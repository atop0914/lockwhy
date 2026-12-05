package verdict

import "github.com/atop0914/lockwhy/internal/locks"

// Roles a record can play in one answer. They describe a table line, not a
// verdict: every record on the inode lands in exactly one of them.
const (
	// RoleListed is used when no question was asked. The record is on screen
	// because it names this inode, and nothing has been decided about it.
	RoleListed = "listed"
	// RoleConflict is a holder that would refuse the request.
	RoleConflict = "conflict"
	// RoleOtherSpace is a holder in the other lock space. It is reported
	// precisely because it does not refuse the request, which is the fact
	// most readers came for.
	RoleOtherSpace = "other-space"
	// RoleWaiter has not acquired its lock. It is never a holder.
	RoleWaiter = "waiter"
	// RoleLease is recognised and never interpreted.
	RoleLease = "lease"
	// RoleHolding is a holder in the request's own space that does not
	// conflict with it - a read lock against a read request, for instance.
	RoleHolding = "holding"
)

// Role names what this record did in this answer.
//
// It exists so that a renderer does not re-decide which set a record landed in.
// The sets are the ones Judge filled, and the mapping from a class to a lock
// space lives in exactly one place (spaceOf); a second copy in a report package
// would be a second rule, free to drift.
func (a Answer) Role(rec locks.Lock) string {
	if rec.Class == locks.ClassLease {
		// Checked before Blocked, because Judge files a lease as a lease
		// whether or not it is queued: nothing about it is interpreted.
		return RoleLease
	}
	if rec.Blocked {
		return RoleWaiter
	}
	if hasLine(a.By, rec) {
		return RoleConflict
	}
	if hasLine(a.Ignored, rec) {
		return RoleOtherSpace
	}
	return RoleHolding
}

func hasLine(set []locks.Lock, rec locks.Lock) bool {
	for _, s := range set {
		if s.LineNo == rec.LineNo {
			return true
		}
	}
	return false
}
