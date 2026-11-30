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
func TestScanFindsThisProcess(t *testing.T) {
	p := filepath.Join(t.TempDir(), "held")
	dev, ino, _ := openTarget(t, p)

	s := ScanFor(System{}, dev, ino, DefaultLimits())
	if s.State != ScanFound {
		t.Fatalf("state: got %v want ScanFound (%q)", s.State, s.Lines())
	}
	if !s.Complete() {
		t.Fatalf("a clean walk over /proc is complete: %q", s.Lines())
	}
	me := os.Getpid()
	for _, m := range s.Matches {
		if m.PID == me {
			if len(m.FDs) == 0 {
				t.Fatalf("own match has no descriptor: %+v", m)
			}
			return
		}
	}
	t.Fatalf("the scan did not see this process (%d) holding the file: %+v", me, s.Matches)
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
	if s.State != ScanNothing {
		t.Fatalf("state: got %v want ScanNothing (%q)", s.State, s.Lines())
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
