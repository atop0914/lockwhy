package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/atop0914/lockwhy/internal/locks"
	"github.com/atop0914/lockwhy/internal/waitgraph"
)

// The table answers "who holds what". The queue answers the next question a
// stuck reader actually asks: who is ahead of me, and what is that process
// waiting for. Everything printed here comes from the same single table read
// the rest of the report used, so the chain and the records cannot disagree.
//
// Two words are deliberately absent: "deadlock" and "stuck". One read of one
// table draws one instant. It can show a closed loop; it cannot show how long
// the loop has existed, whether it will clear, or that the processes are
// waiting for nothing else. Users act on that difference by killing things.

// waitChains prints the queue on this file, if there is one. It reports whether
// anything was printed, because the "one instant" caveat is only worth a line
// when a queue was actually described.
func waitChains(p *printer, g waitgraph.Graph, dev locks.Dev, ino uint64, indent string) bool {
	queued := g.QueuedOn(dev, ino)
	if len(queued) == 0 {
		// No edge to draw is not a statement that nobody is waiting
		// elsewhere, and this report is about one file. Silent here, said in
		// docs/design.md 8.
		return false
	}
	for _, w := range queued {
		printChain(p, indent, g.Chain(w), "wait: ")
	}
	return true
}

// printQueueNote says where the caller's own request would land. It is only
// reached for a refusal, because a request the kernel grants immediately never
// joins a queue at all; telling a free request it is "behind" something would
// invent a delay that does not exist.
func printQueueNote(p *printer, g waitgraph.Graph, ahead []waitgraph.Wait, indent string) {
	p.printf("%squeue: %d request(s) are already queued on this lock; yours would join behind them\n",
		indent, len(ahead))
	for _, w := range ahead {
		printChain(p, indent, g.Chain(w), "wait: ")
	}
}

// printChain renders one walk. The first step describes the file the report is
// about; later steps can stand on another file, so they carry their own
// device:inode — an inode alone is only unique within one filesystem.
func printChain(p *printer, indent string, c waitgraph.Chain, label string) {
	if len(c.Steps) == 0 {
		return
	}
	for i, step := range c.Steps {
		line := stepLine(step, i > 0)
		if i == 0 {
			p.printf("%s%s%s\n", indent, label, line)
		} else {
			p.printf("%s  %s\n", indent, line)
		}
		if step.AlsoQueued > 0 {
			p.printf("%s    (this process is queued for %d more lock(s) that this chain does not follow)\n",
				indent, step.AlsoQueued)
		}
	}

	last := c.Steps[len(c.Steps)-1].Wait
	switch c.Stop {
	case waitgraph.StopHoldsOnly:
		p.printf("%s  pid %d holds it and is not queued for anything else in this table\n",
			indent, last.Holder.PID)
	case waitgraph.StopUnnamed:
		p.printf("%s  the lock is held by no process (an open file description), so no pid can be named\n",
			indent)
		p.printf("%s  for the holder and the queue ends there\n", indent)
	case waitgraph.StopIncomplete:
		printIncomplete(p, indent, last)
	case waitgraph.StopUnattributable:
		p.printf("%s  the queued request itself carries no process, so no pid can be named for it\n", indent)
	case waitgraph.StopSelfWait:
		p.printf("%s  self: pid %d is queued for a lock its own thread group holds (lock #%d)\n",
			indent, last.Waiter.PID, last.Waiter.WaitsOn)
		p.printf("%s  /proc/locks prints one pid per thread group, so this may be two threads of one\n", indent)
		p.printf("%s  process; if it is one thread, the request cannot be granted until that descriptor\n", indent)
		p.printf("%s  is released\n", indent)
	case waitgraph.StopCycle:
		p.printf("%s  loop: %s\n", indent, loopPath(c.CyclePIDs))
		p.printf("%s  each is waiting for a lock the other holds. As of this read none of these requests\n", indent)
		p.printf("%s  can be granted; one read says nothing about how long this has lasted, or how it ends\n", indent)
	case waitgraph.StopTruncated:
		p.printf("%s  the queue continues past %d hops; this chain is cut, not finished\n",
			indent, waitgraph.MaxChain)
	default:
		p.printf("%s  the queue could not be followed\n", indent)
	}
}

// printIncomplete explains exactly which of the three unreadable shapes stopped
// the walk. They are different holes and a reader chasing a lock needs to know
// which one they are looking at.
func printIncomplete(p *printer, indent string, w waitgraph.Wait) {
	switch w.Pairing {
	case waitgraph.NoHolder:
		p.printf("%s  no holding record for lock #%d is in this table, so what this request is queued\n",
			indent, w.Waiter.WaitsOn)
		p.printf("%s  behind is not visible here; \"no loop\" would say nothing about it\n", indent)
	case waitgraph.AmbiguousHolder:
		p.printf("%s  %d records claim lock #%d; this tool will not pick one, so the queue behind it\n",
			indent, w.Candidates, w.Waiter.WaitsOn)
		p.printf("%s  is not followed\n", indent)
	default:
		p.printf("%s  this record says it waits on lock #%d but carries lock #%d; that shape has not\n",
			indent, w.Waiter.WaitsOn, w.Waiter.ID)
		p.printf("%s  been measured, so no edge was drawn\n", indent)
	}
}

// stepLine describes one queue entry. The range is printed the way the kernel
// prints records, because it is a record being described, not a request.
func stepLine(step waitgraph.Step, later bool) string {
	w := step.Wait
	who := "pid " + strconv.Itoa(w.Waiter.PID)
	if w.Waiter.PID == locks.NoOwner {
		who = "a request with no owning process"
	}
	verb := "is queued for"
	if later {
		verb = "is itself queued for"
	}
	where := ""
	if later {
		where = fmt.Sprintf(" (%s:%d)", w.Waiter.Dev, w.Waiter.Inode)
	}
	return fmt.Sprintf("%s %s %s %s %s%s behind %s",
		who, verb, w.Waiter.Class, w.Waiter.Access, w.Waiter.Range(), where, targetOf(w))
}

// targetOf names the thing a request is queued behind. A record the walk could
// not pair is named as a lock, not as a process: inventing a pid here is how a
// tool sends someone to kill an innocent program.
func targetOf(w waitgraph.Wait) string {
	switch w.Pairing {
	case waitgraph.Paired:
		return "pid " + strconv.Itoa(w.Holder.PID)
	case waitgraph.PairedUnnamed:
		return "a lock with no owning process"
	default:
		return "lock #" + strconv.Itoa(w.Waiter.WaitsOn)
	}
}

// loopPath renders a closed loop so it reads in one direction: each pid is
// waiting for the next, and the first is repeated to close the ring.
func loopPath(pids []int) string {
	if len(pids) == 0 {
		return ""
	}
	parts := make([]string, 0, len(pids)+1)
	for _, pid := range pids {
		parts = append(parts, "pid "+strconv.Itoa(pid))
	}
	parts = append(parts, "pid "+strconv.Itoa(pids[0]))
	return strings.Join(parts, " -> ")
}

// anyFiniteRange reports whether a chain shows a record with a last byte, which
// is the case where the kernel's inclusive notation sits next to the request's
// half-open one and the legend is worth printing.
func anyFiniteRange(ws []waitgraph.Wait) bool {
	for _, w := range ws {
		if !w.Waiter.EndIsEOF {
			return true
		}
	}
	return false
}
