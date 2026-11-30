//go:build linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/atop0914/lockwhy/internal/locks"
)

// tableFixture writes a lock table the way the kernel would print it, so a
// report about another machine can be reproduced. Device numbers are
// hexadecimal in that format and decimal everywhere else in this codebase.
func tableFixture(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "locks")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write table: %v", err)
	}
	return p
}

func recordLine(id int, class, access string, pid int, tgt locks.Target, start, end string) string {
	return fmt.Sprintf("%d: %-7s ADVISORY %-5s %d %02x:%02x:%d %s %s",
		id, class, access, pid, tgt.Dev.Major, tgt.Dev.Minor, tgt.Inode, start, end)
}

// Reading /proc costs a walk over every process, so the default report must not
// do it. This is the reverse assertion for every test below: the name only
// shows up when it was asked for.
func TestOwnersAreOffUntilAsked(t *testing.T) {
	p := tempFile(t)
	h := startNamedHolder(t, p, "flock-ex", "lockwhy-hold")
	defer h.release()

	code, out, errOut := runFor(t, "-want", "flock", p)
	if code != exitBlocked {
		t.Fatalf("exit %d want %d (%q %q)", code, exitBlocked, out, errOut)
	}
	if strings.Contains(out, "lockwhy-hold") {
		t.Fatalf("the report looked up a task name without being asked: %q", out)
	}
	if strings.Contains(out, "descriptor") {
		t.Fatalf("the report walked /proc without being asked: %q", out)
	}
	if !strings.Contains(out, "pid "+strconv.Itoa(h.pid)) {
		t.Fatalf("the kernel's own pid must still be printed: %q", out)
	}
}

func TestOwnersNameTheHolder(t *testing.T) {
	p := tempFile(t)
	h := startNamedHolder(t, p, "flock-ex", "lockwhy-hold")
	defer h.release()

	code, out, errOut := runFor(t, "-want", "flock", "-owners", p)
	if code != exitBlocked {
		t.Fatalf("exit %d want %d (%q %q)", code, exitBlocked, out, errOut)
	}
	want := fmt.Sprintf("pid %d (lockwhy-hold)", h.pid)
	if !strings.Contains(out, want) {
		t.Fatalf("the report does not name the holder as %q: %q", want, out)
	}
	// The exit code is the answer, not the decoration: -owners must not move it.
	if code != exitBlocked {
		t.Fatalf("-owners changed the exit code to %d", code)
	}
}

// An OFD lock has no pid, so the only way to say anything about its holder is
// to look for descriptors on the inode — and then say what that does not prove.
func TestOwnersFindDescriptorsForALockWithNoProcess(t *testing.T) {
	p := tempFile(t)
	h := startNamedHolder(t, p, "ofd-write:0:0", "lockwhy-hold")
	defer h.release()

	code, out, errOut := runFor(t, "-want", "posix:write", "-owners", p)
	if code != exitBlocked {
		t.Fatalf("exit %d want %d (%q %q)", code, exitBlocked, out, errOut)
	}
	if !strings.Contains(out, "no owning process") {
		t.Fatalf("the record must still say the kernel named no process: %q", out)
	}
	if !strings.Contains(out, "descriptors on this inode") {
		t.Fatalf("the report should list the descriptors that exist: %q", out)
	}
	if !strings.Contains(out, fmt.Sprintf("pid %d (lockwhy-hold) fd ", h.pid)) {
		t.Fatalf("the descriptor list does not lead to the helper: %q", out)
	}
	// Which ending is right depends on who is running this: another user's
	// descriptors are refused, so a non-root walk is legitimately incomplete.
	// What must hold either way is that the sentences match the walk.
	complete := strings.Contains(out, "this does not prove which")
	partial := strings.Contains(out, "only among these if the gaps are empty")
	switch {
	case !complete && !partial:
		t.Fatalf("the descriptor list carries neither ending: %q", out)
	case partial && !strings.Contains(out, "gaps:"):
		t.Fatalf("a partial walk did not count its gaps: %q", out)
	}
}

// The table is one witness, /proc is another, and they can disagree. A lock
// cannot outlive its descriptor, so the disagreement has to be printed.
func TestOwnersReportWhenTheTableAndProcDisagree(t *testing.T) {
	p := tempFile(t)
	sys := locks.System{}
	tgt, err := sys.Locate(p)
	if err != nil {
		t.Fatalf("Locate: %v", err)
	}
	table := tableFixture(t, recordLine(1, "FLOCK", "WRITE", os.Getpid(), tgt, "0", "EOF"))

	code, out, errOut := runFor(t, "-tables", table, "-owners", p)
	if code != exitOK {
		t.Fatalf("exit %d want %d (%q %q)", code, exitOK, out, errOut)
	}
	if !strings.Contains(out, fmt.Sprintf("pid %d", os.Getpid())) {
		t.Fatalf("the record should name this process: %q", out)
	}
	if !strings.Contains(out, "has no descriptor on this inode") {
		t.Fatalf("this process does not have that file open, and the report must say so: %q", out)
	}
	// The names came from this machine while the records did not: that is a
	// reading the report owes the user, because pids are namespace-local.
	if !strings.Contains(out, "came from this machine's /proc") {
		t.Fatalf("a captured table needs a note about where the names came from: %q", out)
	}
}

// A pid that is no longer in /proc is a different answer from a name that could
// not be read, and the report must not fall silent about it.
func TestOwnersReportAPidThatIsGone(t *testing.T) {
	p := tempFile(t)
	sys := locks.System{}
	tgt, err := sys.Locate(p)
	if err != nil {
		t.Fatalf("Locate: %v", err)
	}
	// No kernel here allocates a pid this high (pid_max defaults to 4194304),
	// so the lookup finds nothing without racing a real process's exit.
	const absent = 9999999
	table := tableFixture(t, recordLine(1, "POSIX", "WRITE", absent, tgt, "0", "EOF"))

	code, out, errOut := runFor(t, "-tables", table, "-owners", p)
	if code != exitOK {
		t.Fatalf("exit %d want %d (%q %q)", code, exitOK, out, errOut)
	}
	if !strings.Contains(out, fmt.Sprintf("pid %d is not in this /proc", absent)) {
		t.Fatalf("an absent pid must be stated: %q", out)
	}
	if !strings.Contains(out, "another pid namespace") {
		t.Fatalf("an absent pid has two readings and both belong in the report: %q", out)
	}
}

// -owners is a lookup, not a second opinion about whether the answer exists.
func TestOwnersDoNotChangeTheUnknownPaths(t *testing.T) {
	p := tempFile(t)
	code, out, _ := runFor(t, "-tables", filepath.Join(t.TempDir(), "absent"), "-owners", p)
	if code != exitUnknown {
		t.Fatalf("exit %d want %d (%q)", code, exitUnknown, out)
	}
	if strings.Contains(out, "free") {
		t.Fatalf("an unread table produced a verdict: %q", out)
	}
}
