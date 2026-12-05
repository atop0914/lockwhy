package jsonreport

import (
	"fmt"
	"strings"

	"github.com/atop0914/lockwhy/internal/fsinfo"
	"github.com/atop0914/lockwhy/internal/locks"
	"github.com/atop0914/lockwhy/internal/owner"
	"github.com/atop0914/lockwhy/internal/probe"
	"github.com/atop0914/lockwhy/internal/verdict"
)

// Build lays the fields out. Every value comes from an input that was already
// decided elsewhere: an answer that was judged, a table that was read, a walk
// that was taken. Nothing here may take a second look at the kernel, and nothing
// here may judge.
func Build(in Input) Report {
	rep := Report{
		SchemaVersion: SchemaVersion,
		Version:       in.Version,
		ExitCode:      in.ExitCode,
		Target: Target{
			Path:   in.Target.Path,
			Device: in.Target.Dev.String(),
			Inode:  in.Target.Inode,
		},
		Filesystem: filesystemOf(in.Filesystem),
		Table:      tableOf(in),
		Warnings:   in.Warnings,
		Owners:     Owners{Attempted: in.Facts != nil},
		Probe:      probeOf(in.Probe),
	}
	if in.Answer != nil {
		kind := in.Answer.Kind.String()
		rep.Kind = &kind
		// An answer with no class is an unknown produced for a run that asked
		// no lock question; there is no request to describe.
		if in.Answer.Want.Class != "" {
			want := wantOf(in.Answer.Want)
			rep.Want = &want
		}
		rep.Reasons = in.Answer.Reasons
	}

	// A table that was read is a measurement even when it has nothing to say,
	// so its records are an empty list rather than null. A table that could
	// not be read leaves both counts and records null, because 0 would read as
	// "looked, found none". A zero device is the same kind of gap: no record
	// can be matched to the file, so there is no list to print.
	if in.Table == nil || in.Target.Dev.IsZero() {
		if in.Facts != nil {
			rep.Owners.Scans = []Scan{}
		}
		return rep
	}
	recs := in.Table.OnInode(in.Target.Dev, in.Target.Inode)
	rep.Counts, rep.Records, rep.Owners = describeRecords(recs, in)
	return rep
}

func filesystemOf(fs fsinfo.Info) Filesystem {
	out := Filesystem{Class: fs.Class.String(), Known: fs.Known()}
	// Both are left null when statfs failed: a zero magic and an empty name
	// are values a filesystem could plausibly have, so neither can stand for
	// "not read".
	if fs.Problem == "" {
		magic := fs.Magic
		out.Magic = &magic
	}
	if fs.Name != "" && fs.Problem == "" {
		name := fs.Name
		out.Name = &name
	}
	if fs.Problem != "" {
		problem := fs.Problem
		out.Problem = &problem
	}
	return out
}

func tableOf(in Input) Table {
	t := Table{Source: in.TableSource}
	if in.Table != nil {
		lines := in.Table.Lines
		t.Lines = &lines
	}
	return t
}

func wantOf(w verdict.Want) Want {
	out := Want{
		Class:  string(w.Class),
		Access: string(w.Access),
		// Span is embedded in the request, and its String is the half-open
		// spelling both notations share.
		Span:     w.String(),
		Start:    w.Start,
		EndIsEOF: w.EndIsEOF,
	}
	if !w.EndIsEOF {
		end := w.End
		out.End = &end
	}
	return out
}

// describeRecords turns the table's lines into the report's records, counts and
// ownership aggregate. They are produced together so that a count can never
// describe a list that was not printed, and so that a walk taken for one record
// is folded once no matter how many records share its inode.
func describeRecords(recs []locks.Lock, in Input) (Counts, []Record, Owners) {
	holding, waiting := 0, 0
	out := make([]Record, 0, len(recs))
	walks := &walkSet{}
	for _, rec := range recs {
		if rec.Blocked {
			waiting++
		} else {
			holding++
		}
		out = append(out, recordOf(rec, roleOf(rec, in), in, walks))
	}
	total := len(recs)
	counts := Counts{Records: &total, Holding: &holding, Waiting: &waiting}
	return counts, out, walks.aggregate(in.Facts != nil)
}

// roleOf asks the answer what the record did. Without a question there is no
// role beyond "it is in the table".
func roleOf(rec locks.Lock, in Input) string {
	if in.Answer == nil {
		return verdict.RoleListed
	}
	return in.Answer.Role(rec)
}

func recordOf(rec locks.Lock, role string, in Input, walks *walkSet) Record {
	out := Record{
		Role:     role,
		Class:    string(rec.Class),
		Mode:     rec.Mode,
		Access:   string(rec.Access),
		PID:      rec.PID,
		Blocked:  rec.Blocked,
		Device:   rec.Dev.String(),
		Inode:    rec.Inode,
		Start:    rec.Start,
		EndIsEOF: rec.EndIsEOF,
		Range:    rec.Range(),
		Line:     rec.LineNo,
		Raw:      rec.Raw,
	}
	if rec.Blocked {
		waits := rec.WaitsOn
		out.WaitsOn = &waits
	}
	if !rec.EndIsEOF {
		end := rec.End
		out.End = &end
	}
	if in.Facts != nil {
		if facts, ok := in.Facts(rec); ok {
			out.Owner = ownerOf(facts)
			if facts.Scanned != nil {
				walks.add(*facts.Scanned)
			}
		}
	}
	return out
}

func ownerOf(f OwnerFacts) *RecordOwner {
	out := &RecordOwner{State: nameState(f.Name)}
	if f.Name.State == owner.NameKnown {
		// Even an empty string is a name the kernel holds, so it is passed
		// through instead of being turned into "no name".
		name := f.Name.Comm
		out.Name = &name
	}
	if f.Name.Err != nil {
		msg := f.Name.Err.Error()
		out.Error = &msg
	}
	if f.Verified != nil {
		out.Witness = witnessOf(*f.Verified)
	}
	return out
}

func nameState(n owner.Name) string {
	switch n.State {
	case owner.NameKnown:
		return "known"
	case owner.NameNoProcess:
		return "no_process"
	case owner.NameNotListed:
		return "not_listed"
	case owner.NameUnreadable:
		return "unreadable"
	}
	return "not_looked_up"
}

func witnessOf(v owner.Verification) *Witness {
	out := &Witness{}
	switch v.State {
	case owner.OpenYes:
		out.State = "confirmed"
		out.FDs = append([]int{}, v.FDs...)
	case owner.OpenNo:
		out.State = "disagrees"
		out.FDs = append([]int{}, v.FDs...)
	default:
		// Unknown keeps the descriptor list null: an empty list would say
		// every descriptor was read, which is exactly what did not happen.
		out.State = "unknown"
	}
	if v.Err != nil {
		msg := v.Err.Error()
		out.Error = &msg
	}
	return out
}

// walkSet collects the descriptor walks the records needed, once per inode.
type walkSet struct {
	order []owner.Scan
	seen  map[string]bool
}

func (w *walkSet) add(s owner.Scan) {
	key := fmt.Sprintf("%s:%d", s.Dev, s.Inode)
	if w.seen == nil {
		w.seen = map[string]bool{}
	}
	if w.seen[key] {
		return
	}
	w.seen[key] = true
	w.order = append(w.order, s)
}

func (w *walkSet) aggregate(attempted bool) Owners {
	if !attempted {
		return Owners{}
	}
	out := Owners{Attempted: true, Scans: make([]Scan, 0, len(w.order))}
	read, denied, broken := 0, 0, 0
	for _, s := range w.order {
		out.Scans = append(out.Scans, scanOf(s))
		read += s.Procs
		denied += len(s.Denied)
		broken += len(s.Broken)
	}
	// Null, not 0, when no walk ran: "no walk was needed" and "a walk looked
	// at no process" are different statements, and only the second is a zero.
	if len(w.order) > 0 {
		out.ProcsRead, out.ProcsDenied, out.ProcsBroken = &read, &denied, &broken
	}
	if sentence := gapSentence(out.Scans); sentence != "" {
		out.Error = &sentence
	}
	return out
}

func scanOf(s owner.Scan) Scan {
	out := Scan{
		Device:      s.Dev.String(),
		Inode:       s.Inode,
		State:       scanState(s.State),
		ProcsRead:   s.Procs,
		ProcsDenied: len(s.Denied),
		ProcsBroken: len(s.Broken),
		Gone:        s.Gone,
		Unresolved:  s.Unresolved,
		Matches:     make([]Match, 0, len(s.Matches)),
	}
	if s.Namespace != "" {
		ns := s.Namespace
		out.Namespace = &ns
	}
	switch {
	case s.Err != nil:
		msg := s.Err.Error()
		out.Problem = &msg
	case s.Gap() != "":
		gap := s.Gap()
		out.Problem = &gap
	}
	for _, m := range s.Matches {
		match := Match{PID: m.PID, FDs: append([]int{}, m.FDs...)}
		if m.Name.State == owner.NameKnown {
			name := m.Name.Comm
			match.Name = &name
		}
		out.Matches = append(out.Matches, match)
	}
	return out
}

func scanState(s owner.ScanState) string {
	switch s {
	case owner.ScanFound:
		return "found"
	case owner.ScanNothing:
		return "nothing"
	case owner.ScanIncomplete:
		return "incomplete"
	}
	return "not_run"
}

func probeOf(ev *probe.Evidence) Probe {
	if ev == nil {
		return Probe{}
	}
	out := Probe{ForeignTable: ev.ForeignTable}
	if ev.Skipped != "" {
		skipped := ev.Skipped
		out.Skipped = &skipped
	}
	if len(ev.Attempts) > 0 {
		out.Attempted = true
		out.Attempts = make([]Attempt, 0, len(ev.Attempts))
		for _, a := range ev.Attempts {
			out.Attempts = append(out.Attempts, attemptOf(a))
		}
	}
	if s := ev.SideEffect(); s != "" {
		out.SideEffect = &s
	}
	return out
}

func attemptOf(a probe.Attempt) Attempt {
	out := Attempt{
		Mechanism: string(a.Mechanism),
		Span:      a.Intent.String(),
		Access:    string(a.Intent.Access),
		Outcome:   outcomeWord(a.Outcome),
		Called:    a.Called,
	}
	if a.Code != "" {
		code := a.Code
		out.Errno = &code
	}
	if a.Reason != "" {
		reason := a.Reason
		out.Reason = &reason
	}
	if a.ReleaseErr != nil {
		msg := a.ReleaseErr.Error()
		out.ReleaseError = &msg
	}
	if !a.At.IsZero() {
		at := a.At.Format("2006-01-02T15:04:05Z07:00")
		out.At = &at
	}
	return out
}

// outcomeWord is the only place the three outcomes are spelled for a machine.
// Refused is the only one that means the kernel declined; the zero value says
// so in words rather than with a dash a consumer could read as "fine".
func outcomeWord(o probe.Outcome) string {
	switch o {
	case probe.Succeeded:
		return "granted"
	case probe.Refused:
		return "refused"
	}
	return "no evidence"
}

// gapSentence joins what the walks could not see into one sentence, and returns
// an empty string when every walk saw everything it was allowed to.
func gapSentence(scans []Scan) string {
	var parts []string
	incomplete := 0
	for _, s := range scans {
		if s.Problem != nil {
			incomplete++
			parts = append(parts, fmt.Sprintf("%s:%d: %s", s.Device, s.Inode, *s.Problem))
		}
	}
	if incomplete == 0 {
		return ""
	}
	return fmt.Sprintf("%d of %d descriptor walk(s) could not see every process: %s",
		incomplete, len(scans), strings.Join(parts, "; "))
}
