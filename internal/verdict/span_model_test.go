package verdict

import (
	"fmt"
	"testing"
)

// universe is the number of byte offsets the model tracks. Every range the
// fuzz targets build lies inside it, so a set of flags over this range is an
// exact description of a byte range rather than a sample of one.
const universe = 40

// byteSet is one range's worth of bytes, one flag per offset. It is written
// from the definitions in span.go — "the bytes at or after Start and before
// End, and for EOF everything at or after Start" — and never by calling the
// functions it checks.
type byteSet [universe]bool

// model holds the oracle. Its methods are the only source of expected values
// in the property tests: an expectation computed by the code under test agrees
// with that code by construction and proves nothing.
type model struct{}

var spanModel model

func (model) cover(s Span) byteSet {
	var set byteSet
	if s.empty() {
		return set
	}
	lo := s.Start
	if lo < 0 {
		lo = 0
	}
	hi := s.End
	if s.EndIsEOF {
		hi = universe
	}
	for i := lo; i < hi && i < universe; i++ {
		set[i] = true
	}
	return set
}

func (m model) coverAll(spans []Span) byteSet {
	var set byteSet
	for _, s := range spans {
		set = m.union(set, m.cover(s))
	}
	return set
}

func (model) union(a, b byteSet) byteSet {
	var out byteSet
	for i := range out {
		out[i] = a[i] || b[i]
	}
	return out
}

func (model) minus(a, b byteSet) byteSet {
	var out byteSet
	for i := range out {
		out[i] = a[i] && !b[i]
	}
	return out
}

func (model) intersect(a, b byteSet) byteSet {
	var out byteSet
	for i := range out {
		out[i] = a[i] && b[i]
	}
	return out
}

func (model) empty(set byteSet) bool { return set == byteSet{} }

// TestSubtractExternalExpectations pins Subtract against ranges worked out by
// hand from the documented rule: a cut removes the bytes it overlaps and
// nothing else, a cut that only touches the base removes nothing, adjacent
// cuts describe one run, and "nothing left" is empty rather than zero-length.
func TestSubtractExternalExpectations(t *testing.T) {
	cases := []struct {
		base string
		cuts []string
		want []string // printed half-open forms, in the order Subtract promises
		why  string
	}{
		{"0:EOF", []string{"0:10"}, []string{"[10,EOF)"}, "the refused head leaves the rest of the file"},
		{"0:EOF", []string{"5:20"}, []string{"[0,5)", "[20,EOF)"}, "a hole in the middle leaves both ends"},
		{"10:20", []string{"0:10"}, []string{"[10,20)"}, "a cut that stops at the boundary removes nothing"},
		{"10:20", []string{"20:30"}, []string{"[10,20)"}, "a cut that starts at the boundary removes nothing"},
		{"10:20", []string{"10:20"}, nil, "the whole request refused leaves nothing, not a zero-length range"},
		{"0:10", []string{"3:5"}, []string{"[0,3)", "[5,10)"}, "an inner cut splits the run"},
		{"0:10", []string{"3:5", "5:8"}, []string{"[0,3)", "[8,10)"}, "adjacent cuts are one run"},
		{"5:20", []string{"0:EOF"}, nil, "a cut covering everything leaves nothing"},
		{"0:EOF", []string{"0:5", "0:10"}, []string{"[10,EOF)"}, "overlapping cuts are applied once"},
		{"0:10", []string{"10:20"}, []string{"[0,10)"}, "a cut entirely after the base changes nothing"},
	}

	for _, c := range cases {
		base := mustSpan(t, c.base)
		cuts := make([]Span, len(c.cuts))
		for i, s := range c.cuts {
			cuts[i] = mustSpan(t, s)
		}
		got := Subtract(base, cuts...)
		if len(got) != len(c.want) {
			t.Errorf("Subtract(%s, %v) = %v, want %v — %s", c.base, c.cuts, got, c.want, c.why)
			continue
		}
		for i, want := range c.want {
			if got[i].String() != want {
				t.Errorf("Subtract(%s, %v)[%d] = %s, want %s — %s", c.base, c.cuts, i, got[i], want, c.why)
			}
		}
	}
}

// TestMergeExternalExpectations is the same for the normal form: touching runs
// are one run, EOF swallows what follows it, and an empty range disappears.
func TestMergeExternalExpectations(t *testing.T) {
	cases := []struct {
		in   []string
		want []string
		why  string
	}{
		{[]string{"5:10", "0:5"}, []string{"[0,10)"}, "two touching runs are one run of twenty... ten bytes"},
		{[]string{"0:EOF", "10:20"}, []string{"[0,EOF)"}, "EOF covers anything after it"},
		{[]string{"0:10", "10:EOF"}, []string{"[0,EOF)"}, "touching at a boundary still joins"},
		{[]string{"10:10"}, nil, "an empty range is dropped, not printed as a free byte"},
		{[]string{"20:30", "0:10"}, []string{"[0,10)", "[20,30)"}, "a real gap stays a gap"},
		{[]string{"3:9", "7:7"}, []string{"[3,9)"}, "an empty range inside another changes nothing"},
	}

	for _, c := range cases {
		in := make([]Span, len(c.in))
		for i, s := range c.in {
			in[i] = mustSpan(t, s)
		}
		got := Merge(in)
		if len(got) != len(c.want) {
			t.Errorf("Merge(%v) = %v, want %v — %s", c.in, got, c.want, c.why)
			continue
		}
		for i, want := range c.want {
			if got[i].String() != want {
				t.Errorf("Merge(%v)[%d] = %s, want %s — %s", c.in, i, got[i], want, c.why)
			}
		}
	}
}

// TestPrintedSpanIsNotARequest records a fact the first fuzz run established:
// Span prints "[0,10)" and ParseSpan reads "0:10". They are two forms, not one
// round trip, so a report cannot be pasted straight back into -span.
//
// The test exists to keep that distinction deliberate. Whoever teaches
// ParseSpan to accept the bracketed form has to change this assertion, and will
// then also have to fix the usage line and the README — which is the point: the
// change should not be able to happen by accident.
func TestPrintedSpanIsNotARequest(t *testing.T) {
	for _, printed := range []string{"[0,10)", "[0,EOF)"} {
		if s, err := ParseSpan(printed); err == nil {
			t.Fatalf("ParseSpan(%q) = %#v; the printed form is not an argument form", printed, s)
		}
	}
	// Both forms must at least describe the same range, which is why a reader
	// is never in doubt about what was asked.
	for _, c := range [][2]string{{"0:10", "[0,10)"}, {"0:EOF", "[0,EOF)"}, {"7:9", "[7,9)"}} {
		if s := mustSpan(t, c[0]); s.String() != c[1] {
			t.Fatalf("%s prints %s, want %s", c[0], s, c[1])
		}
	}
}

// gridSpans is every range whose ends come from {0,5,10,20} plus the four
// whole-file variants. It includes the shapes a hand-written test leaves out:
// empty ([10,10)), reversed ([20,5)), and one that starts where another ends.
func gridSpans() []Span {
	var out []Span
	ends := []int64{0, 5, 10, 20}
	for _, a := range ends {
		for _, b := range ends {
			out = append(out, Span{Start: a, End: b})
		}
		out = append(out, Span{Start: a, EndIsEOF: true})
	}
	return out
}

// TestArithmeticOverEveryPair runs the properties over all 400 pairs rather
// than a sample: with a universe this small, "every pair" is affordable and it
// removes the question of whether the sample happened to miss the bad shape.
func TestArithmeticOverEveryPair(t *testing.T) {
	spans := gridSpans()
	for _, a := range spans {
		for _, b := range spans {
			// Subtract leaves exactly the bytes of a that b did not take, and
			// the pieces it returns are sorted, non-empty, and non-touching.
			out := Subtract(a, b)
			checkPieces(t, "Subtract", out)
			want := spanModel.minus(spanModel.cover(a), spanModel.cover(b))
			if got := spanModel.coverAll(out); got != want {
				t.Errorf("Subtract(%s, %s) = %v covers %s, want %s", a, b, out, got, want)
			}

			// Intersect agrees with the byte model, and reports "no shared
			// bytes" exactly when the model does.
			shared := spanModel.intersect(spanModel.cover(a), spanModel.cover(b))
			got, ok := Intersect(a, b)
			if wantOK := !spanModel.empty(shared); ok != wantOK {
				t.Errorf("Intersect(%s, %s) ok=%v, want %v", a, b, ok, wantOK)
			}
			if ok {
				if covered := spanModel.cover(got); covered != shared {
					t.Errorf("Intersect(%s, %s) = %s covers %s, want %s", a, b, got, covered, shared)
				}
			}

			// Merge is a normal form: sorted, non-touching, idempotent, and
			// order-insensitive, all three of which describe the same bytes.
			merged := Merge([]Span{a, b})
			checkPieces(t, "Merge", merged)
			if again := Merge(merged); !sameSpans(again, merged) {
				t.Errorf("Merge(%s, %s) is not idempotent: %v then %v", a, b, merged, again)
			}
			if flipped := Merge([]Span{b, a}); !sameSpans(flipped, merged) {
				t.Errorf("Merge(%s, %s) = %v but Merge(%s, %s) = %v", a, b, merged, b, a, flipped)
			}
			if got, want := spanModel.coverAll(merged), spanModel.coverAll([]Span{a, b}); got != want {
				t.Errorf("Merge(%s, %s) = %v covers %s, want %s", a, b, merged, got, want)
			}
		}
	}
}

// TestAdjacentRangesDoNotOverlap is the one fact the project exists to get
// right, asserted against the byte model rather than against the code: one file
// split at byte 10 is two requests that can both be granted.
func TestAdjacentRangesDoNotOverlap(t *testing.T) {
	a, b := mustSpan(t, "0:10"), mustSpan(t, "10:20")
	if _, ok := Intersect(a, b); ok {
		t.Fatalf("[0,10) and [10,20) share a byte")
	}
	if overlap(a, b) {
		t.Fatalf("overlap says two adjacent ranges conflict")
	}
	if got := spanModel.intersect(spanModel.cover(a), spanModel.cover(b)); !spanModel.empty(got) {
		t.Fatalf("the byte model says adjacent ranges share %s", got)
	}
	// The other side of the same rule: subtracting one from the other leaves
	// the whole range, because no byte was taken.
	if out := Subtract(a, b); len(out) != 1 || out[0].String() != "[0,10)" {
		t.Fatalf("Subtract(%s, %s) = %v, want [0,10) untouched", a, b, out)
	}
}

func mustSpan(t *testing.T, text string) Span {
	t.Helper()
	s, err := ParseSpan(text)
	if err != nil {
		t.Fatalf("ParseSpan(%q): %v", text, err)
	}
	return s
}

// String renders the covered offsets, for failure messages.
func (set byteSet) String() string {
	var out []string
	for i, on := range set {
		if on {
			out = append(out, fmt.Sprint(i))
		}
	}
	return fmt.Sprintf("{%v}", out)
}
