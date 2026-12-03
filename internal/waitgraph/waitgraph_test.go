package waitgraph

import (
	"fmt"
	"strings"
	"testing"

	"github.com/atop0914/lockwhy/internal/locks"
	"github.com/atop0914/lockwhy/internal/verdict"
)

// fixture parses table text exactly the way the real reader does, so a fixture
// that this package accepts is a table the parser accepted too.
func fixture(t *testing.T, lines ...string) *locks.Table {
	t.Helper()
	tbl, err := locks.Parse("fixture", strings.NewReader(strings.Join(lines, "\n")+"\n"))
	if err != nil {
		t.Fatalf("fixture does not parse: %v", err)
	}
	return tbl
}

var (
	devA = locks.Dev{Major: 0, Minor: 129}
)

// The one convention this package rests on: a blocked record carries the id of
// the record it is queued behind, and that record's pid is the holder.
func TestWaiterIsPairedWithTheHolderOfItsID(t *testing.T) {
	tbl := fixture(t,
		"1: FLOCK  ADVISORY  WRITE 100 00:81:1000 0 EOF",
		"1: -> FLOCK  ADVISORY  WRITE 200 00:81:1000 0 EOF",
	)
	g := Build(tbl)
	if !g.Complete {
		t.Fatalf("a table with one resolved queue was called incomplete")
	}
	if len(g.Waits) != 1 {
		t.Fatalf("waits: got %d want 1", len(g.Waits))
	}
	w := g.Waits[0]
	if w.Pairing != Paired {
		t.Fatalf("pairing: got %v want Paired", w.Pairing)
	}
	if w.Holder.PID != 100 || w.Waiter.PID != 200 {
		t.Fatalf("edge is wrong: holder %d waiter %d", w.Holder.PID, w.Waiter.PID)
	}
	if w.Candidates != 1 {
		t.Fatalf("candidates: got %d want 1", w.Candidates)
	}
}

// A blocked record is not a holder, however many of them share an id. Making
// one the holder would turn "somebody is queued" into "somebody holds", which
// is the mistake the whole tool is arranged against.
func TestBlockedRecordsAreNeverHolders(t *testing.T) {
	tbl := fixture(t,
		"7: -> FLOCK  ADVISORY  WRITE 200 00:81:1000 0 EOF",
		"7: -> FLOCK  ADVISORY  WRITE 300 00:81:1000 0 EOF",
	)
	g := Build(tbl)
	if g.Complete {
		t.Fatalf("a queue with no visible holder was called complete")
	}
	if len(g.Waits) != 2 {
		t.Fatalf("waits: got %d want 2", len(g.Waits))
	}
	for i, w := range g.Waits {
		if w.Pairing != NoHolder {
			t.Fatalf("wait %d: pairing %v, want NoHolder", i, w.Pairing)
		}
		if w.Holder.ID != 0 || w.Holder.PID != 0 {
			t.Fatalf("wait %d invented a holder: id %d pid %d", i, w.Holder.ID, w.Holder.PID)
		}
	}
	for _, w := range g.Waits {
		if c := g.Chain(w); c.Stop != StopIncomplete {
			t.Fatalf("chain over a missing holder stopped with %v, want StopIncomplete", c.Stop)
		}
	}
}

// Two holding records with one id is not a shape the kernel produces. Picking
// either one would be a guess, and a guess here names the wrong process.
func TestAmbiguousHolderIsNotGuessed(t *testing.T) {
	tbl := fixture(t,
		"7: FLOCK  ADVISORY  WRITE 100 00:81:1000 0 EOF",
		"7: FLOCK  ADVISORY  WRITE 101 00:81:2000 0 EOF",
		"7: -> FLOCK  ADVISORY  WRITE 200 00:81:1000 0 EOF",
	)
	g := Build(tbl)
	if g.Complete {
		t.Fatalf("an ambiguous table was called complete")
	}
	w := g.Waits[0]
	if w.Pairing != AmbiguousHolder {
		t.Fatalf("pairing: got %v want AmbiguousHolder", w.Pairing)
	}
	if w.Candidates != 2 {
		t.Fatalf("candidates: got %d want 2", w.Candidates)
	}
	if w.Holder.PID != 0 {
		t.Fatalf("an ambiguous holder was chosen anyway: pid %d", w.Holder.PID)
	}
}

// An OFD holder has no pid. The queue ends there — but it ends at a lock
// somebody holds, so "no owning process" must not be dressed as a hole.
func TestUnnamedHolderEndsTheQueueWithoutInventingAPID(t *testing.T) {
	tbl := fixture(t,
		"3: OFDLCK  ADVISORY  WRITE -1 00:81:1000 0 9",
		"3: -> POSIX  ADVISORY  WRITE 200 00:81:1000 0 9",
	)
	g := Build(tbl)
	if !g.Complete {
		t.Fatalf("a queue ending at a named record was called incomplete")
	}
	w := g.Waits[0]
	if w.Pairing != PairedUnnamed {
		t.Fatalf("pairing: got %v want PairedUnnamed", w.Pairing)
	}
	if w.Holder.PID != locks.NoOwner {
		t.Fatalf("holder pid: got %d want %d", w.Holder.PID, locks.NoOwner)
	}
	c := g.Chain(w)
	if c.Stop != StopUnnamed {
		t.Fatalf("stop: got %v want StopUnnamed", c.Stop)
	}
	if got := c.PIDs(); len(got) != 1 || got[0] != 200 {
		t.Fatalf("chain pids: got %v want [200]", got)
	}
}

// The kernel prints the id of the record a request waits on; it always printed
// the same number as the record's own id. If that ever changes, the pairing is
// unmeasured and the graph says so instead of trusting one of the two numbers.
func TestDisagreeingIDsAreNotPaired(t *testing.T) {
	tbl := &locks.Table{
		Source: "synthetic",
		Lines:  2,
		Locks: []locks.Lock{
			{ID: 1, Class: locks.ClassFlock, Access: locks.AccessWrite, PID: 100, Dev: devA, Inode: 1000, EndIsEOF: true},
			{ID: 2, Blocked: true, WaitsOn: 1, Class: locks.ClassFlock, Access: locks.AccessWrite, PID: 200, Dev: devA, Inode: 1000, EndIsEOF: true},
		},
	}
	g := Build(tbl)
	if g.Complete {
		t.Fatalf("an unmeasured pairing shape was called complete")
	}
	if g.Waits[0].Pairing != Unpaired {
		t.Fatalf("pairing: got %v want Unpaired", g.Waits[0].Pairing)
	}
}

// One hop is not a loop. Reporting a cycle here would be the single most
// damaging false positive the tool could produce: users kill processes over it.
func TestOneHopIsNotALoop(t *testing.T) {
	tbl := fixture(t,
		"1: FLOCK  ADVISORY  WRITE 100 00:81:1000 0 EOF",
		"1: -> FLOCK  ADVISORY  WRITE 200 00:81:1000 0 EOF",
	)
	c := Build(tbl).Chain(Build(tbl).Waits[0])
	if c.Stop != StopHoldsOnly {
		t.Fatalf("stop: got %v want StopHoldsOnly", c.Stop)
	}
	if c.CyclePIDs != nil {
		t.Fatalf("a single hop produced cycle pids %v", c.CyclePIDs)
	}
	if len(c.Steps) != 1 {
		t.Fatalf("steps: got %d want 1", len(c.Steps))
	}
}

// Two files, two processes, each holding one and queued for the other. This is
// the shape a reader is actually looking for, and the report must be able to
// name the loop.
func TestTwoProcessLoopIsFound(t *testing.T) {
	tbl := fixture(t,
		"1: FLOCK  ADVISORY  WRITE 100 00:81:1000 0 EOF",
		"1: -> FLOCK  ADVISORY  WRITE 200 00:81:1000 0 EOF",
		"2: FLOCK  ADVISORY  WRITE 200 00:81:2000 0 EOF",
		"2: -> FLOCK  ADVISORY  WRITE 100 00:81:2000 0 EOF",
	)
	g := Build(tbl)
	if !g.Complete {
		t.Fatalf("a closed queue was called incomplete")
	}
	for i, w := range g.Waits {
		c := g.Chain(w)
		if c.Stop != StopCycle {
			t.Fatalf("walk %d from pid %d: stop %v, want StopCycle", i, w.Waiter.PID, c.Stop)
		}
		if len(c.CyclePIDs) != 2 || c.CyclePIDs[0] != 100 || c.CyclePIDs[1] != 200 {
			t.Fatalf("walk %d cycle pids: got %v want [100 200]", i, c.CyclePIDs)
		}
	}
}

// A process queued for two locks must not hide a loop reachable only through
// the second one. The walk prefers the branch that closes, and says how many
// branches it did not take.
func TestLoopThroughTheSecondLockIsStillFound(t *testing.T) {
	tbl := fixture(t,
		"1: FLOCK  ADVISORY  WRITE 100 00:81:1000 0 EOF",    // A holds f1
		"1: -> FLOCK  ADVISORY  WRITE 200 00:81:1000 0 EOF", // B queued on f1
		"5: FLOCK  ADVISORY  WRITE 300 00:81:3000 0 EOF",    // C holds f3
		"5: -> FLOCK  ADVISORY  WRITE 100 00:81:3000 0 EOF", // A queued on f3 (dead end)
		"9: FLOCK  ADVISORY  WRITE 200 00:81:2000 0 EOF",    // B holds f2
		"9: -> FLOCK  ADVISORY  WRITE 100 00:81:2000 0 EOF", // A queued on f2 (closes)
	)
	g := Build(tbl)
	var start Wait
	for _, w := range g.Waits {
		if w.Waiter.PID == 200 && w.Waiter.ID == 1 {
			start = w
		}
	}
	if start.Waiter.PID == 0 {
		t.Fatal("fixture did not produce the queue this test is about")
	}
	c := g.Chain(start)
	if c.Stop != StopCycle {
		t.Fatalf("stop: got %v want StopCycle; a loop through the second lock was missed", c.Stop)
	}
	if got := c.CyclePIDs; len(got) != 2 || got[0] != 100 || got[1] != 200 {
		t.Fatalf("cycle pids: got %v want [100 200]", got)
	}
	if len(c.Steps) < 2 || c.Steps[1].AlsoQueued != 1 {
		t.Fatalf("the skipped branch was not disclosed: %+v", c.Steps)
	}
}

// A thread group queued for a lock it holds itself is its own fact, not a loop
// of two processes. /proc/locks prints one pid per thread group, so this may be
// two threads — the report has to say so rather than declare a deadlock.
func TestSelfWaitIsItsOwnAnswer(t *testing.T) {
	tbl := fixture(t,
		"5: FLOCK  ADVISORY  WRITE 300 00:81:1000 0 EOF",
		"5: -> FLOCK  ADVISORY  WRITE 300 00:81:1000 0 EOF",
	)
	g := Build(tbl)
	if len(g.Waits) != 1 {
		t.Fatalf("waits: got %d want 1", len(g.Waits))
	}
	c := g.Chain(g.Waits[0])
	if c.Stop != StopSelfWait {
		t.Fatalf("stop: got %v want StopSelfWait", c.Stop)
	}
	if len(c.CyclePIDs) != 1 || c.CyclePIDs[0] != 300 {
		t.Fatalf("cycle pids: got %v want [300]", c.CyclePIDs)
	}
}

// A queue longer than the limit is cut and said to be cut. Silently printing
// the first sixteen hops would read as "the queue ends here".
func TestLongQueueIsTruncatedNotEnded(t *testing.T) {
	const hops = MaxChain + 4
	var lines []string
	for i := 0; i < hops+1; i++ {
		id := i + 1
		pid := 1000 + i
		lines = append(lines, lockLine(id, false, pid, 5000+i))
		if i > 0 {
			lines = append(lines, lockLine(id, true, pid-1, 5000+i))
		}
	}
	g := Build(fixture(t, lines...))
	var start Wait
	for _, w := range g.Waits {
		if w.Waiter.PID == 1000 {
			start = w
		}
	}
	c := g.Chain(start)
	if c.Stop != StopTruncated {
		t.Fatalf("stop: got %v want StopTruncated", c.Stop)
	}
	if len(c.Steps) != MaxChain {
		t.Fatalf("steps: got %d want %d", len(c.Steps), MaxChain)
	}
}

func lockLine(id int, blocked bool, pid, inode int) string {
	marker := ""
	if blocked {
		marker = "-> "
	}
	return fmt.Sprintf("%d: %sFLOCK  ADVISORY  WRITE %d 00:81:%d 0 EOF", id, marker, pid, inode)
}

// Nothing read is not nothing there: an unread table must not produce a graph
// that claims completeness.
func TestUnreadTableIsNotACompleteGraph(t *testing.T) {
	g := Build(nil)
	if g.Complete {
		t.Fatalf("a nil table produced a complete graph")
	}
	if len(g.Waits) != 0 {
		t.Fatalf("a nil table produced %d waits", len(g.Waits))
	}
	if q := g.QueuedOn(devA, 1000); len(q) != 0 {
		t.Fatalf("a nil table answered a queue question with %d waits", len(q))
	}
}

// Only requests queued on the very lock that refuses you, and only on bytes you
// asked for, are ahead of you. A neighbour on the same file is not.
func TestAheadOfIsNarrow(t *testing.T) {
	tbl := fixture(t,
		"1: POSIX  ADVISORY  WRITE 100 00:81:1000 0 9",      // holder [0,10)
		"1: -> POSIX  ADVISORY  WRITE 300 00:81:1000 0 4",   // queued [0,5) on the same lock
		"2: POSIX  ADVISORY  WRITE 101 00:81:1000 10 19",    // another holder [10,20)
		"2: -> POSIX  ADVISORY  WRITE 301 00:81:1000 10 19", // queued on the other lock
	)
	g := Build(tbl)
	holders := tbl.OnInode(devA, 1000)
	var first locks.Lock
	for _, h := range holders {
		if h.ID == 1 && !h.Blocked {
			first = h
		}
	}
	if first.ID == 0 {
		t.Fatal("fixture lost the first holder")
	}

	ahead := g.AheadOf([]locks.Lock{first}, verdict.Span{Start: 0, End: 10})
	if len(ahead) != 1 || ahead[0].Waiter.PID != 300 {
		t.Fatalf("ahead of [0,10): got %v, want only pid 300", pidsOf(ahead))
	}

	// [5,10) touches the same lock but not the bytes the request is queued
	// for: adjacent is not overlapping, and the queue is not ahead of it.
	if got := g.AheadOf([]locks.Lock{first}, verdict.Span{Start: 5, End: 10}); len(got) != 0 {
		t.Fatalf("a request on [5,10) was told to queue behind %v", pidsOf(got))
	}
	// A request refused by the second holder must not inherit the first
	// holder's queue.
	var second locks.Lock
	for _, h := range holders {
		if h.ID == 2 && !h.Blocked {
			second = h
		}
	}
	got := g.AheadOf([]locks.Lock{second}, verdict.Span{Start: 10, End: 20})
	if len(got) != 1 || got[0].Waiter.PID != 301 {
		t.Fatalf("ahead of the second lock: got %v, want only pid 301", pidsOf(got))
	}
}

// The queue is per lock record, not per file. A waiter queued on a different
// holder can have a range that overlaps yours and still not be ahead of you:
// when the record that refuses you is released, your bytes are granted whatever
// that other request is still waiting for.
func TestAheadOfIgnoresAnotherLockOnTheSameFile(t *testing.T) {
	tbl := fixture(t,
		"1: POSIX  ADVISORY  WRITE 100 00:81:1000 0 9",     // A holds [0,10)
		"2: POSIX  ADVISORY  WRITE 101 00:81:1000 20 29",   // B holds [20,30)
		"2: -> POSIX  ADVISORY  WRITE 300 00:81:1000 0 29", // C queued behind B for [0,30)
	)
	g := Build(tbl)
	byID := map[int]locks.Lock{}
	for _, lk := range tbl.OnInode(devA, 1000) {
		if !lk.Blocked {
			byID[lk.ID] = lk
		}
	}
	if len(byID) != 2 {
		t.Fatalf("fixture has %d holders, want 2", len(byID))
	}

	// Refused by A only: C's range overlaps, C's queue does not.
	if got := g.AheadOf([]locks.Lock{byID[1]}, verdict.Span{Start: 0, End: 10}); len(got) != 0 {
		t.Fatalf("a request queued on another lock was put ahead: %v", pidsOf(got))
	}
	// The same waiter is ahead of a request refused by the lock it is actually
	// queued on. Without this the assertion above would also pass on an
	// implementation that never finds anything.
	got := g.AheadOf([]locks.Lock{byID[2]}, verdict.Span{Start: 0, End: 30})
	if len(got) != 1 || got[0].Waiter.PID != 300 {
		t.Fatalf("ahead of the lock it is queued on: got %v want [300]", pidsOf(got))
	}
}

func pidsOf(ws []Wait) []int {
	out := make([]int, len(ws))
	for i, w := range ws {
		out[i] = w.Waiter.PID
	}
	return out
}

// Two reads of the same state must print the same report; the queue on a file
// is ordered by pid, not by whatever order the kernel happened to use.
func TestQueuedOnIsOrdered(t *testing.T) {
	tbl := fixture(t,
		"1: FLOCK  ADVISORY  WRITE 100 00:81:1000 0 EOF",
		"1: -> FLOCK  ADVISORY  WRITE 300 00:81:1000 0 EOF",
		"1: -> FLOCK  ADVISORY  WRITE 200 00:81:1000 0 EOF",
	)
	q := Build(tbl).QueuedOn(devA, 1000)
	if got := pidsOf(q); len(got) != 2 || got[0] != 200 || got[1] != 300 {
		t.Fatalf("queue order: got %v want [200 300]", got)
	}
}
