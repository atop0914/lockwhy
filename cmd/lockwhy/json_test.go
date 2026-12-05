//go:build linux

package main

import (
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

// jsonRun runs the command and insists that stdout is exactly one JSON object.
// A second object, a trailing hint, or anything else on that stream would break
// every consumer that pipes the output into a parser.
func jsonRun(t *testing.T, args ...string) (int, map[string]any, string) {
	t.Helper()
	code, out, errOut := runFor(t, args...)
	dec := json.NewDecoder(strings.NewReader(out))
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		t.Fatalf("stdout is not a JSON object: %v\nstdout: %q\nstderr: %q", err, out, errOut)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		t.Fatalf("stdout carries more than one value (%v): %q", err, out)
	}
	return code, obj, out
}

// verdictLine is the first sentence of the text report that carries a verdict
// word. It is the line a reader acts on, and the line the document has to agree
// with.
func verdictLine(out string) string {
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		for _, word := range []string{"free:", "blocked:", "unknown:"} {
			if strings.HasPrefix(trimmed, word) {
				return trimmed
			}
		}
	}
	return ""
}

func childObject(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	v, ok := m[key].(map[string]any)
	if !ok {
		t.Fatalf("%q is %v, want an object", key, m[key])
	}
	return v
}

// The acceptance rule for this day: the two notations are one answer. Same file,
// same instant, same exit code, and the document's kind is the word the text
// report leads with.
func TestJSONAndTextAgree(t *testing.T) {
	cases := []struct {
		name string
		hold string // helper mode, empty for none
		args []string
		kind string // "" means "no question was asked"
		exit int
	}{
		{name: "free", args: []string{"-want", "posix:write", "-span", "0:10"}, kind: "free", exit: exitOK},
		{name: "flock held, asking flock", hold: "flock-ex", args: []string{"-want", "flock"}, kind: "blocked", exit: exitBlocked},
		{name: "flock held, asking posix", hold: "flock-ex", args: []string{"-want", "posix:write"}, kind: "free", exit: exitOK},
		{name: "range held", hold: "posix-write:0:10", args: []string{"-want", "posix:write", "-span", "5:20"}, kind: "blocked", exit: exitBlocked},
		{name: "adjacent range", hold: "posix-write:0:10", args: []string{"-want", "posix:write", "-span", "10:20"}, kind: "free", exit: exitOK},
		{name: "lease", args: []string{"-want", "lease"}, kind: "unknown", exit: exitUnknown},
		{name: "no question", args: nil, kind: "", exit: exitOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := tempFile(t)
			if tc.hold != "" {
				h := startHolder(t, p, tc.hold)
				defer h.release()
			}
			textCode, textOut, textErr := runFor(t, append(tc.args, p)...)
			jsonCode, doc, _ := jsonRun(t, append(append([]string{"-json"}, tc.args...), p)...)

			if textCode != tc.exit || jsonCode != tc.exit {
				t.Fatalf("exit codes: text %d, json %d, want %d (text stderr %q)", textCode, jsonCode, tc.exit, textErr)
			}
			if got := doc["exit_code"]; got != float64(tc.exit) {
				t.Errorf("exit_code = %v, want %d", got, tc.exit)
			}

			if tc.kind == "" {
				if doc["kind"] != nil {
					t.Errorf("kind = %v, want null when no question was asked", doc["kind"])
				}
				return
			}
			if doc["kind"] != tc.kind {
				t.Errorf("kind = %v, want %q", doc["kind"], tc.kind)
			}
			sentence := verdictLine(textOut)
			if sentence == "" {
				t.Fatalf("text report has no verdict sentence: %q", textOut)
			}
			if !strings.HasPrefix(sentence, tc.kind+":") {
				t.Errorf("text leads with %q, document says %q", sentence, tc.kind)
			}
			// Same wording, not a paraphrase: one answer, two renderings.
			reasons, ok := doc["reasons"].([]any)
			if !ok || len(reasons) == 0 {
				t.Fatalf("reasons = %v, want at least the verdict sentence", doc["reasons"])
			}
			if reasons[0] != sentence {
				t.Errorf("reasons[0] = %q, text says %q", reasons[0], sentence)
			}
		})
	}
}

// An unreadable table is the case this whole schema exists for: the document must
// be emitted, must say unknown, and must not contain a single zero that could be
// read as "the table was read and this file is unlocked".
func TestUnreadableTableInJSONHasNullCountsAndNoZeroRecords(t *testing.T) {
	p := tempFile(t)
	code, doc, raw := jsonRun(t, "-json", "-tables", filepath.Join(t.TempDir(), "absent"), "-want", "flock", p)

	if code != exitUnknown {
		t.Fatalf("exit %d, want %d", code, exitUnknown)
	}
	if doc["kind"] != "unknown" {
		t.Errorf("kind = %v, want unknown", doc["kind"])
	}
	counts := childObject(t, doc, "counts")
	for _, key := range []string{"records", "holding", "waiting"} {
		if counts[key] != nil {
			t.Errorf("counts.%s = %v, want null when the table was not read", key, counts[key])
		}
	}
	if doc["records"] != nil {
		t.Errorf("records = %v, want null when the table was not read", doc["records"])
	}
	if strings.Contains(raw, `"records": 0`) {
		t.Errorf("the document claims 0 records for a table that was never read: %s", raw)
	}
	if table := childObject(t, doc, "table"); table["lines"] != nil {
		t.Errorf("table.lines = %v, want null", table["lines"])
	}
}

// The text report and the document must not disagree about which filesystem the
// answer was measured on: on an unmeasured one, free is not an answer.
func TestJSONCarriesTheFilesystemClass(t *testing.T) {
	p := tempFile(t)
	_, doc, _ := jsonRun(t, "-json", "-want", "posix:write", p)
	fs := childObject(t, doc, "filesystem")
	if fs["class"] == nil || fs["name"] == nil {
		t.Fatalf("filesystem = %v, want a name and a class", fs)
	}
	if fs["known"] != true {
		t.Errorf("known = %v, want true for a filesystem that was read", fs["known"])
	}
	if doc["kind"] == "free" && fs["class"] != "measured" {
		// A free verdict on anything but a measured filesystem would be the
		// bug this field exists to expose.
		t.Errorf("kind is free on a %v filesystem", fs["class"])
	}
}

func TestJSONOwnersCarryTheNameAndTheSecondWitness(t *testing.T) {
	p := tempFile(t)
	h := startNamedHolder(t, p, "flock-ex", "jsonholder")
	defer h.release()

	code, doc, _ := jsonRun(t, "-json", "-owners", "-want", "flock", p)
	if code != exitBlocked {
		t.Fatalf("exit %d, want %d", code, exitBlocked)
	}
	recs, ok := doc["records"].([]any)
	if !ok || len(recs) != 1 {
		t.Fatalf("records = %v, want the one held flock", doc["records"])
	}
	rec := recs[0].(map[string]any)
	if rec["role"] != "conflict" {
		t.Errorf("role = %v, want conflict", rec["role"])
	}
	ownerObj, ok := rec["owner"].(map[string]any)
	if !ok {
		t.Fatalf("owner = %v, want the looked-up name", rec["owner"])
	}
	if ownerObj["state"] != "known" || ownerObj["name"] != "jsonholder" {
		t.Errorf("owner = %v, want the task name the kernel holds", ownerObj)
	}
	witness, ok := ownerObj["witness"].(map[string]any)
	if !ok {
		t.Fatalf("witness = %v, want a second check on a named holder", ownerObj["witness"])
	}
	if witness["state"] != "confirmed" {
		t.Errorf("witness = %v, want confirmed: a holder must have the file open", witness)
	}
	agg := childObject(t, doc, "owners")
	if agg["attempted"] != true {
		t.Errorf("owners.attempted = %v, want true", agg["attempted"])
	}
}

func TestJSONProbeCarriesTheAttemptThatDecided(t *testing.T) {
	p := tempFile(t)
	h := startHolder(t, p, "posix-write:0:10")
	defer h.release()

	code, doc, _ := jsonRun(t, "-json", "-probe", "-want", "posix:write", "-span", "0:10", p)
	if code != exitBlocked {
		t.Fatalf("exit %d, want %d", code, exitBlocked)
	}
	probeObj := childObject(t, doc, "probe")
	if probeObj["attempted"] != true {
		t.Fatalf("probe.attempted = %v, want true", probeObj["attempted"])
	}
	attempts, ok := probeObj["attempts"].([]any)
	if !ok || len(attempts) == 0 {
		t.Fatalf("attempts = %v, want at least one", probeObj["attempts"])
	}
	anyRefused := false
	for _, a := range attempts {
		attempt := a.(map[string]any)
		if attempt["outcome"] == "refused" {
			anyRefused = true
			if attempt["errno"] == nil {
				t.Errorf("a refusal without an errno: %v", attempt)
			}
			if attempt["at"] == nil {
				t.Errorf("a refusal without the instant it happened: %v", attempt)
			}
		}
	}
	if !anyRefused {
		t.Errorf("attempts = %v, want the refusal that made this blocked", attempts)
	}
	if probeObj["side_effect"] == nil {
		t.Errorf("side_effect is null, but attempts reached the kernel")
	}
}

// -probe on an unknown answer must not turn it into a verdict, and the document
// has to say why no attempt was made rather than leaving the field empty.
func TestJSONProbeSkippedOnUnknownAnswer(t *testing.T) {
	p := tempFile(t)
	code, doc, _ := jsonRun(t, "-json", "-probe", "-want", "lease", p)
	if code != exitUnknown {
		t.Fatalf("exit %d, want %d", code, exitUnknown)
	}
	if doc["kind"] != "unknown" {
		t.Errorf("kind = %v, want unknown", doc["kind"])
	}
	probeObj := childObject(t, doc, "probe")
	if probeObj["attempted"] != false {
		t.Errorf("probe.attempted = %v, want false", probeObj["attempted"])
	}
	if probeObj["skipped"] == nil {
		t.Errorf("probe.skipped is null: a flag that did nothing must say why")
	}
}

// A usage error stays a usage error in both notations, and it puts nothing on
// stdout: exit 2 means there was no run to describe.
func TestJSONUsageErrorWritesNothingToStdout(t *testing.T) {
	p := tempFile(t)
	code, out, errOut := runFor(t, "-json", "-want", "nonsense", p)
	if code != exitUsage {
		t.Fatalf("exit %d, want %d", code, exitUsage)
	}
	if strings.TrimSpace(out) != "" {
		t.Errorf("stdout = %q, want empty on a usage error", out)
	}
	if strings.TrimSpace(errOut) == "" {
		t.Error("stderr is empty: a usage error must say what was wrong")
	}
}

// The document has no place for a pid the kernel did not print as a process, so
// an OFD lock must arrive as -1 and never as a substituted number or a null.
func TestJSONKeepsNegativePIDAsTheKernelsAnswer(t *testing.T) {
	p := tempFile(t)
	h := startHolder(t, p, "ofd-write:0:0")
	defer h.release()

	code, doc, _ := jsonRun(t, "-json", "-want", "posix:write", p)
	if code != exitBlocked {
		t.Fatalf("exit %d, want %d", code, exitBlocked)
	}
	recs := doc["records"].([]any)
	if len(recs) == 0 {
		t.Fatal("no records: the OFD lock should be the one that blocked")
	}
	rec := recs[0].(map[string]any)
	if rec["pid"] != float64(-1) {
		t.Errorf("pid = %v, want -1 exactly as the kernel printed it", rec["pid"])
	}
}
