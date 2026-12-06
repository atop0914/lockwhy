package watch

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/atop0914/lockwhy/internal/verdict"
)

var t0 = time.Date(2026, 12, 6, 20, 33, 0, 0, time.UTC)

func round(at time.Time, items ...Reading) Round {
	return Round{At: at, Items: items}
}

func reading(path string, k verdict.Kind) Reading {
	return Reading{Path: path, Kind: k, Found: true}
}

func summary(cs []Change) string {
	parts := make([]string, len(cs))
	for i, c := range cs {
		parts[i] = c.Reading.Path + ":" + c.Reading.Kind.String()
	}
	return strings.Join(parts, ",")
}

// A watch started on a blocked file must say so on its first line. Silence here
// would read as "nothing to report", which is the answer this project exists to
// stop the tool from giving by accident.
func TestTheFirstRoundReportsEveryTarget(t *testing.T) {
	cs := Diff(nil, round(t0, reading("a", verdict.Free), reading("b", verdict.Blocked)))
	if len(cs) != 2 {
		t.Fatalf("got %d change(s) want 2: %s", len(cs), summary(cs))
	}
	for _, c := range cs {
		if !c.First {
			t.Errorf("%s was not marked as a first observation", c.Reading.Path)
		}
	}
	if cs[1].Reading.Kind != verdict.Blocked {
		t.Errorf("the blocked target was reported as %s", cs[1].Reading.Kind)
	}
}

func TestAnUnchangedRoundSaysNothing(t *testing.T) {
	prev := round(t0, reading("a", verdict.Free), reading("b", verdict.Blocked))
	cur := round(t0.Add(time.Second), reading("a", verdict.Free), reading("b", verdict.Blocked))
	if cs := Diff(&prev, cur); len(cs) != 0 {
		t.Fatalf("an unchanged round produced %d line(s): %s", len(cs), summary(cs))
	}
}

func TestOnlyTheTargetThatChangedIsReported(t *testing.T) {
	prev := round(t0, reading("a", verdict.Free), reading("b", verdict.Free))
	cur := round(t0.Add(time.Second), reading("a", verdict.Free), reading("b", verdict.Blocked))
	cs := Diff(&prev, cur)
	if len(cs) != 1 {
		t.Fatalf("got %d line(s) want 1: %s", len(cs), summary(cs))
	}
	if cs[0].Reading.Path != "b" || cs[0].Was != verdict.Free || cs[0].First {
		t.Fatalf("wrong change: path=%s was=%s first=%v", cs[0].Reading.Path, cs[0].Was, cs[0].First)
	}
}

// The same state must not be printed twice: two rounds that both see blocked
// after a change are one line, not three.
func TestTheSameStateIsNotPrintedTwice(t *testing.T) {
	free := round(t0, reading("a", verdict.Free))
	blocked := round(t0.Add(time.Second), reading("a", verdict.Blocked))
	again := round(t0.Add(2*time.Second), reading("a", verdict.Blocked))

	if n := len(Diff(&free, blocked)); n != 1 {
		t.Fatalf("the change produced %d line(s) want 1", n)
	}
	if n := len(Diff(&blocked, again)); n != 0 {
		t.Fatalf("a repeated state produced %d line(s) want 0", n)
	}
}

// Going from an answer to no answer is a change and has to be reported: a
// table that stopped being readable is the moment the watch stopped knowing
// anything, and staying quiet there is the failure mode this project is built
// against.
func TestAnAnswerThatStopsBeingKnownIsReportedWithItsReason(t *testing.T) {
	prev := round(t0, reading("a", verdict.Free))
	cur := round(t0.Add(time.Second), Reading{
		Path:   "a",
		Kind:   verdict.Unknown,
		Reason: "cannot read the lock table",
	})
	cs := Diff(&prev, cur)
	if len(cs) != 1 {
		t.Fatalf("got %d line(s) want 1", len(cs))
	}
	if cs[0].Reading.Kind != verdict.Unknown || cs[0].Was != verdict.Free {
		t.Fatalf("change is %s (was %s)", cs[0].Reading.Kind, cs[0].Was)
	}
	if !strings.Contains(cs[0].Reading.Reason, "cannot read the lock table") {
		t.Fatalf("the reason was dropped: %q", cs[0].Reading.Reason)
	}
}

// A different sentence about the same non-answer is not news; saying it every
// interval is how a watch becomes noise.
func TestAnUnknownThatStaysUnknownSaysNothing(t *testing.T) {
	prev := round(t0, Reading{Path: "a", Kind: verdict.Unknown, Reason: "stat: no such file"})
	cur := round(t0.Add(time.Second), Reading{Path: "a", Kind: verdict.Unknown, Reason: "stat: permission denied"})
	if cs := Diff(&prev, cur); len(cs) != 0 {
		t.Fatalf("got %d line(s) want 0: %s", len(cs), summary(cs))
	}
}

// scripted is a Poll that returns prepared rounds, so the loop can be checked
// without a clock or a kernel.
func scripted(rounds ...Round) func() (Round, error) {
	i := 0
	return func() (Round, error) {
		if i >= len(rounds) {
			return Round{}, errors.New("polled more often than the script allows")
		}
		r := rounds[i]
		i++
		return r, nil
	}
}

func TestTheLoopPrintsOnlyTheChanges(t *testing.T) {
	var got []string
	var slept int
	loop := Loop{
		Poll: scripted(
			round(t0, reading("a", verdict.Free)),
			round(t0, reading("a", verdict.Blocked)),
			round(t0, reading("a", verdict.Blocked)),
			round(t0, reading("a", verdict.Free)),
		),
		Emit: func(c Change) error {
			got = append(got, c.Reading.Kind.String())
			return nil
		},
		Interval: time.Second,
		Sleep:    func(time.Duration) bool { slept++; return true },
	}
	// Four rounds means three waits between them; a loop that slept after the
	// last round would sit there for an interval before exiting.
	loop.Rounds = 4
	if err := loop.Run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if want := "free,blocked,free"; strings.Join(got, ",") != want {
		t.Fatalf("printed %v want %s", got, want)
	}
	if slept != 3 {
		t.Fatalf("slept %d time(s) for 4 rounds want 3", slept)
	}
}

func TestTheLoopStopsWhenAsked(t *testing.T) {
	stop := make(chan struct{})
	rounds := 0
	loop := Loop{
		Poll: func() (Round, error) {
			rounds++
			return round(t0, reading("a", verdict.Free)), nil
		},
		Emit: func(Change) error {
			// Stopped from inside a round, the way a signal arrives while a
			// line is being written.
			close(stop)
			return nil
		},
		Interval: time.Second,
		Sleep:    func(time.Duration) bool { return true },
		Stop:     stop,
	}
	if err := loop.Run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if rounds != 1 {
		t.Fatalf("polled %d time(s) after being stopped want 1", rounds)
	}
}

// A poll that cannot build a round ends the watch: continuing would print
// timestamps for a machine nobody looked at.
func TestTheLoopReturnsAPollFailure(t *testing.T) {
	loop := Loop{
		Poll:     func() (Round, error) { return Round{}, errors.New("no table") },
		Emit:     func(Change) error { return nil },
		Interval: time.Second,
		Sleep:    func(time.Duration) bool { return true },
	}
	err := loop.Run()
	if err == nil {
		t.Fatal("a failed poll was swallowed")
	}
	if !strings.Contains(err.Error(), "round 1") || !strings.Contains(err.Error(), "no table") {
		t.Fatalf("the error does not say which round failed or why: %v", err)
	}
}

func TestAnEmitFailureEndsTheWatch(t *testing.T) {
	loop := Loop{
		Poll: func() (Round, error) {
			return round(t0, reading("a", verdict.Free)), nil
		},
		Emit:     func(Change) error { return errors.New("pipe closed") },
		Interval: time.Second,
		Sleep:    func(time.Duration) bool { return true },
		Rounds:   3,
	}
	if err := loop.Run(); err == nil {
		t.Fatal("a failed write was ignored, so the watch would keep polling forever")
	}
}
