// Package batch answers one question about several files from one reading of
// the lock table.
//
// The reason this is a package rather than a loop is the thing it exists to
// prevent. Asking one file at a time means each answer comes from a different
// reading of the table, and a set of answers taken at different instants can be
// assembled into a conclusion that was never true at any single moment: "A was
// blocked while B was free" is not a state the machine was ever in. So Run
// takes exactly one *locks.Table and there is a source-level assertion that
// this package has no way to obtain a second one.
//
// Everything else here is the second half of that promise: one target that
// cannot be resolved must not damage the others, because a batch is only useful
// if the answer for the file that did resolve can be trusted while its
// neighbour failed.
package batch

import (
	"github.com/atop0914/lockwhy/internal/fsinfo"
	"github.com/atop0914/lockwhy/internal/locks"
	"github.com/atop0914/lockwhy/internal/probe"
	"github.com/atop0914/lockwhy/internal/verdict"
)

// Item is one target, already resolved to the device and inode the table is
// keyed on.
type Item struct {
	// Path is what the caller named. It is kept even when resolution failed,
	// because that is the only name the report can print.
	Path string
	// Target is the file. It is meaningful only when Problem is empty; a
	// failed resolution leaves a zero device, which must never be matched
	// against the table's anonymous 0:0.
	Target locks.Target
	// Where is the filesystem the path lives on, measured from the path and
	// not from wherever a -tables fixture came from.
	Where fsinfo.Info
	// Problem, when set, is why this target could not be resolved at all. Its
	// answer is unknown and carries this sentence; every other item is
	// answered as if this one did not exist.
	Problem string
	// Probe is asked, once per target that was resolved and only after the
	// table has been judged, whether a trial lock should be taken. It returns
	// nil when nothing was asked.
	//
	// It is a callback because taking a lock is a measurement: this package
	// decides, and must not measure. The same shape as jsonreport's Facts,
	// for the same reason.
	Probe func(verdict.Answer) *probe.Evidence
}

// Question is what was asked of every target. Asked is separate from a zero
// Want because "no question" and "a question about class \"\"" are different
// runs: the first lists records, the second is a usage error.
type Question struct {
	Want  verdict.Want
	Asked bool
}

// Answer is one target's result, ready to render.
type Answer struct {
	Item Item
	// Answer is nil when no question was asked and the target was resolved:
	// there is a list of records, but no verdict to give about them.
	Answer *verdict.Answer
	// Evidence is the trial lock's outcome, nil when -probe was not given or
	// the target was not probed. It is kept beside the answer, not folded into
	// it, so a consumer can see the attempt that moved the verdict.
	Evidence *probe.Evidence
}

// Run answers every item from the one table it is given.
func Run(tbl *locks.Table, items []Item, q Question) []Answer {
	answers := make([]Answer, 0, len(items))
	for _, it := range items {
		answers = append(answers, one(tbl, it, q))
	}
	return answers
}

func one(tbl *locks.Table, it Item, q Question) Answer {
	a := Answer{Item: it}
	if it.Problem != "" {
		// Nothing was looked up, so the device is unknown and the table cannot
		// be matched to this file at all. This is the whole point of the
		// per-item failure: the sentence is about this target, and the batch
		// goes on.
		u := verdict.Unanswered(q.Want, "this target was not looked up: "+it.Problem)
		a.Answer = &u
		return a
	}
	if !q.Asked {
		// A table that was not read is not an empty table, and a listing run
		// would otherwise print "no records" for a file nobody managed to
		// look at.
		if tbl == nil {
			u := verdict.Unanswered(q.Want, unreadTable)
			a.Answer = &u
		}
		return a
	}
	ans := verdict.Judge(tbl, it.Target, q.Want)
	if it.Probe != nil {
		if ev := it.Probe(ans); ev != nil {
			a.Evidence = ev
			ans = verdict.ApplyProbe(ans, *ev)
		}
	}
	// After the probe, never before: a refusal measured by a real syscall has
	// to survive the filesystem's opinion about the table's silence.
	ans = verdict.ApplyFilesystem(ans, it.Where)
	a.Answer = &ans
	return a
}

// unreadTable is verdict's own wording for a missing table. It is repeated here
// rather than exported from that package because the listing path needs the
// sentence without asking a question, and a second phrasing would be a second
// meaning.
const unreadTable = "the lock table was not read, so this file has no answer; that is not the same as \"no locks\""

// Worst is the answer a batch as a whole deserves: one file the tool could not
// speak about outranks one file that is blocked, which outranks one that is
// free. A caller that reads only the exit code then stops for the strongest
// reason to stop, rather than for whichever target happened to be last.
//
// A bad invocation never appears here: an unparsable flag or a malformed -want
// is decided before any target is looked at, so this ranks answers only.
func Worst(answers []Answer) verdict.Kind {
	worst := verdict.Free
	seen := false
	for _, a := range answers {
		if a.Answer == nil {
			// No question was asked, so this target produced no verdict and
			// has no severity to contribute.
			continue
		}
		if !seen || rank(a.Answer.Kind) > rank(worst) {
			worst, seen = a.Answer.Kind, true
		}
	}
	return worst
}

// rank states the severity once, by name.
//
// The numeric values of verdict.Kind happen to run Free < Blocked < Unknown
// today, and a batch's exit code is not something to inherit from an iota that
// a future constant could renumber.
func rank(k verdict.Kind) int {
	switch k {
	case verdict.Unknown:
		return 2
	case verdict.Blocked:
		return 1
	}
	return 0
}
