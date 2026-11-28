package locks

import "errors"

// ErrUnsupported reports that this build cannot read a lock table at all.
//
// It is returned instead of an empty table on every platform where the kernel
// does not expose /proc/locks. An empty table would be indistinguishable from
// "nothing is locked", which is exactly the wrong answer for a tool whose job
// is to explain a refused lock.
var ErrUnsupported = errors.New("lock tables are only readable on linux")

// Target is a resolved file: what the path points at, in the terms the kernel
// prints in its lock table.
type Target struct {
	Path  string
	Dev   Dev
	Inode uint64
}
