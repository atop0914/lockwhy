package probe

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/atop0914/lockwhy/internal/locks"
)

// at is the instant every captured report in this file was taken, so the
// rendered lines can be compared as text instead of being read for a clock.
var at = time.Date(2026, 12, 2, 20, 33, 46, 0, time.UTC)

var writeTen = Intent{Class: locks.ClassPOSIX, Access: locks.AccessWrite, Start: 0, End: 10}

// fake is an attempter that answers from a script. It exists so every rule in
// probe.go can be tested on the platform running the tests, including the ones
// about failures a real kernel would not produce on demand.
type fake struct {
	calls int
	ms    []Mechanism
	ints  []Intent
	mk    func(Mechanism, Intent) Attempt
}

func (f *fake) Try(m Mechanism, in Intent) Attempt {
	f.calls++
	f.ms = append(f.ms, m)
	f.ints = append(f.ints, in)
	if f.mk != nil {
		return f.mk(m, in)
	}
	return Attempt{Mechanism: m, Intent: in, Outcome: Unproven, At: at}
}

func attempt(m Mechanism, out Outcome, code string) Attempt {
	return Attempt{Mechanism: m, Intent: writeTen, Outcome: out, Called: true, Code: code, At: at}
}

// A refusal is the stronger signal: the two mechanisms share one lock space, so
// one refusal proves something is in the way, while a success beside it may be
// the kernel being lenient with the process that already holds the lock.
func TestOutcomeFavoursTheRefusal(t *testing.T) {
	cases := []struct {
		name string
		ev   Evidence
		want Outcome
	}{
		{"nothing asked", Evidence{}, Unproven},
		{"all unproven", Evidence{Attempts: []Attempt{attempt(MechPOSIX, Unproven, ""), attempt(MechOFD, Unproven, "")}}, Unproven},
		{"one refused", Evidence{Attempts: []Attempt{attempt(MechPOSIX, Refused, "EAGAIN")}}, Refused},
		{"refused beside a success", Evidence{Attempts: []Attempt{attempt(MechPOSIX, Succeeded, ""), attempt(MechOFD, Refused, "EAGAIN")}}, Refused},
		{"both succeeded", Evidence{Attempts: []Attempt{attempt(MechPOSIX, Succeeded, ""), attempt(MechOFD, Succeeded, "")}}, Succeeded},
	}
	for _, c := range cases {
		if got := c.ev.Outcome(); got != c.want {
			t.Errorf("%s: outcome %v want %v", c.name, got, c.want)
		}
	}
}

// The report line is a contract with the reader, so it is compared as text.
func TestRefusedLineNamesTheQuestionAndTheAnswer(t *testing.T) {
	got := attempt(MechPOSIX, Refused, "EAGAIN").Line()
	want := "probe: F_SETLK write [0,10) at 20:33:46 → EAGAIN (would block)"
	if got != want {
		t.Fatalf("line:\n got %q\nwant %q", got, want)
	}
}

// A flock is taken in one of two modes depending on the access asked for, and
// the label has to say which one, or two reports cannot be compared.
func TestFlockLabelFollowsTheAccessAsked(t *testing.T) {
	whole := Intent{Class: locks.ClassFlock, Access: locks.AccessWrite, EndIsEOF: true}
	got := Attempt{Mechanism: MechFlock, Intent: whole, Outcome: Refused, Code: "EAGAIN", At: at}.Line()
	if !strings.Contains(got, "flock(LOCK_EX|LOCK_NB) [0,EOF)") {
		t.Fatalf("write flock was not spelled LOCK_EX: %q", got)
	}
	whole.Access = locks.AccessRead
	got = Attempt{Mechanism: MechFlock, Intent: whole, Outcome: Refused, Code: "EAGAIN", At: at}.Line()
	if !strings.Contains(got, "flock(LOCK_SH|LOCK_NB) [0,EOF)") {
		t.Fatalf("read flock was not spelled LOCK_SH: %q", got)
	}
}

// The whole point of three states: an attempt that never reached the kernel, or
// that the kernel rejected for its own reasons, must not read like a conflict.
func TestUnprovenNeverWearsTheWordsOfARefusal(t *testing.T) {
	notAsked := Attempt{Mechanism: MechPOSIX, Intent: writeTen, Outcome: Unproven, At: at,
		Reason: "the file could not be opened for the attempt (is a directory)"}
	line := notAsked.Line()
	if !strings.Contains(line, "not asked") {
		t.Fatalf("an attempt that never reached the kernel does not say so: %q", line)
	}
	if strings.Contains(line, "would block") {
		t.Fatalf("an attempt that never reached the kernel claims a conflict: %q", line)
	}

	rejected := Attempt{Mechanism: MechPOSIX, Intent: writeTen, Outcome: Unproven, Called: true,
		Code: "EBADF", Reason: "the kernel rejected the call itself, so this says nothing about who holds a lock", At: at}
	line = rejected.Line()
	if !strings.Contains(line, "EBADF") || !strings.Contains(line, "no evidence") {
		t.Fatalf("a rejected call must be named and disclaimed: %q", line)
	}
	if strings.Contains(line, "would block") {
		t.Fatalf("a rejected call is not a conflict: %q", line)
	}
}

// A release that fails is a defect in this program, not a leak and not a
// refusal, and it gets its own sentence so nobody reads it as either.
func TestReleaseFailureIsNeitherSilenceNorRefusal(t *testing.T) {
	a := attempt(MechOFD, Succeeded, "")
	a.ReleaseErr = errors.New("EINVAL")
	line := a.Line()
	if !strings.Contains(line, "granted, but the release call failed") {
		t.Fatalf("a failed release was not reported: %q", line)
	}
	if strings.Contains(line, "would block") || strings.Contains(line, "not asked") {
		t.Fatalf("a failed release was described as something else: %q", line)
	}
}

// The side-effect sentence is the only place the report admits what it did, so
// it may not claim a lock was held when none was taken.
func TestSideEffectOnlyClaimsWhatWasDone(t *testing.T) {
	held := Evidence{Intent: writeTen, Attempts: []Attempt{attempt(MechPOSIX, Succeeded, "")}}
	lines := strings.Join(held.Lines(), "\n")
	if !strings.Contains(lines, "briefly held a write lock on [0,10)") {
		t.Fatalf("a taken lock is not admitted: %q", lines)
	}

	refused := Evidence{Intent: writeTen, Attempts: []Attempt{attempt(MechPOSIX, Refused, "EAGAIN")}}
	lines = strings.Join(refused.Lines(), "\n")
	if !strings.Contains(lines, "no lock was ever taken") {
		t.Fatalf("a refusal must not be written up as a hold: %q", lines)
	}

	// Never asked: no side effect at all, because none happened.
	nothing := Evidence{Intent: writeTen, Attempts: []Attempt{{
		Mechanism: MechPOSIX, Intent: writeTen, Outcome: Unproven, At: at, Reason: "no descriptor"}}}
	if lines := strings.Join(nothing.Lines(), "\n"); strings.Contains(lines, "side effect") {
		t.Fatalf("a report that took nothing declared a side effect: %q", lines)
	}
}

func TestMechanismsCoverEachClass(t *testing.T) {
	cases := []struct {
		class locks.Class
		want  int
	}{
		{locks.ClassFlock, 1},
		{locks.ClassPOSIX, 2},
		{locks.ClassOFD, 2},
		{locks.ClassLease, 0},
	}
	for _, c := range cases {
		mechs, reason := MechanismsFor(c.class)
		if len(mechs) != c.want {
			t.Errorf("%s: %d mechanism(s) want %d", c.class, len(mechs), c.want)
		}
		if c.want == 0 && !strings.Contains(reason, "lease") {
			t.Errorf("%s: no mechanism but no reason either: %q", c.class, reason)
		}
		if c.want > 0 && reason != "" {
			t.Errorf("%s: a mechanism exists but a refusal was returned: %q", c.class, reason)
		}
	}
}

// A byte range is asked twice because the two mechanisms can disagree, and a
// disagreement is evidence in its own right. A flock is asked once.
func TestRunAsksExactlyWhatTheClassNeeds(t *testing.T) {
	f := &fake{}
	ev := Run(f, writeTen)
	if f.calls != 2 {
		t.Fatalf("a POSIX request was asked %d time(s), want 2", f.calls)
	}
	if f.ms[0] != MechPOSIX || f.ms[1] != MechOFD {
		t.Fatalf("mechanisms out of order: %v", f.ms)
	}
	if len(ev.Attempts) != 2 {
		t.Fatalf("evidence holds %d attempt(s), want 2", len(ev.Attempts))
	}
	for i, in := range f.ints {
		if in != writeTen {
			t.Fatalf("attempt %d got a different intent: %+v", i, in)
		}
	}

	f = &fake{}
	whole := Intent{Class: locks.ClassFlock, Access: locks.AccessWrite, EndIsEOF: true}
	Run(f, whole)
	if f.calls != 1 || f.ms[0] != MechFlock {
		t.Fatalf("a flock request was asked %d time(s) with %v", f.calls, f.ms)
	}

	f = &fake{}
	ev = Run(f, Intent{Class: locks.ClassLease, Access: locks.AccessRead, EndIsEOF: true})
	if f.calls != 0 {
		t.Fatalf("a lease was tried %d time(s); it has no measured rules to test", f.calls)
	}
	if ev.Skipped == "" || len(ev.Attempts) != 0 {
		t.Fatalf("a skipped class must say why and hold nothing: %+v", ev)
	}
	if lines := ev.Lines(); len(lines) != 1 || !strings.Contains(lines[0], "not attempted") {
		t.Fatalf("a skipped class must print exactly one sentence: %v", lines)
	}
}

func TestDisagreementIsStatedOnlyWhenBothHappened(t *testing.T) {
	both := Evidence{Intent: writeTen, Attempts: []Attempt{
		attempt(MechPOSIX, Succeeded, ""), attempt(MechOFD, Refused, "EAGAIN")}}
	if !strings.Contains(strings.Join(both.Lines(), "\n"), "disagree") {
		t.Fatal("a disagreement between the two mechanisms was not explained")
	}
	one := Evidence{Intent: writeTen, Attempts: []Attempt{attempt(MechPOSIX, Succeeded, "")}}
	if strings.Contains(strings.Join(one.Lines(), "\n"), "disagree") {
		t.Fatal("a single success was written up as a disagreement")
	}
}

func TestIntentNotationIsHalfOpen(t *testing.T) {
	if got := writeTen.String(); got != "[0,10)" {
		t.Fatalf("finite span prints %q", got)
	}
	if got := (Intent{Start: 5, EndIsEOF: true}).String(); got != "[5,EOF)" {
		t.Fatalf("open span prints %q", got)
	}
}
