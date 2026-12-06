//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/atop0914/lockwhy/internal/jsonreport"
	"github.com/atop0914/lockwhy/internal/locks"
)

// The acceptance case for the day: one locked file, one free file, one path
// that does not exist, asked about together.
func TestABatchAnswersEveryTargetFromOneReading(t *testing.T) {
	locked := tempFile(t)
	h := startHolder(t, locked, "posix:0:0")
	defer h.release()
	free := tempFile(t)
	missing := filepath.Join(t.TempDir(), "gone")

	code, out, errOut := runFor(t, "-batch", "-want", "posix:write", locked, free, missing)
	if code != exitUnknown {
		t.Fatalf("exit %d want %d (one target has no answer):\n%s\n%s", code, exitUnknown, out, errOut)
	}
	if !strings.Contains(out, "blocked:") {
		t.Fatalf("the locked target is not reported as blocked:\n%s", out)
	}
	if !strings.Contains(out, "pid "+strconv.Itoa(h.pid)) {
		t.Fatalf("the blocked segment does not name %d:\n%s", h.pid, out)
	}
	if got := strings.Count(out, "blocked:"); got != 1 {
		t.Fatalf("the refusal is explained %d time(s): a segment must own its own reason\n%s", got, out)
	}
	if !strings.Contains(out, "free:") {
		t.Fatalf("the free target is missing:\n%s", out)
	}
	if !strings.Contains(out, missing) || !strings.Contains(out, "was not looked up") {
		t.Fatalf("the missing target is not reported as unresolved:\n%s", out)
	}
	// Each segment names its own path, so a reader can grep for one of them.
	for _, p := range []string{locked, free, missing} {
		if !strings.Contains(out, p) {
			t.Fatalf("%s appears nowhere in the batch:\n%s", p, out)
		}
	}
	if !strings.Contains(out, "3 target(s): 1 blocked, 1 free, 1 unknown") {
		t.Fatalf("the summary does not count the batch:\n%s", out)
	}
}

// A typo in one path must not throw away the answers for the others: that is
// the whole reason each target is answered on its own.
func TestABadPathSpoilsOnlyItsOwnAnswer(t *testing.T) {
	locked := tempFile(t)
	h := startHolder(t, locked, "posix:0:0")
	defer h.release()
	missing := filepath.Join(t.TempDir(), "gone")

	code, out, _ := runFor(t, "-batch", "-want", "posix:write", missing, locked)
	if code != exitUnknown {
		t.Fatalf("exit %d want %d", code, exitUnknown)
	}
	if !strings.Contains(out, "pid "+strconv.Itoa(h.pid)) {
		t.Fatalf("the resolved target lost its answer:\n%s", out)
	}
	if strings.Count(out, "blocked:") != 1 {
		t.Fatalf("the refusal was not reported exactly once:\n%s", out)
	}
}

// In a single-target run the same failure is a usage error, because there the
// only argument is a typo. The two modes disagree on purpose, and both
// directions are asserted so neither can drift silently.
func TestAMissingPathIsUnknownInABatchAndUsageAlone(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "gone")

	code, _, errOut := runFor(t, missing)
	if code != exitUsage {
		t.Fatalf("single target: exit %d want %d", code, exitUsage)
	}
	if !strings.Contains(errOut, "stat") {
		t.Fatalf("single target: stderr does not say what failed: %q", errOut)
	}

	code, out, errOut := runFor(t, "-batch", "-want", "posix:write", missing)
	if code != exitUnknown {
		t.Fatalf("batch: exit %d want %d", code, exitUnknown)
	}
	if strings.Contains(errOut, "usage:") {
		t.Fatalf("batch: a missing target was reported as a bad invocation: %q", errOut)
	}
	if !strings.Contains(out, "was not looked up") {
		t.Fatalf("batch: the target was not reported as unresolved:\n%s", out)
	}
}

// The exit code is the worst answer in the batch: a caller that only reads it
// must stop for the strongest reason to stop.
func TestTheBatchExitCodeIsTheWorstAnswer(t *testing.T) {
	free := tempFile(t)
	locked := tempFile(t)
	missing := filepath.Join(t.TempDir(), "gone")

	h := startHolder(t, locked, "posix:0:0")
	defer h.release()

	cases := []struct {
		name  string
		paths []string
		want  int
	}{
		{"all free", []string{free, free}, exitOK},
		{"one blocked", []string{free, locked}, exitBlocked},
		{"unknown outranks blocked", []string{locked, missing}, exitUnknown},
	}
	for _, c := range cases {
		args := append([]string{"-batch", "-want", "posix:write"}, c.paths...)
		if code, out, _ := runFor(t, args...); code != c.want {
			t.Errorf("%s: exit %d want %d\n%s", c.name, code, c.want, out)
		}
	}
}

// One object per target, on one line each, each of them the same document a
// single-target run writes.
func TestBatchJSONIsOneObjectPerLine(t *testing.T) {
	locked := tempFile(t)
	h := startHolder(t, locked, "posix:0:0")
	defer h.release()
	free := tempFile(t)
	missing := filepath.Join(t.TempDir(), "gone")
	paths := []string{locked, free, missing}

	code, out, errOut := runFor(t, append([]string{"-batch", "-json", "-want", "posix:write"}, paths...)...)
	if code != exitUnknown {
		t.Fatalf("exit %d want %d: %s", code, exitUnknown, errOut)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != len(paths) {
		t.Fatalf("got %d line(s) for %d target(s):\n%s", len(lines), len(paths), out)
	}
	for i, line := range lines {
		if strings.HasPrefix(line, " ") {
			t.Fatalf("line %d is indented, so a stream parser would read it as part of the previous object: %q", i+1, line)
		}
		var rep jsonreport.Report
		if err := json.Unmarshal([]byte(line), &rep); err != nil {
			t.Fatalf("line %d is not a JSON object: %v\n%s", i+1, err, line)
		}
		if rep.SchemaVersion != jsonreport.SchemaVersion {
			t.Errorf("line %d: schema_version %d want %d", i+1, rep.SchemaVersion, jsonreport.SchemaVersion)
		}
		if rep.Target.Path != paths[i] {
			t.Errorf("line %d describes %q, want %q", i+1, rep.Target.Path, paths[i])
		}
		if rep.Kind == nil {
			t.Errorf("line %d has no kind although a question was asked", i+1)
		}
	}
}

// The reverse assertion that keeps the two notations from drifting: a batch
// line and a standalone document about the same file are the same object. If a
// batch ever grew a field of its own, a consumer would need two parsers.
func TestABatchLineIsTheSameDocumentAsASingleRun(t *testing.T) {
	p := tempFile(t)
	tgt, err := locks.System{}.Locate(p)
	if err != nil {
		t.Fatalf("locate: %v", err)
	}
	// A fixture table keeps the comparison about the document shape: a live
	// table could gain a line from another process between the two runs.
	table := tableFixture(t, recordLine(11, "POSIX", "WRITE", 4242, tgt, "0", "EOF"))
	common := []string{"-json", "-want", "posix:write", "-tables", table}

	_, single, singleErr := runFor(t, append(common, p)...)
	if singleErr != "" {
		t.Fatalf("single run stderr: %q", singleErr)
	}
	_, batch, batchErr := runFor(t, append(append([]string{"-batch"}, common...), p)...)
	if batchErr != "" {
		t.Fatalf("batch run stderr: %q", batchErr)
	}

	var fromSingle, fromBatch jsonreport.Report
	if err := json.Unmarshal([]byte(single), &fromSingle); err != nil {
		t.Fatalf("single: %v\n%s", err, single)
	}
	if err := json.Unmarshal([]byte(strings.TrimRight(batch, "\n")), &fromBatch); err != nil {
		t.Fatalf("batch: %v\n%s", err, batch)
	}
	if !reflect.DeepEqual(fromSingle, fromBatch) {
		t.Fatalf("the two documents differ:\n single: %+v\n batch:  %+v", fromSingle, fromBatch)
	}
}

// Without -want a batch lists records and gives no verdict: inventing "free"
// would answer a question nobody asked.
func TestABatchWithoutAQuestionListsRecords(t *testing.T) {
	p := tempFile(t)
	h := startHolder(t, p, "posix:0:0")
	defer h.release()

	code, out, errOut := runFor(t, "-batch", p)
	if code != exitOK {
		t.Fatalf("exit %d want %d: %s", code, exitOK, errOut)
	}
	if !strings.Contains(out, "POSIX") {
		t.Fatalf("the record was not listed:\n%s", out)
	}
	if strings.Contains(out, "free:") || strings.Contains(out, "blocked:") {
		t.Fatalf("a listing run answered a question nobody asked:\n%s", out)
	}
	if strings.Contains(out, "target(s)") {
		t.Fatalf("a listing run printed a verdict summary:\n%s", out)
	}
}

// A probe is a measurement per target, and a target that was never looked up
// has nothing to measure.
func TestABatchProbesOnlyTheTargetsItCouldResolve(t *testing.T) {
	free := tempFile(t)
	missing := filepath.Join(t.TempDir(), "gone")

	code, out, errOut := runFor(t, "-batch", "-json", "-probe", "-want", "posix:write", free, missing)
	if code != exitUnknown {
		t.Fatalf("exit %d want %d: %s", code, exitUnknown, errOut)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d line(s) want 2:\n%s", len(lines), out)
	}
	var probed, unresolved jsonreport.Report
	if err := json.Unmarshal([]byte(lines[0]), &probed); err != nil {
		t.Fatalf("first line: %v", err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &unresolved); err != nil {
		t.Fatalf("second line: %v", err)
	}
	if !probed.Probe.Attempted {
		t.Fatalf("the resolved target was not probed: %+v", probed.Probe)
	}
	if unresolved.Probe.Attempted {
		t.Fatalf("an unresolved target was probed: %+v", unresolved.Probe)
	}
}

// The promise of the mode, counted: N targets, one reading of the table. Two
// readings would put two instants into one report, and a file that was locked
// in the first would be described as free in the second - which is exactly the
// conclusion a batch exists to make impossible.
func TestABatchReadsTheTableOnce(t *testing.T) {
	sys := locks.System{}
	reads := 0
	run := batchRun{
		sys:   sys,
		paths: []string{tempFile(t), tempFile(t), tempFile(t)},
		want:  flockWrite(t),
		asked: true,
		readTable: func() (*locks.Table, error) {
			reads++
			return sys.Table()
		},
	}
	var out, errb bytes.Buffer
	runBatch(run, &out, &errb)
	if reads != 1 {
		t.Fatalf("the table was read %d time(s) for %d target(s), want 1", reads, len(run.paths))
	}
}
