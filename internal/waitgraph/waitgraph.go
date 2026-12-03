// Package waitgraph turns one read of the lock table into the wait relation
// between processes: which request is queued behind which holder, and what that
// holder is itself queued for.
//
// The relation is not in the table as a column. It is one convention, measured
// here (docs/design.md 8): a blocked record carries the id of the record it is
// queued behind, and the holder of that id is the process it wants something
// from. Two measurements back that up: with `flock` and with `F_SETLKW`, the
// blocked line reprinted the holder's id, its class and its range, differing
// only in the pid.
//
// Everything in this package is a function of a parsed table. It opens no file,
// takes no lock, reads no clock: the answer describes the instant the table was
// read and nothing after it. A queue can drain a microsecond later, so nothing
// here says "deadlock" — the word is absent from this package on purpose.
package waitgraph

import (
	"sort"

	"github.com/atop0914/lockwhy/internal/locks"
	"github.com/atop0914/lockwhy/internal/verdict"
)

// MaxChain is how many hops a printed queue may have.
//
// A longer queue is cut and said to be cut rather than followed: the shape a
// reader needs (the process that holds and waits, or a closed loop) is within a
// few hops, and forty lines of pids help nobody.
const MaxChain = 16

// Pairing says how a blocked record was matched to the record it is queued
// behind. The zero value is Unresolved so that a Wait nobody built cannot be
// mistaken for a resolved edge.
type Pairing int

const (
	// Unresolved is the zero value: nothing was decided about this record.
	Unresolved Pairing = iota
	// Paired: exactly one record carries the waiter's id, it holds that id,
	// and the kernel named the process that holds it.
	Paired
	// PairedUnnamed: exactly one record carries the id, but the kernel named
	// no process for it. That is an OFD lock: the holder is an open file
	// description. The queue ends there, and no pid may be invented for it.
	PairedUnnamed
	// NoHolder: no holding record carries the id. The queue exists — this
	// record is proof of it — but what it is queued behind is not in the
	// table.
	NoHolder
	// AmbiguousHolder: more than one holding record carries the id. The kernel
	// does not produce this; a table that does is not interpreted.
	AmbiguousHolder
	// Unpaired: the record's own id and the id it says it waits on disagree.
	// The pairing convention itself is not what this code was built on, so
	// choosing either number would put an unmeasured edge in the graph.
	Unpaired
)

// Wait is one blocked record and the holder record it is queued behind.
type Wait struct {
	Waiter locks.Lock
	// Holder is set only for Paired and PairedUnnamed.
	Holder locks.Lock
	// Pairing says which of those cases this is.
	Pairing Pairing
	// Candidates is how many holding records carried the waiter's id: 0, 1, or
	// more than one. It is kept separately from Pairing so a report can say
	// "two records claim this id" instead of only "uninterpretable".
	Candidates int
}

// Resolved reports whether the waiter was matched with exactly one holder
// record, named or not.
func (w Wait) Resolved() bool {
	return w.Pairing == Paired || w.Pairing == PairedUnnamed
}

// Graph is the wait relation of one table read.
type Graph struct {
	// Waits holds one entry per blocked record, in the order the kernel
	// printed them.
	Waits []Wait
	// Complete reports whether every blocked record was matched with exactly
	// one holding record. False means edges are missing from this graph, and
	// "no loop was found" then says nothing about the machine.
	//
	// It deliberately says nothing about a waiter the kernel named no process
	// for: such a request is a source, never part of a loop, and it is
	// disclosed where it is followed (see StopUnattributable).
	Complete bool
}

// Build derives the wait relation from a parsed table.
//
// A nil table — one that could not be read — yields an incomplete graph with no
// waits, never an empty complete one: the difference between "nothing is
// waiting" and "nobody looked" is the difference this project exists to keep.
func Build(tbl *locks.Table) Graph {
	if tbl == nil {
		return Graph{Complete: false}
	}
	holders := make(map[int][]locks.Lock, len(tbl.Locks))
	for _, lk := range tbl.Locks {
		if lk.Blocked {
			continue
		}
		holders[lk.ID] = append(holders[lk.ID], lk)
	}

	g := Graph{Complete: true}
	for _, lk := range tbl.Locks {
		if !lk.Blocked {
			continue
		}
		cands := holders[lk.WaitsOn]
		w := Wait{Waiter: lk, Candidates: len(cands)}
		switch {
		case lk.WaitsOn != lk.ID:
			w.Pairing = Unpaired
			g.Complete = false
		case len(cands) == 0:
			w.Pairing = NoHolder
			g.Complete = false
		case len(cands) > 1:
			w.Pairing = AmbiguousHolder
			g.Complete = false
		case !cands[0].HasOwner():
			w.Pairing = PairedUnnamed
			w.Holder = cands[0]
		default:
			w.Pairing = Paired
			w.Holder = cands[0]
		}
		g.Waits = append(g.Waits, w)
	}
	return g
}

// QueuedOn returns the queued requests on one file, sorted by pid and then by
// lock id, so that two reads of the same state print the same report.
func (g Graph) QueuedOn(dev locks.Dev, ino uint64) []Wait {
	var out []Wait
	for _, w := range g.Waits {
		if w.Waiter.Dev == dev && w.Waiter.Inode == ino {
			out = append(out, w)
		}
	}
	sortWaits(out)
	return out
}

// AheadOf returns the queued requests that already sit on one of the records
// that would refuse a request for span.
//
// This is the only place the question "would I be first in line" is answered,
// and it is answered narrowly: the queued request must be queued on the very
// lock record that refuses the request (same id, hence the same space and the
// same inode) and its bytes must overlap. A request queued on a different lock
// — a different holder, even on the same file — would not be ahead of it, and
// counting it would overstate the queue.
func (g Graph) AheadOf(holders []locks.Lock, span verdict.Span) []Wait {
	if len(holders) == 0 {
		return nil
	}
	ids := make(map[int]bool, len(holders))
	for _, h := range holders {
		ids[h.ID] = true
	}
	var out []Wait
	for _, w := range g.Waits {
		if w.Pairing == Unpaired || !ids[w.Waiter.WaitsOn] {
			continue
		}
		if _, ok := verdict.Intersect(span, verdict.RecordSpan(w.Waiter)); !ok {
			continue
		}
		out = append(out, w)
	}
	sortWaits(out)
	return out
}

// StopReason says why a walk through the queue ended.
type StopReason int

const (
	// StopUnresolved is the zero value: the walk never ran.
	StopUnresolved StopReason = iota
	// StopHoldsOnly: the last process in the chain holds what the walk was
	// waiting for and is not queued for anything else in this table.
	StopHoldsOnly
	// StopUnnamed: the queue ends at a lock no process owns (an OFD lock).
	StopUnnamed
	// StopIncomplete: a hop could not be resolved — no holder record, several,
	// or a shape this code does not recognise. The chain stops, and the graph
	// is not complete.
	StopIncomplete
	// StopUnattributable: the queued request itself carries no process, so no
	// pid can be named for it and no queue can be followed out of it.
	StopUnattributable
	// StopSelfWait: the walk came back to the process it started from after
	// one hop, so one thread group is queued for a lock it holds itself.
	StopSelfWait
	// StopCycle: the walk closed on itself through two or more processes.
	StopCycle
	// StopTruncated: the queue is longer than MaxChain.
	StopTruncated
)

// Step is one hop of a chain: a process queued for a record.
type Step struct {
	Wait Wait
	// AlsoQueued is how many further records the same process is queued for
	// that this walk did not follow. Zero is the ordinary case; a non-zero
	// value means the printed chain is one of several possible paths.
	AlsoQueued int
}

// Chain is one walk from a queued request towards whatever it is waiting for.
type Chain struct {
	// Steps is the path, starting at the request the walk was asked about.
	Steps []Step
	Stop  StopReason
	// CyclePIDs is set for StopCycle: the processes in the loop, in the order
	// they wait for each other, rotated so the smallest pid is first. The first
	// pid is not repeated.
	CyclePIDs []int
}

// PIDs returns the processes the chain passes through, in order.
func (c Chain) PIDs() []int {
	out := make([]int, 0, len(c.Steps))
	for _, s := range c.Steps {
		out = append(out, s.Wait.Waiter.PID)
	}
	return out
}

// Chain follows the queue from one blocked request.
//
// One hop is followed per process: when a process is queued for several locks,
// the walk prefers the branch that closes a loop, because that is the answer a
// stuck reader is looking for, and otherwise takes the smallest lock id so the
// result is reproducible. The number of branches not taken is reported on the
// step, so a chain that is one of several paths says so.
func (g Graph) Chain(start Wait) Chain {
	c := Chain{Stop: StopUnresolved}
	seen := make(map[int]int) // pid -> index in the pid path
	var pids []int
	cur := start
	// branches carries the count of records the *next* step's process is
	// queued for beyond the one being followed. It belongs to that step, not
	// to the one this process is on.
	branches := 0
	for {
		step := Step{Wait: cur, AlsoQueued: branches}
		if !cur.Resolved() {
			c.Steps = append(c.Steps, step)
			c.Stop = StopIncomplete
			return c
		}
		pid := cur.Waiter.PID
		if pid == locks.NoOwner {
			// The queued request belongs to no process. It is still a real
			// queue — saying otherwise would hide it — but there is no pid to
			// follow, and none may be substituted.
			c.Steps = append(c.Steps, step)
			c.Stop = StopUnattributable
			return c
		}
		if idx, ok := seen[pid]; ok {
			// This process is already waiting further up the chain: the queue
			// closes here. Self-wait and a loop of two or more are different
			// facts and are named separately.
			loop := append([]int(nil), pids[idx:]...)
			if len(loop) == 1 {
				c.Stop = StopSelfWait
				c.CyclePIDs = loop
			} else {
				c.Stop = StopCycle
				c.CyclePIDs = rotateToSmallest(loop)
			}
			return c
		}
		seen[pid] = len(pids)
		pids = append(pids, pid)

		if cur.Pairing == PairedUnnamed {
			c.Steps = append(c.Steps, step)
			c.Stop = StopUnnamed
			return c
		}

		next, also, ok := g.nextFor(cur.Holder.PID)
		c.Steps = append(c.Steps, step)
		if !ok {
			c.Stop = StopHoldsOnly
			return c
		}
		if len(c.Steps) >= MaxChain {
			c.Stop = StopTruncated
			return c
		}
		branches = also
		cur = next
	}
}

// nextFor picks the record a process is queued for that the walk should follow.
func (g Graph) nextFor(pid int) (Wait, int, bool) {
	cands := g.queuedBy(pid)
	if len(cands) == 0 {
		return Wait{}, 0, false
	}
	return g.preferCycle(cands), len(cands) - 1, true
}

// queuedBy returns the records one process is queued for, in a fixed order.
func (g Graph) queuedBy(pid int) []Wait {
	var out []Wait
	for _, w := range g.Waits {
		if w.Waiter.PID == pid {
			out = append(out, w)
		}
	}
	sortWaits(out)
	return out
}

// preferCycle returns the first candidate that leads to a closed loop, or the
// first candidate when none does. Without this, a process queued on two locks
// would show whichever lock sorted first, and a loop reachable only through the
// other one would go unreported — silently, which is the one failure this
// project does not allow.
func (g Graph) preferCycle(cands []Wait) Wait {
	color := make(map[int]uint8)
	memo := make(map[int]bool)
	for _, w := range cands {
		if w.Pairing == Paired && w.Holder.HasOwner() && g.reachesCycle(w.Holder.PID, color, memo) {
			return w
		}
	}
	return cands[0]
}

// reachesCycle reports whether a closed loop is reachable from pid. Colours are
// white (unvisited), grey (on the current path) and black (finished); a step
// onto a grey node is the back edge that closes a loop.
func (g Graph) reachesCycle(pid int, color map[int]uint8, memo map[int]bool) bool {
	switch color[pid] {
	case 1:
		return true
	case 2:
		return memo[pid]
	}
	color[pid] = 1
	found := false
	for _, w := range g.queuedBy(pid) {
		if w.Pairing != Paired || !w.Holder.HasOwner() {
			continue
		}
		if g.reachesCycle(w.Holder.PID, color, memo) {
			found = true
			break
		}
	}
	color[pid] = 2
	memo[pid] = found
	return found
}

// sortWaits puts waits in an order that does not depend on map iteration or on
// which read produced the table.
func sortWaits(ws []Wait) {
	sort.SliceStable(ws, func(i, j int) bool {
		a, b := ws[i].Waiter, ws[j].Waiter
		if a.PID != b.PID {
			return a.PID < b.PID
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		if a.Inode != b.Inode {
			return a.Inode < b.Inode
		}
		return a.Start < b.Start
	})
}

// rotateToSmallest makes a loop print the same way whichever node it was
// entered from. Direction is preserved: each pid is still waiting for the next.
func rotateToSmallest(loop []int) []int {
	best := 0
	for i, pid := range loop {
		if pid < loop[best] {
			best = i
		}
	}
	out := make([]int, 0, len(loop))
	out = append(out, loop[best:]...)
	out = append(out, loop[:best]...)
	return out
}
