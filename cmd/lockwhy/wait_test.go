//go:build linux

package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/atop0914/lockwhy/internal/locks"
)

// waitAndBlock is the helper process for the queue tests: it optionally takes
// one flock, waits for a byte on stdin, then blocks taking a second one. The
// gate exists because a loop only forms if each process holds its first lock
// before either asks for the second; without it the first process simply wins
// both and there is nothing to draw.
//
// Nothing here is mocked. Every assertion below is about what /proc/locks says
// while real processes are really blocked.
func waitAndBlock() {
	if hold := os.Getenv("LOCKWHY_WAIT_HOLD"); hold != "" {
		if err := holdFlock(hold); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "helper: hold %s: %v\n", hold, err)
			os.Exit(1)
		}
		if _, err := fmt.Println("ready"); err != nil {
			os.Exit(1)
		}
		// The gate is optional: a self-wait needs no coordination, and reading
		// a byte nobody will write would park the helper before it ever asked
		// for the second lock.
		if os.Getenv("LOCKWHY_WAIT_GATE") == "1" {
			if _, err := io.CopyN(io.Discard, os.Stdin, 1); err != nil {
				_, _ = fmt.Fprintf(os.Stderr, "helper: gate: %v\n", err)
				os.Exit(1)
			}
		}
	}

	// Same path as the hold above means two descriptors of one file in one
	// process, which is exactly the self-wait shape.
	fd, err := syscall.Open(os.Getenv("LOCKWHY_WAIT_BLOCK"), syscall.O_RDWR, 0)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "helper: open: %v\n", err)
		os.Exit(1)
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "helper: flock: %v\n", err)
		os.Exit(1)
	}
	// The call returned, which means the queue this helper was supposed to be
	// in never formed. Nothing is printed from here: a holder being torn down
	// also releases this lock, so the two cases look identical at this point.
	// The assertion that a queue exists is the parent's poll of the real table,
	// and it fails with the pids it did and did not see.
}

// holdFlock takes a non-blocking exclusive flock and deliberately never closes
// the descriptor: the lock has to live until this process dies.
func holdFlock(path string) error {
	fd, err := syscall.Open(path, syscall.O_RDWR, 0)
	if err != nil {
		return err
	}
	return syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
}

type queueHelper struct {
	pid   int
	cmd   *exec.Cmd
	stdin io.WriteCloser
}

// startQueueHelper runs the helper. hold may be empty (a pure waiter) and may
// equal block (a self-wait).
func startQueueHelper(t *testing.T, hold, block string, gated bool) queueHelper {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(),
		"LOCKWHY_WAIT_HOLD="+hold,
		"LOCKWHY_WAIT_BLOCK="+block,
	)
	if gated {
		cmd.Env = append(cmd.Env, "LOCKWHY_WAIT_GATE=1")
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
	h := queueHelper{pid: cmd.Process.Pid, cmd: cmd, stdin: stdin}
	t.Cleanup(h.kill)
	if gated {
		line, err := bufio.NewReader(stdout).ReadString('\n')
		if err != nil {
			t.Fatalf("helper never reported ready: %v", err)
		}
		if strings.TrimSpace(line) != "ready" {
			t.Fatalf("helper said %q", line)
		}
	}
	return h
}

// release opens the gate: the helper proceeds to the blocking call.
func (h queueHelper) release() {
	_, _ = h.stdin.Write([]byte("g"))
}

func (h queueHelper) kill() {
	_ = h.cmd.Process.Kill()
	_ = h.cmd.Wait()
}

// waitForQueue blocks until the kernel shows a blocked record for every pid, on
// this file. Polling the real table is the point: it proves the waiter exists
// before the report is asked about it.
func waitForQueue(t *testing.T, path string, pids ...int) locks.Target {
	t.Helper()
	sys := locks.System{}
	tgt, err := sys.Locate(path)
	if err != nil {
		t.Fatalf("Locate: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		tbl, err := sys.Table()
		if err != nil {
			t.Fatalf("Table: %v", err)
		}
		seen := map[int]bool{}
		for _, r := range tbl.OnInode(tgt.Dev, tgt.Inode) {
			if r.Blocked {
				seen[r.PID] = true
			}
		}
		missing := 0
		for _, pid := range pids {
			if !seen[pid] {
				missing++
			}
		}
		if missing == 0 {
			return tgt
		}
		if time.Now().After(deadline) {
			t.Fatalf("no blocked record for %v on %s (saw %v)", pids, path, seen)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The flagship case: a real holder, a real waiter, and a report that names the
// edge between them. Before Day 6 the report could only say "queued behind #36",
// a lock id the reader cannot resolve to a process.
func TestRealQueueNamesTheHolder(t *testing.T) {
	p := tempFile(t)
	holder := startHolder(t, p, "flock-ex")
	waiter := startQueueHelper(t, "", p, false)
	waitForQueue(t, p, waiter.pid)

	code, out, errOut := runFor(t, p)
	if code != exitOK {
		t.Fatalf("exit %d want %d (stderr %q)", code, exitOK, errOut)
	}
	wantEdge := fmt.Sprintf("wait: pid %d is queued for FLOCK WRITE 0..EOF behind pid %d", waiter.pid, holder.pid)
	if !strings.Contains(out, wantEdge) {
		t.Fatalf("report has no edge %q:\n%s", wantEdge, out)
	}
	if !strings.Contains(out, fmt.Sprintf("pid %d holds it and is not queued for anything else", holder.pid)) {
		t.Fatalf("report does not end the chain at the holder:\n%s", out)
	}
	// It must describe one instant, not a diagnosis.
	if !strings.Contains(out, "at the moment the table was read") {
		t.Fatalf("report does not scope itself to one read:\n%s", out)
	}
	for _, banned := range []string{"deadlock", "stuck forever"} {
		if strings.Contains(strings.ToLower(out), banned) {
			t.Fatalf("report claims %q from a single table read:\n%s", banned, out)
		}
	}
}

// A holder with nobody queued has no edge to draw, and the report must not
// grow a queue section to say so.
func TestHolderAloneHasNoQueueSection(t *testing.T) {
	p := tempFile(t)
	h := startHolder(t, p, "flock-ex")
	defer h.release()

	code, out, errOut := runFor(t, p)
	if code != exitOK {
		t.Fatalf("exit %d want %d (stderr %q)", code, exitOK, errOut)
	}
	for _, unwanted := range []string{"wait:", "loop:", "queue:", "self:"} {
		if strings.Contains(out, unwanted) {
			t.Fatalf("a report with no waiter printed %q:\n%s", unwanted, out)
		}
	}
}

// The caller's own request would join the queue, and the report says so —
// without changing the verdict it already gave.
func TestQueueNoteIsAddedWithoutChangingTheVerdict(t *testing.T) {
	p := tempFile(t)
	holder := startHolder(t, p, "flock-ex")
	waiter := startQueueHelper(t, "", p, false)
	waitForQueue(t, p, waiter.pid)

	code, out, errOut := runFor(t, "-want", "flock", p)
	if code != exitBlocked {
		t.Fatalf("exit %d want %d (stderr %q)", code, exitBlocked, errOut)
	}
	if !strings.Contains(out, "blocked:") {
		t.Fatalf("a held flock did not produce a refusal:\n%s", out)
	}
	if !strings.Contains(out, "queue: 1 request(s) are already queued on this lock") {
		t.Fatalf("report does not say the caller would queue:\n%s", out)
	}
	if !strings.Contains(out, fmt.Sprintf("pid %d is queued for FLOCK WRITE 0..EOF behind pid %d", waiter.pid, holder.pid)) {
		t.Fatalf("queue note does not name the edge:\n%s", out)
	}
}

// The queue is per lock space. A flock waiter is not ahead of a byte-range
// request — they never compete — and saying otherwise would invent a delay.
func TestQueueNoteDoesNotCrossLockSpaces(t *testing.T) {
	p := tempFile(t)
	holder := startHolder(t, p, "flock-ex")
	waiter := startQueueHelper(t, "", p, false)
	waitForQueue(t, p, waiter.pid)

	code, out, errOut := runFor(t, "-want", "posix:write", p)
	if code != exitOK {
		t.Fatalf("a POSIX request beside a held flock: exit %d want %d (stdout %q stderr %q)",
			code, exitOK, out, errOut)
	}
	if strings.Contains(out, "queue:") {
		t.Fatalf("a flock waiter was put ahead of a byte-range request:\n%s", out)
	}
	if strings.Contains(out, "wait:") {
		t.Fatalf("a -want report grew an unrelated queue section:\n%s", out)
	}
	// The other space is still named, as the reason nothing there was counted.
	if !strings.Contains(out, "ignored: 1 record(s) sit in the other lock space") {
		t.Fatalf("report stopped explaining which space it ignored:\n%s", out)
	}
	// And that space really did hold something: the test is only meaningful
	// while a flock is held and a flock request is queued.
	if holder.pid == 0 || waiter.pid == 0 {
		t.Fatal("helpers did not start")
	}
}

// Two files, two processes, each holding one and blocked on the other. The
// report must draw the loop from a real table — and still refuse to call it
// anything but one instant.
func TestRealLoopIsDrawnFromRealProcesses(t *testing.T) {
	f1 := tempFile(t)
	f2 := filepath.Join(filepath.Dir(f1), "second.lock")
	if err := os.WriteFile(f2, []byte("lockwhy"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	a := startQueueHelper(t, f1, f2, true)
	b := startQueueHelper(t, f2, f1, true)
	a.release()
	b.release()

	waitForQueue(t, f1, b.pid)
	waitForQueue(t, f2, a.pid)

	code, out, errOut := runFor(t, f1)
	if code != exitOK {
		t.Fatalf("exit %d want %d (stderr %q)", code, exitOK, errOut)
	}
	lo, hi := a.pid, b.pid
	if lo > hi {
		lo, hi = hi, lo
	}
	wantLoop := fmt.Sprintf("loop: pid %d -> pid %d -> pid %d", lo, hi, lo)
	if !strings.Contains(out, wantLoop) {
		t.Fatalf("report does not draw the loop %q:\n%s", wantLoop, out)
	}
	if !strings.Contains(out, "As of this read") {
		t.Fatalf("the loop is not scoped to this read:\n%s", out)
	}
	if strings.Contains(strings.ToLower(out), "deadlock") {
		t.Fatalf("one table read claimed a deadlock:\n%s", out)
	}
}

// One thread group queued for a lock it holds itself: two descriptors of one
// file in one process. The report must name it as its own shape, because at
// tgid resolution it may be two threads and it may resolve itself.
func TestRealSelfWaitIsNotReportedAsALoop(t *testing.T) {
	p := tempFile(t)
	self := startQueueHelper(t, p, p, false)
	waitForQueue(t, p, self.pid)

	code, out, errOut := runFor(t, p)
	if code != exitOK {
		t.Fatalf("exit %d want %d (stderr %q)", code, exitOK, errOut)
	}
	if !strings.Contains(out, fmt.Sprintf("self: pid %d is queued for a lock its own thread group holds", self.pid)) {
		t.Fatalf("report does not name the self-wait:\n%s", out)
	}
	if strings.Contains(out, "loop:") {
		t.Fatalf("a self-wait was drawn as a loop of two processes:\n%s", out)
	}
	if !strings.Contains(out, "one pid per thread group") {
		t.Fatalf("report does not disclose what a pid can and cannot distinguish:\n%s", out)
	}
}

// A table with a blocked record but no holder is a read that lost a line. The
// report must stop at the hole and say the queue is invisible, never print a
// pid it does not have.
func TestQueueWithNoVisibleHolderStopsAndSaysSo(t *testing.T) {
	p := tempFile(t)
	tgt, err := locks.System{}.Locate(p)
	if err != nil {
		t.Fatalf("Locate: %v", err)
	}
	// Device numbers are hexadecimal in the kernel's format and decimal
	// everywhere else here; recordLine already knows that, but it has no way to
	// print the blocked marker, so the line is built here with the same %02x.
	table := tableFixture(t, fmt.Sprintf("9: -> FLOCK  ADVISORY  WRITE 4242 %02x:%02x:%d 0 EOF",
		tgt.Dev.Major, tgt.Dev.Minor, tgt.Inode))

	code, out, errOut := runFor(t, "-tables", table, p)
	if code != exitOK {
		t.Fatalf("exit %d want %d (stderr %q)", code, exitOK, errOut)
	}
	if !strings.Contains(out, "no holding record for lock #9") {
		t.Fatalf("report does not name the missing holder:\n%s", out)
	}
	if !strings.Contains(out, "\"no loop\" would say nothing about it") {
		t.Fatalf("report does not refuse the stronger claim:\n%s", out)
	}
	if strings.Contains(out, "loop:") {
		t.Fatalf("a missing holder was reported as a loop:\n%s", out)
	}
}
