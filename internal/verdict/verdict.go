// Package verdict answers the question a lock table cannot answer by itself:
// would the lock you are about to take be refused, and by whom?
//
// It is a pure function of a parsed table, a resolved target, and a request. It
// opens no file and takes no lock, so its answer describes the instant the
// table was read and nothing after it.
//
// The rules implemented here are the measured ones, not the folklore ones
// (docs/design.md section 2): flock and byte-range locks live in separate
// spaces and never conflict; POSIX and OFD locks share one space and do
// conflict; read-read is the only combination that does not.
//
// The one thing this package must never do is answer "free" because it could
// not tell. Every gap — no table, no device, an unmeasured class, a waiter with
// no visible holder — becomes Unknown, and the caller turns that into a
// non-zero exit.
package verdict

import (
	"fmt"

	"github.com/atop0914/lockwhy/internal/locks"
)

// Kind is the answer, and only three things may happen: the request would be
// granted, it would be refused, or this tool cannot tell.
//
// The zero value is Free, which is why Judge never returns a bare Answer: an
// uninitialised one would read as good news.
type Kind int

const (
	Free Kind = iota
	Blocked
	Unknown
)

func (k Kind) String() string {
	switch k {
	case Free:
		return "free"
	case Blocked:
		return "blocked"
	default:
		// Unknown and anything out of range. Fail towards the answer that
		// makes the caller look again.
		return "unknown"
	}
}

// space is one of the two lock spaces, or the refusal to pick one.
type space int

const (
	// spaceNone is a class whose conflict rules are unmeasured here (LEASE).
	spaceNone space = iota
	spaceFlock
	spaceRange
)

// spaceOf folds a class into the space it competes in.
//
// This mapping is the whole point of the package. Putting FLOCK in the same
// space as POSIX would produce a tool that tells people their fcntl lock is
// blocked by a flock, which the kernel does not do (docs/design.md 2.1).
func spaceOf(c locks.Class) space {
	switch c {
	case locks.ClassFlock:
		return spaceFlock
	case locks.ClassPOSIX, locks.ClassOFD:
		return spaceRange
	case locks.ClassLease:
		return spaceNone
	}
	return spaceNone
}

func classKnown(c locks.Class) bool {
	return spaceOf(c) != spaceNone || c == locks.ClassLease
}

func (s space) name() string {
	if s == spaceFlock {
		return "flock"
	}
	return "byte-range"
}

func (s space) records() string {
	if s == spaceFlock {
		return "FLOCK"
	}
	return "POSIX or OFDLCK"
}

// Want is the lock the caller is about to take.
type Want struct {
	Class  locks.Class
	Access locks.Access
	Span
}

// Validate rejects requests that do not describe a lock the kernel could be
// asked for. Every rejection is a usage error at the CLI, not an Unknown: the
// request itself is malformed, so there is nothing to look up.
func (w Want) Validate() error {
	if !classKnown(w.Class) {
		return fmt.Errorf("unknown lock class %q (want flock, posix, ofd or lease)", w.Class)
	}
	switch w.Access {
	case locks.AccessRead, locks.AccessWrite:
	case locks.AccessRW:
		return fmt.Errorf("RW is a state the kernel prints for a held lock, not a request; ask for read or write")
	default:
		return fmt.Errorf("unknown access %q (want read or write)", w.Access)
	}
	if err := w.validate(); err != nil {
		return err
	}
	if w.Class == locks.ClassFlock && (w.Start != 0 || !w.EndIsEOF) {
		// Accepting a range here would suggest the answer depends on it. A
		// flock covers the file; there is no smaller question to ask.
		return fmt.Errorf("a flock always covers the whole file, so asking for %s is not a question the kernel has; use 0:EOF", w.Span)
	}
	return nil
}

// Answer is the verdict plus everything a reader needs to distrust it
// correctly.
type Answer struct {
	Kind Kind
	Want Want
	// By holds the records that would refuse the request. Empty unless Blocked.
	By []locks.Lock
	// Ignored holds holders on this inode that live in the other lock space.
	// They are reported because their absence from the verdict is the fact
	// most users are here to learn.
	Ignored []locks.Lock
	// Waiters holds records that have not acquired their lock. They are never
	// holders, whatever they are queued for.
	Waiters []locks.Lock
	// Leases holds LEASE records, which this tool recognises but does not
	// interpret.
	Leases []locks.Lock
	// Reasons are the sentences the report prints, first one carrying the
	// verdict word.
	Reasons []string
}

const (
	coverage = "this covers every lock in the table at the moment it was read; a lock taken afterwards is not in it"
	// assumption is stated on every verdict because it is the one thing the
	// table cannot tell us: who is asking.
	assumption = "the answer assumes the request comes from another process or another open file description; " +
		"a process re-locking what it already holds is not refused"
	leaseUnmeasured = "lease rules are unmeasured here: no lease could be captured on this filesystem, " +
		"so this tool will not say whether one would refuse a request"
)

func (a *Answer) reason(format string, args ...any) {
	a.Reasons = append(a.Reasons, fmt.Sprintf(format, args...))
}

// giveUp is the only path to Unknown, and it drops every record: a verdict of
// "no answer" must not be decorated with evidence that suggests one.
func (a Answer) giveUp(reason string) Answer {
	a.Kind = Unknown
	a.By = nil
	a.Reasons = []string{"unknown: " + reason}
	return a
}

// Unanswered builds the answer for a question this tool could not put. It is
// the shape every give-up has: no evidence, one sentence carrying the word the
// exit code stands for.
//
// It exists so that a caller whose table could not be read produces the same
// answer Judge would have produced, instead of assembling an Unknown by hand and
// getting the shape slightly different - an Unknown carrying records would be
// read as evidence towards a verdict it never reached.
func Unanswered(want Want, reason string) Answer {
	a := Answer{Want: want}
	return a.giveUp(reason)
}

// Judge decides whether want would be refused at the instant tbl was read.
//
// A nil table means "not read" and yields Unknown. A table that was read and
// happened to be empty yields Free: zero locks anywhere is a real measurement,
// and the report says what such a measurement does not cover.
func Judge(tbl *locks.Table, target locks.Target, want Want) Answer {
	a := Answer{Want: want}
	if err := want.Validate(); err != nil {
		return a.giveUp("the request is not one this tool can answer: " + err.Error())
	}
	if want.Class == locks.ClassLease {
		return a.giveUp(leaseUnmeasured)
	}
	if tbl == nil {
		return a.giveUp("the lock table was not read, so this file has no answer; that is not the same as \"no locks\"")
	}
	if target.Dev.IsZero() {
		// Matching on inode alone would collect locks from unrelated
		// filesystems, and a zero device matches the anonymous one.
		return a.giveUp("the file's device could not be determined, so the table cannot be matched to it")
	}

	sp := spaceOf(want.Class)
	// Indexed by space: a waiter in one space says nothing about the other,
	// and a checker that mixed them would refuse to answer a POSIX question
	// because a flock was queued.
	var holders, queued [3][]locks.Lock
	var leases []locks.Lock

	for _, rec := range tbl.OnInode(target.Dev, target.Inode) {
		if rec.Class == locks.ClassLease {
			// Recognised, never interpreted: this project could not capture a
			// single lease, so it has no measured rules to apply.
			leases = append(leases, rec)
			continue
		}
		s := spaceOf(rec.Class)
		if s == spaceNone {
			continue
		}
		if rec.Blocked {
			queued[s] = append(queued[s], rec)
			continue
		}
		holders[s] = append(holders[s], rec)
	}

	// A queued request is proof that a holder exists in that space. If none is
	// visible, the read is incomplete, and "free" would be a guess dressed as a
	// measurement.
	for _, s := range [...]space{spaceFlock, spaceRange} {
		if len(queued[s]) > 0 && len(holders[s]) == 0 {
			return a.giveUp("a waiter is queued in the " + s.name() + " lock space but no holder is listed for it; " +
				"a consistent table shows the holder, so this read is incomplete")
		}
	}

	var conflicted []locks.Lock
	for _, rec := range holders[sp] {
		if !overlap(want.Span, spanOf(rec)) {
			continue
		}
		if !conflicts(want.Access, rec.Access) {
			continue
		}
		conflicted = append(conflicted, rec)
	}

	var ignored []locks.Lock
	for _, s := range [...]space{spaceFlock, spaceRange} {
		if s != sp {
			ignored = append(ignored, holders[s]...)
		}
	}
	waiters := append(append([]locks.Lock(nil), queued[spaceFlock]...), queued[spaceRange]...)

	if len(conflicted) > 0 {
		a.Kind = Blocked
		a.By = conflicted
		a.reason("blocked: %d %s record(s) in the %s lock space conflict with %s",
			len(conflicted), sp.records(), sp.name(), want.Span)
	} else {
		a.Kind = Free
		a.reason("free: no %s record in the %s lock space conflicts with %s",
			sp.records(), sp.name(), want.Span)
	}

	if len(ignored) > 0 {
		a.reason("ignored: %d record(s) sit in the other lock space%s", len(ignored), otherSpaceNote(sp))
	}
	if len(waiters) > 0 {
		a.Waiters = waiters
		a.reason("not counted: %d record(s) are waiters, queued for a lock they have not acquired, so they are not holders",
			len(waiters))
		if a.Kind == Free {
			a.reason("the file is contended: someone else is already queued on it")
		}
	}
	if len(leases) > 0 {
		a.Leases = leases
		a.reason("not interpreted: %d LEASE record(s) are present on this file; lease rules are unmeasured, "+
			"so they were neither counted as a conflict nor cleared", len(leases))
	}
	a.Ignored = ignored
	a.reason("%s", assumption)
	a.reason("%s", coverage)
	return a
}

// conflicts reports whether a request is refused by a held lock of the given
// access. Read-read is the only combination that is not a conflict, and an
// unrecognised access counts as a conflict so that a future kernel word cannot
// quietly grant a lock.
func conflicts(want, held locks.Access) bool {
	// Read against read is the only combination that does not conflict; every
	// other pair does, including an access word this code has never seen,
	// which is why the test is phrased as "unless" rather than as a list.
	return want != locks.AccessRead || held != locks.AccessRead
}

func otherSpaceNote(s space) string {
	if s == spaceFlock {
		return " (POSIX and OFDLCK share the byte-range space); a flock and a byte-range lock do not conflict"
	}
	return " (FLOCK); a flock and a byte-range lock do not conflict"
}
