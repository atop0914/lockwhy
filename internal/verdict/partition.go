package verdict

import (
	"sort"

	"github.com/atop0914/lockwhy/internal/locks"
)

// Refusal is one run of bytes in the request that a holder in the same lock
// space would refuse.
//
// The run is a byte range, not a record: two adjacent records held by the same
// process describe one blocked stretch of the file.
type Refusal struct {
	Span Span
	// PIDs names the processes the covering records were printed with, without
	// duplicates and in table order. An empty slice means every record covering
	// this run carried no owning process (an OFD lock), which is a complete
	// answer and not a gap.
	PIDs []int
}

// Partition splits the request into the bytes that would be refused and the
// bytes that would still be granted.
//
// ok is false unless the answer is Blocked and something in By actually
// overlaps the request. That is deliberate: an empty free list printed beside a
// question that was never split reads as "nothing is left", and an empty
// blocked list printed beside a refusal reads as "you can have it after all".
// A caller that gets ok == false must print nothing about bytes.
func (a Answer) Partition() (refused []Refusal, stillFree []Span, ok bool) {
	if a.Kind != Blocked || len(a.By) == 0 {
		return nil, nil, false
	}

	// Grouping is per process so a run can be attributed to a holder rather
	// than to "some record". Records the kernel printed without an owner share
	// the NoOwner key, which is the right grouping: they are one class of
	// holder, not one unknown process each.
	var order []int
	byPID := map[int][]Span{}
	var clamped []Span
	for _, rec := range a.By {
		inside, overlapped := Intersect(a.Want.Span, spanOf(rec))
		if !overlapped {
			continue
		}
		if _, seen := byPID[rec.PID]; !seen {
			order = append(order, rec.PID)
		}
		byPID[rec.PID] = append(byPID[rec.PID], inside)
		clamped = append(clamped, inside)
	}
	if len(clamped) == 0 {
		// Blocked, yet nothing kept in By touches the request. That is a
		// contradiction inside this package; picking whichever half is
		// convenient would publish a byte-level answer nobody computed.
		return nil, nil, false
	}

	for _, pid := range order {
		for _, s := range Merge(byPID[pid]) {
			r := Refusal{Span: s}
			if pid != locks.NoOwner {
				r.PIDs = []int{pid}
			}
			refused = append(refused, r)
		}
	}
	// Grouping by process can produce runs out of byte order; a report that
	// lists [20,30) before [0,10) makes a reader work out the file layout
	// themselves.
	sort.SliceStable(refused, func(i, j int) bool {
		if refused[i].Span.Start != refused[j].Span.Start {
			return refused[i].Span.Start < refused[j].Span.Start
		}
		return refused[i].Span.End < refused[j].Span.End
	})

	stillFree = Subtract(a.Want.Span, clamped...)
	return refused, stillFree, true
}
