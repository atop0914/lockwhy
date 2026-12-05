package jsonreport

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/atop0914/lockwhy/internal/fsinfo"
	"github.com/atop0914/lockwhy/internal/locks"
	"github.com/atop0914/lockwhy/internal/owner"
	"github.com/atop0914/lockwhy/internal/probe"
	"github.com/atop0914/lockwhy/internal/verdict"
)

// The fixtures below are transcriptions of what the kernel prints, so a change
// in the parser shows up here as a failing report rather than as a silently
// missing record.
const (
	lineFlockHeld   = "1: FLOCK  ADVISORY  WRITE 791 00:6f:1234 0 EOF"
	lineFlockWaiter = "1: -> FLOCK  ADVISORY  WRITE 812 00:6f:1234 0 EOF"
	linePOSIXHeld   = "9: POSIX  ADVISORY  WRITE 640 00:6f:1234 0 9"
	lineOFDHeld     = "12: OFDLCK ADVISORY  WRITE -1 00:6f:1234 0 EOF"
	lineOtherInode  = "15: FLOCK  ADVISORY  WRITE 700 00:6f:9999 0 EOF"
)

var target = locks.Target{Path: "/tmp/app.lock", Dev: locks.Dev{Minor: 111}, Inode: 1234}

func tableFrom(t *testing.T, lines ...string) *locks.Table {
	t.Helper()
	tbl, err := locks.Parse("fixture", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	return tbl
}

// object is the report rendered the way a consumer sees it: through encoding/json,
// not through the struct. Asserting on the struct would not prove that null and 0
// stay distinct on the wire.
func object(t *testing.T, rep Report) map[string]any {
	t.Helper()
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal %s: %v", b, err)
	}
	return m
}

func child(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	v, ok := m[key].(map[string]any)
	if !ok {
		t.Fatalf("%q is %v, want an object", key, m[key])
	}
	return v
}

// An unread table must not produce a single zero. 0 records reads as "the table
// was read and this file is unlocked", which is the one mistake this project
// exists to prevent.
func TestUnreadTableProducesNullsNotZeroes(t *testing.T) {
	m := object(t, Build(Input{Target: target, Filesystem: fsinfo.Info{Name: "ext", Class: fsinfo.Measured, Magic: 0xef53}}))

	counts := child(t, m, "counts")
	for _, key := range []string{"records", "holding", "waiting"} {
		if counts[key] != nil {
			t.Errorf("counts.%s is %v, want null when the table was not read", key, counts[key])
		}
	}
	if m["records"] != nil {
		t.Errorf("records is %v, want null when the table was not read", m["records"])
	}
	if lines := child(t, m, "table")["lines"]; lines != nil {
		t.Errorf("table.lines is %v, want null", lines)
	}
}

// The other half of the same rule: a table that was read and had nothing for
// this file is a measurement, so it is a zero and an empty list.
func TestReadTableWithNoRecordsProducesZeroes(t *testing.T) {
	tbl := tableFrom(t, lineOtherInode)
	m := object(t, Build(Input{Target: target, Table: tbl, TableSource: "fixture"}))

	counts := child(t, m, "counts")
	if counts["records"] != float64(0) {
		t.Errorf("counts.records is %v, want 0 for a read table with no record on this inode", counts["records"])
	}
	recs, ok := m["records"].([]any)
	if !ok || len(recs) != 0 {
		t.Errorf("records is %v, want [] for a read table with no record on this inode", m["records"])
	}
}

func TestCountsAndRecordsDescribeTheSameLines(t *testing.T) {
	tbl := tableFrom(t, lineFlockHeld, lineFlockWaiter, lineOtherInode)
	rep := Build(Input{Target: target, Table: tbl, TableSource: "fixture"})
	m := object(t, rep)

	counts := child(t, m, "counts")
	if counts["records"] != float64(2) || counts["holding"] != float64(1) || counts["waiting"] != float64(1) {
		t.Fatalf("counts = %v, want 2 records: 1 holding, 1 waiting", counts)
	}
	recs, ok := m["records"].([]any)
	if !ok || len(recs) != 2 {
		t.Fatalf("records has %d entries, want 2 (the counts and the list must agree)", len(recs))
	}
	first := recs[0].(map[string]any)
	if first["class"] != "FLOCK" || first["pid"] != float64(791) || first["role"] != "listed" {
		t.Errorf("first record = %v, want the flock line with role listed", first)
	}
	second := recs[1].(map[string]any)
	if second["blocked"] != true || second["waits_on"] != float64(1) {
		t.Errorf("second record = %v, want the waiter with waits_on 1", second)
	}
	// A record with no finite end prints EOF, and the end offset stays null:
	// "the whole file" is not offset 0.
	if first["end"] != nil || first["end_is_eof"] != true {
		t.Errorf("an EOF record has end %v, want null", first["end"])
	}
}

// Without -owners nothing about a process may appear: the default run must not
// even look.
func TestOwnersAbsentLeavesEveryOwnerFieldEmpty(t *testing.T) {
	tbl := tableFrom(t, lineFlockHeld)
	m := object(t, Build(Input{Target: target, Table: tbl, TableSource: "fixture"}))

	recs := m["records"].([]any)
	if recs[0].(map[string]any)["owner"] != nil {
		t.Errorf("owner is %v, want null without -owners", recs[0].(map[string]any)["owner"])
	}
	own := child(t, m, "owners")
	if own["attempted"] != false {
		t.Errorf("owners.attempted is %v, want false", own["attempted"])
	}
	for _, key := range []string{"procs_read", "procs_denied", "procs_broken", "scans"} {
		if own[key] != nil {
			t.Errorf("owners.%s is %v, want null when -owners was not given", key, own[key])
		}
	}
}

// -owners given, no record needed a walk: attempted is true and the counters are
// still null, because no walk looked at zero processes — there was no walk.
func TestOwnersWithoutAWalkKeepsCountersNull(t *testing.T) {
	tbl := tableFrom(t, lineFlockHeld)
	in := Input{
		Target: target, Table: tbl, TableSource: "fixture",
		Facts: func(locks.Lock) (OwnerFacts, bool) {
			return OwnerFacts{Name: owner.Name{PID: 791, State: owner.NameKnown, Comm: "nginx"}}, true
		},
	}
	m := object(t, Build(in))

	rec := m["records"].([]any)[0].(map[string]any)
	own := rec["owner"].(map[string]any)
	if own["state"] != "known" || own["name"] != "nginx" {
		t.Errorf("owner = %v, want the name that was read", own)
	}
	if own["witness"] != nil {
		t.Errorf("witness is %v, want null when no check was made", own["witness"])
	}
	agg := child(t, m, "owners")
	if agg["attempted"] != true {
		t.Errorf("owners.attempted is %v, want true: -owners was given", agg["attempted"])
	}
	if agg["procs_read"] != nil {
		t.Errorf("owners.procs_read is %v, want null when no walk ran", agg["procs_read"])
	}
	if scans, ok := agg["scans"].([]any); !ok || len(scans) != 0 {
		t.Errorf("owners.scans is %v, want [] when -owners was given and no walk was needed", agg["scans"])
	}
}

func TestWalkIsFoldedOncePerInode(t *testing.T) {
	tbl := tableFrom(t, lineOFDHeld, lineOFDHeld)
	scan := owner.Scan{
		State:     owner.ScanFound,
		Dev:       target.Dev,
		Inode:     target.Inode,
		Matches:   []owner.Match{{PID: 119, FDs: []int{4}, Name: owner.Name{PID: 119, State: owner.NameKnown, Comm: "python3"}}},
		Procs:     42,
		FDs:       130,
		Namespace: "4026532488",
	}
	in := Input{
		Target: target, Table: tbl, TableSource: "fixture",
		Facts: func(locks.Lock) (OwnerFacts, bool) {
			// The same memoised walk is handed back for every record on the
			// inode, which is what the CLI's annotator does.
			s := scan
			return OwnerFacts{Name: owner.Name{PID: locks.NoOwner, State: owner.NameNoProcess}, Scanned: &s}, true
		},
	}
	m := object(t, Build(in))

	agg := child(t, m, "owners")
	scans := agg["scans"].([]any)
	if len(scans) != 1 {
		t.Fatalf("owners.scans has %d walk(s), want 1: one walk serves every record on the inode", len(scans))
	}
	if agg["procs_read"] != float64(42) {
		t.Errorf("owners.procs_read is %v, want 42 (a sum, counted once per walk)", agg["procs_read"])
	}
	first := scans[0].(map[string]any)
	if first["state"] != "found" || first["inode"] != float64(target.Inode) || first["namespace"] != "4026532488" {
		t.Errorf("scan = %v", first)
	}
	if first["problem"] != nil {
		t.Errorf("scan.problem is %v, want null for a walk that saw everything", first["problem"])
	}
	matches := first["matches"].([]any)
	if len(matches) != 1 || matches[0].(map[string]any)["name"] != "python3" {
		t.Errorf("matches = %v, want the one process the walk found", matches)
	}
	// A record with no owning process says so with the kernel's own number,
	// never with a placeholder.
	if rec := m["records"].([]any)[0].(map[string]any); rec["pid"] != float64(-1) {
		t.Errorf("pid is %v, want -1 exactly as the kernel printed it", rec["pid"])
	}
}

func TestIncompleteWalkIsCarriedIntoTheAggregate(t *testing.T) {
	tbl := tableFrom(t, lineOFDHeld)
	scan := owner.Scan{
		State:     owner.ScanIncomplete,
		Dev:       target.Dev,
		Inode:     target.Inode,
		Procs:     10,
		Denied:    []int{1, 2},
		Broken:    []int{3},
		Truncated: "",
	}
	in := Input{
		Target: target, Table: tbl, TableSource: "fixture",
		Facts: func(locks.Lock) (OwnerFacts, bool) {
			s := scan
			return OwnerFacts{Name: owner.Name{PID: locks.NoOwner, State: owner.NameNoProcess}, Scanned: &s}, true
		},
	}
	agg := child(t, object(t, Build(in)), "owners")

	if agg["procs_denied"] != float64(2) || agg["procs_broken"] != float64(1) {
		t.Errorf("aggregate = %v, want 2 denied and 1 broken", agg)
	}
	if agg["error"] == nil {
		t.Fatal("owners.error is null, but the walk could not see three processes")
	}
	if !strings.Contains(agg["error"].(string), "could not see every process") {
		t.Errorf("owners.error = %q", agg["error"])
	}
}

func TestAnswerRolesFollowTheJudgement(t *testing.T) {
	tbl := tableFrom(t, lineFlockHeld, linePOSIXHeld, lineFlockWaiter)
	want := verdict.Want{Class: locks.ClassPOSIX, Access: locks.AccessWrite, Span: verdict.WholeFile()}
	answer := verdict.Judge(tbl, target, want)
	rep := Build(Input{Target: target, Table: tbl, TableSource: "fixture", Answer: &answer})

	if len(rep.Records) != 3 {
		t.Fatalf("records: got %d, want 3", len(rep.Records))
	}
	// A held flock does not refuse a byte-range request, and the report says so
	// by giving it a role of its own rather than dropping it.
	if rep.Records[0].Role != verdict.RoleOtherSpace {
		t.Errorf("the held flock has role %q, want %q", rep.Records[0].Role, verdict.RoleOtherSpace)
	}
	if rep.Records[1].Role != verdict.RoleConflict {
		t.Errorf("the held POSIX lock has role %q, want %q", rep.Records[1].Role, verdict.RoleConflict)
	}
	// The waiter shares its class and range with the holder, so position is the
	// only thing that separates them; collapsing them would erase the queue.
	if rep.Records[2].Role != verdict.RoleWaiter {
		t.Errorf("the third record has role %q, want %q", rep.Records[2].Role, verdict.RoleWaiter)
	}
}

func TestProbeAbsentAndSkippedAreDifferent(t *testing.T) {
	absent := child(t, object(t, Build(Input{Target: target})), "probe")
	if absent["attempted"] != false || absent["attempts"] != nil || absent["skipped"] != nil {
		t.Errorf("probe = %v, want attempted false with everything else null", absent)
	}

	skipped := &probe.Evidence{Skipped: "the answer is unknown"}
	skippedJSON := child(t, object(t, Build(Input{Target: target, Probe: skipped})), "probe")
	if skippedJSON["attempted"] != false {
		t.Errorf("a skipped probe claimed attempted: %v", skippedJSON["attempted"])
	}
	if skippedJSON["skipped"] != "the answer is unknown" {
		t.Errorf("probe.skipped = %v, want the reason it was not attempted", skippedJSON["skipped"])
	}
	if skippedJSON["attempts"] != nil {
		t.Errorf("probe.attempts = %v, want null when nothing was asked", skippedJSON["attempts"])
	}
}

func TestProbeAttemptsCarryOutcomeAndSideEffect(t *testing.T) {
	ev := &probe.Evidence{
		Intent: probe.Intent{Class: locks.ClassPOSIX, Access: locks.AccessWrite, EndIsEOF: true},
		Attempts: []probe.Attempt{
			{Mechanism: probe.MechPOSIX, Intent: probe.Intent{Class: locks.ClassPOSIX, Access: locks.AccessWrite, EndIsEOF: true},
				Outcome: probe.Refused, Called: true, Code: "EAGAIN"},
			{Mechanism: probe.MechOFD, Intent: probe.Intent{Class: locks.ClassPOSIX, Access: locks.AccessWrite, EndIsEOF: true},
				Outcome: probe.Unproven, Reason: "the call was refused for another reason"},
		},
	}
	got := child(t, object(t, Build(Input{Target: target, Probe: ev})), "probe")
	attempts := got["attempts"].([]any)
	if got["attempted"] != true || len(attempts) != 2 {
		t.Fatalf("probe = %v, want two attempts", got)
	}
	first := attempts[0].(map[string]any)
	if first["outcome"] != "refused" || first["errno"] != "EAGAIN" || first["called"] != true {
		t.Errorf("first attempt = %v", first)
	}
	second := attempts[1].(map[string]any)
	if second["outcome"] != "no evidence" {
		t.Errorf("second outcome = %v, want \"no evidence\" so it is never read as a refusal", second["outcome"])
	}
	if got["side_effect"] == nil {
		t.Error("side_effect is null, but one attempt reached the kernel")
	}
}

func TestUnknownFilesystemHasNullNameAndMagic(t *testing.T) {
	rep := Build(Input{Target: target, Filesystem: fsinfo.Failed(errors.New("statfs: permission denied"))})
	m := object(t, rep)
	fs := child(t, m, "filesystem")
	if fs["name"] != nil {
		t.Errorf("filesystem.name is %v, want null when statfs failed", fs["name"])
	}
	if fs["magic"] != nil {
		t.Errorf("filesystem.magic is %v, want null when statfs failed", fs["magic"])
	}
	if fs["known"] != false || fs["problem"] == nil {
		t.Errorf("filesystem = %v, want known false with a problem sentence", fs)
	}
	if fs["class"] != "unverified" {
		t.Errorf("filesystem.class = %v, want unverified", fs["class"])
	}
}

// An unrecognised magic is a number the tool can print; it is not a name, and it
// must not become a null either.
func TestUnknownMagicIsReportedAsItsNumber(t *testing.T) {
	fs := fsinfo.Classify(0x1234abcd)
	m := object(t, Build(Input{Target: target, Filesystem: fs}))
	got := child(t, m, "filesystem")
	if got["magic"] != float64(0x1234abcd) {
		t.Errorf("magic = %v, want the hex value read as a number", got["magic"])
	}
	if got["name"] != "0x1234abcd" {
		t.Errorf("name = %v, want the hex spelling of the same number", got["name"])
	}
}
