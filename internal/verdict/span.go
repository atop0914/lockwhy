package verdict

import (
	"fmt"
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

// overlap reports whether two ranges share at least one byte.
//
// Adjacent ranges do not overlap: [0,10) and [10,20) are the first twenty bytes
// split in two, and a lock on one does not stop a lock on the other. This is
// the single easiest rule to get wrong, so it is stated as its own function.
func overlap(a, b Span) bool {
	if !b.EndIsEOF && a.Start >= b.End {
		return false
	}
	if !a.EndIsEOF && b.Start >= a.End {
		return false
	}
	return true
}
