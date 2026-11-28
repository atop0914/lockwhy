//go:build linux

package locks

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// The helper process is this test binary re-executed with an environment
// marker. It takes a real flock and then blocks until its stdin closes, which
// is what lets the parent read the kernel's table while the lock is genuinely
// held by another process. Nothing here is mocked: the assertion is about what
// /proc/locks says while a real lock exists.
func TestMain(m *testing.M) {
	if os.Getenv("LOCKWHY_HELPER") == "1" {
		helperHold()
		return
	}
	os.Exit(m.Run())
}

func helperHold() {
	path := os.Getenv("LOCKWHY_HELPER_PATH")
	fd, err := syscall.Open(path, syscall.O_RDWR, 0)
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper open: %v\n", err)
		os.Exit(1)
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		fmt.Fprintf(os.Stderr, "helper flock: %v\n", err)
		os.Exit(1)
	}
	if _, err := fmt.Println("ready"); err != nil {
		os.Exit(1)
	}
	// Hold until the parent closes the pipe. Releasing earlier would make the
	// parent's read racy in exactly the way this test exists to avoid.
	_, _ = io.Copy(io.Discard, os.Stdin)
	_ = syscall.Close(fd)
}

type holder struct {
	pid     int
	release func()
}

func startHolder(t *testing.T, path string) holder {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "LOCKWHY_HELPER=1", "LOCKWHY_HELPER_PATH="+path)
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
	if line != "ready\n" {
		_ = cmd.Process.Kill()
		t.Fatalf("helper said %q", line)
	}
	return holder{
		pid: cmd.Process.Pid,
		release: func() {
			_ = stdin.Close()
			_ = cmd.Wait()
		},
	}
}

func newFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "held.lock")
	if err := os.WriteFile(p, []byte("lockwhy"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	return p
}

func TestRealFlockIsVisibleWithItsOwner(t *testing.T) {
	sys := System{}
	p := newFile(t)
	target, err := sys.Locate(p)
	if err != nil {
		t.Fatalf("Locate: %v", err)
	}

	h := startHolder(t, p)
	defer h.release()

	tbl, err := sys.Table()
	if err != nil {
		t.Fatalf("Table: %v", err)
	}
	recs := tbl.OnInode(target.Dev, target.Inode)
	if len(recs) == 0 {
		t.Fatalf("a real flock is held on %s (%s/%d) but the kernel's table has no record",
			p, target.Dev, target.Inode)
	}
	var found bool
	for _, r := range recs {
		if r.Class != ClassFlock {
			t.Errorf("unexpected class %q on a file only flocked", r.Class)
			continue
		}
		if r.Blocked {
			t.Errorf("holder line parsed as a waiter")
		}
		if r.PID != h.pid {
			t.Errorf("owner pid: got %d want %d", r.PID, h.pid)
		}
		if !r.EndIsEOF || r.Start != 0 {
			t.Errorf("flock covers the whole file, got %s", r.Range())
		}
		found = true
	}
	if !found {
		t.Fatalf("no FLOCK record among %d records", len(recs))
	}
}

// A file that nobody locked must not appear. This is the reverse assertion: a
// tool that reports phantom locks is worse than one that reports nothing,
// because the user goes looking for a process that never existed.
func TestUnlockedFileHasNoRecord(t *testing.T) {
	sys := System{}
	p := newFile(t)
	target, err := sys.Locate(p)
	if err != nil {
		t.Fatalf("Locate: %v", err)
	}
	tbl, err := sys.Table()
	if err != nil {
		t.Fatalf("Table: %v", err)
	}
	if recs := tbl.OnInode(target.Dev, target.Inode); len(recs) != 0 {
		t.Fatalf("unlocked file reported %d lock records", len(recs))
	}
}

func TestRecordDisappearsWhenHolderExits(t *testing.T) {
	sys := System{}
	p := newFile(t)
	target, err := sys.Locate(p)
	if err != nil {
		t.Fatalf("Locate: %v", err)
	}
	h := startHolder(t, p)

	tbl, err := sys.Table()
	if err != nil {
		t.Fatalf("Table: %v", err)
	}
	if len(tbl.OnInode(target.Dev, target.Inode)) == 0 {
		t.Fatal("no record while the helper holds the lock")
	}

	h.release()

	deadline := time.Now().Add(5 * time.Second)
	for {
		tbl, err = sys.Table()
		if err != nil {
			t.Fatalf("Table: %v", err)
		}
		if len(tbl.OnInode(target.Dev, target.Inode)) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("record survived the holder's exit: %+v", tbl.OnInode(target.Dev, target.Inode))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// This test guards the fact the whole tool is built on: on a local Linux
// filesystem a flock and a POSIX byte-range lock on the same inode do not
// conflict. The kernel lists them side by side with the same device and inode.
//
// It is written as an assertion on the kernel, not on our code, so that a
// kernel or filesystem that changes the rule breaks this test instead of
// silently making lockwhy give the wrong answer.
func TestFlockAndPOSIXAreSeparateLockSpaces(t *testing.T) {
	sys := System{}
	p := newFile(t)
	target, err := sys.Locate(p)
	if err != nil {
		t.Fatalf("Locate: %v", err)
	}

	h := startHolder(t, p)
	defer h.release()

	fd, err := syscall.Open(p, syscall.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = syscall.Close(fd) }()

	lk := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: io.SeekStart, Start: 0, Len: 0}
	if err := syscall.FcntlFlock(uintptr(fd), syscall.F_SETLK, &lk); err != nil {
		t.Fatalf("POSIX write lock refused while a flock is held (%v); "+
			"if this is real, the two lock spaces are not independent here and the report must say so", err)
	}
	defer func() {
		unlock := syscall.Flock_t{Type: syscall.F_UNLCK, Whence: io.SeekStart, Start: 0, Len: 0}
		_ = syscall.FcntlFlock(uintptr(fd), syscall.F_SETLK, &unlock)
	}()

	tbl, err := sys.Table()
	if err != nil {
		t.Fatalf("Table: %v", err)
	}
	var flock, posix int
	for _, r := range tbl.OnInode(target.Dev, target.Inode) {
		switch r.Class {
		case ClassFlock:
			flock++
		case ClassPOSIX:
			posix++
		}
	}
	if flock == 0 || posix == 0 {
		t.Fatalf("expected both records on one inode, got %d flock %d posix", flock, posix)
	}
}

func TestLocateFollowsSymlinks(t *testing.T) {
	sys := System{}
	p := newFile(t)
	link := filepath.Join(filepath.Dir(p), "link.lock")
	if err := os.Symlink(p, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	a, err := sys.Locate(p)
	if err != nil {
		t.Fatalf("Locate target: %v", err)
	}
	b, err := sys.Locate(link)
	if err != nil {
		t.Fatalf("Locate link: %v", err)
	}
	if a.Inode != b.Inode || a.Dev != b.Dev {
		t.Fatalf("symlink resolved differently: %v/%d vs %v/%d", a.Dev, a.Inode, b.Dev, b.Inode)
	}
}

func TestLocateReportsMissingPath(t *testing.T) {
	sys := System{}
	if _, err := sys.Locate(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Fatal("Locate accepted a path that does not exist")
	}
}

func TestTableReadFailureIsNotAnEmptyTable(t *testing.T) {
	sys := System{TablePath: filepath.Join(t.TempDir(), "absent")}
	tbl, err := sys.Table()
	if err == nil {
		t.Fatalf("unreadable table returned %+v", tbl)
	}
	if tbl != nil {
		t.Fatalf("failed read returned a non-nil table")
	}
}

// Two things are checked by this round trip: that the decoder inverts the
// encoder, and that a (major, minor) pair survives the 12+20 bit split that the
// kernel uses. Numbers copied from one machine would only pin that machine.
func TestSplitDevRoundTrips(t *testing.T) {
	cases := []Dev{
		{Major: 0, Minor: 129},
		{Major: 8, Minor: 1},
		{Major: 0xfff, Minor: 0xfffff},
		{Major: 0x1000, Minor: 0x100000},
		{Major: 259, Minor: 3},
	}
	for _, want := range cases {
		got := splitDev(makeDev(want.Major, want.Minor))
		if got != want {
			t.Errorf("round trip %v: got %v", want, got)
		}
	}
}

// The device the kernel prints must be the device stat reported, or every lock
// on the file would be filtered out and the file would look unlocked.
func TestLocateMatchesWhatTheTablePrints(t *testing.T) {
	sys := System{}
	p := newFile(t)
	target, err := sys.Locate(p)
	if err != nil {
		t.Fatalf("Locate: %v", err)
	}
	var st syscall.Stat_t
	if err := syscall.Stat(p, &st); err != nil {
		t.Fatalf("stat: %v", err)
	}
	if target.Inode != uint64(st.Ino) {
		t.Fatalf("inode: got %d want %d", target.Inode, st.Ino)
	}
	h := startHolder(t, p)
	defer h.release()
	tbl, err := sys.Table()
	if err != nil {
		t.Fatalf("Table: %v", err)
	}
	if len(tbl.OnInode(target.Dev, target.Inode)) == 0 {
		t.Fatalf("dev %v did not match the table for a file we just locked", target.Dev)
	}
}
