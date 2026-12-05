// Package owner turns the pid the kernel printed into something a person can
// act on, and refuses to invent the parts the kernel did not say.
//
// The lock table names a number, not a program: "791" is a slot that is reused
// as soon as the process exits. Turning it into a name is a second read of the
// kernel, taken later than the first, so it can fail, and it can disagree with
// the table. This package reports which of those happened instead of filling
// the gap with a guess.
//
// Three questions are answered here, and they have different certainties:
//
//   - a pid the kernel named: its task name, and whether it still has the file
//     open. Both can be refused by permissions.
//   - pid -1, which is a complete answer on its own: no process owns the lock.
//     The question a reader then has is different — which descriptors on this
//     inode exist at all — and the answer to that is a scan of /proc, which can
//     be bounded, refused, or partial.
//   - a scan that finished: it saw every process visible in one pid namespace,
//     which is not the same as every process on the machine.
//
// Everything here is a pure function of a ProcFS. The implementation that talks
// to the kernel is proc_linux.go, so every rule below is tested against a fake
// that fails on purpose.
package owner

import (
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/atop0914/lockwhy/internal/locks"
)

// ErrNoProcFS reports that this build has no /proc to answer from. It is
// returned instead of an empty result on every non-linux platform: an empty
// scan would be indistinguishable from "nothing has the file open".
var ErrNoProcFS = errors.New("process details are only readable on linux")

// ProcFS is the whole OS surface this package needs.
//
// The contract is narrow on purpose. Comm returns an error wrapping
// fs.ErrNotExist when the process is not in this /proc, and one wrapping
// fs.ErrPermission when it is there but cannot be read. FDs returns the same
// distinction for a whole descriptor table, because "this process was not
// visible to us" and "this process has nothing open" must never be confused.
type ProcFS interface {
	// PIDs lists the processes visible in this /proc, as the kernel numbers
	// them in this pid namespace.
	PIDs() ([]int, error)
	// Comm reads the task name the kernel holds for a pid.
	Comm(pid int) (string, error)
	// FDs lists a process's descriptors and what each one points at.
	FDs(pid int) ([]FD, error)
	// Namespace identifies the pid namespace this /proc belongs to, so a
	// report can say what its silence covers. An error only costs that
	// sentence; it does not hide a process.
	Namespace() (string, error)
}

// FD is one descriptor and the file it points at.
type FD struct {
	Num   int
	Dev   locks.Dev
	Inode uint64
	// Err is set when this descriptor could not be resolved. It is a hole in
	// the scan rather than a descriptor that points nowhere: the difference
	// decides whether a missing match is evidence.
	Err error
}

// NameState is how much is known about the process the kernel named.
type NameState int

const (
	// NameUnknown is the zero value: nothing was looked up. It is not a claim.
	NameUnknown NameState = iota
	// NameKnown means the task name was read.
	NameKnown
	// NameNoProcess is the kernel's -1. There is no process to name, and that
	// is a complete answer rather than a failed lookup.
	NameNoProcess
	// NameNotListed means the pid is not in this /proc. Two readings fit and
	// this package cannot separate them: the process exited after the table
	// was read, or the table came from another pid namespace, where the same
	// number is a different process.
	NameNotListed
	// NameUnreadable means the process is there but its name is not readable.
	NameUnreadable
)

// Name is the answer to "who is this pid".
type Name struct {
	PID   int
	State NameState
	// Comm is set only when State is NameKnown. It is the kernel's own string:
	// it can be empty, and it can contain spaces or newlines.
	Comm string
	Err  error
}

// NameOf reads the name of the process the kernel named.
//
// A negative pid is not an error to report but a fact to state: the kernel
// prints -1 for a lock that belongs to an open file description, and no lookup
// can improve on that.
func NameOf(proc ProcFS, pid int) Name {
	n := Name{PID: pid}
	if pid < 0 {
		n.State = NameNoProcess
		return n
	}
	comm, err := proc.Comm(pid)
	if err != nil {
		n.Err = err
		if errors.Is(err, fs.ErrNotExist) {
			n.State = NameNotListed
		} else {
			n.State = NameUnreadable
		}
		return n
	}
	n.State = NameKnown
	// comm is written with a trailing newline; nothing else is stripped,
	// because a task name really can contain spaces.
	n.Comm = strings.TrimSuffix(comm, "\n")
	return n
}

// Annotation renders the name the way it belongs on the record line. It reports
// false when there is no name to print: an unknown name must never be rendered
// as empty parentheses or a dash, both of which read as "no name" when the
// truth is "not read".
func (n Name) Annotation() (string, bool) {
	if n.State != NameKnown || n.Comm == "" {
		return "", false
	}
	return "(" + printableComm(n.Comm) + ")", true
}

// Lines are the sentences a report owes the reader when the name is not simply
// a name. A successful read produces none: the annotation already carries it.
func (n Name) Lines() []string {
	switch n.State {
	case NameKnown:
		if n.Comm == "" {
			return []string{fmt.Sprintf("pid %d is running, but its task name is empty; "+
				"that is the kernel's answer, not a missing field", n.PID)}
		}
	case NameNotListed:
		return []string{
			fmt.Sprintf("pid %d is not in this /proc, so that number names nothing here now", n.PID),
			"two readings fit: the process exited after the table was read, or the table came " +
				"from another pid namespace",
			"a pid is only comparable inside one pid namespace, and there the same number is a " +
				"different process",
		}
	case NameUnreadable:
		return []string{fmt.Sprintf("pid %d exists but its name could not be read (%v), "+
			"so this report has no name for it", n.PID, n.Err)}
	}
	return nil
}

// printableComm quotes a task name that would otherwise break the report line.
// Replacing the offending bytes would print a name the kernel never held.
func printableComm(s string) string {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '(' || r == ')' {
			return strconv.Quote(s)
		}
	}
	return s
}

// OpenState is whether a named process still has a descriptor on the inode.
type OpenState int

const (
	// OpenUnknown means the question was not answered: not asked, or the
	// descriptor table could not be read.
	OpenUnknown OpenState = iota
	OpenYes
	OpenNo
)

// Verification is the second witness on a pid the table named.
//
// The table says a process holds a lock on an inode, so that process must have
// the file open; a lock cannot outlive its descriptor. When the process is
// visible and its descriptors are readable, the two witnesses can therefore be
// checked against each other, and a disagreement is worth printing: it means
// the table is older than the scan, or the pid belongs to another namespace.
type Verification struct {
	PID   int
	State OpenState
	FDs   []int
	Err   error
}

// Verify checks whether a process has a descriptor on the target inode.
//
// OpenYes is proof; OpenNo is only reported when every descriptor of the
// process was resolved, because an unreadable descriptor could be the one.
func Verify(proc ProcFS, pid int, dev locks.Dev, ino uint64, lim Limits) Verification {
	v := Verification{PID: pid, State: OpenUnknown}
	if pid < 0 {
		v.Err = errors.New("a negative pid names no process to inspect")
		return v
	}
	if dev.IsZero() || ino == 0 {
		v.Err = errors.New("the target inode is not identified")
		return v
	}
	fds, err := proc.FDs(pid)
	if err != nil {
		v.Err = err
		return v
	}
	unresolved := 0
	for _, fd := range fds {
		if fd.Err != nil {
			unresolved++
			continue
		}
		if fd.Dev == dev && fd.Inode == ino {
			v.FDs = append(v.FDs, fd.Num)
		}
	}
	sort.Ints(v.FDs)
	switch {
	case len(v.FDs) > 0:
		v.State = OpenYes
	case unresolved > 0:
		v.Err = fmt.Errorf("%d descriptor(s) could not be resolved", unresolved)
	default:
		v.State = OpenNo
	}
	return v
}

// Lines are the sentences a disagreement owes the reader. A confirmed or
// unanswerable check says nothing: no claim was made, so none needs qualifying.
func (v Verification) Lines() []string {
	if v.State != OpenNo {
		return nil
	}
	return []string{
		fmt.Sprintf("pid %d has no descriptor on this inode now, but the table says it holds a "+
			"lock on it", v.PID),
		"a lock cannot outlive the descriptor it was taken on, so one of the two witnesses is " +
			"out of date",
		"either the lock was released after the table was read, or that pid is a different " +
			"process than the kernel meant",
		"a pid is only comparable inside one pid namespace, so a table captured elsewhere can " +
			"name a process that has nothing to do with this file",
	}
}

// ScanState is the answer to "which processes have this inode open".
type ScanState int

const (
	// ScanNotRun is the zero value: no scan was attempted.
	ScanNotRun ScanState = iota
	// ScanFound means at least one descriptor on the inode was seen.
	ScanFound
	// ScanNothing means every visible process was read and none had it open.
	// It is a statement about one pid namespace, not about the machine.
	ScanNothing
	// ScanIncomplete means the walk stopped early or lost processes, so the
	// absence of a match is not evidence.
	ScanIncomplete
)

// Limits bound a scan. Hitting one of them makes the scan incomplete, and an
// incomplete scan may not be reported as "nothing found": the processes it
// skipped are exactly the ones that might hold the lock.
type Limits struct {
	// MaxProcs and MaxFDs cap the work; a zero or negative field takes the
	// default, so the zero Limits is usable but not unlimited.
	MaxProcs int
	MaxFDs   int
	MaxTime  time.Duration
	// Now is the clock, injectable so the deadline can be tested without
	// sleeping. Nil means time.Now.
	Now func() time.Time
}

// DefaultLimits returns the budget a CLI run uses. Two seconds is far more than
// a full walk costs on a quiet machine and short enough that a busy one still
// gets an answer instead of a hang.
func DefaultLimits() Limits {
	return Limits{MaxProcs: 8192, MaxFDs: 200000, MaxTime: 2 * time.Second}
}

func (l Limits) procs() int { return positive(l.MaxProcs, 8192) }
func (l Limits) fds() int   { return positive(l.MaxFDs, 200000) }
func (l Limits) timeout() time.Duration {
	if l.MaxTime > 0 {
		return l.MaxTime
	}
	return 2 * time.Second
}

func (l Limits) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

func positive(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

// Match is one process with at least one descriptor on the inode.
type Match struct {
	PID int
	// FDs are the descriptor numbers, sorted. Several descriptors of one
	// process can share a file description, and this package cannot tell
	// which of them do (that needs kcmp, which is usually denied), so they
	// are listed rather than folded.
	FDs  []int
	Name Name
}

// Scan is the result of walking /proc for descriptors on one inode.
type Scan struct {
	State   ScanState
	Dev     locks.Dev
	Inode   uint64
	Matches []Match
	// Procs and FDs are how much was looked at, so a reader can weigh the
	// answer.
	Procs int
	FDs   int
	// Denied and Broken are the processes whose descriptor tables could not
	// be read, split by cause: permission is expected for other users' work,
	// anything else is a surprise.
	Denied []int
	Broken []int
	// Gone counts the processes that exited while the walk was running. They
	// are not a gap: an exited process has no descriptors left, and if it
	// passed one on, the receiving process is still visible. Counting them as
	// gaps would mark almost every walk on a busy machine incomplete, which is
	// the fastest way to teach a reader to ignore the caveat.
	Gone int
	// Unresolved counts descriptors that could not be resolved, each of which
	// could have been the one.
	Unresolved int
	// Truncated says why the walk stopped before the end, empty when it
	// finished.
	Truncated string
	// Namespace is the pid namespace the walk covered, empty when unreadable.
	Namespace string
	// Err is set when the scan could not start at all.
	Err error
}

// Complete reports whether the scan saw every process it was allowed to see.
func (s Scan) Complete() bool {
	if s.State == ScanNotRun || s.Err != nil || s.Truncated != "" {
		return false
	}
	return len(s.Denied) == 0 && len(s.Broken) == 0 && s.Unresolved == 0
}

// ScanFor walks the visible processes looking for descriptors on one inode.
//
// Device and inode are matched together: inode numbers are only unique within a
// filesystem, so matching on the number alone collects strangers, and a zero
// device would match the anonymous device.
func ScanFor(proc ProcFS, dev locks.Dev, ino uint64, lim Limits) Scan {
	s := Scan{Dev: dev, Inode: ino}
	if dev.IsZero() || ino == 0 {
		s.State = ScanIncomplete
		s.Err = errors.New("the target inode is not identified, so no descriptor can be matched to it")
		return s
	}
	if ns, err := proc.Namespace(); err == nil {
		s.Namespace = ns
	}
	pids, err := proc.PIDs()
	if err != nil {
		s.State = ScanIncomplete
		s.Err = fmt.Errorf("list processes: %w", err)
		return s
	}
	sort.Ints(pids)

	total := len(pids)
	if max := lim.procs(); total > max {
		pids = pids[:max]
		s.Truncated = fmt.Sprintf("examined the first %d of %d processes", max, total)
	}
	deadline := lim.now().Add(lim.timeout())

walk:
	for _, pid := range pids {
		if lim.now().After(deadline) {
			s.Truncated = fmt.Sprintf("reached the time budget after %d process(es)", s.Procs)
			break
		}
		fds, err := proc.FDs(pid)
		if err != nil {
			switch {
			case errors.Is(err, fs.ErrNotExist):
				// The process exited between being listed and being read.
				s.Gone++
			case errors.Is(err, fs.ErrPermission):
				s.Denied = append(s.Denied, pid)
			default:
				s.Broken = append(s.Broken, pid)
			}
			continue
		}
		s.Procs++
		var hit []int
		for _, fd := range fds {
			if s.FDs >= lim.fds() {
				s.Truncated = fmt.Sprintf("stopped after %d descriptor(s)", s.FDs)
				break walk
			}
			s.FDs++
			if fd.Err != nil {
				s.Unresolved++
				continue
			}
			if fd.Dev == dev && fd.Inode == ino {
				hit = append(hit, fd.Num)
			}
		}
		if len(hit) > 0 {
			sort.Ints(hit)
			s.Matches = append(s.Matches, Match{PID: pid, FDs: hit, Name: NameOf(proc, pid)})
		}
	}

	// Classify only after the walk: Complete() refuses a scan that has not
	// run, so asking it while the state is still the zero value would call
	// every finished walk incomplete.
	gapped := s.Truncated != "" || len(s.Denied) > 0 || len(s.Broken) > 0 || s.Unresolved > 0
	switch {
	case len(s.Matches) > 0:
		s.State = ScanFound
	case !gapped:
		s.State = ScanNothing
	default:
		s.State = ScanIncomplete
	}
	return s
}

// Lines are the sentences the scan owes the reader.
//
// The one thing they may never do is turn a gap into an absence. "Nothing has
// this file open" is only printed when every visible process was read, and even
// then it is scoped to the namespace that was walked.
func (s Scan) Lines() []string {
	if s.State == ScanNotRun {
		return nil
	}
	if s.Err != nil {
		return []string{
			"descriptor lookup did not run: " + s.Err.Error(),
			"so this report cannot say which process has this inode open",
		}
	}
	var out []string
	switch s.State {
	case ScanFound:
		out = append(out, "descriptors on this inode: "+s.describe())
		if s.Complete() {
			out = append(out, "an OFD lock belongs to an open file description, and a description "+
				"stays alive only while some descriptor references it")
			out = append(out, "so the holder is one of these, though this does not prove which")
		} else {
			out = append(out, "an open descriptor is where an OFD lock lives, but this walk did "+
				"not see every process")
			out = append(out, "so the holder is only among these if the gaps are empty")
		}
	case ScanNothing:
		out = append(out, "no process visible in "+s.scope()+" has a descriptor on this inode")
		out = append(out, "an OFD lock keeps its description alive only while a descriptor "+
			"references it")
		out = append(out, "so the holder is outside "+s.scope()+", or the table is older than "+
			"this scan")
		out = append(out, "that is two witnesses disagreeing, not a verdict that nobody holds the lock")
	case ScanIncomplete:
		out = append(out, "the descriptor lookup is incomplete, so this report cannot say which "+
			"process has this inode open")
	}
	if gap := s.gapLine(); gap != "" {
		out = append(out, gap)
	}
	if s.State == ScanIncomplete {
		out = append(out, "an incomplete lookup is not an empty one")
		out = append(out, "the processes this walk could not read are exactly the ones that might "+
			"hold the lock")
	}
	return out
}

func (s Scan) scope() string {
	if s.Namespace == "" {
		return "this /proc"
	}
	return "pid namespace " + s.Namespace
}

func (s Scan) describe() string {
	parts := make([]string, 0, len(s.Matches))
	for _, m := range s.Matches {
		part := fmt.Sprintf("pid %d", m.PID)
		if a, ok := m.Name.Annotation(); ok {
			part += " " + a
		}
		part += " fd " + joinInts(m.FDs)
		parts = append(parts, part)
	}
	return strings.Join(parts, "; ")
}

func (s Scan) gapLine() string {
	var parts []string
	if len(s.Denied) > 0 {
		parts = append(parts, fmt.Sprintf("%d process(es) could not be read (permission denied)", len(s.Denied)))
	}
	if len(s.Broken) > 0 {
		parts = append(parts, fmt.Sprintf("%d process(es) could not be read (other errors)", len(s.Broken)))
	}
	if s.Unresolved > 0 {
		parts = append(parts, fmt.Sprintf("%d descriptor(s) could not be resolved", s.Unresolved))
	}
	if s.Truncated != "" {
		parts = append(parts, s.Truncated)
	}
	if len(parts) == 0 {
		return ""
	}
	return "gaps: " + strings.Join(parts, "; ")
}

// Gap says what this walk could not see, in one sentence, and is empty when it
// saw everything it was allowed to.
//
// It is exported so that a machine-readable report carries this sentence rather
// than paraphrasing it: two wordings of the same gap drift, and the one a
// consumer reads would be the wrong one.
func (s Scan) Gap() string { return strings.TrimPrefix(s.gapLine(), "gaps: ") }

func joinInts(v []int) string {
	out := make([]string, 0, len(v))
	for _, n := range v {
		out = append(out, strconv.Itoa(n))
	}
	return strings.Join(out, ",")
}
