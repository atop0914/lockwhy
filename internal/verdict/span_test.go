package verdict

import (
	"embed"
	"strings"
	"testing"
)

// packageSources embeds the package's own source at compile time. Reading the
// files from the working directory instead would make the assertion below
// depend on where the test binary happens to be run from — and it *is* run from
// elsewhere: `go test -c` plus `su nobody` is how this project checks the
// non-root path.
//
//go:embed *.go
var packageSources embed.FS

// same reports whether two ranges describe the same bytes.
func same(a, b Span) bool {
	if a.Start != b.Start || a.EndIsEOF != b.EndIsEOF {
		return false
	}
	return a.EndIsEOF || a.End == b.End
}

// The four ranges the plan names, intersected with each other: sixteen cases,
// not a sample. Adjacent pairs are in here on purpose (B∩D, D∩B) because that
// is the pair a hand-written overlap test gets wrong.
func TestIntersectTruthTable(t *testing.T) {
	cases := []struct {
		a, b string
		want string // empty means "no shared bytes"
	}{
		{"0:EOF", "0:EOF", "0:EOF"},
		{"0:EOF", "0:10", "0:10"},
		{"0:EOF", "5:20", "5:20"},
		{"0:EOF", "10:20", "10:20"},
		{"0:10", "0:EOF", "0:10"},
		{"0:10", "0:10", "0:10"},
		{"0:10", "5:20", "5:10"},
		{"0:10", "10:20", ""},
		{"5:20", "0:EOF", "5:20"},
		{"5:20", "0:10", "5:10"},
		{"5:20", "5:20", "5:20"},
		{"5:20", "10:20", "10:20"},
		{"10:20", "0:EOF", "10:20"},
		{"10:20", "0:10", ""},
		{"10:20", "5:20", "10:20"},
		{"10:20", "10:20", "10:20"},
	}
	for _, tc := range cases {
		t.Run(tc.a+"&"+tc.b, func(t *testing.T) {
			got, ok := Intersect(span(t, tc.a), span(t, tc.b))
			if tc.want == "" {
				if ok {
					t.Fatalf("%s & %s: got %s, want no shared bytes", tc.a, tc.b, got)
				}
				return
			}
			if !ok {
				t.Fatalf("%s & %s: got no shared bytes, want %s", tc.a, tc.b, tc.want)
			}
			if !same(got, span(t, tc.want)) {
				t.Fatalf("%s & %s: got %s, want %s", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

// The reverse assertion the plan starts with: touching ranges are not an
// overlap, and a subtract must not eat the byte on either side of the seam.
func TestAdjacentRangesNeverOverlap(t *testing.T) {
	left, right := span(t, "0:10"), span(t, "10:20")
	if overlap(left, right) {
		t.Fatal("[0,10) and [10,20) were called an overlap")
	}
	if _, ok := Intersect(left, right); ok {
		t.Fatal("[0,10) and [10,20) share a byte")
	}
	if merged := Merge([]Span{left, right}); len(merged) != 1 || !same(merged[0], span(t, "0:20")) {
		t.Fatalf("touching ranges should read as one run of twenty bytes, got %v", merged)
	}

	// Subtracting an adjacent range removes nothing: the request starts exactly
	// where the lock ends.
	if got := Subtract(span(t, "10:EOF"), left); len(got) != 1 || !same(got[0], span(t, "10:EOF")) {
		t.Fatalf("an adjacent cut changed the answer: %v", got)
	}
	if got := Subtract(span(t, "0:20"), right); len(got) != 1 || !same(got[0], left) {
		t.Fatalf("an adjacent cut changed the answer: %v", got)
	}
}

func TestMergeJoinsTouchingAndOverlappingRuns(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"unsorted and touching", []string{"10:20", "0:10"}, []string{"0:20"}},
		{"inside a bigger one", []string{"0:100", "20:30"}, []string{"0:100"}},
		{"overlapping", []string{"0:20", "10:30"}, []string{"0:30"}},
		{"EOF absorbs everything after it", []string{"100:200", "0:EOF"}, []string{"0:EOF"}},
		{"two separate runs stay separate", []string{"20:30", "0:10"}, []string{"0:10", "20:30"}},
		{"nothing", nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := make([]Span, len(tc.in))
			for i, text := range tc.in {
				in[i] = span(t, text)
			}
			got := Merge(in)
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for i := range tc.want {
				if !same(got[i], span(t, tc.want[i])) {
					t.Fatalf("run %d: got %s, want %s", i, got[i], tc.want[i])
				}
			}
			assertRunsAreSeparate(t, got)
		})
	}
}

// The plan's headline case: two locks in the middle of the file leave three
// runs, and the runs must be reported as [10,20) and [30,EOF) rather than as
// four boundaries.
func TestSubtractLeavesTheGapsBetweenLocks(t *testing.T) {
	got := Subtract(span(t, "0:EOF"), span(t, "0:10"), span(t, "20:30"))
	assertSpans(t, got, "10:20", "30:EOF")
	assertRunsAreSeparate(t, got)
}

func TestSubtractCases(t *testing.T) {
	cases := []struct {
		name string
		base string
		cuts []string
		want []string
	}{
		{"whole range cut out", "0:10", []string{"0:10"}, nil},
		{"cut covers base and more", "5:10", []string{"0:EOF"}, nil},
		{"cut at the start", "0:20", []string{"0:5"}, []string{"5:20"}},
		{"cut at the end", "0:20", []string{"15:20"}, []string{"0:15"}},
		{"cut in the middle", "0:20", []string{"5:15"}, []string{"0:5", "15:20"}},
		{"cut outside to the left", "10:20", []string{"0:5"}, []string{"10:20"}},
		{"cut outside to the right", "0:10", []string{"20:30"}, []string{"0:10"}},
		{"unsorted and overlapping cuts", "0:100", []string{"50:60", "10:30", "20:40"}, []string{"0:10", "40:50", "60:100"}},
		{"open base", "10:EOF", []string{"20:30"}, []string{"10:20", "30:EOF"}},
		{"no cuts", "0:20", nil, []string{"0:20"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cuts := make([]Span, len(tc.cuts))
			for i, text := range tc.cuts {
				cuts[i] = span(t, text)
			}
			got := Subtract(span(t, tc.base), cuts...)
			assertSpans(t, got, tc.want...)
			assertRunsAreSeparate(t, got)
		})
	}
}

// EOF is +∞, and a Span with EndIsEOF set carries End == 0. Any function that
// reads that zero as an offset turns "the whole file" into "one byte at the
// start", which then reports every locked byte as free.
func TestEOFBehavesAsInfinity(t *testing.T) {
	whole := span(t, "0:EOF")

	if got, ok := Intersect(whole, whole); !ok || !same(got, whole) {
		t.Fatalf("the whole file intersected with itself became %s (ok=%v)", got, ok)
	}
	if got, ok := Intersect(span(t, "5:EOF"), span(t, "0:10")); !ok || !same(got, span(t, "5:10")) {
		t.Fatalf("[5,EOF) ∩ [0,10) = %s (ok=%v), want [5,10)", got, ok)
	}
	if got := Subtract(span(t, "10:EOF"), span(t, "0:10")); len(got) != 1 || !same(got[0], span(t, "10:EOF")) {
		t.Fatalf("[10,EOF) minus an adjacent [0,10) = %v, want it untouched", got)
	}
	if got := Subtract(whole, whole); len(got) != 0 {
		t.Fatalf("the whole file minus itself left %v", got)
	}
	if got := Subtract(span(t, "50:EOF"), span(t, "0:50")); len(got) != 1 || !same(got[0], span(t, "50:EOF")) {
		t.Fatalf("[50,EOF) minus [0,50) = %v, want [50,EOF)", got)
	}
	if got := Merge([]Span{span(t, "100:200"), whole}); len(got) != 1 || !same(got[0], whole) {
		t.Fatalf("merging the whole file with a later range gave %v", got)
	}
}

// A zero-length span is not a range a caller may receive: printing [10,10)
// invites a reader to believe byte 10 is free. The parser refuses one, so the
// only way in is a struct literal, and every function here has to survive it.
func TestEmptyRangesAreDroppedNotReturned(t *testing.T) {
	degenerate := Span{Start: 10, End: 10}

	// A lone zero-length range must disappear. Asserting only the case where it
	// sits inside another run proves nothing: the touching-run merge absorbs it
	// either way, and the first version of this test passed with the drop
	// removed.
	if got := Merge([]Span{degenerate}); len(got) != 0 {
		t.Fatalf("a lone zero-length span survived Merge: %v", got)
	}
	if got := Merge([]Span{span(t, "0:10"), {Start: 20, End: 20}}); len(got) != 1 || !same(got[0], span(t, "0:10")) {
		t.Fatalf("a zero-length span away from the others survived Merge: %v", got)
	}
	if merged := Merge([]Span{degenerate, span(t, "0:10")}); len(merged) != 1 || !same(merged[0], span(t, "0:10")) {
		t.Fatalf("a zero-length span at a boundary survived Merge: %v", merged)
	}
	if _, ok := Intersect(degenerate, span(t, "0:EOF")); ok {
		t.Fatal("a zero-length span intersected something")
	}
	if got := Subtract(span(t, "0:20"), degenerate); len(got) != 1 || !same(got[0], span(t, "0:20")) {
		t.Fatalf("a zero-length cut changed the answer: %v", got)
	}
	if got := Subtract(degenerate, span(t, "0:EOF")); len(got) != 0 {
		t.Fatalf("subtracting from a zero-length base gave %v", got)
	}
}

func assertSpans(t *testing.T, got []Span, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i, text := range want {
		if !same(got[i], span(t, text)) {
			t.Fatalf("run %d: got %s, want %s", i, got[i], text)
		}
	}
}

// Every list handed to a reader has to be ascending, free of empty ranges, and
// free of touching ones: two runs that touch are one run printed twice, and the
// seam between them reads as a gap that is not there.
func assertRunsAreSeparate(t *testing.T, spans []Span) {
	t.Helper()
	for i, s := range spans {
		if s.empty() {
			t.Fatalf("run %d is empty: %s", i, s)
		}
		if i == 0 {
			continue
		}
		prev := spans[i-1]
		if prev.EndIsEOF {
			t.Fatalf("run %d follows an open-ended run %s", i, prev)
		}
		if s.Start <= prev.End {
			t.Fatalf("runs %s and %s overlap or touch", prev, s)
		}
	}
}

// The conversion from the kernel's inclusive end to a half-open one happens in
// exactly one statement. A second one is how this project would acquire an
// off-by-one it cannot see, so the count is asserted rather than reviewed.
func TestOnlyOnePlaceConvertsThePrintedEnd(t *testing.T) {
	entries, err := packageSources.ReadDir(".")
	if err != nil {
		t.Fatalf("read the embedded package sources: %v", err)
	}
	total, where := 0, map[string]int{}
	seen := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		seen++
		b, err := packageSources.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		src := string(b)
		n := strings.Count(src, "End + 1") + strings.Count(src, "End+1")
		if n > 0 {
			where[name] = n
			total += n
		}
	}
	if seen < 3 {
		// A silent zero here would make the assertion below pass for the wrong
		// reason, so the scan itself is checked first.
		t.Fatalf("only %d non-test source file(s) were scanned; the embed is not seeing the package", seen)
	}
	if total != 1 || where["span.go"] != 1 {
		t.Fatalf("the inclusive-to-half-open conversion appears %d time(s) in %v; it belongs in spanOf alone",
			total, where)
	}
}
