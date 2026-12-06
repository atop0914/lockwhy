package main

import (
	"fmt"
	"io"

	"github.com/atop0914/lockwhy/internal/batch"
	"github.com/atop0914/lockwhy/internal/fsinfo"
	"github.com/atop0914/lockwhy/internal/jsonreport"
	"github.com/atop0914/lockwhy/internal/locks"
	"github.com/atop0914/lockwhy/internal/probe"
	"github.com/atop0914/lockwhy/internal/verdict"
	"github.com/atop0914/lockwhy/internal/waitgraph"
)

// batchRun is one -batch invocation, already parsed. It holds no state that a
// renderer needs: the table is read once, in runBatch, and everything below
// works from that reading.
type batchRun struct {
	sys    locks.System
	paths  []string
	want   verdict.Want
	asked  bool
	probe  bool
	owners bool
	json   bool
	// foreign says the records came from -tables while a trial lock would use
	// the real path, so the report has to disclose that the two measurements
	// come from different places.
	foreign bool
	// readTable is how the table is obtained, and it is only ever replaced by a
	// test that counts the readings. "One table, N answers" is this mode's
	// whole promise, and a count is the only way to see it from outside.
	readTable func() (*locks.Table, error)
}

func runBatch(b batchRun, stdout, stderr io.Writer) int {
	// The one read. Every answer in this batch describes the machine as it was
	// at this instant; reading again per target is how a batch starts
	// reporting a state that never existed.
	read := b.readTable
	if read == nil {
		read = b.sys.Table
	}
	tbl, tblErr := read()
	if tblErr != nil {
		// The per-target answers already say "unknown". stderr says why once,
		// rather than once per target, and keeps the distinction the whole
		// project is arranged around.
		_, _ = fmt.Fprintf(stderr, "lockwhy: cannot read the lock table: %v\n", tblErr)
		_, _ = fmt.Fprintln(stderr,
			"lockwhy: this is not the same as \"no locks\"; every target in this batch has no answer")
	}

	items := make([]batch.Item, 0, len(b.paths))
	for _, p := range b.paths {
		items = append(items, b.resolve(p))
	}
	answers := batch.Run(tbl, items, batch.Question{Want: b.want, Asked: b.asked})

	an := newAnnotator(b.owners, b.foreign)
	// The queue is derived from the same lines the records came from, so a
	// segment can never describe a state another segment's records contradict.
	graph := waitgraph.Build(tbl)
	source := ""
	if tbl != nil {
		source = tbl.Source
	}

	for i, a := range answers {
		if b.json {
			if err := writeJSONLine(stdout, jsonreport.Build(b.input(a, tbl, source, an))); err != nil {
				_, _ = fmt.Fprintf(stderr, "lockwhy: %v\n", err)
				return exitUnknown
			}
			continue
		}
		if i > 0 {
			if _, err := fmt.Fprintln(stdout); err != nil {
				_, _ = fmt.Fprintf(stderr, "lockwhy: %v\n", err)
				return exitUnknown
			}
		}
		if err := renderBatchAnswer(stdout, tbl, source, a, an, graph); err != nil {
			_, _ = fmt.Fprintf(stderr, "lockwhy: %v\n", err)
			return exitUnknown
		}
	}
	if !b.json && b.asked {
		if err := batchSummary(stdout, answers); err != nil {
			_, _ = fmt.Fprintf(stderr, "lockwhy: %v\n", err)
			return exitUnknown
		}
	}
	return exitFor(batch.Worst(answers))
}

// resolve turns one named path into an item.
//
// A path that cannot be resolved becomes one unknown answer instead of a usage
// error. That is the opposite of what the single-target run does with the same
// failure, and deliberately so: there the only argument is a typo, while here
// failing the whole invocation would throw away the answers for every file that
// did resolve - exactly when a list of paths is most likely to contain a stale
// one.
func (b batchRun) resolve(p string) batch.Item {
	it := batch.Item{Path: p, Target: locks.Target{Path: p}}
	tgt, err := b.sys.Locate(p)
	if err != nil {
		it.Problem = err.Error()
		return it
	}
	it.Target = tgt
	// Measured from the path the caller named, because that is where the lock
	// would be taken - not from where a -tables fixture came.
	it.Where = fsinfo.Lookup(p)
	if b.probe {
		path := p
		it.Probe = func(a verdict.Answer) *probe.Evidence {
			ev := trialEvidence(a, path, b.want, b.foreign)
			return &ev
		}
	}
	return it
}

// input assembles the document for one answer. It is the same builder the
// single-target run uses, so a line of a batch stream and a standalone document
// describe the same shape; only the indentation differs.
func (b batchRun) input(a batch.Answer, tbl *locks.Table, source string, an *annotator) jsonreport.Input {
	code := exitOK
	if a.Answer != nil {
		code = exitFor(a.Answer.Kind)
	}
	in := jsonreport.Input{
		Version:     programVersion(),
		ExitCode:    code,
		Target:      a.Item.Target,
		Filesystem:  a.Item.Where,
		Table:       tbl,
		TableSource: source,
		Answer:      a.Answer,
		Probe:       a.Evidence,
		Warnings:    an.warnings(),
	}
	if b.owners {
		in.Facts = an.facts
	}
	return in
}

// renderBatchAnswer writes one target's segment. Each segment stands alone: it
// names its own path, carries its own reason, and would be true if the others
// were not printed - because the reader who greps for one path should not have
// to reassemble the batch around it.
func renderBatchAnswer(w io.Writer, tbl *locks.Table, source string, a batch.Answer, an *annotator, g waitgraph.Graph) error {
	if a.Item.Problem != "" {
		// There is no device or inode to print beside the path, so the path is
		// the whole heading.
		p := &printer{w: w}
		p.printf("%s\n", a.Item.Path)
		if a.Answer != nil && len(a.Answer.Reasons) > 0 {
			p.printf("  %s\n", a.Answer.Reasons[0])
		}
		return p.err
	}
	if a.Answer != nil {
		return reportWant(w, a.Item.Target, a.Item.Where, *a.Answer, an, g)
	}
	var recs []locks.Lock
	if tbl != nil {
		recs = tbl.OnInode(a.Item.Target.Dev, a.Item.Target.Inode)
	}
	return report(w, a.Item.Target, a.Item.Where, source, recs, an, g)
}

// batchSummary counts the answers. It deliberately repeats no reason: the
// sentence that explains a refusal belongs to the target it is about, and a
// summary that repeated it would be a second place to keep in step.
func batchSummary(w io.Writer, answers []batch.Answer) error {
	var blocked, free, unknown int
	for _, a := range answers {
		if a.Answer == nil {
			continue
		}
		switch a.Answer.Kind {
		case verdict.Blocked:
			blocked++
		case verdict.Free:
			free++
		default:
			unknown++
		}
	}
	p := &printer{w: w}
	p.printf("\n%d target(s): %d blocked, %d free, %d unknown\n", len(answers), blocked, free, unknown)
	return p.err
}
