// Package jsonreport renders one run as a single JSON object.
//
// The shape exists for one reason: a consumer must be able to tell "measured,
// and the answer was empty" from "not measured" without guessing at a default.
// That is why nothing here is optional by omission. Every field is always
// present, and the fields that can be unmeasured are pointers: null means "this
// run did not look", 0 and "" mean "it looked and found nothing".
//
// This package decides no lock rules. It is handed an answer that has already
// been judged, probed and lowered for its filesystem, and it lays the fields out
// in the order a reader needs them. The reverse assertion that keeps it that way
// is a test asserting that no judging call appears in this package at all.
package jsonreport

import (
	"github.com/atop0914/lockwhy/internal/fsinfo"
	"github.com/atop0914/lockwhy/internal/locks"
	"github.com/atop0914/lockwhy/internal/owner"
	"github.com/atop0914/lockwhy/internal/probe"
	"github.com/atop0914/lockwhy/internal/verdict"
)

// SchemaVersion identifies the shape of this document. It changes when a field
// changes meaning, and it has nothing to do with the program's own version: a
// consumer pins the schema, not the release.
const SchemaVersion = 1

// Report is the whole object one run writes.
type Report struct {
	SchemaVersion int    `json:"schema_version"`
	Version       string `json:"version"`
	// Kind is the verdict. It is null when no question was asked (-want was
	// not given), which is not the same as "free".
	Kind       *string    `json:"kind"`
	ExitCode   int        `json:"exit_code"`
	Target     Target     `json:"target"`
	Filesystem Filesystem `json:"filesystem"`
	Table      Table      `json:"table"`
	// Want is the request. Null when there was none.
	Want *Want `json:"want"`
	// Counts describes the table's records for this inode, never the verdict.
	Counts Counts `json:"counts"`
	// Records is null when the table was not read, and [] when it was read
	// and had nothing to show for this inode.
	Records []Record `json:"records"`
	// Reasons are the sentences the text report prints, in the same order, so
	// a consumer can show the same wording instead of paraphrasing it.
	Reasons  []string `json:"reasons"`
	Warnings []string `json:"warnings"`
	Owners   Owners   `json:"owners"`
	Probe    Probe    `json:"probe"`
}

// Target is the file the question was about.
type Target struct {
	Path string `json:"path"`
	// Device is printed as major:minor, the form the kernel's records use.
	Device string `json:"device"`
	Inode  uint64 `json:"inode"`
}

// Filesystem says which filesystem the file is on, because that decides how far
// the measured rules reach.
type Filesystem struct {
	// Name is null when statfs failed: an empty string would read as a
	// filesystem called "".
	Name  *string `json:"name"`
	Class string  `json:"class"`
	// Magic is null when statfs failed. An unknown magic is reported as its
	// number, with a name that spells the same number in hex.
	Magic   *int64  `json:"magic"`
	Known   bool    `json:"known"`
	Problem *string `json:"problem"`
}

// Table is where the records came from, and how much was read.
type Table struct {
	Source string `json:"source"`
	// Lines is null when the table could not be read at all.
	Lines *int `json:"lines"`
}

// Want is the lock the caller asked about, in the half-open form of the request
// rather than the kernel's last-byte form.
type Want struct {
	Class  string `json:"class"`
	Access string `json:"access"`
	Span   string `json:"span"`
	Start  int64  `json:"start"`
	// End is null when the request runs to EOF, because "the end of the file"
	// is not an offset.
	End      *int64 `json:"end"`
	EndIsEOF bool   `json:"end_is_eof"`
}

// Counts is what the table said about this inode. All three fields are null
// together when the table was not read; 0 means the table was read and had no
// record for this file.
type Counts struct {
	Records *int `json:"records"`
	Holding *int `json:"holding"`
	Waiting *int `json:"waiting"`
}

// Record is one line of the lock table, transcribed, plus what this run learned
// about who holds it.
type Record struct {
	// Role is how this record took part in the answer: conflict, other-space,
	// waiter, lease, holding, or listed when no question was asked.
	Role   string `json:"role"`
	Class  string `json:"class"`
	Mode   string `json:"mode"`
	Access string `json:"access"`
	// PID is the number the kernel printed, including -1, which means no
	// process owns the lock. It is never a placeholder.
	PID     int  `json:"pid"`
	Blocked bool `json:"blocked"`
	// WaitsOn is the id of the lock this waiter is queued behind; null for a
	// holder.
	WaitsOn *int   `json:"waits_on"`
	Device  string `json:"device"`
	Inode   uint64 `json:"inode"`
	Start   int64  `json:"start"`
	// End is the last byte the record covers, exactly as the kernel printed
	// it; null when the kernel printed EOF.
	End      *int64 `json:"end"`
	EndIsEOF bool   `json:"end_is_eof"`
	Range    string `json:"range"`
	Line     int    `json:"line"`
	Raw      string `json:"raw"`
	// Owner is null unless -owners was given.
	Owner *RecordOwner `json:"owner"`
}

// RecordOwner is what -owners learned about one record. When the record names
// no process, the descriptor walk that answers the leftover question is in
// Owners.Scans for the same device and inode.
type RecordOwner struct {
	// State is known, no_process, not_listed, unreadable, or not_looked_up.
	State string `json:"state"`
	// Name is null unless State is known. An empty string is a name the
	// kernel holds and reports as empty, not a failure to read it.
	Name  *string `json:"name"`
	Error *string `json:"error"`
	// Witness is the second check on a named process: the table says it
	// holds a lock, so it must have the file open. Null when it was not made.
	Witness *Witness `json:"witness"`
}

// Witness is whether a named process still has a descriptor on the inode.
type Witness struct {
	// State is confirmed (a descriptor was found), disagrees (every
	// descriptor was read and none pointed at this inode), or unknown (the
	// question could not be answered).
	State string `json:"state"`
	// FDs is the list of descriptor numbers, [] when none was found, null
	// when the state is unknown.
	FDs   []int   `json:"fds"`
	Error *string `json:"error"`
}

// Owners is the aggregate of the /proc work -owners asked for.
type Owners struct {
	Attempted bool `json:"attempted"`
	// The counters are null when no walk ran, and a sum over Scans when one
	// did. A process is counted once per walk, so two walks on two inodes
	// count the same process twice: the number describes the work done, not
	// the number of processes on the machine.
	ProcsRead   *int `json:"procs_read"`
	ProcsDenied *int `json:"procs_denied"`
	ProcsBroken *int `json:"procs_broken"`
	// Error is non-null when any walk could not see every process it was
	// allowed to see.
	Error *string `json:"error"`
	// Scans is null when -owners was not given, and [] when it was given and
	// no record needed a walk.
	Scans []Scan `json:"scans"`
}

// Scan is one walk of /proc for descriptors on one inode.
type Scan struct {
	Device string `json:"device"`
	Inode  uint64 `json:"inode"`
	// State is found, nothing, or incomplete.
	State       string  `json:"state"`
	Namespace   *string `json:"namespace"`
	ProcsRead   int     `json:"procs_read"`
	ProcsDenied int     `json:"procs_denied"`
	ProcsBroken int     `json:"procs_broken"`
	Gone        int     `json:"gone"`
	Unresolved  int     `json:"unresolved"`
	// Problem says what the walk could not see; null when it saw everything.
	Problem *string `json:"problem"`
	Matches []Match `json:"matches"`
}

// Match is one process holding a descriptor on the inode.
type Match struct {
	PID  int     `json:"pid"`
	Name *string `json:"name"`
	FDs  []int   `json:"fds"`
}

// Probe is the trial lock, if one was asked for.
type Probe struct {
	Attempted bool `json:"attempted"`
	// Skipped says why no attempt was made, null when one was.
	Skipped *string `json:"skipped"`
	// SideEffect is the sentence stating what this process did to the file,
	// null when nothing was asked.
	SideEffect *string `json:"side_effect"`
	// ForeignTable is true when the table came from a file while the attempt
	// used the path named on the command line.
	ForeignTable bool `json:"foreign_table"`
	// Attempts is null when no attempt was made.
	Attempts []Attempt `json:"attempts"`
}

// Attempt is one mechanism's answer.
type Attempt struct {
	Mechanism string `json:"mechanism"`
	Span      string `json:"span"`
	Access    string `json:"access"`
	// Outcome is granted, refused, or no evidence. Only refused means the
	// kernel declined; the third is not an answer about other holders.
	Outcome string `json:"outcome"`
	// Called says whether the locking call itself was made, which separates
	// "never asked" from "asked and got nothing".
	Called bool `json:"called"`
	// Errno is the symbolic error, null when the call succeeded or was never
	// made.
	Errno  *string `json:"errno"`
	Reason *string `json:"reason"`
	// ReleaseError is set when the lock was taken but the release call
	// failed. The descriptor is closed right after, which drops it.
	ReleaseError *string `json:"release_error"`
	At           *string `json:"at"`
}

// Input is everything a report is built from. Every field is already decided;
// nothing here is looked up, judged, or probed.
type Input struct {
	Version    string
	ExitCode   int
	Target     locks.Target
	Filesystem fsinfo.Info
	// Table is nil when it could not be read. That nil is the difference
	// between a null and a 0 in the output, so it is passed, not flattened.
	Table       *locks.Table
	TableSource string
	// Answer is nil when no question was asked.
	Answer *verdict.Answer
	// Facts answers "who is this record" for -owners, and is nil when the
	// flag was absent. It is a callback so that this package stays the one
	// place that decides which records are in the report.
	Facts Facts
	// Probe is nil unless a trial was asked for. A trial that ran and was
	// skipped is not nil: it has a reason worth carrying.
	Probe    *probe.Evidence
	Warnings []string
}

// Facts returns the ownership detail for one record, or false when -owners was
// not given. It reads /proc; it decides nothing.
type Facts func(locks.Lock) (OwnerFacts, bool)

// OwnerFacts is what a run learned about one record's owner.
type OwnerFacts struct {
	Name owner.Name
	// Verified is the second witness on a named pid, nil when no check was
	// made (a waiter holds nothing yet, and a record with no process has no
	// pid to check).
	Verified *owner.Verification
	// Scanned is the descriptor walk for a record the kernel gave no process,
	// nil when no walk was made.
	Scanned *owner.Scan
}
