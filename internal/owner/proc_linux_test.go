//go:build linux

package owner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/atop0914/lockwhy/internal/locks"
)

// openTarget opens a file and returns the dev/inode the kernel will use for it.
func openTarget(t *testing.T, path string) (locks.Dev, uint64, *os.File) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { _ = f.Close() })
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return locks.SplitDev(uint64(st.Dev)), uint64(st.Ino), f
}

func TestSystemReadsARealTaskName(t *testing.T) {
	sys := System{}
	got, err := sys.Comm(os.Getpid())
	if err != nil {
		t.Fatalf("Comm(self): %v", err)
	}
	want, err := os.ReadFile("/proc/self/comm")
	if err != nil {
		t.Fatalf("read /proc/self/comm: %v", err)
	}
	if got != string(want) {
		t.Fatalf("Comm: got %q want %q", got, want)
	}
	if n := NameOf(sys, os.Getpid()); n.State != NameKnown || n.Comm == "" {
		t.Fatalf("NameOf(self): %+v", n)
	}
}

func TestFDsSeeAFileThisProcessHasOpen(t *testing.T) {
	p := filepath.Join(t.TempDir(), "held")
	dev, ino, f := openTarget(t, p)

	fds, err := System{}.FDs(os.Getpid())
	if err != nil {
		t.Fatalf("FDs: %v", err)
	}
	found := false
	for _, fd := range fds {
		if fd.Err == nil && fd.Dev == dev && fd.Inode == ino {
			found = true
		}
	}
	if !found {
		t.Fatalf("descriptor on %s (fd %d) is not in the list", p, f.Fd())
	}
}

// The scan is the answer to "which descriptors could an OFD lock live on", so
// its one non-negotiable property is that it finds a descriptor this process
// really holds.
//
// What it cannot assert here is that the walk was complete: on any machine with
// more than one user, a non-root walk is refused by other users' processes, and
// that is the true answer rather than a defect. So the assertion is the coupling
// instead — a complete walk may present the list as the list, a partial one may
// not, and a partial one must count its gaps.
func TestScanFindsThisProcess(t *testing.T) {
	p := filepath.Join(t.TempDir(), "held")
	dev, ino, _ := openTarget(t, p)

	s := ScanFor(System{}, dev, ino, DefaultLimits())
	if s.State != ScanFound {
		t.Fatalf("state: got %v want ScanFound (%q)", s.State, s.Lines())
	}
	me := os.Getpid()
	found := false
	for _, m := range s.Matches {
		if m.PID == me {
			if len(m.FDs) == 0 {
				t.Fatalf("own match has no descriptor: %+v", m)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("the scan did not see this process (%d) holding the file: %+v", me, s.Matches)
	}
	assertListMatchesTheWalk(t, s)
}

// assertListMatchesTheWalk is the invariant that has to hold in every
// environment: what the report claims about its own completeness must agree
// with what the walk actually achieved.
func assertListMatchesTheWalk(t *testing.T, s Scan) {
	t.Helper()
	lines := strings.Join(s.Lines(), " ")
	if s.Complete() {
		if !strings.Contains(lines, "does not prove which") {
			t.Fatalf("a complete list must say what it still does not prove: %q", lines)
		}
		return
	}
	if strings.Contains(lines, "does not prove which") {
		t.Fatalf("a partial walk presented its list as the list: %q", lines)
	}
	if !strings.Contains(lines, "gaps:") {
		t.Fatalf("a partial walk must count its gaps: %q", lines)
	}
}

// An unlinked file is still locked and still open, and its descriptor still
// points at the inode. A scan that skipped it would report nothing for a lock
// the table clearly lists.
func TestScanMatchesAnUnlinkedButOpenFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "gone")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	dev, ino, _ := openTarget(t, p)
	if err := os.Remove(p); err != nil {
		t.Fatalf("remove: %v", err)
	}

	s := ScanFor(System{}, dev, ino, DefaultLimits())
	if s.State != ScanFound {
		t.Fatalf("state: got %v want ScanFound (%q)", s.State, s.Lines())
	}
}

func TestScanFindsNothingForAFileNobodyHasOpen(t *testing.T) {
	p := filepath.Join(t.TempDir(), "closed")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	var st syscall.Stat_t
	if err := syscall.Stat(p, &st); err != nil {
		t.Fatalf("stat: %v", err)
	}
	s := ScanFor(System{}, locks.SplitDev(uint64(st.Dev)), uint64(st.Ino), DefaultLimits())
	// The kernel fact is that nothing here has it open. Whether the walk could
	// prove that everywhere depends on who is running it: another user's
	// descriptors are refused, and then the honest answer is "incomplete"
	// rather than "nothing".
	if len(s.Matches) != 0 {
		t.Fatalf("a file nobody opened was matched: %+v", s.Matches)
	}
	if s.State != ScanNothing && s.State != ScanIncomplete {
		t.Fatalf("state: got %v want ScanNothing or ScanIncomplete", s.State)
	}
	if s.State == ScanNothing && !s.Complete() {
		t.Fatalf("an absence was claimed by an incomplete walk: %q", s.Lines())
	}
	if s.State == ScanIncomplete && strings.Contains(strings.Join(s.Lines(), " "), "no process visible") {
		t.Fatalf("an incomplete walk claimed an absence: %q", s.Lines())
	}
	if s.Namespace == "" || !strings.HasPrefix(s.Namespace, "pid:[") {
		t.Fatalf("the walk should name the namespace it covered, got %q", s.Namespace)
	}
}

func TestVerifyAgreesWithARealDescriptor(t *testing.T) {
	p := filepath.Join(t.TempDir(), "held")
	dev, ino, _ := openTarget(t, p)

	if v := Verify(System{}, os.Getpid(), dev, ino, DefaultLimits()); v.State != OpenYes {
		t.Fatalf("state: got %v want OpenYes (err %v)", v.State, v.Err)
	}

	other := filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(other, []byte("y"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	var st syscall.Stat_t
	if err := syscall.Stat(other, &st); err != nil {
		t.Fatalf("stat: %v", err)
	}
	if v := Verify(System{}, os.Getpid(), locks.SplitDev(uint64(st.Dev)), uint64(st.Ino), DefaultLimits()); v.State != OpenNo {
		t.Fatalf("a file we never opened: state got %v want OpenNo", v.State)
	}
}

// A pid that has exited is gone from /proc. That is a different answer from
// "the name could not be read", and the report says which.
func TestNameOfAnExitedProcess(t *testing.T) {
	cmd := exec.Command("/bin/true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("run helper: %v", err)
	}
	pid := cmd.Process.Pid
	n := NameOf(System{}, pid)
	if n.State != NameNotListed {
		t.Fatalf("state: got %v want NameNotListed (pid %d)", n.State, pid)
	}
	if !strings.Contains(strings.Join(n.Lines(), " "), "another pid namespace") {
		t.Fatalf("the absent-pid sentence must carry both readings: %q", n.Lines())
	}
}
