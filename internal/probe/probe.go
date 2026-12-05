// Package probe asks the kernel the question the lock table can only infer:
// would this lock be granted right now?
//
// The table is a written record, so it can be older than the question, and it
// is a record of what the kernel keeps, not of what the kernel will do. This
// package is the second witness: it opens the file, asks for the lock, and
// releases it. That makes it the only code in the program that changes a kernel
// object in order to answer a question, which is why it is opt-in, why it says
// what it did, and why it may only ever move a verdict towards caution.
//
// Nothing here decides a lock space: that is verdict's job, and the trial is
// asked for one class at a time so the caller's rule stays the only rule. What
// this package produces is evidence, classified into exactly three things — it
// succeeded, it was refused, or it is no evidence at all. The last one matters
// most: an attempt that never reached the kernel (the file could not be opened,
// this platform cannot take locks) is not the kernel saying no, and a report
// that confused the two would name a conflict nobody measured.
package probe

import (
	"fmt"
	"time"

	"github.com/atop0914/lockwhy/internal/locks"
)

// Mechanism is one way of putting the question to the kernel.
type Mechanism string

const (
	// MechFlock is flock(2). It covers the whole file and competes only with
	// itself, which is why a trial of it says nothing about byte ranges.
	MechFlock Mechanism = "flock"
	// MechPOSIX is fcntl(F_SETLK). Its lock belongs to the process.
	MechPOSIX Mechanism = "F_SETLK"
	// MechOFD is fcntl(F_OFD_SETLK). Its lock belongs to the open file
	// description, and it competes with POSIX locks in the same space.
	MechOFD Mechanism = "F_OFD_SETLK"
)

// label is how the mechanism is spelled in a report. The flock modes are part
// of the name because LOCK_SH and LOCK_EX ask different questions, and a reader
// comparing two reports has to be able to see which one was asked.
func (m Mechanism) label(access locks.Access) string {
	if m == MechFlock {
		if access == locks.AccessRead {
			return "flock(LOCK_SH|LOCK_NB)"
		}
		return "flock(LOCK_EX|LOCK_NB)"
	}
	return string(m)
}

// Intent is the lock the caller is about to take, in the half-open form the
// verdict uses. It is a separate type from verdict.Span on purpose: this
// package never compares or arithmetics on ranges, it only prints them and
// hands the numbers to the kernel, so there is no second implementation of the
// overlap rules to drift away from the first.
type Intent struct {
	Class    locks.Class
	Access   locks.Access
	Start    int64
	End      int64
	EndIsEOF bool
}

func (i Intent) String() string {
	if i.EndIsEOF {
		return fmt.Sprintf("[%d,EOF)", i.Start)
	}
	return fmt.Sprintf("[%d,%d)", i.Start, i.End)
}

func (i Intent) accessWord() string {
	if i.Access == locks.AccessRead {
		return "read"
	}
	return "write"
}

// Outcome is what an attempt established. The zero value is Unproven so that
// an attempt nobody filled in cannot be read as good news.
type Outcome int

const (
	// Unproven means the question was not answered. Either it was never put
	// to the kernel, or the kernel answered something that is not about
	// other holders. Neither is evidence.
	Unproven Outcome = iota
	// Succeeded means the lock was taken and released: the request would be
	// granted, at the moment printed.
	Succeeded
	// Refused means the kernel declined the request itself. Someone holds
	// something in the way, at the moment printed.
	Refused
)

// Attempt is one mechanism's answer, with everything needed to distrust it: how
// it was asked, when, and what came back.
type Attempt struct {
	Mechanism Mechanism
	Intent    Intent
	Outcome   Outcome
	// Called is true when the locking call itself was made. It separates
	// "never asked" from "asked and got no answer", which read alike in the
	// result and are not alike in what they cost.
	Called bool
	// Code is the symbolic errno, set whenever the kernel returned one.
	Code string
	// Reason explains an Unproven attempt. It is never printed for the other
	// two, which explain themselves.
	Reason string
	// ReleaseErr is set when the lock was taken but could not be released
	// through the mechanism's own call. The descriptor is closed immediately
	// afterwards, which drops the lock, so this is a defect to report rather
	// than a leak to fear.
	ReleaseErr error
	At         time.Time
}

// Call names the question that was put: the mechanism, the access where it is
// not already in the mechanism's name, and the range. Another package prints it
// in a sentence, so it is exported.
func (a Attempt) Call() string {
	m := a.Mechanism.label(a.Intent.Access)
	if a.Mechanism == MechFlock {
		// The mode is in the name and a flock always covers the file, but
		// the range is still printed: a report that omits it invites the
		// reader to think a smaller question was asked.
		return fmt.Sprintf("%s %s", m, a.Intent)
	}
	return fmt.Sprintf("%s %s %s", m, a.Intent.accessWord(), a.Intent)
}

// Line renders one attempt for a report.
//
// The three outcomes are worded so they cannot be mistaken for each other: only
// a refusal says "would block", and only an attempt that reached the kernel is
// allowed to name an errno. "Not asked" says so in words, because a reader who
// saw an errno would reasonably think the kernel had an opinion about locks.
func (a Attempt) Line() string {
	at := a.At.Format("15:04:05")
	switch a.Outcome {
	case Succeeded:
		if a.ReleaseErr != nil {
			return fmt.Sprintf("probe: %s at %s → granted, but the release call failed (%v); "+
				"the descriptor is closed immediately after, which drops it",
				a.Call(), at, a.ReleaseErr)
		}
		return fmt.Sprintf("probe: %s at %s → granted, then released", a.Call(), at)
	case Refused:
		return fmt.Sprintf("probe: %s at %s → %s (would block)", a.Call(), at, a.Code)
	}
	if !a.Called {
		return fmt.Sprintf("probe: %s at %s → not asked (%s)", a.Call(), at, a.Reason)
	}
	return fmt.Sprintf("probe: %s at %s → %s (no evidence: %s)", a.Call(), at, a.Code, a.Reason)
}

// Attempter is the whole OS surface this package needs.
//
// The intent must already describe a lock the kernel could be asked for; the
// implementation refuses what it cannot encode rather than guessing, but it does
// not re-decide whether a request is legal — that rule lives in verdict.
type Attempter interface {
	Try(m Mechanism, in Intent) Attempt
}

// Evidence is what one run of attempts established, and what it cost.
type Evidence struct {
	Intent   Intent
	Attempts []Attempt
	// Skipped says why no mechanism was tried at all. It is a full sentence
	// fragment, and its presence means Attempts is empty.
	Skipped string
	// ForeignTable is set by a caller whose table came from a file rather than
	// from this machine, so the two records can describe different things.
	ForeignTable bool
}

// AnyRefused reports whether the kernel declined any attempt.
func (e Evidence) AnyRefused() bool {
	for _, a := range e.Attempts {
		if a.Outcome == Refused {
			return true
		}
	}
	return false
}

// AnySucceeded reports whether the kernel granted any attempt.
func (e Evidence) AnySucceeded() bool {
	for _, a := range e.Attempts {
		if a.Outcome == Succeeded {
			return true
		}
	}
	return false
}

// Disagreement reports whether the mechanisms answered differently. That is not
// an error: F_SETLK is granted to a process that already holds the POSIX lock,
// while F_OFD_SETLK asks on a new description and is refused, so a disagreement
// is what holding the lock yourself looks like from inside.
func (e Evidence) Disagreement() bool { return e.AnyRefused() && e.AnySucceeded() }

// Outcome folds the attempts into one answer.
//
// A refusal wins over a success. The two mechanisms for a byte range ask the
// same space, so one refusal is proof that something is in the way; a success
// next to it is the weaker signal, because the kernel is allowed to grant a lock
// to the process that already holds it.
func (e Evidence) Outcome() Outcome {
	switch {
	case e.AnyRefused():
		return Refused
	case e.AnySucceeded():
		return Succeeded
	}
	return Unproven
}

// FirstRefused returns the attempt that was refused, for a sentence that names
// what was actually asked.
func (e Evidence) FirstRefused() (Attempt, bool) {
	for _, a := range e.Attempts {
		if a.Outcome == Refused {
			return a, true
		}
	}
	return Attempt{}, false
}

// Lines are the sentences a report owes the reader about the attempt.
func (e Evidence) Lines() []string {
	if e.Skipped != "" {
		return []string{"probe: not attempted, because " + e.Skipped}
	}
	out := make([]string, 0, len(e.Attempts)+3)
	for _, a := range e.Attempts {
		out = append(out, a.Line())
	}
	if e.Disagreement() {
		out = append(out, "the two mechanisms disagree, and that is a readable state: a POSIX lock is "+
			"granted to the process holding it and refused to a separate file description, so this is "+
			"what holding the lock yourself looks like from here")
	}
	if s := e.sideEffect(); s != "" {
		out = append(out, s)
	}
	if e.ForeignTable {
		out = append(out, "the attempt used the path you named, while the table came from a file; the two "+
			"records can describe different moments or even different files")
	}
	return out
}

// sideEffect states what this process did to the file, and is careful not to
// claim a lock was taken when none was.
func (e Evidence) sideEffect() string {
	granted, asked := false, false
	for _, a := range e.Attempts {
		if a.Outcome == Succeeded {
			granted = true
		}
		if a.Called {
			asked = true
		}
	}
	switch {
	case granted:
		return "side effect: this process briefly held " + e.held() +
			" and released it; nothing was written and no other process was signalled"
	case asked:
		return "side effect: none — every attempt that reached the kernel was refused, so no lock was ever taken"
	}
	return ""
}

// SideEffect is the sentence stating what this process did to the file, and is
// empty when nothing was asked.
//
// It is exported so a machine-readable report can carry this sentence instead of
// recomposing it from the attempts: a second composition is a second wording,
// and the two would disagree exactly where the reader needs them not to.
func (e Evidence) SideEffect() string { return e.sideEffect() }

func (e Evidence) held() string {
	if e.Intent.Class == locks.ClassFlock {
		return "the file lock on this file"
	}
	return fmt.Sprintf("a %s lock on %s of this file", e.Intent.accessWord(), e.Intent)
}

// MechanismsFor is which mechanisms can ask about a class, and why none can when
// that is the answer.
func MechanismsFor(c locks.Class) ([]Mechanism, string) {
	switch c {
	case locks.ClassFlock:
		return []Mechanism{MechFlock}, ""
	case locks.ClassPOSIX, locks.ClassOFD:
		// Both mechanisms ask the same space from different sides. Asking
		// twice is the point: an agreement is stronger evidence than either
		// attempt, and a disagreement is itself a readable state.
		return []Mechanism{MechPOSIX, MechOFD}, ""
	}
	return nil, "a lease cannot be tried: this project never captured one on any filesystem it ran on, " +
		"so there is no measured rule for what taking one would mean"
}

// Run puts the question with every mechanism the class needs.
func Run(a Attempter, in Intent) Evidence {
	mechs, reason := MechanismsFor(in.Class)
	if len(mechs) == 0 {
		return Evidence{Intent: in, Skipped: reason}
	}
	e := Evidence{Intent: in}
	for _, m := range mechs {
		e.Attempts = append(e.Attempts, a.Try(m, in))
	}
	return e
}

// clockOf is the one place a nil clock is replaced, so both platform files read
// the time the same way.
func clockOf(now func() time.Time) time.Time {
	if now != nil {
		return now()
	}
	return time.Now()
}
