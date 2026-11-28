// Command lockwhy explains a file lock: which lock space it is in, which
// process holds it, and which bytes it covers.
//
// Day 1 reports the kernel's own records. It does not yet decide whether a
// lock will block a given caller; that judgement needs the lock-space rules,
// which arrive with their own tests.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/atop0914/lockwhy/internal/locks"
)

// Exit codes are part of the contract. They are few and they mean different
// things: 0 is "the kernel's table was read", 3 is "it was not". A tool that
// returns 0 after failing to read the table would report an unlocked file.
const (
	exitOK      = 0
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
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: lockwhy [-tables PATH] <path>")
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

	recs := tbl.OnInode(target.Dev, target.Inode)
	if err := report(stdout, target, tbl.Source, recs); err != nil {
		_, _ = fmt.Fprintf(stderr, "lockwhy: %v\n", err)
		return exitUnknown
	}
	return exitOK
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
		owner := fmt.Sprintf("pid %d", r.PID)
		if !r.HasOwner() {
			// Say it plainly instead of a dash. This is a real answer, not a
			// gap: an OFD lock belongs to a file description and no process
			// owns it, so no pid exists to print.
			owner = "no owning process"
		}
		state := ""
		if r.Blocked {
			state = fmt.Sprintf("  (waiter, queued behind #%d)", r.WaitsOn)
			waiting++
		} else {
			holding++
		}
		p.printf("  %-7s %-5s %-22s %s%s\n", r.Class, r.Access, owner, r.Range(), state)
	}
	p.printf("  %d record(s): %d holding, %d waiting\n", len(recs), holding, waiting)
	return p.err
}
