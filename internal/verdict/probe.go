package verdict

import (
	"fmt"

	"github.com/atop0914/lockwhy/internal/probe"
)

// ApplyProbe folds the evidence of a real attempt into an answer.
//
// The rule is a direction, and it is the whole of this file: an attempt may move
// a verdict towards caution and never away from it. Free becomes Blocked when the
// kernel declines a real request, because the table is a written record and the
// attempt is the kernel answering now. Blocked stays Blocked even when an attempt
// is granted, because the kernel is allowed to grant a lock to the process that
// already holds it — the record is evidence that something refuses *someone*, and
// dropping it would turn a real holder into "free".
//
// No evidence changes nothing. An attempt that never reached the kernel, or that
// the kernel rejected for its own reasons, is not a refusal, and treating it as
// one would name a holder nobody measured.
func ApplyProbe(a Answer, ev probe.Evidence) Answer {
	if a.Kind == Unknown {
		// The gap is the point of this answer: no table, no device, or a class
		// with no measured rules. One trial would replace that gap with an
		// unqualified "free", and the caveat that made it unknown would be
		// gone from the report.
		//
		// Only the reason for not asking is printed. An attempt that ran
		// anyway is not evidence about an answer whose whole content is "the
		// context is missing", so it is dropped rather than shown beside it.
		if ev.Skipped != "" {
			a.Reasons = append(a.Reasons, ev.Lines()...)
		}
		return a
	}

	switch ev.Outcome() {
	case probe.Refused:
		if a.Kind == Blocked {
			a.reason("confirmed: a real attempt was refused as well, so the table and the kernel agree")
		} else {
			a.Kind = Blocked
			// The first sentence carries the verdict word, so it has to move
			// with the verdict. A report that says "free" above "blocked"
			// would be worse than either answer on its own.
			a.Reasons[0] = refusalSentence(ev)
		}
	case probe.Succeeded:
		if a.Kind == Blocked {
			a.reason("two witnesses disagree: the table lists a record that should refuse this, yet a real " +
				"attempt was granted; a lock held by the process asking is granted to that same process, " +
				"and a record can also outlive the lock it describes")
		} else {
			a.reason("confirmed: the kernel granted a real attempt, so this is a measurement and not only " +
				"an inference from the table")
		}
	case probe.Unproven:
		// Nothing to say about the verdict; the attempt lines below carry the
		// reason, and a sentence here would imply something was established.
	}

	a.Reasons = append(a.Reasons, ev.Lines()...)
	return a
}

// refusalSentence says what the trial established without overstating it: the
// table did not show this, and the report has to name both halves, or a reader
// will conclude the table is wrong when it is only older.
func refusalSentence(ev probe.Evidence) string {
	at, ok := ev.FirstRefused()
	if !ok {
		// Unreachable while Outcome() is Refused. Phrased so that it stays
		// true if it ever is reached.
		return "blocked: a real attempt was refused, although no record in the table conflicts with the request"
	}
	return fmt.Sprintf("blocked: no record in the table conflicts with %s, but the kernel refused a real "+
		"%s at %s; the table is older than the attempt, or the record that refuses it is not one this "+
		"table lists", ev.Intent, at.Call(), at.At.Format("15:04:05"))
}
