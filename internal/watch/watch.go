// Package watch decides when a polling observer has something new to say.
//
// A watch is not a subscription: it looks, at an interval, and it can only see
// the states it happened to look at. So this package models the thing it can
// actually promise - a reading, and the difference between two readings - and
// says nothing about the moments between them. The caller prints that limit;
// nothing here may imply otherwise.
//
// The rule that makes a watch usable is the one enforced by Diff: an unchanged
// round says nothing. A watch that repeats itself every interval teaches its
// reader to stop reading it, and then the one line that mattered goes past.
package watch

import (
	"fmt"
	"time"

	"github.com/atop0914/lockwhy/internal/verdict"
)

// Reading is one target at one moment.
type Reading struct {
	Path string
	Kind verdict.Kind
	// Reason explains an unknown reading. It travels with the change because
	// "unknown" on its own sends the reader hunting for a cause this run
	// already knew.
	Reason string
	// Found is false when the target itself could not be looked up. Both cases
	// are unknown to the reader, but they are different sentences and a report
	// that merged them would send someone to check a file that is not the
	// problem.
	Found bool
}

// Round is one poll of every target. All items share one At because they came
// from one reading of the table: stamping them separately would suggest they
// were measured separately.
type Round struct {
	At    time.Time
	Items []Reading
}

// Change is one line worth printing.
type Change struct {
	At      time.Time
	Reading Reading
	// Was is the kind this target had on the previous round. Meaningless when
	// First is set.
	Was verdict.Kind
	// First marks a target seen for the first time: the watch has an answer,
	// not a change.
	First bool
}

// Diff says what is new since the previous round.
//
// A nil prev means the first round, which reports every target. Starting a
// watch on a file that is already blocked and printing nothing would leave the
// reader with the impression they are watching something that is fine - the
// same failure as answering "free" when the truth is "not looked at".
func Diff(prev *Round, cur Round) []Change {
	before := map[string]Reading{}
	if prev != nil {
		for _, r := range prev.Items {
			before[r.Path] = r
		}
	}
	var out []Change
	for _, r := range cur.Items {
		was, seen := before[r.Path]
		if !seen {
			out = append(out, Change{At: cur.At, Reading: r, First: true})
			continue
		}
		// Only the kind is compared. A reason that changes while the answer
		// stays unknown is a different sentence about the same non-answer, and
		// printing it every round would be a watch that talks to itself.
		if was.Kind == r.Kind {
			continue
		}
		out = append(out, Change{At: cur.At, Reading: r, Was: was.Kind})
	}
	return out
}

// Loop is one watch: poll, compare, emit only what changed.
type Loop struct {
	// Poll reads the world once. It is called once per round and must build a
	// fresh reading: a cached table is a stale answer with a new timestamp.
	Poll func() (Round, error)
	// Emit is called once per change, in the order the targets were given.
	Emit func(Change) error
	// Interval is how long to wait between rounds.
	Interval time.Duration
	// Rounds caps the number of polls; zero means until Stop is closed.
	Rounds int
	// Sleep waits one interval and reports whether the watch should go on. It
	// is injected so that a test spends no wall-clock time, and so the waiting
	// is the only part of the loop that has to be faked.
	Sleep func(time.Duration) bool
	// Stop is consulted between rounds. A nil channel is never closed, which
	// is what a caller that stops on Rounds wants.
	Stop <-chan struct{}
}

// Run polls until the rounds run out or the watch is stopped.
//
// An error from Poll or Emit ends the watch: both mean the tool can no longer
// say what it was asked to say, and a watch that keeps printing lines after
// that is publishing half-truths with fresh timestamps.
func (l Loop) Run() error {
	var prev *Round
	for round := 1; ; round++ {
		if stopped(l.Stop) {
			return nil
		}
		cur, err := l.Poll()
		if err != nil {
			return fmt.Errorf("round %d: %w", round, err)
		}
		for _, c := range Diff(prev, cur) {
			if err := l.Emit(c); err != nil {
				return err
			}
		}
		prev = &cur
		if l.Rounds > 0 && round >= l.Rounds {
			return nil
		}
		if !l.Sleep(l.Interval) {
			return nil
		}
	}
}

// stopped reports whether the watch was asked to end. A nil channel is never
// ready, which is what a caller that stops on Rounds wants.
func stopped(stop <-chan struct{}) bool {
	select {
	case <-stop:
		return true
	default:
		return false
	}
}
