//go:build linux

package probe

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/atop0914/lockwhy/internal/locks"
)

// The helper is this test binary re-executed with an environment marker. It
// takes a real lock and then blocks until its stdin closes, which is the only
// way to have the kernel hold something while this process asks about it.
// Nothing below is mocked: every assertion is about what the kernel does.
func TestMain(m *testing.M) {
	if mode := os.Getenv("LOCKWHY_PROBE_HOLD"); mode != "" {
		holdAndWait(mode)
		return
	}
	os.Exit(m.Run())
}

func holdAndWait(mode string) {
	if err := hold(os.Getenv("LOCKWHY_PROBE_HOLD_PATH"), mode); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "helper: %v\n", err)
		os.Exit(1)
	}
	if _, err := fmt.Println("ready"); err != nil {
		os.Exit(1)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func hold(path, mode string) error {
	kind, rest, _ := strings.Cut(mode, ":")
	read := strings.HasSuffix(kind, "-read")
	flags := syscall.O_RDWR
	if read {
		flags = syscall.O_RDONLY
	}
	fd, err := syscall.Open(path, flags, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	switch kind {
	case "flock-ex":
		return syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
	case "flock-sh":
		return syscall.Flock(fd, syscall.LOCK_SH|syscall.LOCK_NB)
	}
	startText, lengthText, ok := strings.Cut(rest, ":")
	if !ok {
		return fmt.Errorf("mode %q wants START:LENGTH after the kind", mode)
	}
	start, err := strconv.ParseInt(startText, 10, 64)
	if err != nil {
		return fmt.Errorf("start %q: %w", startText, err)
	}
	length, err := strconv.ParseInt(lengthText, 10, 64)
	if err != nil {
		return fmt.Errorf("length %q: %w", lengthText, err)
	}
	typ := int16(syscall.F_WRLCK)
	cmd := syscall.F_SETLK
	if read {
		typ = int16(syscall.F_RDLCK)
	}
	if strings.HasPrefix(kind, "ofd") {
		cmd = fcntlOFDSetLK
	}
	return syscall.FcntlFlock(uintptr(fd), cmd, &syscall.Flock_t{
		Type: typ, Whence: io.SeekStart, Start: start, Len: length})
}

type held struct{ release func() }

func startHolder(t *testing.T, path, mode string) held {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "LOCKWHY_PROBE_HOLD="+mode, "LOCKWHY_PROBE_HOLD_PATH="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatalf("helper never reported ready: %v", err)
	}
	if strings.TrimSpace(line) != "ready" {
		_ = cmd.Process.Kill()
		t.Fatalf("helper said %q", line)
	}
	return held{release: func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}}
}

func tempFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "trial.dat")
	if err := os.WriteFile(p, []byte("0123456789abcdef"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	return p
}

func fixedClock() func() time.Time { return func() time.Time { return at } }

// A trial that succeeds must leave nothing behind. This is the assertion behind
// "take it and give it straight back": the table is read again after the
// attempt, and a record on this inode would mean the lock outlived the answer.
func TestTrialLeavesNoRecordBehind(t *testing.T) {
	p := tempFile(t)
	sys := System{Path: p, Now: fixedClock()}

	a := sys.Try(MechPOSIX, writeTen)
	if a.Outcome != Succeeded || a.ReleaseErr != nil {
		t.Fatalf("a trial on a free file did not simply succeed: %s", a.Line())
	}
	if !a.At.Equal(at) {
		t.Fatalf("the attempt did not use the injected clock: %v", a.At)
	}

	target, err := locks.System{}.Locate(p)
	if err != nil {
		t.Fatalf("locate: %v", err)
	}
	tbl, err := locks.System{}.Table()
	if err != nil {
		t.Fatalf("read the table after the trial: %v", err)
	}
	if recs := tbl.OnInode(target.Dev, target.Inode); len(recs) != 0 {
		for _, r := range recs {
			t.Errorf("the trial left a record behind: %q", r.Raw)
		}
	}
}

// The flagship case: a held range refuses and the bytes beside it do not.
func TestHeldRangeRefusesAndTheNextRangeIsGranted(t *testing.T) {
	p := tempFile(t)
	h := startHolder(t, p, "posix:0:10")
	defer h.release()
	sys := System{Path: p, Now: fixedClock()}

	a := sys.Try(MechPOSIX, writeTen)
	if a.Outcome != Refused || a.Code != "EAGAIN" {
		t.Fatalf("a held [0,10) was not refused: %s", a.Line())
	}
	// The OFD mechanism asks the same space from another description, so it
	// must be refused too. If it were granted, the two would be in different
	// spaces and the whole model would be wrong.
	a = sys.Try(MechOFD, writeTen)
	if a.Outcome != Refused {
		t.Fatalf("an OFD trial was not refused by a POSIX holder: %s", a.Line())
	}

	next := Intent{Class: locks.ClassPOSIX, Access: locks.AccessWrite, Start: 10, End: 20}
	for _, m := range []Mechanism{MechPOSIX, MechOFD} {
		if a := sys.Try(m, next); a.Outcome != Succeeded {
			t.Fatalf("%s on the free range beside the holder was not granted: %s", m, a.Line())
		}
	}
}

// The claim the tool is built on, asserted against the kernel from the trial
// side: a byte-range trial does not see a flock, and a flock trial does not see
// a byte-range lock.
func TestTheTwoSpacesDoNotSeeEachOther(t *testing.T) {
	p := tempFile(t)
	whole := Intent{Class: locks.ClassFlock, Access: locks.AccessWrite, EndIsEOF: true}

	h := startHolder(t, p, "posix:0:10")
	if a := (System{Path: p, Now: fixedClock()}).Try(MechFlock, whole); a.Outcome != Succeeded {
		h.release()
		t.Fatalf("a flock trial was refused by a POSIX holder: %s", a.Line())
	}
	h.release()

	h = startHolder(t, p, "flock-ex")
	defer h.release()
	sys := System{Path: p, Now: fixedClock()}
	if a := sys.Try(MechPOSIX, writeTen); a.Outcome != Succeeded {
		t.Fatalf("a byte-range trial was refused by a flock holder: %s", a.Line())
	}
	if a := sys.Try(MechFlock, whole); a.Outcome != Refused {
		t.Fatalf("a flock trial was not refused by a flock holder: %s", a.Line())
	}
}

// Read against read is granted, so a trial of a read request must be granted
// beside a reader. Probing a read request with a write lock would report a
// conflict here that the kernel does not have.
func TestReadTrialBesideAReaderIsGranted(t *testing.T) {
	p := tempFile(t)
	h := startHolder(t, p, "posix-read:0:10")
	defer h.release()
	sys := System{Path: p, Now: fixedClock()}

	readTen := Intent{Class: locks.ClassPOSIX, Access: locks.AccessRead, Start: 0, End: 10}
	for _, m := range []Mechanism{MechPOSIX, MechOFD} {
		if a := sys.Try(m, readTen); a.Outcome != Succeeded {
			t.Fatalf("%s of a read range beside a reader was not granted: %s", m, a.Line())
		}
	}
	if a := sys.Try(MechPOSIX, writeTen); a.Outcome != Refused {
		t.Fatalf("a write trial beside a reader was not refused: %s", a.Line())
	}
}

// A path this process cannot ask about is not evidence. The directory makes the
// kernel refuse the open, which is the real version of "the question was never
// put"; a report that called this a conflict would invent a holder.
func TestUnopenablePathIsNotEvidence(t *testing.T) {
	sys := System{Path: t.TempDir(), Now: fixedClock()}
	a := sys.Try(MechPOSIX, writeTen)
	if a.Outcome != Unproven {
		t.Fatalf("a directory was reported as an answer: %s", a.Line())
	}
	if a.Called {
		t.Fatalf("the lock call was recorded as made: %+v", a)
	}
	if !strings.Contains(a.Reason, "opened") {
		t.Fatalf("the reason does not say the file could not be opened: %q", a.Reason)
	}

	missing := System{Path: filepath.Join(t.TempDir(), "absent"), Now: fixedClock()}
	whole := Intent{Class: locks.ClassFlock, Access: locks.AccessWrite, EndIsEOF: true}
	if a := missing.Try(MechFlock, whole); a.Outcome != Unproven || a.Called {
		t.Fatalf("a missing file was reported as an answer: %s", a.Line())
	}
}

// A write lock on a descriptor opened for reading is the kernel saying the call
// is wrong (EBADF), not the kernel saying someone is in the way. The two arrive
// from the same call and must not be classified alike.
func TestWriteLockOnAReadOnlyDescriptorIsNotAConflict(t *testing.T) {
	p := tempFile(t)
	fd, err := syscall.Open(p, syscall.O_RDONLY, 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = syscall.Close(fd) }()

	err = takeLock(fd, MechPOSIX, writeTen, 10)
	if err == nil {
		t.Fatal("a write lock on a read-only descriptor was granted")
	}
	if isConflict(err) {
		t.Fatalf("EBADF was classified as a conflict: %v", err)
	}
	if got := errnoName(err); got != "EBADF" {
		t.Fatalf("errno was named %q, want EBADF", got)
	}
}

// Every attempt must give its descriptor back. The lock is released either way,
// because closing is what does it, so a leaked descriptor is invisible to the
// table and only a count catches it — and a tool that asks in a loop must not
// leak one per question.
func TestTrialLeaksNoDescriptors(t *testing.T) {
	p := tempFile(t)
	sys := System{Path: p, Now: fixedClock()}
	before := openFDs(t)
	for i := 0; i < 5; i++ {
		if a := sys.Try(MechPOSIX, writeTen); a.Outcome != Succeeded {
			t.Fatalf("attempt %d did not succeed: %s", i, a.Line())
		}
	}
	if after := openFDs(t); after != before {
		t.Fatalf("five attempts left %d descriptor(s) behind (%d -> %d)", after-before, before, after)
	}
}

func openFDs(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatalf("read /proc/self/fd: %v", err)
	}
	return len(entries)
}

// The trial must ask for exactly the bytes named. A length computed as an end
// offset instead of a length would reach past the request, and reaching past it
// is the direction that turns a free range into a refusal.
func TestTrialAsksOnlyForTheBytesRequested(t *testing.T) {
	p := tempFile(t)
	h := startHolder(t, p, "posix:20:10")
	defer h.release()
	sys := System{Path: p, Now: fixedClock()}

	// [10,20) ends one byte before the holder's [20,30) starts, so a trial
	// that started at 10 with a length of 20 would overlap it and be refused.
	next := Intent{Class: locks.ClassPOSIX, Access: locks.AccessWrite, Start: 10, End: 20}
	for _, m := range []Mechanism{MechPOSIX, MechOFD} {
		if a := sys.Try(m, next); a.Outcome != Succeeded {
			t.Fatalf("%s reached past [10,20) and was refused: %s", m, a.Line())
		}
	}
}

// A request the encoder cannot express must be refused here, not turned into a
// question about different bytes: fcntl reads a negative length as a range that
// extends backwards from the start.
func TestUnencodableRangeIsRefusedBeforeTheCall(t *testing.T) {
	p := tempFile(t)
	a := (System{Path: p, Now: fixedClock()}).Try(MechPOSIX,
		Intent{Class: locks.ClassPOSIX, Access: locks.AccessWrite, Start: 10, End: 10})
	if a.Outcome != Unproven || a.Called {
		t.Fatalf("an empty range was put to the kernel: %s", a.Line())
	}
}
