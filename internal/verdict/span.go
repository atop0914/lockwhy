package verdict

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/atop0914/lockwhy/internal/locks"
)

// Span is a byte range in the half-open form every caller thinks in: Start is
// the first byte, End is one past the last byte, and EndIsEOF means "to the end
// of the file and any growth after it".
//
// Half-open is a deliberate choice on this side of the boundary. The kernel
// prints the *last* byte of a range (fl_end is inclusive), so a ten-byte lock
// at offset 0 appears in /proc/locks as "0 9". Comparisons against the printed
// numbers would be off by one in the direction that reports a locked byte as
// free. All conversion happens in spanOf, and nowhere else.
type Span struct {
	Start int64
	// End is ignored when EndIsEOF is true.
	End      int64
	EndIsEOF bool
}

// WholeFile is the range a flock covers and the default a caller gets when no
// range is given.
func WholeFile() Span { return Span{EndIsEOF: true} }

func (s Span) String() string {
	if s.EndIsEOF {
		return fmt.Sprintf("[%d,EOF)", s.Start)
	}
	return fmt.Sprintf("[%d,%d)", s.Start, s.End)
}

// validate rejects ranges the kernel could not be asked for. A zero length is
// rejected rather than reinterpreted: fcntl turns a length of zero into "to the
// end of the file", so silently upgrading the request would answer a different
// question than the one asked.
func (s Span) validate() error {
	if s.Start < 0 {
		return fmt.Errorf("range start %d is negative", s.Start)
	}
	if s.EndIsEOF {
		return nil
	}
	if s.End < s.Start {
		return fmt.Errorf("range %s ends before it starts", s)
	}
	if s.End == s.Start {
		return fmt.Errorf("range %s is empty; fcntl reads a length of zero as \"to the end of the file\", "+
			"so use END=EOF when that is what you mean", s)
	}
	return nil
}

// ParseSpan reads START:END, where END is a byte offset or the word EOF. The
// range is half-open: "0:10" is the first ten bytes.
func ParseSpan(text string) (Span, error) {
	startText, endText, ok := strings.Cut(text, ":")
	if !ok {
		return Span{}, fmt.Errorf("range %q is not START:END (for example 0:10, or 0:EOF)", text)
	}
	start, err := strconv.ParseInt(strings.TrimSpace(startText), 10, 64)
	if err != nil {
		return Span{}, fmt.Errorf("range start %q: %w", startText, err)
	}
	endText = strings.TrimSpace(endText)
	if strings.EqualFold(endText, "EOF") {
		return Span{Start: start, EndIsEOF: true}, nil
	}
	end, err := strconv.ParseInt(endText, 10, 64)
	if err != nil {
		return Span{}, fmt.Errorf("range end %q: %w", endText, err)
	}
	return Span{Start: start, End: end}, nil
}

// spanOf converts a record into the half-open form.
//
// The kernel prints the last byte of a range, so the exclusive end is one past
// it. The addition cannot overflow: the parser refuses a printed end at the
// maximum offset, which the kernel would have printed as EOF instead.
func spanOf(l locks.Lock) Span {
	if l.EndIsEOF {
		return Span{Start: l.Start, EndIsEOF: true}
	}
	return Span{Start: l.Start, End: l.End + 1}
}

// RecordSpan converts a printed record to the half-open form, for callers
// outside this package.
//
// It is a name for spanOf, not a second implementation: the rule that a printed
// end is the last byte lives in one place, and anything outside that compares a
// record with a request has to go through it.
func RecordSpan(l locks.Lock) Span { return spanOf(l) }

// edge is one end of a range. EOF is +∞ rather than an offset: a Span whose
// EndIsEOF is set has End == 0, and reading that zero as a byte offset would
// turn "the whole file" into "one byte at the start" — the exact direction that
// reports locked bytes as free.
type edge struct {
	at    int64
	atEOF bool
}

func (s Span) lo() edge { return edge{at: s.Start} }

func (s Span) hi() edge {
	if s.EndIsEOF {
		return edge{atEOF: true}
	}
	return edge{at: s.End}
}

// less orders two ends. +∞ is greater than every offset and equal to itself.
func (e edge) less(o edge) bool {
	if e.atEOF {
		return false
	}
	if o.atEOF {
		return true
	}
	return e.at < o.at
}

func (e edge) equal(o edge) bool {
	if e.atEOF != o.atEOF {
		return false
	}
	if e.atEOF {
		return true
	}
	return e.at == o.at
}

// spanFrom builds a half-open range from two ends that are known to be ordered.
// A lower end is always finite: if it were +∞ there would be no byte above it
// for the range to cover.
func spanFrom(lo, hi edge) Span {
	if hi.atEOF {
		return Span{Start: lo.at, EndIsEOF: true}
	}
	return Span{Start: lo.at, End: hi.at}
}

// empty reports whether a range covers no byte. Zero-length ranges cannot come
// out of ParseSpan, but Span is exported, so every function here tolerates one
// by dropping it instead of handing it back to a caller who would read it as a
// free slice of the file.
func (s Span) empty() bool {
	if s.EndIsEOF {
		return false
	}
	return s.End <= s.Start
}

// Intersect returns the bytes two ranges share.
//
// Adjacent ranges share nothing: [0,10) and [10,20) are one file split in two,
// so their intersection is empty. This is the rule most easily lost, and it now
// lives only here — overlap is defined in terms of it.
func Intersect(a, b Span) (Span, bool) {
	lo := a.lo()
	if lo.less(b.lo()) {
		lo = b.lo()
	}
	hi := a.hi()
	if b.hi().less(hi) {
		hi = b.hi()
	}
	if !lo.less(hi) {
		// Empty. Reported as "no range", never as a zero-length one: a caller
		// holding [10,10) would print a free slice of width zero and a reader
		// would believe there is room at byte 10.
		return Span{}, false
	}
	return spanFrom(lo, hi), true
}

// overlap reports whether two ranges share at least one byte.
func overlap(a, b Span) bool {
	_, ok := Intersect(a, b)
	return ok
}

// Merge sorts and coalesces a set of ranges, joining the ones that touch.
//
// Touching ranges are merged because [0,10) plus [10,20) describes one run of
// twenty bytes; printing them apart would invite a reader to look for a gap
// between byte 9 and byte 10, where there is none. Empty ranges are dropped.
func Merge(spans []Span) []Span {
	kept := make([]Span, 0, len(spans))
	for _, s := range spans {
		if s.empty() {
			continue
		}
		kept = append(kept, s)
	}
	sort.SliceStable(kept, func(i, j int) bool {
		if !kept[i].lo().equal(kept[j].lo()) {
			return kept[i].lo().less(kept[j].lo())
		}
		return kept[i].hi().less(kept[j].hi())
	})

	out := make([]Span, 0, len(kept))
	for _, s := range kept {
		if len(out) == 0 {
			out = append(out, s)
			continue
		}
		last := &out[len(out)-1]
		// last.hi() >= s.lo() means the two overlap or touch. The input is
		// sorted by start, so last starts no later than s.
		if !last.hi().less(s.lo()) {
			if last.hi().less(s.hi()) {
				last.End, last.EndIsEOF = s.End, s.EndIsEOF
			}
			continue
		}
		out = append(out, s)
	}
	return out
}

// Subtract removes every cut from base and returns what is left: ranges in
// ascending order that neither overlap each other nor touch.
//
// A cut that lies outside base changes nothing, and a cut that touches base
// removes nothing — the bytes on either side of the boundary are still free.
// When nothing is left the result is empty, not a zero-length range.
func Subtract(base Span, cuts ...Span) []Span {
	if base.empty() {
		return nil
	}
	applied := make([]Span, 0, len(cuts))
	for _, c := range cuts {
		if inside, overlapped := Intersect(base, c); overlapped {
			applied = append(applied, inside)
		}
	}
	applied = Merge(applied)

	var out []Span
	cur := base.lo()
	for _, c := range applied {
		if cur.less(c.lo()) {
			out = append(out, spanFrom(cur, c.lo()))
		}
		if cur.less(c.hi()) {
			cur = c.hi()
		}
	}
	if cur.less(base.hi()) {
		out = append(out, spanFrom(cur, base.hi()))
	}
	return out
}
