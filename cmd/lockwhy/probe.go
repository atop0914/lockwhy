package main

import (
	"github.com/atop0914/lockwhy/internal/probe"
	"github.com/atop0914/lockwhy/internal/verdict"
)

// trialEvidence puts the same question to the kernel that the table answered.
//
// This function is the only place in the program that can take a lock, and it
// is only reached from the -probe branch, so a report without that flag runs no
// new syscall at all. That is a promise worth keeping literal: the default
// report is a read of the kernel's own records, and a reader who did not ask
// for anything else should not have their file locked even for a microsecond.
func trialEvidence(a verdict.Answer, path string, want verdict.Want, foreign bool) probe.Evidence {
	if a.Kind == verdict.Unknown {
		// Nothing is asked. An unknown answer exists because the context could
		// not be established, and one successful trial would then print "free"
		// with every caveat that made it unknown gone. Spending a real lock on
		// the user's file to produce that is the worst trade available, and the
		// report says so instead of staying silent about the flag.
		return probe.Evidence{Skipped: "the answer is unknown, and a verdict taken from a single trial " +
			"would publish \"free\" while the evidence that made it unknown is missing"}
	}
	ev := probe.Run(probe.System{Path: path}, intentOf(want))
	// A table read from a file and a trial against the real path are two
	// different measurements; the report has to say so rather than let them be
	// compared as if they described the same thing.
	ev.ForeignTable = foreign
	return ev
}

// intentOf restates the request in the form the probe takes. The range is
// copied, never recomputed: the half-open convention and the EOF sentinel are
// verdict's to define, and a second definition here would drift.
func intentOf(w verdict.Want) probe.Intent {
	return probe.Intent{
		Class:    w.Class,
		Access:   w.Access,
		Start:    w.Start,
		End:      w.End,
		EndIsEOF: w.EndIsEOF,
	}
}
