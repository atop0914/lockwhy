package verdict

import (
	"strings"
	"testing"

	"github.com/atop0914/lockwhy/internal/locks"
)

// The fixtures are written in the kernel's own format and fed through the real
// parser, so a change to the table grammar breaks these tests instead of
// leaving them to assert against a struct that no longer matches the file.
const (
	flockWrite  = `1: FLOCK  ADVISORY  WRITE 791 00:81:524949 0 EOF`
	flockWaiter = `1: -> FLOCK  ADVISORY  WRITE 798 00:81:524949 0 EOF`
	posixW0to9  = `2: POSIX  ADVISORY  WRITE 792 00:81:524949 0 9`
	posixR0to9  = `3: POSIX  ADVISORY  READ 793 00:81:524949 0 9`
	posixW10EOF = `4: POSIX  ADVISORY  WRITE 794 00:81:524949 10 EOF`
	ofdW0to9    = `5: OFDLCK ADVISORY  WRITE -1 00:81:524949 0 9`
	leaseLine   = `6: LEASE  ACTIVE  READ 795 00:81:524949 0 EOF`
)

func mustParse(t *testing.T, lines ...string) *locks.Table {
	t.Helper()
	tbl, err := locks.Parse("fixture", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatalf("fixture does not parse: %v", err)
	}
	return tbl
}

func target() locks.Target {
	return locks.Target{Path: "/tmp/x", Dev: locks.Dev{Major: 0, Minor: 0x81}, Inode: 524949}
}

func span(t *testing.T, text string) Span {
	t.Helper()
	s, err := ParseSpan(text)
	if err != nil {
		t.Fatalf("ParseSpan(%q): %v", text, err)
	}
	return s
}

func wants(t *testing.T, class locks.Class, access locks.Access, rangeText string) Want {
	t.Helper()
	return Want{Class: class, Access: access, Span: span(t, rangeText)}
}

func hasReason(a Answer, sub string) bool {
	for _, r := range a.Reasons {
		if strings.Contains(r, sub) {
			return true
		}
	}
	return false
}

// The fact the whole tool exists for: a held flock does not refuse a byte-range
// lock, and a held byte-range lock does not refuse a flock. Anything that folds
// the three classes into one space fails here and nowhere else.
func TestFlockOnlyBlocksFlock(t *testing.T) {
	tbl := mustParse(t, flockWrite)

	blocked := Judge(tbl, target(), wants(t, locks.ClassFlock, locks.AccessWrite, "0:EOF"))
	if blocked.Kind != Blocked {
		t.Fatalf("flock vs flock: got %v want blocked (%v)", blocked.Kind, blocked.Reasons)
	}
	if len(blocked.By) != 1 || blocked.By[0].PID != 791 {
		t.Fatalf("the blocking record should be pid 791, got %+v", blocked.By)
	}

	free := Judge(tbl, target(), wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:EOF"))
	if free.Kind != Free {
		t.Fatalf("POSIX vs a held flock: got %v want free; "+
			"a flock and a byte-range lock are separate lock spaces (%v)", free.Kind, free.Reasons)
	}
	if len(free.By) != 0 {
		t.Fatalf("free verdict carried %d blockers", len(free.By))
	}
	if len(free.Ignored) != 1 {
		t.Fatalf("the flock record must be reported as ignored, got %d", len(free.Ignored))
	}
	if !hasReason(free, "do not conflict") {
		t.Fatalf("the report must say why the flock was ignored: %v", free.Reasons)
	}
}

func TestPOSIXAndOFDShareOneSpace(t *testing.T) {
	tbl := mustParse(t, ofdW0to9)

	got := Judge(tbl, target(), wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:10"))
	if got.Kind != Blocked {
		t.Fatalf("POSIX vs a held OFD write lock: got %v want blocked (%v)", got.Kind, got.Reasons)
	}
	if len(got.By) != 1 || got.By[0].Class != locks.ClassOFD {
		t.Fatalf("blocker should be the OFD record, got %+v", got.By)
	}
	if got.By[0].HasOwner() {
		t.Fatalf("an OFD lock has no pid; the report invented one: %d", got.By[0].PID)
	}

	// The same record must not touch the flock space.
	if other := Judge(tbl, target(), wants(t, locks.ClassFlock, locks.AccessWrite, "0:EOF")); other.Kind != Free {
		t.Fatalf("flock vs a held OFD lock: got %v want free", other.Kind)
	}
}

// The kernel prints a record's last byte, so a ten-byte lock at offset 0 is
// "0 9" and covers bytes 0 through 9. Getting this wrong by one byte reports
// byte 9 as free while a lock covers it.
func TestRangeBoundariesAreExact(t *testing.T) {
	tbl := mustParse(t, posixW0to9)

	cases := []struct {
		rangeText string
		want      Kind
		why       string
	}{
		{"0:10", Blocked, "the exact range that is held"},
		{"0:1", Blocked, "the first held byte"},
		{"9:10", Blocked, "byte 9 is the last byte the record covers"},
		{"10:20", Free, "adjacent: the range ends where the lock ends"},
		{"10:EOF", Free, "adjacent, open on the right"},
		{"5:20", Blocked, "overlaps the tail of the held range"},
	}
	for _, tc := range cases {
		got := Judge(tbl, target(), wants(t, locks.ClassPOSIX, locks.AccessWrite, tc.rangeText))
		if got.Kind != tc.want {
			t.Errorf("%s: got %v want %v (%v)", tc.rangeText, got.Kind, tc.want, got.Reasons)
		}
		if tc.want == Blocked && len(got.By) != 1 {
			t.Errorf("%s: expected exactly one blocker, got %d", tc.rangeText, len(got.By))
		}
	}
}

func TestReadDoesNotConflictWithRead(t *testing.T) {
	tbl := mustParse(t, posixR0to9)

	if got := Judge(tbl, target(), wants(t, locks.ClassPOSIX, locks.AccessRead, "0:10")); got.Kind != Free {
		t.Fatalf("read vs read: got %v want free (%v)", got.Kind, got.Reasons)
	}
	if got := Judge(tbl, target(), wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:10")); got.Kind != Blocked {
		t.Fatalf("write vs read: got %v want blocked", got.Kind)
	}
}

func TestHeldWriteBlocksRead(t *testing.T) {
	tbl := mustParse(t, posixW0to9)
	if got := Judge(tbl, target(), wants(t, locks.ClassPOSIX, locks.AccessRead, "0:10")); got.Kind != Blocked {
		t.Fatalf("read vs write: got %v want blocked (%v)", got.Kind, got.Reasons)
	}
}

// Inode numbers are only unique within a filesystem, so both halves of the key
// have to match. Either half alone would collect a stranger's lock.
func TestOnlyTheSameFileParticipates(t *testing.T) {
	cases := []struct {
		name string
		line string
	}{
		{"same device, other inode", strings.Replace(flockWrite, "524949", "524950", 1)},
		{"same inode, other device", strings.Replace(flockWrite, "00:81", "00:82", 1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tbl := mustParse(t, tc.line)
			got := Judge(tbl, target(), wants(t, locks.ClassFlock, locks.AccessWrite, "0:EOF"))
			if got.Kind != Free {
				t.Fatalf("got %v want free: a lock on another file was counted (%v)", got.Kind, got.Reasons)
			}
			if len(got.By) != 0 || len(got.Ignored) != 0 {
				t.Fatalf("records from another file leaked into the answer: %+v %+v", got.By, got.Ignored)
			}
		})
	}
}

func TestEOFIsOpenEnded(t *testing.T) {
	tbl := mustParse(t, posixW10EOF) // [10, EOF)

	cases := []struct {
		rangeText string
		want      Kind
	}{
		{"0:10", Free},    // stops exactly where the lock starts
		{"0:11", Blocked}, // reaches byte 10
		{"9:10", Free},    // byte 9 only; the lock starts at 10
		{"9:EOF", Blocked},
		{"10:EOF", Blocked},
		{"0:9", Free},
	}
	for _, tc := range cases {
		got := Judge(tbl, target(), wants(t, locks.ClassPOSIX, locks.AccessWrite, tc.rangeText))
		if got.Kind != tc.want {
			t.Errorf("%s: got %v want %v (%v)", tc.rangeText, got.Kind, tc.want, got.Reasons)
		}
	}
}

// A waiter has not acquired anything. Counting it as a holder would report a
// conflict that does not exist — but the holder it is queued behind does exist
// and must be the only named blocker.
func TestWaiterIsNotAHolder(t *testing.T) {
	tbl := mustParse(t, flockWrite, flockWaiter)

	got := Judge(tbl, target(), wants(t, locks.ClassFlock, locks.AccessWrite, "0:EOF"))
	if got.Kind != Blocked {
		t.Fatalf("got %v want blocked", got.Kind)
	}
	if len(got.By) != 1 || got.By[0].PID != 791 {
		t.Fatalf("the blocker must be the holder (791), got %+v", got.By)
	}
	if got.By[0].Blocked {
		t.Fatal("a waiter was named as a blocker")
	}
	if len(got.Waiters) != 1 || got.Waiters[0].PID != 798 {
		t.Fatalf("the waiter should be reported separately, got %+v", got.Waiters)
	}
	if !hasReason(got, "not counted") {
		t.Fatalf("the report must say waiters are not holders: %v", got.Reasons)
	}
}

// A queued request proves a holder exists. If it is not in the table the read
// is incomplete, and the honest answer is Unknown rather than free.
func TestWaiterWithoutItsHolderIsUnknown(t *testing.T) {
	tbl := mustParse(t, flockWaiter)
	got := Judge(tbl, target(), wants(t, locks.ClassFlock, locks.AccessWrite, "0:EOF"))
	if got.Kind != Unknown {
		t.Fatalf("got %v want unknown: a waiter with no visible holder means the read is incomplete", got.Kind)
	}
	if !hasReason(got, "incomplete") {
		t.Fatalf("the reason should say the read is incomplete: %v", got.Reasons)
	}
}

// The consistency check is per space. A queued flock must not stop the tool
// from answering a byte-range question, which the flock cannot affect.
func TestWaiterInTheOtherSpaceDoesNotPoisonTheAnswer(t *testing.T) {
	tbl := mustParse(t, flockWrite, flockWaiter)
	got := Judge(tbl, target(), wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:EOF"))
	if got.Kind != Free {
		t.Fatalf("got %v want free: a flock waiter is not evidence about the byte-range space (%v)",
			got.Kind, got.Reasons)
	}
}

func TestNoTableIsUnknown(t *testing.T) {
	got := Judge(nil, target(), wants(t, locks.ClassFlock, locks.AccessWrite, "0:EOF"))
	if got.Kind != Unknown {
		t.Fatalf("a table that was not read produced %v", got.Kind)
	}
	if len(got.By) != 0 {
		t.Fatalf("an unknown answer carried blockers: %+v", got.By)
	}
	if !hasReason(got, "not the same as") {
		t.Fatalf("the reason must separate 'not read' from 'no locks': %v", got.Reasons)
	}
}

// A table that was read and holds nothing is a real measurement, not a gap.
func TestEmptyTableIsFreeButSaysWhatItCovers(t *testing.T) {
	tbl := mustParse(t, "")
	got := Judge(tbl, target(), wants(t, locks.ClassFlock, locks.AccessWrite, "0:EOF"))
	if got.Kind != Free {
		t.Fatalf("got %v want free", got.Kind)
	}
	if !hasReason(got, "taken afterwards") {
		t.Fatalf("a free answer must say a later lock is not covered: %v", got.Reasons)
	}
}

func TestLeaseRequestIsNotAnswered(t *testing.T) {
	got := Judge(mustParse(t, flockWrite), target(), wants(t, locks.ClassLease, locks.AccessWrite, "0:EOF"))
	if got.Kind != Unknown {
		t.Fatalf("got %v want unknown: lease rules were never measured here", got.Kind)
	}
	if !hasReason(got, "unmeasured") {
		t.Fatalf("the reason should say the rules are unmeasured: %v", got.Reasons)
	}
}

// A lease record must neither block nor clear: this tool has no measured rule
// for leases, so the only honest thing is to mention it and leave the verdict
// to the classes it does understand.
func TestLeaseRecordIsNeitherConflictNorClear(t *testing.T) {
	tbl := mustParse(t, leaseLine)

	got := Judge(tbl, target(), wants(t, locks.ClassFlock, locks.AccessWrite, "0:EOF"))
	if got.Kind != Free {
		t.Fatalf("got %v want free (%v)", got.Kind, got.Reasons)
	}
	if len(got.By) != 0 {
		t.Fatalf("a lease was counted as a blocker: %+v", got.By)
	}
	if len(got.Leases) != 1 {
		t.Fatalf("the lease should still be reported, got %d", len(got.Leases))
	}
	if !hasReason(got, "LEASE") {
		t.Fatalf("the report must mention the lease it did not interpret: %v", got.Reasons)
	}
}

// Without a device the table cannot be matched: matching the inode alone would
// collect locks from unrelated filesystems.
func TestUnknownDeviceIsUnknownNotFree(t *testing.T) {
	tbl := mustParse(t, flockWrite)
	zero := locks.Target{Path: "/tmp/x", Inode: 524949}
	got := Judge(tbl, zero, wants(t, locks.ClassFlock, locks.AccessWrite, "0:EOF"))
	if got.Kind != Unknown {
		t.Fatalf("got %v want unknown", got.Kind)
	}
}

func TestValidateRejectsWhatTheKernelCannotBeAsked(t *testing.T) {
	cases := []struct {
		name string
		want Want
		sub  string
	}{
		{"unknown class", Want{Class: "SEMAPHORE", Access: locks.AccessWrite, Span: WholeFile()}, "unknown lock class"},
		{"rw is a state", Want{Class: locks.ClassPOSIX, Access: locks.AccessRW, Span: WholeFile()}, "not a request"},
		{"unknown access", Want{Class: locks.ClassPOSIX, Access: "EXCLUSIVE", Span: WholeFile()}, "unknown access"},
		{"empty access", Want{Class: locks.ClassPOSIX, Span: WholeFile()}, "unknown access"},
		{"negative start", Want{Class: locks.ClassPOSIX, Access: locks.AccessWrite, Span: Span{Start: -1, End: 10}}, "negative"},
		{"end before start", Want{Class: locks.ClassPOSIX, Access: locks.AccessWrite, Span: Span{Start: 10, End: 5}}, "before it starts"},
		{"zero length", Want{Class: locks.ClassPOSIX, Access: locks.AccessWrite, Span: Span{Start: 5, End: 5}}, "empty"},
		{"flock with a range", Want{Class: locks.ClassFlock, Access: locks.AccessWrite, Span: Span{Start: 0, End: 10}}, "whole file"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.want.Validate()
			if err == nil {
				t.Fatalf("%s was accepted", tc.name)
			}
			if !strings.Contains(err.Error(), tc.sub) {
				t.Fatalf("error %q does not mention %q", err, tc.sub)
			}
		})
	}
}

// A malformed request must never come back as Free, whatever else happens.
func TestMalformedRequestIsNeverFree(t *testing.T) {
	tbl := mustParse(t, "")
	bad := []Want{
		{Class: "SEMAPHORE", Access: locks.AccessWrite, Span: WholeFile()},
		{Class: locks.ClassPOSIX, Access: locks.AccessRW, Span: WholeFile()},
		{Class: locks.ClassPOSIX, Access: locks.AccessWrite, Span: Span{Start: 0, End: 0}},
	}
	for _, w := range bad {
		if got := Judge(tbl, target(), w); got.Kind != Unknown {
			t.Errorf("%+v produced %v", w, got.Kind)
		}
	}
}

func TestParseSpan(t *testing.T) {
	cases := []struct {
		in   string
		want Span
	}{
		{"0:10", Span{Start: 0, End: 10}},
		{"5:EOF", Span{Start: 5, EndIsEOF: true}},
		{"0:eof", Span{Start: 0, EndIsEOF: true}},
		{" 3 : 4 ", Span{Start: 3, End: 4}},
		{"0:0", Span{Start: 0, End: 0}}, // parseable; Validate rejects it
	}
	for _, tc := range cases {
		got, err := ParseSpan(tc.in)
		if err != nil {
			t.Fatalf("ParseSpan(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("ParseSpan(%q) = %+v want %+v", tc.in, got, tc.want)
		}
	}
	for _, bad := range []string{"", "10", "a:b", "0:", ":10"} {
		if got, err := ParseSpan(bad); err == nil {
			t.Errorf("ParseSpan(%q) accepted it as %+v", bad, got)
		}
	}
}

func TestSpanString(t *testing.T) {
	cases := []struct {
		span Span
		want string
	}{
		{WholeFile(), "[0,EOF)"},
		{Span{Start: 5, End: 10}, "[5,10)"},
		{Span{Start: 5, EndIsEOF: true}, "[5,EOF)"},
	}
	for _, tc := range cases {
		if got := tc.span.String(); got != tc.want {
			t.Errorf("got %q want %q", got, tc.want)
		}
	}
}
