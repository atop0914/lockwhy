//go:build linux

package main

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
)

// fcntlCommandOFDSetLK is F_OFD_SETLK (0x25). The standard library's syscall
// package defines it only on loong64, s390x and riscv64 — all as 0x25 — because
// the command number is architecture-independent. The tests that use it would
// fail with EINVAL if that were not true here.
const fcntlCommandOFDSetLK = 0x25

func TestMain(m *testing.M) {
	if mode := os.Getenv("LOCKWHY_HOLD"); mode != "" {
		holdAndWait(mode)
		return
	}
	// The queue tests need a process that is genuinely blocked, which is a
	// different shape from a holder: it must not print ready until it holds
	// something, and it must never return from the blocking call.
	if path := os.Getenv("LOCKWHY_WAIT_BLOCK"); path != "" {
		waitAndBlock()
		return
	}
	// The watch tests need a process that takes and releases a lock on
	// command, so the test decides the instant the kernel state changes
	// instead of racing a sleep.
	if path := os.Getenv("LOCKWHY_GATE"); path != "" {
		gatedHold(path)
		return
	}
	os.Exit(m.Run())
}

// holdAndWait is the helper process: it takes a real lock and then reports
// ready, holding the lock until its stdin closes. Every verdict test below is
// an assertion about what the kernel says while another process really holds
// something — nothing here is mocked.
func holdAndWait(mode string) {
	if err := hold(os.Getenv("LOCKWHY_HOLD_PATH"), mode); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "helper: %v\n", err)
		os.Exit(1)
	}
	// The ownership tests need a task name that provably belongs to this
	// process, so the helper sets one and reports back the name the kernel
	// actually holds. If the kernel did not take it, the test fails on a
	// mismatch instead of quietly matching something else.
	named := ""
	if name := os.Getenv("LOCKWHY_HOLD_NAME"); name != "" {
		got, err := setTaskName(name)
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "helper: set task name: %v\n", err)
			os.Exit(1)
		}
		named = " " + got
	}
	if _, err := fmt.Println("ready" + named); err != nil {
		os.Exit(1)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// setTaskName makes /proc/<pid>/comm hold name and returns what the kernel
// reports having kept, so a rename that did not take is a failure here rather
// than a puzzling assertion later.
//
// comm is a label on a *thread*, and /proc/<pid>/comm is the thread group
// leader's. prctl(PR_SET_NAME) renames whichever thread happens to run the
// call, and Go gives no guarantee that this goroutine is on the leader — the
// helper opens a file and takes a lock first, and a syscall is enough to have
// the goroutine resumed on another M. Measured: prctl from a worker thread
// leaves /proc/self/comm at the binary's name while /proc/thread-self/comm
// carries the new one, which is how this helper once reported
// "ready lockwhy.test" on CI. Writing the leader's own comm entry has no such
// dependency: any thread in the group may write it (same_thread_group).
func setTaskName(name string) (string, error) {
	entry := fmt.Sprintf("/proc/self/task/%d/comm", os.Getpid())
	if err := os.WriteFile(entry, []byte(name), 0); err != nil {
		return "", err
	}
	b, err := os.ReadFile("/proc/self/comm")
	if err != nil {
		return "", err
	}
	got := strings.TrimSpace(string(b))
	if got != name {
		return got, fmt.Errorf("%s was written with %q, the kernel kept %q", entry, name, got)
	}
	return got, nil
}

func hold(path, mode string) error {
	kind, rest, _ := strings.Cut(mode, ":")
	flags := syscall.O_RDWR
	if strings.HasSuffix(kind, "-read") {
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
	if strings.HasSuffix(kind, "-read") {
		typ = int16(syscall.F_RDLCK)
	}
	if strings.HasPrefix(kind, "ofd-") {
		cmd = fcntlCommandOFDSetLK
	}
	lk := syscall.Flock_t{Type: typ, Whence: io.SeekStart, Start: start, Len: length}
	if err := syscall.FcntlFlock(uintptr(fd), cmd, &lk); err != nil {
		return fmt.Errorf("%s on [%d,%d+%d): %w", mode, start, start, length, err)
	}
	return nil
}

type holder struct {
	pid     int
	release func()
}

func startHolder(t *testing.T, path, mode string) holder {
	t.Helper()
	return startNamedHolder(t, path, mode, "")
}

// startNamedHolder starts the helper with a task name of our choosing. The name
// comes back from the helper's own /proc/self/comm, so a failure to rename is
// reported rather than silently weakening the assertion that follows.
func startNamedHolder(t *testing.T, path, mode, name string) holder {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "LOCKWHY_HOLD="+mode, "LOCKWHY_HOLD_PATH="+path)
	if name != "" {
		cmd.Env = append(cmd.Env, "LOCKWHY_HOLD_NAME="+name)
	}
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
	line = strings.TrimSpace(line)
	if line != "ready" && line != "ready "+name {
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

// The claim the tool is built on, asserted end to end against a real lock: a
// held flock refuses a flock and does not refuse a byte-range lock. If anyone
// ever folds the three classes into one space, this is the test that fails.
func TestFlockRefusesFlockAndNotByteRange(t *testing.T) {
	p := tempFile(t)
	h := startHolder(t, p, "flock-ex")
	defer h.release()

	code, out, errOut := runFor(t, "-want", "flock", p)
	if code != exitBlocked {
		t.Fatalf("flock vs a held flock: exit %d want %d (stdout %q stderr %q)",
			code, exitBlocked, out, errOut)
	}
	if !strings.Contains(out, "blocked:") {
		t.Fatalf("output does not say blocked: %q", out)
	}
	if !strings.Contains(out, "pid "+strconv.Itoa(h.pid)) {
		t.Fatalf("output does not name the holder %d: %q", h.pid, out)
	}

	code, out, errOut = runFor(t, "-want", "posix:write", p)
	if code != exitOK {
		t.Fatalf("POSIX vs a held flock: exit %d want %d (stdout %q stderr %q)",
			code, exitOK, out, errOut)
	}
	if !strings.Contains(out, "free:") {
		t.Fatalf("output does not say free: %q", out)
	}
	if strings.Contains(out, "blocked:") {
		t.Fatalf("a flock refused a byte-range lock: %q", out)
	}
	if !strings.Contains(out, "do not conflict") {
		t.Fatalf("the report must explain why the flock was ignored: %q", out)
	}
	if !strings.Contains(out, "taken afterwards") {
		t.Fatalf("a free answer must say a later lock is not covered: %q", out)
	}
}

func TestSharedFlockRefusesOnlyWriters(t *testing.T) {
	p := tempFile(t)
	h := startHolder(t, p, "flock-sh")
	defer h.release()

	if code, out, _ := runFor(t, "-want", "flock:read", p); code != exitOK {
		t.Fatalf("read vs a shared flock: exit %d want %d (%q)", code, exitOK, out)
	}
	if code, out, _ := runFor(t, "-want", "flock:write", p); code != exitBlocked {
		t.Fatalf("write vs a shared flock: exit %d want %d (%q)", code, exitBlocked, out)
	}
}

// The kernel prints a record's last byte, so a ten-byte lock at offset 0 covers
// bytes 0..9. Asking about 9:10 must be refused and 10:20 must not be, or the
// tool is answering about the wrong byte.
func TestRangeBoundariesAgainstTheKernel(t *testing.T) {
	p := tempFile(t)
	h := startHolder(t, p, "posix-write:0:10")
	defer h.release()

	cases := []struct {
		span string
		want int
		why  string
	}{
		{"0:10", exitBlocked, "the held range itself"},
		{"9:10", exitBlocked, "byte 9 is the last byte the record covers"},
		{"10:20", exitOK, "adjacent: the lock ends at 10"},
		{"10:EOF", exitOK, "adjacent, open on the right"},
	}
	for _, tc := range cases {
		code, out, errOut := runFor(t, "-want", "posix:write", "-span", tc.span, p)
		if code != tc.want {
			t.Errorf("%s (%s): exit %d want %d (stdout %q stderr %q)", tc.span, tc.why, code, tc.want, out, errOut)
		}
	}

	// The same boundaries for a reader, which the write lock also refuses.
	if code, out, _ := runFor(t, "-want", "posix:read", "-span", "0:10", p); code != exitBlocked {
		t.Fatalf("read inside a write lock: exit %d want %d (%q)", code, exitBlocked, out)
	}
	if code, out, _ := runFor(t, "-want", "posix:read", "-span", "10:20", p); code != exitOK {
		t.Fatalf("read past the end of a write lock: exit %d want %d (%q)", code, exitOK, out)
	}
}

// An OFD lock and a POSIX lock are one space; a flock is not in it.
func TestOFDLockSharesTheByteRangeSpace(t *testing.T) {
	p := tempFile(t)
	h := startHolder(t, p, "ofd-write:0:0") // length 0 is "to EOF"
	defer h.release()

	code, out, errOut := runFor(t, "-want", "posix:write", p)
	if code != exitBlocked {
		t.Fatalf("POSIX vs a held OFD write lock: exit %d want %d (stdout %q stderr %q)",
			code, exitBlocked, out, errOut)
	}
	if !strings.Contains(out, "no owning process") {
		t.Fatalf("an OFD lock has no pid and the report must say so: %q", out)
	}
	if code, out, _ := runFor(t, "-want", "flock", p); code != exitOK {
		t.Fatalf("flock vs a held OFD lock: exit %d want %d (%q)", code, exitOK, out)
	}
}

func TestUnlockedFileIsFreeInWantMode(t *testing.T) {
	p := tempFile(t)
	code, out, errOut := runFor(t, "-want", "flock", p)
	if code != exitOK {
		t.Fatalf("exit %d want %d (stderr %q)", code, exitOK, errOut)
	}
	if !strings.Contains(out, "free:") {
		t.Fatalf("output does not say free: %q", out)
	}
}

// A table that could not be read must never become a verdict, in either mode.
func TestUnreadableTableIsUnknownInWantMode(t *testing.T) {
	p := tempFile(t)
	code, out, errOut := runFor(t, "-tables", filepath.Join(t.TempDir(), "absent"), "-want", "flock", p)
	if code != exitUnknown {
		t.Fatalf("exit %d want %d", code, exitUnknown)
	}
	if strings.Contains(out, "free") {
		t.Fatalf("an unread table produced a verdict: %q", out)
	}
	if !strings.Contains(errOut, "not the same as") {
		t.Fatalf("stderr must separate the two answers: %q", errOut)
	}
}

func TestLeaseRequestIsUnknownViaCLI(t *testing.T) {
	p := tempFile(t)
	code, out, _ := runFor(t, "-want", "lease", p)
	if code != exitUnknown {
		t.Fatalf("exit %d want %d (%q)", code, exitUnknown, out)
	}
	if strings.Contains(out, "free") {
		t.Fatalf("a lease question got a verdict: %q", out)
	}
	if !strings.Contains(out, "lease") {
		t.Fatalf("the report should say why it cannot answer: %q", out)
	}
}

func TestWantUsageErrors(t *testing.T) {
	p := tempFile(t)
	cases := []struct {
		name string
		args []string
	}{
		{"unknown class", []string{"-want", "nonsense", p}},
		{"rw is a state", []string{"-want", "flock:rw", p}},
		{"unknown access", []string{"-want", "posix:exclusive", p}},
		{"span without want", []string{"-span", "0:10", p}},
		{"flock with a range", []string{"-want", "flock", "-span", "0:10", p}},
		{"end before start", []string{"-want", "posix", "-span", "10:5", p}},
		{"empty range", []string{"-want", "posix", "-span", "5:5", p}},
		{"range is not start:end", []string{"-want", "posix", "-span", "0-10", p}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errOut := runFor(t, tc.args...)
			if code != exitUsage {
				t.Fatalf("exit %d want %d (stdout %q stderr %q)", code, exitUsage, out, errOut)
			}
			if strings.TrimSpace(errOut) == "" {
				t.Fatalf("%s was rejected without a reason", tc.name)
			}
		})
	}
}

// When a record with a finite end is on screen the report shows two notations,
// so it says what the difference is instead of leaving an off-by-one to be
// discovered.
func TestBlockedReportExplainsBothRangeNotations(t *testing.T) {
	p := tempFile(t)
	h := startHolder(t, p, "posix-write:0:10")
	defer h.release()

	code, out, _ := runFor(t, "-want", "posix:write", "-span", "0:10", p)
	if code != exitBlocked {
		t.Fatalf("exit %d want %d (%q)", code, exitBlocked, out)
	}
	if !strings.Contains(out, "0..9") {
		t.Fatalf("the record should be printed as the kernel printed it: %q", out)
	}
	if !strings.Contains(out, "0,10)") {
		t.Fatalf("the request should be printed half-open: %q", out)
	}
	if !strings.Contains(out, "half-open") {
		t.Fatalf("the report must explain the two notations: %q", out)
	}
}
