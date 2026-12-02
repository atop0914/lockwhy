//go:build linux

package main

import (
	"embed"
	"strings"
	"testing"

	"github.com/atop0914/lockwhy/internal/locks"
)

//go:embed *.go
var commandSources embed.FS

// The captured report is embedded rather than read from a path: a test binary
// produced with `go test -c` runs from wherever it is put, and a relative
// os.ReadFile would then fail — or worse, succeed on a different file.
//
//go:embed testdata/report_without_probe.txt
var capturedReport string

// A trial lock with no question would take a lock on the user's file to learn
// nothing, so the pair is required rather than inferred.
func TestProbeNeedsAQuestion(t *testing.T) {
	p := tempFile(t)
	code, _, errOut := runFor(t, "-probe", p)
	if code != exitUsage {
		t.Fatalf("exit %d want %d", code, exitUsage)
	}
	if !strings.Contains(errOut, "-probe needs -want") {
		t.Fatalf("stderr does not explain the pair: %q", errOut)
	}
}

// The table says blocked and the kernel refuses too: the report should say the
// two agree, and name the mechanism that was asked.
func TestProbeOnAHeldRangeBlocks(t *testing.T) {
	p := tempFile(t)
	h := startHolder(t, p, "posix:0:10")
	defer h.release()

	code, out, errOut := runFor(t, "-probe", "-want", "posix:write", "-span", "0:10", p)
	if code != exitBlocked {
		t.Fatalf("exit %d want %d (%q %q)", code, exitBlocked, out, errOut)
	}
	if !strings.Contains(out, "probe: F_SETLK write [0,10)") {
		t.Fatalf("the attempt is not on the report: %q", out)
	}
	if !strings.Contains(out, "EAGAIN (would block)") {
		t.Fatalf("the refusal is not named: %q", out)
	}
	if !strings.Contains(out, "confirmed: a real attempt was refused as well") {
		t.Fatalf("agreement between the two witnesses was not stated: %q", out)
	}
	if strings.Contains(out, "free:") {
		t.Fatalf("a blocked answer printed a free sentence: %q", out)
	}
}

// The bytes beside the holder are still askable, and the trial proves it rather
// than inferring it.
func TestProbeOnTheFreeRangeBesideAHolderStaysFree(t *testing.T) {
	p := tempFile(t)
	h := startHolder(t, p, "posix:0:10")
	defer h.release()

	code, out, errOut := runFor(t, "-probe", "-want", "posix:write", "-span", "10:20", p)
	if code != exitOK {
		t.Fatalf("exit %d want %d (%q %q)", code, exitOK, out, errOut)
	}
	if !strings.Contains(out, "confirmed: the kernel granted a real attempt") {
		t.Fatalf("a granted trial was not called a measurement: %q", out)
	}
	if !strings.Contains(out, "side effect: this process briefly held a write lock on [10,20)") {
		t.Fatalf("the side effect was not admitted: %q", out)
	}
}

// The core fact asserted from the trial side: a byte-range trial is granted
// beside a flock holder, and a flock trial is refused by it. If anyone folds the
// three classes into one space, this is the test that fails.
func TestProbeOfAByteRangeBesideAFlockIsGranted(t *testing.T) {
	p := tempFile(t)
	h := startHolder(t, p, "flock-ex")
	defer h.release()

	code, out, errOut := runFor(t, "-probe", "-want", "posix:write", p)
	if code != exitOK {
		t.Fatalf("a byte-range trial beside a flock: exit %d want %d (%q %q)", code, exitOK, out, errOut)
	}
	if !strings.Contains(out, "F_SETLK write [0,EOF)") {
		t.Fatalf("the trial is not on the report: %q", out)
	}

	code, out, _ = runFor(t, "-probe", "-want", "flock", p)
	if code != exitBlocked {
		t.Fatalf("a flock trial beside a flock: exit %d want %d (%q)", code, exitBlocked, out)
	}
}

// A flock taken twice from the same process on two descriptors does conflict, so
// a leaked trial would show up as a refusal on the second run. This is the
// behavioural half of "take it and give it straight back".
func TestProbeDoesNotKeepTheLockItTook(t *testing.T) {
	p := tempFile(t)
	for i := 1; i <= 2; i++ {
		code, out, errOut := runFor(t, "-probe", "-want", "flock", p)
		if code != exitOK {
			t.Fatalf("run %d: exit %d want %d (%q %q)", i, code, exitOK, out, errOut)
		}
		if !strings.Contains(out, "granted, then released") {
			t.Fatalf("run %d did not report the release: %q", i, out)
		}
	}
}

// An unknown answer is not improved by a trial, and the report must say the flag
// was seen rather than silently doing nothing.
func TestProbeIsSkippedWhenTheAnswerIsUnknown(t *testing.T) {
	p := tempFile(t)
	code, out, errOut := runFor(t, "-probe", "-want", "lease", p)
	if code != exitUnknown {
		t.Fatalf("exit %d want %d (%q %q)", code, exitUnknown, out, errOut)
	}
	if !strings.Contains(out, "probe: not attempted, because the answer is unknown") {
		t.Fatalf("the skipped trial was not explained: %q", out)
	}
	if strings.Contains(out, "side effect") {
		t.Fatalf("nothing was taken, so no side effect should be declared: %q", out)
	}
}

// A table captured elsewhere and a trial against the real file are two different
// measurements; letting them read as one would hide that.
func TestProbeWithACapturedTableSaysWhichFileWasTried(t *testing.T) {
	p := tempFile(t)
	tbl := tableFixture(t)
	code, out, errOut := runFor(t, "-tables", tbl, "-probe", "-want", "posix:write", p)
	if code != exitOK {
		t.Fatalf("exit %d want %d (%q %q)", code, exitOK, out, errOut)
	}
	if !strings.Contains(out, "the attempt used the path you named, while the table came from a file") {
		t.Fatalf("the two sources were not distinguished: %q", out)
	}
}

// The report without -probe must be exactly the report the table alone produced
// before this feature existed: no extra line, no reworded sentence. The header
// is normalised because it carries a device and an inode number, which belong to
// the machine rather than to the wording.
func TestReportWithoutProbeIsUnchanged(t *testing.T) {
	p := tempFile(t)
	tgt, err := locks.System{}.Locate(p)
	if err != nil {
		t.Fatalf("locate: %v", err)
	}
	tbl := tableFixture(t,
		recordLine(2, "POSIX", "WRITE", 791, tgt, "0", "9"),
		recordLine(3, "POSIX", "WRITE", 794, tgt, "20", "29"),
	)

	code, out, errOut := runFor(t, "-tables", tbl, "-want", "posix:write", "-span", "0:30", p)
	if code != exitBlocked {
		t.Fatalf("exit %d want %d (%q %q)", code, exitBlocked, out, errOut)
	}
	if !strings.HasPrefix(out, p+"  (device ") {
		t.Fatalf("the report does not start with the header this test normalises: %q", out)
	}
	got := normaliseHeader(out)
	if got != capturedReport {
		t.Fatalf("the table-only report changed.\n--- got ---\n%s\n--- want ---\n%s", got, capturedReport)
	}
	if strings.Contains(got, "probe:") || strings.Contains(got, "side effect") {
		t.Fatalf("the default report mentions the probe: %s", got)
	}
}

func normaliseHeader(out string) string {
	_, rest, ok := strings.Cut(out, "\n")
	if !ok {
		return out
	}
	return "TARGET  (device D, inode N)\n" + rest
}

// The trial is the only code in the program that changes a kernel object, so
// there must be exactly one place that can construct it, and it must be the
// -probe branch. A second call site would be a side effect nobody asked for.
func TestOnlyOnePlaceCanTakeATrialLock(t *testing.T) {
	entries, err := commandSources.ReadDir(".")
	if err != nil {
		t.Fatalf("read the command sources: %v", err)
	}
	sites := 0
	scanned := 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		scanned++
		src, err := commandSources.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if n := strings.Count(string(src), "probe.System{"); n > 0 {
			sites += n
		}
	}
	if scanned < 2 {
		t.Fatalf("only %d source file(s) were scanned, so this assertion proves nothing", scanned)
	}
	if sites != 1 {
		t.Fatalf("the trial attempter is constructed %d time(s), want exactly 1", sites)
	}
}
