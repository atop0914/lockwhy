package verdict

import (
	"flag"
	"strconv"
	"strings"
	"testing"
)

// The three fuzz targets in this package cover the two halves that have no
// expected values to compare against: the printer/parser pair for a range, and
// the arithmetic that decides which bytes are left.
//
// Expectations for the arithmetic come from spanModel (byte sets over a small
// fixed universe, written from the definitions in span.go rather than from the
// implementation) — a property test whose expectation is computed by the code
// under test agrees with that code by construction.

// FuzzParseSpan asserts that a range's numbers survive the trip through this
// package unchanged: what the text said is what the Span carries, EOF is never
// read as an offset, and the printed form prints those same numbers.
//
// The trip is not text -> Span -> the printer's output -> text: String() is the
// display form ("[0,10)") and ParseSpan takes the argument form ("0:10"), and
// conflating them is exactly what this target found on its first run. So the
// second leg is built by the test from the parsed values, which is the
// independent side of the comparison.
func FuzzParseSpan(f *testing.F) {
	seeds := []string{
		"0:EOF", "0:10", "5:20", "10:20", "0:0", "10:5",
		"0:eof", " 7 : 9 ", "-1:10", "0:", ":10", "0", "",
		"9223372036854775807:EOF", "18446744073709551616:EOF",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	var execs int
	f.Fuzz(func(t *testing.T, text string) {
		execs++

		s, err := ParseSpan(text)
		if err != nil {
			if s != (Span{}) {
				t.Fatalf("ParseSpan(%q) failed but returned %#v", text, s)
			}
			return
		}

		startText, endText, _ := strings.Cut(text, ":")

		// The numbers carried are the numbers written — no trimming of a
		// digit, no shift by one at the parse boundary.
		if want, err := strconv.ParseInt(strings.TrimSpace(startText), 10, 64); err != nil {
			t.Fatalf("ParseSpan(%q) succeeded but its start %q is not a number", text, startText)
		} else if s.Start != want {
			t.Fatalf("ParseSpan(%q) carries start %d, the text said %d", text, s.Start, want)
		}

		// "EOF" is the word the caller wrote. If it was read as an offset, a
		// whole-file request silently became a request for one byte at that
		// offset — the direction that reports locked bytes as free.
		wantEOF := strings.EqualFold(strings.TrimSpace(endText), "EOF")
		if s.EndIsEOF != wantEOF {
			t.Fatalf("ParseSpan(%q) set EndIsEOF=%v for end %q", text, s.EndIsEOF, endText)
		}
		if !wantEOF {
			if want, err := strconv.ParseInt(strings.TrimSpace(endText), 10, 64); err != nil {
				t.Fatalf("ParseSpan(%q) succeeded but its end %q is not a number", text, endText)
			} else if s.End != want {
				t.Fatalf("ParseSpan(%q) carries end %d, the text said %d", text, s.End, want)
			}
		}

		// Printing must show those numbers, not a recomputed neighbour: a
		// report that prints End-1 would have a reader ask for one byte less.
		endPrinted := strconv.FormatInt(s.End, 10)
		if s.EndIsEOF {
			endPrinted = "EOF"
		}
		if want := "[" + strconv.FormatInt(s.Start, 10) + "," + endPrinted + ")"; s.String() != want {
			t.Fatalf("ParseSpan(%q) = %#v prints %s, want %s", text, s, s, want)
		}

		// And the argument form rebuilt from the parsed values reads back as
		// the same range, EOF included.
		canonical := strconv.FormatInt(s.Start, 10) + ":" + endPrinted
		again, err := ParseSpan(canonical)
		if err != nil {
			t.Fatalf("rebuilt argument %q does not parse: %v", canonical, err)
		}
		if !same(again, s) {
			t.Fatalf("ParseSpan(%q) = %#v, rebuilt as %q, read back as %#v", text, s, canonical, again)
		}
	})

	fuzzRan(f, execs)
}

// FuzzSubtract asserts the two things Subtract promises, on ranges nobody
// chose: what is left covers exactly base minus the cuts, and the pieces it
// returns are neither overlapping nor touching.
func FuzzSubtract(f *testing.F) {
	seeds := [][]byte{
		// base [0,EOF), cut [0,10): the head of the file is refused.
		{0, 0, 1, 0, 10, 0},
		// base [10,20), cut [0,10): a cut that only touches the base.
		{10, 20, 0, 0, 10, 0},
		// base [10,20), cut [12,15): a hole in the middle.
		{10, 20, 0, 12, 15, 0},
		// base [5,20), three cuts that overlap each other.
		{5, 20, 0, 0, 12, 0, 8, 30, 0, 10, 11, 0},
		// Reversed and empty ranges: Span is exported, so the arithmetic has
		// to drop them instead of handing them back.
		{20, 5, 0, 0, 40, 0},
		{10, 10, 0, 15, 15, 0},
		{},
	}
	for _, s := range seeds {
		f.Add(s)
	}

	var execs int
	f.Fuzz(func(t *testing.T, data []byte) {
		execs++
		spans := decodeSpans(data)
		var base Span
		var cuts []Span
		if len(spans) > 0 {
			base, cuts = spans[0], spans[1:]
		}

		out := Subtract(base, cuts...)
		checkPieces(t, "Subtract", out)

		want := spanModel.minus(spanModel.cover(base), spanModel.coverAll(cuts))
		if got := spanModel.coverAll(out); got != want {
			t.Fatalf("Subtract(%s, %v) = %v covers %s, want %s",
				base, cuts, out, got, want)
		}
	})

	fuzzRan(f, execs)
}

// FuzzMerge asserts that merging is a normal form: the result is sorted,
// nothing touches, merging it again changes nothing, and it covers the same
// bytes as the input in any order.
func FuzzMerge(f *testing.F) {
	seeds := [][]byte{
		{0, 5, 0, 5, 10, 0},  // two touching runs become one
		{10, 20, 0, 0, 5, 0}, // unsorted
		{0, 0, 1, 10, 20, 0}, // EOF swallows everything after it
		{7, 7, 0, 3, 9, 0},   // an empty range next to a real one
		{60, 4, 0},           // reversed
		{},                   // nothing to merge
	}
	for _, s := range seeds {
		f.Add(s)
	}

	var execs int
	f.Fuzz(func(t *testing.T, data []byte) {
		execs++
		spans := decodeSpans(data)

		out := Merge(spans)
		checkPieces(t, "Merge", out)

		if again := Merge(out); !sameSpans(again, out) {
			t.Fatalf("Merge is not idempotent: %v then %v", out, again)
		}
		reversed := make([]Span, len(spans))
		for i, s := range spans {
			reversed[len(spans)-1-i] = s
		}
		if !sameSpans(Merge(reversed), out) {
			t.Fatalf("Merge depends on input order: %v vs %v", spans, reversed)
		}

		if got, want := spanModel.coverAll(out), spanModel.coverAll(spans); got != want {
			t.Fatalf("Merge(%v) = %v covers %s, want %s", spans, out, got, want)
		}
	})

	fuzzRan(f, execs)
}

// decodeSpans turns fuzz input into ranges. Three bytes per range: a start, an
// end, and flags. Both offsets are taken modulo the model's universe so that
// every range in a run is inside it, and reversed or empty ranges are produced
// on purpose: Span is exported and callers can hand one over.
func decodeSpans(data []byte) []Span {
	out := make([]Span, 0, len(data)/3)
	for i := 0; i+3 <= len(data); i += 3 {
		s := Span{Start: int64(data[i] % universe)}
		if data[i+2]&1 == 1 {
			s.EndIsEOF = true
		} else {
			s.End = int64(data[i+1] % universe)
		}
		out = append(out, s)
	}
	return out
}

// checkPieces asserts the shape every range list handed to a reader must have:
// sorted, non-empty, and separated by at least one byte.
func checkPieces(t *testing.T, what string, out []Span) {
	t.Helper()
	for i, s := range out {
		if s.empty() {
			t.Fatalf("%s returned %s at %d: a zero-length range reads as free bytes", what, s, i)
		}
		if i == 0 {
			continue
		}
		// Adjacent pieces would describe one run twice and invite the reader
		// to look for a gap between two bytes that are both covered.
		if !out[i-1].hi().less(s.lo()) {
			t.Fatalf("%s returned %s and %s, which overlap or touch", what, out[i-1], s)
		}
	}
}

func sameSpans(a, b []Span) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !same(a[i], b[i]) {
			return false
		}
	}
	return true
}

// fuzzRan fails when the fuzz body never executed. See the note in
// internal/locks: an empty target passes every property it never asked, and
// under -fuzz the body runs in worker processes so the counter here is not the
// one to check.
func fuzzRan(t testing.TB, execs int) {
	t.Helper()
	if fl := flag.Lookup("test.fuzz"); fl != nil && fl.Value.String() != "" {
		return
	}
	if execs == 0 {
		t.Fatalf("the fuzz body never ran: an empty target passes every property")
	}
}
