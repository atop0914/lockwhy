//go:build !linux

package probe

import (
	"errors"
	"time"
)

// ErrUnsupported reports that this build cannot put a lock question to the
// kernel at all. It is returned instead of a quiet "no evidence", because a
// caller must be able to tell "this platform cannot ask" from "the kernel
// declined": the second is a measurement and the first is not.
var ErrUnsupported = errors.New("taking a trial lock is only possible on linux")

// System is the non-linux build of the attempter. It exists so the program
// compiles everywhere the release targets, and it refuses rather than pretending.
type System struct {
	Path string
	Now  func() time.Time
}

// Try refuses. Returning an Unproven attempt that says why is not a stub that
// could be mistaken for an answer: Unproven is the state that carries no weight
// in a verdict, and the report prints the reason beside it.
func (s System) Try(m Mechanism, in Intent) Attempt {
	return Attempt{
		Mechanism: m,
		Intent:    in,
		Outcome:   Unproven,
		At:        clockOf(s.Now),
		Reason:    "this build cannot take a trial lock: " + ErrUnsupported.Error(),
	}
}
