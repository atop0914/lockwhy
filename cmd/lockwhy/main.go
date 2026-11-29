// Command lockwhy explains a file lock: which lock space it is in, which
// process holds it, and which bytes it covers.
//
// Two modes, one source of truth. Without -want it reports the kernel's own
// records for the file. With -want it answers the question the records are
// evidence for: would the lock you are about to take be refused, and by whom.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/atop0914/lockwhy/internal/locks"
	"github.com/atop0914/lockwhy/internal/verdict"
)

// Exit codes are part of the contract. 0 and 1 are answers, 2 is a bad
// invocation, 3 is "no answer": the table could not be read, or this platform
// has none. A tool that returns 0 after failing to read the table would tell
// you a file is unlocked when it is not.
const (
	exitOK      = 0
	exitBlocked = 1
	exitUsage   = 2
	exitUnknown = 3
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("lockwhy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	tablePath := fs.String("tables", "", "read this lock table instead of /proc/locks (for tests and captured evidence)")
	wantText := fs.String("want", "",
		"answer whether a lock would be granted: CLASS[:ACCESS], CLASS is flock, posix, ofd or lease, ACCESS is read or write (default write)")
	spanText := fs.String("span", "0:EOF", "byte range of the request as START:END, END may be EOF (half-open: 0:10 is ten bytes)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: lockwhy [-tables PATH] [-want CLASS[:ACCESS] [-span START:END]] <path>")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return exitUsage
	}
	path := fs.Arg(0)

	// A range with nothing to apply it to is a mistake worth naming; silently
	// ignoring a flag the user typed is how tools teach wrong habits.
	spanGiven := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "span" {
			spanGiven = true
		}
	})
	if *wantText == "" && spanGiven {
		_, _ = fmt.Fprintln(stderr, "lockwhy: -span needs -want: a range on its own is not a request")
		return exitUsage
	}

	var want verdict.Want
	if *wantText != "" {
		var err error
		if want, err = parseWant(*wantText, *spanText); err != nil {
			_, _ = fmt.Fprintf(stderr, "lockwhy: %v\n", err)
			return exitUsage
		}
	}

	sys := locks.System{TablePath: *tablePath}
	target, err := sys.Locate(path)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "lockwhy: %v\n", err)
		return exitUsage
	}

	tbl, err := sys.Table()
	if err != nil {
		if errors.Is(err, locks.ErrUnsupported) {
			_, _ = fmt.Fprintf(stderr, "lockwhy: %v\n", err)
			_, _ = fmt.Fprintln(stderr, "lockwhy: no answer is available on this platform; this is not \"no locks\"")
			return exitUnknown
		}
		_, _ = fmt.Fprintf(stderr, "lockwhy: cannot read the lock table: %v\n", err)
		_, _ = fmt.Fprintln(stderr, "lockwhy: this is not the same as \"no locks\"; nothing was concluded")
		return exitUnknown
	}

	if *wantText == "" {
		recs := tbl.OnInode(target.Dev, target.Inode)
		if err := report(stdout, target, tbl.Source, recs); err != nil {
			_, _ = fmt.Fprintf(stderr, "lockwhy: %v\n", err)
			return exitUnknown
		}
		return exitOK
	}

	answer := verdict.Judge(tbl, target, want)
	if err := reportWant(stdout, target, answer); err != nil {
		_, _ = fmt.Fprintf(stderr, "lockwhy: %v\n", err)
		return exitUnknown
	}
	return exitFor(answer.Kind)
}

func exitFor(k verdict.Kind) int {
	switch k {
	case verdict.Free:
		return exitOK
	case verdict.Blocked:
		return exitBlocked
	}
	return exitUnknown
}

func parseWant(text, spanText string) (verdict.Want, error) {
	name, accessText, hasAccess := strings.Cut(text, ":")
	class, err := parseClass(name)
	if err != nil {
		return verdict.Want{}, err
	}
	access := locks.AccessWrite
	if hasAccess {
		if access, err = parseAccess(accessText); err != nil {
			return verdict.Want{}, err
		}
	}
	sp, err := verdict.ParseSpan(spanText)
	if err != nil {
		return verdict.Want{}, err
	}
	want := verdict.Want{Class: class, Access: access, Span: sp}
	if err := want.Validate(); err != nil {
		return verdict.Want{}, err
	}
	return want, nil
}

func parseClass(text string) (locks.Class, error) {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "flock":
		return locks.ClassFlock, nil
	case "posix":
		return locks.ClassPOSIX, nil
	case "ofd", "ofdlck":
		return locks.ClassOFD, nil
	case "lease":
		return locks.ClassLease, nil
	}
	return "", fmt.Errorf("unknown lock class %q; want flock, posix, ofd or lease", text)
}

// parseAccess accepts exactly the two things a caller can ask for. RW is
// rejected with its own sentence because it is a real word from the table and
// someone will reach for it.
func parseAccess(text string) (locks.Access, error) {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "read":
		return locks.AccessRead, nil
	case "write":
		return locks.AccessWrite, nil
	case "rw":
		return "", fmt.Errorf("RW is a state the kernel prints for a held lock, not a request; ask for read or write")
	}
	return "", fmt.Errorf("unknown access %q; want read or write", text)
}

type printer struct {
	w   io.Writer
	err error
}

func (p *printer) printf(format string, a ...any) {
	if p.err != nil {
		return
	}
	_, p.err = fmt.Fprintf(p.w, format, a...)
}

// printRecord renders one kernel record. Every write is checked, because a
// truncated report that exits 0 is worse than no report.
func printRecord(p *printer, indent string, r locks.Lock) {
	owner := fmt.Sprintf("pid %d", r.PID)
	if !r.HasOwner() {
		// Say it plainly instead of a dash. This is a real answer, not a gap:
		// an OFD lock belongs to a file description and no process owns it, so
		// no pid exists to print.
		owner = "no owning process"
	}
	state := ""
	if r.Blocked {
		state = fmt.Sprintf("  (waiter, queued behind #%d)", r.WaitsOn)
	}
	p.printf("%s%-7s %-5s %-18s %s%s\n", indent, r.Class, r.Access, owner, r.Range(), state)
}

func report(w io.Writer, tgt locks.Target, source string, recs []locks.Lock) error {
	p := &printer{w: w}
	p.printf("%s  (device %s, inode %d)\n", tgt.Path, tgt.Dev, tgt.Inode)

	if len(recs) == 0 {
		// Say what was read and what it does not cover. "No records" is a
		// statement about one instant of one table, and the reader is about to
		// act on it.
		p.printf("  no records in %s for this file\n", source)
		p.printf("  this covers every lock in that table at the moment it was read;\n")
		p.printf("  a lock taken afterwards is not in it\n")
		return p.err
	}

	holding, waiting := 0, 0
	for _, r := range recs {
		printRecord(p, "  ", r)
		if r.Blocked {
			waiting++
		} else {
			holding++
		}
	}
	p.printf("  %d record(s): %d holding, %d waiting\n", len(recs), holding, waiting)
	return p.err
}

func reportWant(w io.Writer, tgt locks.Target, a verdict.Answer) error {
	p := &printer{w: w}
	p.printf("%s  (device %s, inode %d)\n", tgt.Path, tgt.Dev, tgt.Inode)
	p.printf("  want %s %s %s\n", a.Want.Class, a.Want.Access, a.Want.Span)

	if len(a.Reasons) > 0 {
		p.printf("  %s\n", a.Reasons[0])
	}
	if len(a.By) > 0 {
		for _, rec := range a.By {
			printRecord(p, "    ", rec)
		}
	}
	for _, reason := range a.Reasons[min(1, len(a.Reasons)):] {
		p.printf("  %s\n", reason)
	}
	if needsRangeLegend(a) {
		// Two notations meet here. Hiding the difference would leave the
		// reader to discover the off-by-one on their own.
		p.printf("  ranges: the request is half-open [start,end); the kernel prints a record's last byte,\n")
		p.printf("          so a ten-byte lock at offset 0 appears as 0..9\n")
	}
	return p.err
}

// needsRangeLegend reports whether the report will show two range notations
// side by side: the request is half-open, while a record is printed with the
// last byte, exactly as the kernel prints it. It is only worth a legend when a
// record with a finite end is on screen.
func needsRangeLegend(a verdict.Answer) bool {
	for _, rec := range a.By {
		if !rec.EndIsEOF {
			return true
		}
	}
	return false
}
