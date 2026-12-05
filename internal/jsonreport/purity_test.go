package jsonreport

import (
	"embed"
	"strings"
	"testing"
)

// The package's own sources, embedded so the assertion below cannot depend on
// the working directory: `go test -c` and a test binary run from /tmp would
// otherwise scan nothing and pass.
//
//go:embed types.go build.go
var sources embed.FS

// A renderer that judged would be a second set of rules, free to drift from the
// ones the text report uses - and the two would disagree exactly where a reader
// compares them. The JSON path is only allowed to receive an answer.
func TestThisPackageNeverJudges(t *testing.T) {
	forbidden := []string{"verdict.Judge(", "ApplyProbe(", "ApplyFilesystem(", "locks.Parse(", "probe.Run("}
	entries, err := sources.ReadDir(".")
	if err != nil {
		t.Fatalf("read embedded sources: %v", err)
	}
	if len(entries) < 2 {
		t.Fatalf("embedded %d file(s): the scan would pass without checking anything", len(entries))
	}
	for _, e := range entries {
		b, err := sources.ReadFile(e.Name())
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		body := string(b)
		for _, call := range forbidden {
			if strings.Contains(body, call) {
				t.Errorf("%s contains %s: a report may not decide or measure", e.Name(), call)
			}
		}
	}
}
