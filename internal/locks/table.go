// Package locks reads and models the kernel's advisory lock table.
//
// Everything here is a transcription of what the kernel printed. No field is
// inferred: a lock whose owner the kernel did not name keeps Owner = NoOwner
// and stays that way all the way to the report.
package locks

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

// Class is the lock family the kernel printed in the first free column.
//
// The three well-known families live in two different lock spaces, which is the
// single most useful fact this package carries: FLOCK conflicts only with
// FLOCK, while POSIX and OFDLCK conflict with each other. See docs/design.md
// for the measurement that established it.
type Class string

const (
	ClassPOSIX Class = "POSIX"
	ClassFlock Class = "FLOCK"
	ClassOFD   Class = "OFDLCK"
	ClassLease Class = "LEASE"
)

// Access is the protection the lock was taken with.
type Access string

const (
	AccessRead  Access = "READ"
	AccessWrite Access = "WRITE"
	AccessRW    Access = "RW"
)

// NoOwner is the pid the kernel prints for a lock that belongs to no process.
//
// The kernel uses -1 for OFD locks, which are owned by an open file
// description rather than by a process. It is not an error and it is not
// missing data: there is no pid to report. Callers must not substitute the
// reading process's pid or a dash-for-unknown here.
const NoOwner = -1

// Dev is the device in the major:minor form the kernel prints (hexadecimal).
type Dev struct {
	Major uint32
	Minor uint32
}

func (d Dev) String() string { return fmt.Sprintf("%d:%d", d.Major, d.Minor) }

// IsZero reports whether the device was never set. It exists so that a zero Dev
// can be rejected instead of silently matching a file on device 0:0.
func (d Dev) IsZero() bool { return d.Major == 0 && d.Minor == 0 }

// Lock is one line of /proc/locks.
//
// A blocked line (the kernel prints "->" after the id) is a waiter, not a
// holder. Keeping both in one type with an explicit WaitsOn field is deliberate:
// the same inode routinely has a holder line and a waiter line sharing an id,
// and collapsing them by id would erase the waiter.
type Lock struct {
	// ID is the kernel's lock identity. It is reused: a holder line and its
	// waiters carry the same ID.
	ID int
	// Blocked is true for a "->" line: this record is a waiter.
	Blocked bool
	// WaitsOn is the ID of the lock record this waiter is queued behind. Only
	// meaningful when Blocked is true; the kernel always prints it equal to the
	// line's own ID, and we keep it separate so a future format change shows up
	// as a mismatch instead of being assumed.
	WaitsOn int

	Class  Class
	Mode   string // ADVISORY or MANDATORY; LEASE prints ACTIVE/BREAKING
	Access Access
	PID    int // NoOwner (-1) when the kernel printed -1
	Dev    Dev
	Inode  uint64
	Start  int64
	// End is the last byte the range covers — the kernel prints fl_end, which
	// is inclusive. A ten-byte lock at offset 0 prints "0 9", not "0 10".
	// Treating it as an exclusive end shifts every overlap test by one byte and
	// makes a shared byte look free. Meaningless when EndIsEOF is true.
	End int64
	// EndIsEOF is true when the kernel printed the word EOF instead of an end
	// offset: the lock covers everything to the end of the file and any growth.
	EndIsEOF bool
	Extra    []string // trailing fields a newer kernel may add
	Raw      string
	LineNo   int
}

// Holds reports whether this record holds the lock rather than waiting for it.
func (l Lock) Holds() bool { return !l.Blocked }

// HasOwner reports whether the kernel named a process for this lock.
func (l Lock) HasOwner() bool { return l.PID != NoOwner }

// Table is one complete read of a lock table.
type Table struct {
	// Source is where the lines came from, for error messages and reports.
	Source string
	Locks  []Lock
	// Lines is the number of non-empty lines the parser consumed. It is kept so
	// a caller can tell "read an empty table" from "read nothing at all".
	Lines int
}

// Known reports whether the table was actually read. An unread table must never
// be rendered as an empty one.
func (t *Table) Known() bool { return t != nil && t.Lines > 0 }

// ParseError reports the first line the parser could not account for. It is
// deliberately fatal for the whole table: a lock table with a line missing is a
// table that will report a held inode as free.
type ParseError struct {
	Source string
	LineNo int
	Line   string
	Reason string
}

func (e *ParseError) Error() string {
	return fmt.Sprintf("%s:%d: %s: %q", e.Source, e.LineNo, e.Reason, e.Line)
}

// Parse reads a lock table. Every line must be understood; the first line that
// is not produces a ParseError and no table at all.
func Parse(source string, r io.Reader) (*Table, error) {
	t := &Table{Source: source}
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", source, err)
	}
	for i, line := range strings.Split(string(data), "\n") {
		lineNo := i + 1
		if strings.TrimSpace(line) == "" {
			continue
		}
		t.Lines++
		lk, err := parseLine(line, lineNo)
		if err != nil {
			return nil, &ParseError{Source: source, LineNo: lineNo, Line: line, Reason: err.Error()}
		}
		t.Locks = append(t.Locks, lk)
	}
	return t, nil
}

func parseLine(line string, lineNo int) (Lock, error) {
	lk := Lock{Raw: line, LineNo: lineNo}
	f := strings.Fields(line)
	if len(f) < 8 {
		return lk, fmt.Errorf("want at least 8 fields, got %d", len(f))
	}

	idText, ok := strings.CutSuffix(f[0], ":")
	if !ok {
		return lk, fmt.Errorf("first field %q is not an id", f[0])
	}
	id, err := strconv.Atoi(idText)
	if err != nil {
		return lk, fmt.Errorf("id %q: %w", idText, err)
	}
	lk.ID = id
	lk.WaitsOn = id

	i := 1
	if f[i] == "->" {
		lk.Blocked = true
		i++
		if i >= len(f) {
			return lk, fmt.Errorf("blocked marker with nothing after it")
		}
	}

	lk.Class = Class(f[i])
	if !lk.Class.known() {
		return lk, fmt.Errorf("unknown lock class %q", f[i])
	}
	i++
	// Six fields follow the class: mode, access, pid, device, start, end. The
	// count matters more than it looks: a line that stops after the start
	// offset still has eight fields, so the "at least 8" check above lets it
	// through with nothing left in the end position. Guarding five here instead
	// of six is what a fuzz run turned into an index-out-of-range panic.
	if i+6 > len(f) {
		return lk, fmt.Errorf("want 6 fields after the class (mode, access, pid, device, start, end), got %d", len(f)-i)
	}
	lk.Mode = f[i]
	i++
	lk.Access = Access(f[i])
	if !lk.Access.known() {
		return lk, fmt.Errorf("unknown access %q", f[i])
	}
	i++

	lk.PID, err = strconv.Atoi(f[i])
	if err != nil {
		return lk, fmt.Errorf("pid %q: %w", f[i], err)
	}
	if lk.PID < NoOwner {
		return lk, fmt.Errorf("pid %d is below %d", lk.PID, NoOwner)
	}
	i++

	dev, ino, err := parseDevInode(f[i])
	if err != nil {
		return lk, err
	}
	lk.Dev, lk.Inode = dev, ino
	i++

	lk.Start, err = strconv.ParseInt(f[i], 10, 64)
	if err != nil {
		return lk, fmt.Errorf("start %q: %w", f[i], err)
	}
	if lk.Start < 0 {
		return lk, fmt.Errorf("negative start %d", lk.Start)
	}
	i++

	if f[i] == "EOF" {
		lk.EndIsEOF = true
	} else {
		lk.End, err = strconv.ParseInt(f[i], 10, 64)
		if err != nil {
			return lk, fmt.Errorf("end %q: %w", f[i], err)
		}
		// A range that reaches the maximum offset is printed as EOF, so a
		// number here means this line is not the shape the parser was built
		// for. Refusing it also keeps the exclusive end (End+1) used by the
		// overlap rules from overflowing into a negative offset.
		if lk.End == math.MaxInt64 {
			return lk, fmt.Errorf("end %d is the maximum offset but the line does not say EOF", lk.End)
		}
	}
	i++
	if i < len(f) {
		lk.Extra = append([]string(nil), f[i:]...)
	}

	// Fields past the documented ones mean the line is not the shape this
	// parser was built for. The two known causes are a glued read (two records
	// on one line) and a kernel that grew a column. Both have to be refused:
	// absorbing them into Extra would let a lost record look like a parsed one,
	// and the inode whose record was lost reads as unlocked.
	//
	// LEASE is exempt from the field-count rule only because its trailing
	// fields have not been measured by this project (overlayfs refuses
	// F_SETLEASE with EINVAL, so no fixture could be captured). It is not
	// interpreted at all; see the Mode check below.
	if lk.Class != ClassLease {
		if len(lk.Extra) > 0 {
			return lk, fmt.Errorf("found %d trailing field(s) after the documented ones", len(lk.Extra))
		}
		if lk.Mode != "ADVISORY" && lk.Mode != "MANDATORY" {
			return lk, fmt.Errorf("unknown mode %q", lk.Mode)
		}
	}
	if !lk.EndIsEOF && lk.End < lk.Start {
		return lk, fmt.Errorf("end %d is before start %d", lk.End, lk.Start)
	}
	return lk, nil
}

func parseDevInode(text string) (Dev, uint64, error) {
	parts := strings.Split(text, ":")
	if len(parts) != 3 {
		return Dev{}, 0, fmt.Errorf("device:inode %q is not major:minor:inode", text)
	}
	major, err := strconv.ParseUint(parts[0], 16, 32)
	if err != nil {
		return Dev{}, 0, fmt.Errorf("device major %q: %w", parts[0], err)
	}
	minor, err := strconv.ParseUint(parts[1], 16, 32)
	if err != nil {
		return Dev{}, 0, fmt.Errorf("device minor %q: %w", parts[1], err)
	}
	ino, err := strconv.ParseUint(parts[2], 10, 64)
	if err != nil {
		return Dev{}, 0, fmt.Errorf("inode %q: %w", parts[2], err)
	}
	return Dev{Major: uint32(major), Minor: uint32(minor)}, ino, nil
}

func (c Class) known() bool {
	switch c {
	case ClassPOSIX, ClassFlock, ClassOFD, ClassLease:
		return true
	}
	return false
}

func (a Access) known() bool {
	switch a {
	case AccessRead, AccessWrite, AccessRW:
		return true
	}
	return false
}

// OnInode returns the records that name this device and inode, in kernel order.
//
// Device 0:0 is rejected rather than matched: an unset Dev would otherwise
// collect every lock on the anonymous device.
func (t *Table) OnInode(dev Dev, ino uint64) []Lock {
	if t == nil || dev.IsZero() {
		return nil
	}
	var out []Lock
	for _, lk := range t.Locks {
		if lk.Dev == dev && lk.Inode == ino {
			out = append(out, lk)
		}
	}
	return out
}

// Range renders the byte range the way the kernel spells it.
func (l Lock) Range() string {
	if l.Start == 0 && l.EndIsEOF {
		return "0..EOF"
	}
	if l.EndIsEOF {
		return fmt.Sprintf("%d..EOF", l.Start)
	}
	return fmt.Sprintf("%d..%d", l.Start, l.End)
}
