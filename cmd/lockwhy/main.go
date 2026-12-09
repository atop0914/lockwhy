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
	"strconv"
	"strings"
	"time"

	"github.com/atop0914/lockwhy/internal/fsinfo"
	"github.com/atop0914/lockwhy/internal/jsonreport"
	"github.com/atop0914/lockwhy/internal/locks"
	"github.com/atop0914/lockwhy/internal/owner"
	"github.com/atop0914/lockwhy/internal/verdict"
	"github.com/atop0914/lockwhy/internal/waitgraph"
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
	// Before the flags, and only in its bare form. `lockwhy version` is a
	// question about this binary, not about a file, so it answers without
	// reading a lock table - and it answers before the "exactly one path" rule,
	// which exists to stop a report from silently covering one of several
	// files. Adding flags to it would make "which build is this" depend on the
	// rest of the command line, so only the single word is accepted; a file
	// genuinely named version is still reachable as ./version.
	if len(args) == 1 && args[0] == "version" {
		if err := printVersion(stdout); err != nil {
			_, _ = fmt.Fprintf(stderr, "lockwhy: %v\n", err)
			return exitUnknown
		}
		return exitOK
	}
	fs := flag.NewFlagSet("lockwhy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	tablePath := fs.String("tables", "", "read this lock table instead of /proc/locks (for tests and captured evidence)")
	jsonFlag := fs.Bool("json", false,
		"write one JSON object to stdout instead of the text report; stderr still carries only errors, "+
			"and a field that was not measured is null rather than zero")
	wantText := fs.String("want", "",
		"answer whether a lock would be granted: CLASS[:ACCESS], CLASS is flock, posix, ofd or lease, ACCESS is read or write (default write)")
	spanText := fs.String("span", "0:EOF", "byte range of the request as START:END, END may be EOF (half-open: 0:10 is ten bytes)")
	ownersFlag := fs.Bool("owners", false,
		"also report who each record belongs to: the task name of a pid the kernel named, and for a lock with no owning process, the descriptors that could hold it (reads /proc and walks every process)")
	probeFlag := fs.Bool("probe", false,
		"also put the same question to the kernel: open the file, take the requested lock and release it straight "+
			"away. This is the only mode with a side effect, and it can only make the answer more careful: a refusal "+
			"turns free into blocked, a success never turns blocked into free")
	batchFlag := fs.Bool("batch", false,
		"answer several paths from one reading of the lock table: one table, N answers about the same instant, "+
			"and one path that cannot be resolved spoils only its own answer")
	watchFlag := fs.Bool("watch", false,
		"poll the target(s) and print one line when the answer changes; an unchanged round prints nothing")
	interval := fs.Duration("interval", time.Second, "how long -watch waits between polls")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: lockwhy [-tables PATH] [-owners] [-probe] [-want CLASS[:ACCESS] [-span START:END]] <path>")
		_, _ = fmt.Fprintln(stderr, "       lockwhy -batch [same flags] <path>...")
		_, _ = fmt.Fprintln(stderr, "       lockwhy -watch [-interval D] -want CLASS[:ACCESS] <path>...")
		_, _ = fmt.Fprintln(stderr, "       lockwhy version")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	paths := fs.Args()
	// A batch or a watch takes a list; a single report takes exactly one path,
	// because a report that silently answered only the first of several would
	// look like a complete answer.
	if *batchFlag || *watchFlag {
		if len(paths) == 0 {
			fs.Usage()
			return exitUsage
		}
	} else if len(paths) != 1 {
		fs.Usage()
		return exitUsage
	}
	path := paths[0]

	if *batchFlag && *watchFlag {
		_, _ = fmt.Fprintln(stderr,
			"lockwhy: -batch and -watch ask different questions: a batch is one instant, a watch is many")
		return exitUsage
	}
	if *watchFlag && *wantText == "" {
		_, _ = fmt.Fprintln(stderr,
			"lockwhy: -watch needs -want: without a question there is no answer whose change could be reported")
		return exitUsage
	}
	if *watchFlag && *probeFlag {
		_, _ = fmt.Fprintln(stderr,
			"lockwhy: -probe cannot be used with -watch: a trial lock every interval would lock the file it is watching")
		return exitUsage
	}
	if *watchFlag && *jsonFlag {
		// Refused rather than half-implemented. A stream of changes needs a
		// schema of its own, and the honest alternative already exists: loop
		// -batch -json, whose document shape is settled and versioned.
		_, _ = fmt.Fprintln(stderr,
			"lockwhy: -json cannot be used with -watch; a change stream has no document schema yet. "+
				"Loop -batch -json and diff the objects instead")
		return exitUsage
	}
	// A polling interval that no poll will ever use is a flag the user thinks
	// is doing something. Say so instead of ignoring it.
	intervalGiven := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "interval" {
			intervalGiven = true
		}
	})
	if intervalGiven && !*watchFlag {
		_, _ = fmt.Fprintln(stderr, "lockwhy: -interval only applies to -watch")
		return exitUsage
	}
	if *interval <= 0 {
		_, _ = fmt.Fprintln(stderr, "lockwhy: -interval must be positive")
		return exitUsage
	}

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
	// A trial lock exists to answer a question, and a trial with no question
	// would take a lock on the user's file to learn nothing.
	if *probeFlag && *wantText == "" {
		_, _ = fmt.Fprintln(stderr, "lockwhy: -probe needs -want: a trial lock has to answer a question")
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
	if *watchFlag {
		if *ownersFlag {
			// A change line names the answer, not who holds it; accepting
			// -owners here would walk /proc on every round and print none of
			// it.
			_, _ = fmt.Fprintln(stderr,
				"lockwhy: -owners cannot be used with -watch: a change line names the answer, not its holders")
			return exitUsage
		}
		stop, release := stopOnSignal()
		defer release()
		return runWatch(watchRun{
			sys:      sys,
			paths:    paths,
			want:     want,
			interval: *interval,
			stop:     stop,
		}, stdout, stderr)
	}
	if *batchFlag {
		return runBatch(batchRun{
			sys:     sys,
			paths:   paths,
			want:    want,
			asked:   *wantText != "",
			probe:   *probeFlag,
			owners:  *ownersFlag,
			json:    *jsonFlag,
			foreign: *tablePath != "",
		}, stdout, stderr)
	}
	target, err := sys.Locate(path)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "lockwhy: %v\n", err)
		return exitUsage
	}

	// Which filesystem the file lives on decides how far the records can be
	// read. It is measured here, from the path the user named, because that is
	// where the lock would be taken - not from where a -tables fixture came.
	// It is read before the table so that even the "no table" answer can say
	// which filesystem it failed on.
	where := fsinfo.Lookup(path)

	tbl, err := sys.Table()
	if err != nil {
		reason := fmt.Sprintf("cannot read the lock table: %v; this is not the same as \"no locks\"", err)
		if errors.Is(err, locks.ErrUnsupported) {
			_, _ = fmt.Fprintf(stderr, "lockwhy: %v\n", err)
			_, _ = fmt.Fprintln(stderr, "lockwhy: no answer is available on this platform; this is not \"no locks\"")
			reason = fmt.Sprintf("%v; this platform has no lock table to read", err)
		} else {
			_, _ = fmt.Fprintf(stderr, "lockwhy: cannot read the lock table: %v\n", err)
			_, _ = fmt.Fprintln(stderr, "lockwhy: this is not the same as \"no locks\"; nothing was concluded")
		}
		if *jsonFlag {
			// The document still has to come out, and it has to say the one
			// thing that matters: this run has no answer. Emitting nothing
			// would leave a consumer holding the previous run's data with no
			// signal that anything went wrong.
			answer := verdict.Unanswered(want, reason)
			in := jsonreport.Input{
				Version:    programVersion(),
				ExitCode:   exitUnknown,
				Target:     target,
				Filesystem: where,
				Answer:     &answer,
			}
			if werr := reportJSON(stdout, in); werr != nil {
				_, _ = fmt.Fprintf(stderr, "lockwhy: %v\n", werr)
			}
		}
		return exitUnknown
	}

	// One read of the table feeds both answers. The queue is derived from the
	// same lines the records came from, so a chain can never describe a state
	// the records were not taken from.
	graph := waitgraph.Build(tbl)

	// One annotator serves whichever renderer runs. It is nil unless -owners
	// was given, and a nil one is asked nothing: the default report must not
	// read /proc at all, in either notation.
	an := newAnnotator(*ownersFlag, *tablePath != "")

	in := jsonreport.Input{
		Version:     programVersion(),
		Target:      target,
		Filesystem:  where,
		Table:       tbl,
		TableSource: tbl.Source,
		Warnings:    an.warnings(),
	}
	if *ownersFlag {
		in.Facts = an.facts
	}

	if *wantText == "" {
		in.ExitCode = exitOK
		if *jsonFlag {
			if err := reportJSON(stdout, in); err != nil {
				_, _ = fmt.Fprintf(stderr, "lockwhy: %v\n", err)
				return exitUnknown
			}
			return exitOK
		}
		recs := tbl.OnInode(target.Dev, target.Inode)
		if err := report(stdout, target, where, tbl.Source, recs, an, graph); err != nil {
			_, _ = fmt.Fprintf(stderr, "lockwhy: %v\n", err)
			return exitUnknown
		}
		return exitOK
	}

	answer := verdict.Judge(tbl, target, want)
	if *probeFlag {
		ev := trialEvidence(answer, path, want, *tablePath != "")
		// The evidence is kept as well as folded in: a consumer that reads the
		// document must see the attempt that moved the answer, not only its
		// result.
		in.Probe = &ev
		answer = verdict.ApplyProbe(answer, ev)
	}
	// After the probe: a refused trial is a measurement, and it must not be
	// undone by what the filesystem does to the table's silence. Only a
	// remaining free can still be lowered here.
	answer = verdict.ApplyFilesystem(answer, where)

	in.Answer = &answer
	in.ExitCode = exitFor(answer.Kind)
	if *jsonFlag {
		if err := reportJSON(stdout, in); err != nil {
			_, _ = fmt.Fprintf(stderr, "lockwhy: %v\n", err)
			return exitUnknown
		}
		return in.ExitCode
	}
	if err := reportWant(stdout, target, where, answer, an, graph); err != nil {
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

// annotator answers "who is this pid" for the records on screen.
//
// It is nil unless -owners was given, and every method tolerates that: the
// default report must not read /proc at all. Answers are memoised because the
// same pid appears on several ranges and the same inode on several records, and
// walking /proc once per record would cost seconds.
type annotator struct {
	fs  owner.ProcFS
	lim owner.Limits
	// foreign is set when the table came from -tables, so the names come from
	// a different place than the records and the report has to say so.
	foreign bool

	names map[int]owner.Name
	// verifies is keyed by pid and inode, scans by inode: the same question is
	// asked once per run however many records repeat it.
	verifies map[string]owner.Verification
	scans    map[string]owner.Scan
}

func newAnnotator(on, foreign bool) *annotator {
	if !on {
		return nil
	}
	return &annotator{
		fs:       owner.System{},
		lim:      owner.DefaultLimits(),
		names:    map[int]owner.Name{},
		verifies: map[string]owner.Verification{},
		scans:    map[string]owner.Scan{},
		foreign:  foreign,
	}
}

// recordNote is what a record line gets in addition to the kernel's own fields.
type recordNote struct {
	suffix string   // appended to the record line, empty when nothing is known
	lines  []string // sentences printed under the record
}

// ownerDetail is what this run learned about one record's owner, before it is
// rendered. Both renderers start here, so the text report and the JSON document
// cannot disagree about who holds what: there is one lookup, and two ways of
// spelling its result.
type ownerDetail struct {
	name     owner.Name
	verified *owner.Verification
	scanned  *owner.Scan
}

// detail does the lookup. It is the only place in the program that reads /proc
// for ownership, and every part of it is memoised.
func (a *annotator) detail(rec locks.Lock) ownerDetail {
	if a == nil {
		return ownerDetail{}
	}
	if rec.HasOwner() {
		d := ownerDetail{name: a.name(rec.PID)}
		// A holder must have the file open, so the two witnesses can be
		// checked against each other. A waiter holds nothing yet, so there is
		// nothing to confirm.
		if !rec.Blocked {
			v := a.verify(rec.PID, rec.Dev, rec.Inode)
			d.verified = &v
		}
		return d
	}
	// The kernel named no process, which is a complete answer rather than a
	// failed lookup: an OFD lock belongs to an open file description. The
	// question left is which descriptors on this inode exist at all, and that
	// is a walk, not a lookup.
	d := ownerDetail{name: owner.Name{PID: rec.PID, State: owner.NameNoProcess}}
	if !rec.Blocked {
		s := a.scan(rec.Dev, rec.Inode)
		d.scanned = &s
	}
	return d
}

// note renders a detail as the lines the text report prints. A successful read
// produces none: the annotation already carries it.
func (d ownerDetail) note() recordNote {
	var n recordNote
	if s, ok := d.name.Annotation(); ok {
		n.suffix = " " + s
	}
	n.lines = append(n.lines, d.name.Lines()...)
	if d.verified != nil {
		n.lines = append(n.lines, d.verified.Lines()...)
	}
	if d.scanned != nil {
		n.lines = append(n.lines, d.scanned.Lines()...)
	}
	return n
}

// asFacts is the same detail in the form the JSON document takes.
func (d ownerDetail) asFacts() jsonreport.OwnerFacts {
	return jsonreport.OwnerFacts{Name: d.name, Verified: d.verified, Scanned: d.scanned}
}

// facts answers one record for the machine-readable report.
func (a *annotator) facts(rec locks.Lock) (jsonreport.OwnerFacts, bool) {
	if a == nil {
		return jsonreport.OwnerFacts{}, false
	}
	return a.detail(rec).asFacts(), true
}

func (a *annotator) note(rec locks.Lock) recordNote {
	return a.detail(rec).note()
}

func (a *annotator) name(pid int) owner.Name {
	if n, ok := a.names[pid]; ok {
		return n
	}
	n := owner.NameOf(a.fs, pid)
	a.names[pid] = n
	return n
}

// verify is memoised on the (pid, inode) pair: a process holding several ranges
// of one file produces several records, and each would otherwise walk its whole
// descriptor table again.
func (a *annotator) verify(pid int, dev locks.Dev, ino uint64) owner.Verification {
	key := fmt.Sprintf("%d:%s:%d", pid, dev, ino)
	if v, ok := a.verifies[key]; ok {
		return v
	}
	v := owner.Verify(a.fs, pid, dev, ino, a.lim)
	a.verifies[key] = v
	return v
}

func (a *annotator) scan(dev locks.Dev, ino uint64) owner.Scan {
	key := fmt.Sprintf("%s:%d", dev, ino)
	if s, ok := a.scans[key]; ok {
		return s
	}
	s := owner.ScanFor(a.fs, dev, ino, a.lim)
	a.scans[key] = s
	return s
}

// trailer is printed once at the end, only when the names did not come from
// where the records came from.
func (a *annotator) trailer() string {
	if a == nil || !a.foreign {
		return ""
	}
	return "note: names and descriptors came from this machine's /proc, not from where the table came from; " +
		"a pid is only comparable inside one pid namespace, so a captured record may name a different process here"
}

// warnings are the sentences that qualify the whole run rather than one record.
// They are the same sentences the text report prints in its trailer, and they
// are carried into the JSON document because a caveat that only exists in the
// human output is a caveat a machine cannot act on.
func (a *annotator) warnings() []string {
	if t := a.trailer(); t != "" {
		return []string{t}
	}
	return nil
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
func printRecord(p *printer, indent string, r locks.Lock, n recordNote) {
	owning := fmt.Sprintf("pid %d", r.PID)
	if !r.HasOwner() {
		// Say it plainly instead of a dash. This is a real answer, not a gap:
		// an OFD lock belongs to a file description and no process owns it, so
		// no pid exists to print.
		owning = "no owning process"
	}
	owning += n.suffix
	state := ""
	if r.Blocked {
		state = fmt.Sprintf("  (waiter, queued behind #%d)", r.WaitsOn)
	}
	p.printf("%s%-7s %-5s %-18s %s%s\n", indent, r.Class, r.Access, owning, r.Range(), state)
	for _, line := range n.lines {
		p.printf("%s  %s\n", indent, line)
	}
}

func report(w io.Writer, tgt locks.Target, where fsinfo.Info, source string, recs []locks.Lock, an *annotator, g waitgraph.Graph) error {
	p := &printer{w: w}
	p.printf("%s  (device %s, inode %d, %s)\n", tgt.Path, tgt.Dev, tgt.Inode, where.Label())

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
		printRecord(p, "  ", r, an.note(r))
		if r.Blocked {
			waiting++
		} else {
			holding++
		}
	}
	p.printf("  %d record(s): %d holding, %d waiting\n", len(recs), holding, waiting)
	if waitChains(p, g, tgt.Dev, tgt.Inode, "  ") {
		p.printf("  this is the wait graph at the moment the table was read; a queue can drain or form after it\n")
	}
	if t := an.trailer(); t != "" {
		p.printf("  %s\n", t)
	}
	return p.err
}

func reportWant(w io.Writer, tgt locks.Target, where fsinfo.Info, a verdict.Answer, an *annotator, g waitgraph.Graph) error {
	p := &printer{w: w}
	p.printf("%s  (device %s, inode %d, %s)\n", tgt.Path, tgt.Dev, tgt.Inode, where.Label())
	p.printf("  want %s %s %s\n", a.Want.Class, a.Want.Access, a.Want.Span)

	// Computed once, used twice: to describe the queue, and to decide whether
	// the range legend is needed.
	var ahead []waitgraph.Wait
	if a.Kind == verdict.Blocked {
		ahead = g.AheadOf(a.By, a.Want.Span)
	}

	if len(a.Reasons) > 0 {
		p.printf("  %s\n", a.Reasons[0])
	}
	if len(a.By) > 0 {
		for _, rec := range a.By {
			printRecord(p, "    ", rec, an.note(rec))
		}
		// After the records, before the caveats: which bytes are refused and
		// which are still askable. Printed only when the split was computed, so
		// a free or unknown answer never grows a byte list it did not earn.
		if line := segmentLine(a); line != "" {
			p.printf("  %s\n", line)
		}
	}
	if len(ahead) > 0 {
		printQueueNote(p, g, ahead, "  ")
	}
	for _, reason := range a.Reasons[min(1, len(a.Reasons)):] {
		p.printf("  %s\n", reason)
	}
	if needsRangeLegend(a) || anyFiniteRange(ahead) {
		// Two notations meet here. Hiding the difference would leave the
		// reader to discover the off-by-one on their own.
		p.printf("  ranges: the request is half-open [start,end); the kernel prints a record's last byte,\n")
		p.printf("          so a ten-byte lock at offset 0 appears as 0..9\n")
	}
	if t := an.trailer(); t != "" {
		p.printf("  %s\n", t)
	}
	return p.err
}

// segmentLine says which bytes of the request are refused and which are still
// askable, for example:
//
//	blocked on [0,10) by pid 791; free on [10,20), [30,EOF)
//
// The free runs are printed in the same half-open notation -span accepts, so a
// reader can paste one back and ask again. Nothing is printed when the split
// was not computed.
func segmentLine(a verdict.Answer) string {
	refused, stillFree, ok := a.Partition()
	if !ok {
		return ""
	}
	parts := make([]string, 0, len(refused)+1)
	for _, r := range refused {
		parts = append(parts, fmt.Sprintf("blocked on %s by %s", r.Span, holderLabel(r.PIDs)))
	}
	if len(stillFree) > 0 {
		runs := make([]string, len(stillFree))
		for i, s := range stillFree {
			runs[i] = s.String()
		}
		parts = append(parts, "free on "+strings.Join(runs, ", "))
	}
	return strings.Join(parts, "; ")
}

// holderLabel names the holders of one refused run. An empty list is not a gap:
// the kernel printed every covering record without an owning process, which is
// what an OFD lock looks like.
func holderLabel(pids []int) string {
	switch len(pids) {
	case 0:
		return "no owning process"
	case 1:
		return fmt.Sprintf("pid %d", pids[0])
	}
	text := make([]string, len(pids))
	for i, pid := range pids {
		text[i] = strconv.Itoa(pid)
	}
	return "pids " + strings.Join(text, ", ")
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
