//go:build linux

package main

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var (
	blockedRun = regexp.MustCompile(`blocked on (\[[^)]+\)) by ([^;]+)`)
	freeRuns   = regexp.MustCompile(`free on ([^\n]+)`)
)

// runsOf parses the byte-level sentence out of the report and returns the two
// lists in the notation -span accepts. The CLI test deliberately reads the text
// instead of the numbers, because the claim being made is about what a reader
// can copy back into the command line.
func runsOf(t *testing.T, out string) (blocked [][2]string, free []string) {
	t.Helper()
	for _, m := range blockedRun.FindAllStringSubmatch(out, -1) {
		blocked = append(blocked, [2]string{spanArg(t, m[1]), strings.TrimSpace(m[2])})
	}
	if m := freeRuns.FindStringSubmatch(out); m != nil {
		for _, run := range strings.Split(m[1], ", ") {
			free = append(free, spanArg(t, strings.TrimSpace(run)))
		}
	}
	return blocked, free
}

// spanArg turns "[10,20)" or "[30,EOF)" into "10:20" / "30:EOF".
func spanArg(t *testing.T, run string) string {
	t.Helper()
	trimmed := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(run), "["), ")")
	start, end, ok := strings.Cut(trimmed, ",")
	if !ok {
		t.Fatalf("run %q is not [start,end)", run)
	}
	if start == end {
		t.Fatalf("run %q is a zero-length range: that reads as a free byte, not as an empty answer", run)
	}
	return start + ":" + end
}

// Two real locks in the middle of a file leave two gaps. Both the blocked runs
// and the free runs have to be reported, attributed, and — the point of the
// whole day — a free run pasted back into -span has to come out free.
func TestFreeRunsCanBeAskedBack(t *testing.T) {
	p := tempFile(t)
	first := startHolder(t, p, "posix-write:0:10")
	defer first.release()
	second := startHolder(t, p, "posix-write:20:10")
	defer second.release()

	code, out, errOut := runFor(t, "-want", "posix:write", "-span", "0:EOF", p)
	if code != exitBlocked {
		t.Fatalf("exit %d want %d (stdout %q stderr %q)", code, exitBlocked, out, errOut)
	}

	blocked, free := runsOf(t, out)
	wantBlocked := [][2]string{
		{"0:10", "pid " + strconv.Itoa(first.pid)},
		{"20:30", "pid " + strconv.Itoa(second.pid)},
	}
	if len(blocked) != len(wantBlocked) {
		t.Fatalf("blocked runs: got %v, want %v", blocked, wantBlocked)
	}
	for i := range wantBlocked {
		if blocked[i] != wantBlocked[i] {
			t.Fatalf("blocked run %d: got %v, want %v", i, blocked[i], wantBlocked[i])
		}
	}

	wantFree := []string{"10:20", "30:EOF"}
	if len(free) != len(wantFree) {
		t.Fatalf("free runs: got %v, want %v", free, wantFree)
	}
	for i := range wantFree {
		if free[i] != wantFree[i] {
			t.Fatalf("free run %d: got %s, want %s", i, free[i], wantFree[i])
		}
	}

	// Every free run must be askable exactly as printed, and must come back
	// free from the kernel's own table — not from the arithmetic that produced
	// it.
	for _, run := range free {
		code, asked, errOut := runFor(t, "-want", "posix:write", "-span", run, p)
		if code != exitOK {
			t.Fatalf("asking about the reported free run %s: exit %d want %d (stdout %q stderr %q)",
				run, code, exitOK, asked, errOut)
		}
		if !strings.Contains(asked, "free:") {
			t.Fatalf("asking about the reported free run %s did not say free: %q", run, asked)
		}
	}
	// The blocked runs are the same claim from the other side.
	for _, run := range blocked {
		if code, asked, _ := runFor(t, "-want", "posix:write", "-span", run[0], p); code != exitBlocked {
			t.Fatalf("asking about the blocked run %s: exit %d want %d (%q)",
				run[0], code, exitBlocked, asked)
		}
	}
}

// A run of bytes is only reported when it was computed. A free answer and an
// unknown answer have no split, and printing an empty one would read as "the
// whole range is available" or "nothing is left" respectively.
func TestByteSplitIsAbsentWhenNothingWasSplit(t *testing.T) {
	p := tempFile(t)

	code, out, errOut := runFor(t, "-want", "posix:write", "-span", "0:EOF", p)
	if code != exitOK {
		t.Fatalf("unlocked file: exit %d want %d (stdout %q stderr %q)", code, exitOK, out, errOut)
	}
	if strings.Contains(out, "free on") || strings.Contains(out, "blocked on") {
		t.Fatalf("a free answer grew a byte split: %q", out)
	}

	code, out, _ = runFor(t, "-tables", filepath.Join(t.TempDir(), "absent"), "-want", "posix:write", p)
	if code != exitUnknown {
		t.Fatalf("unreadable table: exit %d want %d", code, exitUnknown)
	}
	if strings.Contains(out, "free on") || strings.Contains(out, "blocked on") {
		t.Fatalf("an unknown answer grew a byte split: %q", out)
	}
}

// One lock covering part of the request: the report must say which part, and
// must not claim the rest of the file is free when the request only covered
// part of it. A request of [0,10) against a lock on [0,5) leaves [5,10).
func TestPartialOverlapReportsWhatIsLeftOfTheRequest(t *testing.T) {
	p := tempFile(t)
	h := startHolder(t, p, "posix-write:0:5")
	defer h.release()

	code, out, errOut := runFor(t, "-want", "posix:write", "-span", "0:10", p)
	if code != exitBlocked {
		t.Fatalf("exit %d want %d (stdout %q stderr %q)", code, exitBlocked, out, errOut)
	}
	blocked, free := runsOf(t, out)
	if len(blocked) != 1 || blocked[0][0] != "0:5" {
		t.Fatalf("blocked runs: got %v, want [0:5]", blocked)
	}
	if len(free) != 1 || free[0] != "5:10" {
		t.Fatalf("free runs: got %v, want [5:10] — the request ends at 10, not at EOF", free)
	}
	if code, asked, _ := runFor(t, "-want", "posix:write", "-span", free[0], p); code != exitOK {
		t.Fatalf("the reported free run %s did not come back free (exit %d, %q)", free[0], code, asked)
	}
}
