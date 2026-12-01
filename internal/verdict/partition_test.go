package verdict

import (
	"testing"

	"github.com/atop0914/lockwhy/internal/locks"
)

const (
	holdA0to9   = `1: POSIX  ADVISORY  WRITE 791 00:81:524949 0 9`
	holdA10to19 = `2: POSIX  ADVISORY  WRITE 791 00:81:524949 10 19`
	holdB10to19 = `3: POSIX  ADVISORY  WRITE 793 00:81:524949 10 19`
	holdB20to29 = `4: POSIX  ADVISORY  WRITE 793 00:81:524949 20 29`
	holdOFDEOF  = `5: OFDLCK ADVISORY  WRITE -1 00:81:524949 0 EOF`
)

func TestPartitionSplitsTheRequest(t *testing.T) {
	tbl := mustParse(t, holdA0to9, holdB20to29)
	a := Judge(tbl, target(), wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:EOF"))
	if a.Kind != Blocked {
		t.Fatalf("fixture does not block: %v (%v)", a.Kind, a.Reasons)
	}

	refused, free, ok := a.Partition()
	if !ok {
		t.Fatalf("a blocked answer with %d record(s) would not split", len(a.By))
	}
	if len(refused) != 2 {
		t.Fatalf("got %d refused run(s), want 2: %v", len(refused), refused)
	}
	if !same(refused[0].Span, span(t, "0:10")) || len(refused[0].PIDs) != 1 || refused[0].PIDs[0] != 791 {
		t.Fatalf("first run: got %s by %v, want [0,10) by 791", refused[0].Span, refused[0].PIDs)
	}
	if !same(refused[1].Span, span(t, "20:30")) || len(refused[1].PIDs) != 1 || refused[1].PIDs[0] != 793 {
		t.Fatalf("second run: got %s by %v, want [20,30) by 793", refused[1].Span, refused[1].PIDs)
	}
	assertSpans(t, free, "10:20", "30:EOF")
	assertRunsAreSeparate(t, free)
}

// Two records held by one process describe one blocked stretch. Printing them
// apart would show a seam that is not free.
func TestPartitionJoinsRunsHeldByOneProcess(t *testing.T) {
	tbl := mustParse(t, holdA0to9, holdA10to19)
	a := Judge(tbl, target(), wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:EOF"))

	refused, free, ok := a.Partition()
	if !ok {
		t.Fatal("a blocked answer would not split")
	}
	if len(refused) != 1 || !same(refused[0].Span, span(t, "0:20")) {
		t.Fatalf("got %v, want one run of [0,20)", refused)
	}
	assertSpans(t, free, "20:EOF")
}

// The same two ranges held by two processes are not one run: joining them would
// attribute sixty bytes to a process that holds ten.
func TestPartitionKeepsDifferentHoldersApart(t *testing.T) {
	tbl := mustParse(t, holdA0to9, holdB10to19)
	a := Judge(tbl, target(), wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:EOF"))

	refused, _, ok := a.Partition()
	if !ok {
		t.Fatal("a blocked answer would not split")
	}
	if len(refused) != 2 {
		t.Fatalf("got %v, want two runs with different owners", refused)
	}
	if refused[0].PIDs[0] == refused[1].PIDs[0] {
		t.Fatalf("both runs were attributed to pid %d", refused[0].PIDs[0])
	}
}

// A lock with no owning process is a complete answer, not a gap: the report
// says "no owning process" rather than printing -1 as if it were a pid.
func TestPartitionNamesNoProcessForAnOFDLock(t *testing.T) {
	tbl := mustParse(t, holdOFDEOF)
	a := Judge(tbl, target(), wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:EOF"))

	refused, free, ok := a.Partition()
	if !ok {
		t.Fatal("a blocked answer would not split")
	}
	if len(refused) != 1 || len(refused[0].PIDs) != 0 {
		t.Fatalf("got %v, want one run with no pid", refused)
	}
	if !same(refused[0].Span, span(t, "0:EOF")) {
		t.Fatalf("got %s, want [0,EOF)", refused[0].Span)
	}
	if len(free) != 0 {
		t.Fatalf("nothing is free, yet %v was reported", free)
	}
}

// The request is what gets split, not the record. A whole-file lock against a
// ten-byte question refuses ten bytes, and saying otherwise would tell the
// reader the rest of the file is unavailable too.
func TestPartitionReportsTheRequestNotTheRecord(t *testing.T) {
	tbl := mustParse(t, holdOFDEOF)
	a := Judge(tbl, target(), wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:10"))

	refused, free, ok := a.Partition()
	if !ok {
		t.Fatal("a blocked answer would not split")
	}
	if len(refused) != 1 || !same(refused[0].Span, span(t, "0:10")) {
		t.Fatalf("got %v, want [0,10) — the request, clipped", refused)
	}
	if len(free) != 0 {
		t.Fatalf("the request is fully refused, yet %v was reported free", free)
	}
}

// Nothing is printed for a question that was not split. An empty free list
// beside a refusal reads as "nothing is left"; an empty blocked list beside one
// reads as "you can have it after all". Both are worse than silence.
func TestPartitionDeclinesWhenThereIsNothingToSplit(t *testing.T) {
	free := Judge(mustParse(t), target(), wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:EOF"))
	if free.Kind != Free {
		t.Fatalf("fixture is not free: %v", free.Kind)
	}
	if _, _, ok := free.Partition(); ok {
		t.Fatal("a free answer claimed a byte split")
	}

	unknown := Judge(nil, target(), wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:EOF"))
	if unknown.Kind != Unknown {
		t.Fatalf("fixture is not unknown: %v", unknown.Kind)
	}
	if _, _, ok := unknown.Partition(); ok {
		t.Fatal("an unknown answer claimed a byte split")
	}

	// A hand-built Blocked answer whose records do not touch the request is a
	// contradiction inside this package. Declining beats guessing which half to
	// believe.
	contradiction := Answer{
		Kind: Blocked,
		Want: wants(t, locks.ClassPOSIX, locks.AccessWrite, "100:200"),
		By:   mustParse(t, holdA0to9).OnInode(target().Dev, target().Inode),
	}
	if _, _, ok := contradiction.Partition(); ok {
		t.Fatal("a blocked answer with no overlapping record claimed a byte split")
	}
}
