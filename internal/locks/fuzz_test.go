package locks

import (
	"bytes"
	"errors"
	"flag"
	"strings"
	"testing"
)

// FuzzParse starts from the shapes this parser was written for and then hands
// the printer's job to something that has never read the kernel.
//
// The properties below are the ones the rest of the tool depends on, not a
// sample of interesting lines:
//
//   - a failure never returns a table (half a table is worse than none: the
//     inode whose line was lost reads as unlocked);
//   - a success accounts for every non-empty line it consumed;
//   - every record can be re-parsed from its own Raw text into the same record,
//     so nothing is carried in a field the printer did not print.
func FuzzParse(f *testing.F) {
	seeds := []string{
		realLines,
		// A lease line: the one class the parser deliberately stops short of
		// interpreting, because F_SETLEASE is refused on this project's
		// filesystems and no fixture could be measured.
		"7: LEASE ACTIVE READ 812 00:81:524949 0 EOF\n",
		// A glued read: two records on one line. Must be refused, never
		// absorbed — see parseLine's field-count rule.
		"1: POSIX ADVISORY WRITE 1 00:81:1 0 EOF 2: POSIX ADVISORY WRITE 2 00:81:2 0 EOF\n",
		// Trailing fields from a kernel that grew a column.
		"1: POSIX ADVISORY WRITE 1 00:81:1 0 EOF MANDATORY\n",
		// A blocked marker with nothing after it.
		"1: ->\n",
		// The maximum offset, which the kernel prints as EOF instead.
		"1: POSIX ADVISORY WRITE 1 00:81:1 0 9223372036854775807\n",
		// Empty input: a table with no lines is a complete answer.
		"",
		"\n\n\n",
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}

	var execs int
	f.Fuzz(func(t *testing.T, data []byte) {
		execs++

		tbl, err := Parse("fuzz", bytes.NewReader(data))
		if err != nil {
			if tbl != nil {
				t.Fatalf("Parse failed but still returned a table with %d lock(s): %v", len(tbl.Locks), err)
			}
			// Every rejection has to name the line it rejected. A bare error
			// would leave the reader with no way to find the bad line, and a
			// line number outside the input is a fabricated one.
			var pe *ParseError
			if !errors.As(err, &pe) {
				t.Fatalf("parse failure without a ParseError: %T %v", err, err)
			}
			if pe.LineNo < 1 || !strings.Contains(string(data), pe.Line) {
				t.Fatalf("ParseError names line %d %q, which is not in the input", pe.LineNo, pe.Line)
			}
			return
		}

		if tbl == nil {
			t.Fatalf("Parse returned neither a table nor an error")
		}
		// A success means every non-empty line became a record. One line
		// counted and dropped is exactly the failure mode the whole parser is
		// built to avoid.
		if tbl.Lines != len(tbl.Locks) {
			t.Fatalf("parsed %d line(s) but kept %d record(s)", tbl.Lines, len(tbl.Locks))
		}
		lastLine := 0
		for i, lk := range tbl.Locks {
			if lk.LineNo <= lastLine {
				t.Fatalf("record %d has line %d, previous was %d: line order is not the input's", i, lk.LineNo, lastLine)
			}
			lastLine = lk.LineNo

			if lk.Raw == "" {
				t.Fatalf("record %d has no Raw text", i)
			}
			if lk.Start < 0 {
				t.Fatalf("record %d starts at %d", i, lk.Start)
			}
			if !lk.EndIsEOF && lk.End < lk.Start {
				t.Fatalf("record %d ends at %d, before its start %d", i, lk.End, lk.Start)
			}
			if lk.Blocked && lk.WaitsOn != lk.ID {
				t.Fatalf("record %d waits on %d but carries id %d", i, lk.WaitsOn, lk.ID)
			}

			// Round trip: the record's own Raw text is a whole table of one
			// line, and it must parse back into the same record. This is what
			// catches a field assembled from anything other than the line.
			again, err := Parse("raw", strings.NewReader(lk.Raw))
			if err != nil {
				t.Fatalf("record %d does not re-parse from its Raw text %q: %v", i, lk.Raw, err)
			}
			if len(again.Locks) != 1 {
				t.Fatalf("record %d re-parsed into %d records", i, len(again.Locks))
			}
			if diff := lockDiff(lk, again.Locks[0]); diff != "" {
				t.Fatalf("record %d changed across a re-parse: %s", i, diff)
			}
		}
	})

	fuzzRan(f, execs)
}

// lockDiff names the first field that differs between the same record read
// twice apart from its line number, which is positional by definition.
func lockDiff(a, b Lock) string {
	switch {
	case a.ID != b.ID:
		return "ID"
	case a.Blocked != b.Blocked || a.WaitsOn != b.WaitsOn:
		return "Blocked/WaitsOn"
	case a.Class != b.Class:
		return "Class"
	case a.Mode != b.Mode:
		return "Mode"
	case a.Access != b.Access:
		return "Access"
	case a.PID != b.PID:
		return "PID"
	case a.Dev != b.Dev:
		return "Dev"
	case a.Inode != b.Inode:
		return "Inode"
	case a.Start != b.Start:
		return "Start"
	case a.End != b.End:
		return "End"
	case a.EndIsEOF != b.EndIsEOF:
		return "EndIsEOF"
	case strings.Join(a.Extra, " ") != strings.Join(b.Extra, " "):
		return "Extra"
	}
	return ""
}

// fuzzRan fails when the fuzz body never executed.
//
// A target whose body is empty also "passes": go test runs the seed corpus,
// finds nothing to complain about, and reports ok. Counting executions is the
// only way a plain `go test` can tell "the properties held" from "the
// properties were never asked". Under -fuzz the body runs in worker processes,
// so this process's counter says nothing about them and the check stands down;
// `make fuzz` prints the exec counts for that run instead.
func fuzzRan(t testing.TB, execs int) {
	t.Helper()
	if fl := flag.Lookup("test.fuzz"); fl != nil && fl.Value.String() != "" {
		return
	}
	if execs == 0 {
		t.Fatalf("the fuzz body never ran: an empty target passes every property")
	}
}
