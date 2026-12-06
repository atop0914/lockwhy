package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/atop0914/lockwhy/internal/fsinfo"
	"github.com/atop0914/lockwhy/internal/locks"
	"github.com/atop0914/lockwhy/internal/verdict"
	"github.com/atop0914/lockwhy/internal/watch"
)

// watchRun is one -watch invocation. It carries the round cap and the stop
// channel because a watch normally ends on a signal, and a test cannot send
// one: the loop is the same code either way.
type watchRun struct {
	sys      locks.System
	paths    []string
	want     verdict.Want
	interval time.Duration
	// rounds caps the polls; zero means until stop is closed.
	rounds int
	stop   <-chan struct{}
}

// stopOnSignal ends a watch on Ctrl-C or SIGTERM, and releases the handler when
// the watch is over so a later run in the same process is not stopped by a
// signal aimed at the previous one.
func stopOnSignal() (<-chan struct{}, func()) {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	return ctx.Done(), cancel
}

func runWatch(w watchRun, stdout, stderr io.Writer) int {
	if w.interval <= 0 {
		w.interval = time.Second
	}
	// What a watch can and cannot see is stated once, on stderr, so that stdout
	// carries change lines and nothing else. A limitation discovered by the
	// reader, after acting on an old line, is a limitation this tool hid.
	_, _ = fmt.Fprintf(stderr, "lockwhy: watching %d target(s) every %s, reading the lock table again each round\n",
		len(w.paths), w.interval)
	_, _ = fmt.Fprintln(stderr,
		"lockwhy: this is polling, so a lock taken and released between two rounds is never seen")
	_, _ = fmt.Fprintln(stderr,
		"lockwhy: the first line is the answer as found; every line after it means an answer changed")

	loop := watch.Loop{
		Poll: func() (watch.Round, error) {
			// The table is read here, inside the poll, on purpose: a table
			// hoisted out of the loop would make every round report the first
			// instant it looked at, with a fresh timestamp on it.
			tbl, tblErr := w.sys.Table()
			r := watch.Round{At: time.Now()}
			for _, p := range w.paths {
				r.Items = append(r.Items, w.reading(tbl, tblErr, p))
			}
			return r, nil
		},
		Emit: func(c watch.Change) error { return writeChange(stdout, c) },
		// The same round for every target: one timestamp, one table.
		Interval: w.interval,
		Rounds:   w.rounds,
		Sleep: func(d time.Duration) bool {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-t.C:
				return true
			case <-w.stop:
				return false
			}
		},
		Stop: w.stop,
	}
	if err := loop.Run(); err != nil {
		_, _ = fmt.Fprintf(stderr, "lockwhy: %v\n", err)
		return exitUnknown
	}
	return exitOK
}

// reading answers one target for one round.
//
// Every failure lands on unknown with a sentence, never on free: the reader is
// watching because they suspect a lock, and a watch that reported free because
// it could not see would end their investigation at the worst moment.
func (w watchRun) reading(tbl *locks.Table, tblErr error, p string) watch.Reading {
	r := watch.Reading{Path: p, Kind: verdict.Unknown}
	tgt, err := w.sys.Locate(p)
	if err != nil {
		r.Reason = "this target was not looked up: " + err.Error()
		return r
	}
	r.Found = true
	if tblErr != nil {
		r.Reason = fmt.Sprintf("cannot read the lock table: %v; this is not the same as \"no locks\"", tblErr)
		return r
	}
	ans := verdict.Judge(tbl, tgt, w.want)
	// The filesystem decides how far the records can be read, and it is
	// measured from the path every round: the file may have been moved onto a
	// different filesystem since the last poll.
	ans = verdict.ApplyFilesystem(ans, fsinfo.Lookup(p))
	r.Kind = ans.Kind
	if ans.Kind == verdict.Unknown && len(ans.Reasons) > 0 {
		r.Reason = ans.Reasons[0]
	}
	return r
}

// writeChange prints one line per target whose answer changed.
//
// The timestamp is first because a reader skims for "when", and it is present
// on every line because a line without one is read as "now" - which is how a
// ten-minute-old change gets acted on as if it were the current state.
func writeChange(w io.Writer, c watch.Change) error {
	note := "first observation"
	if !c.First {
		note = "was " + c.Was.String()
	}
	if c.Reading.Reason != "" {
		note += "; " + c.Reading.Reason
	}
	_, err := fmt.Fprintf(w, "%s  %-7s  %s  (%s)\n",
		c.At.Format(time.RFC3339), c.Reading.Kind.String(), c.Reading.Path, note)
	return err
}
