//go:build !linux

package locks

// System exists on every platform so the CLI compiles everywhere, but it can
// only refuse. There is no portable lock table: the BSDs expose their own
// sysctls with different fields, and Windows byte-range locks live in a
// per-file structure with no enumerable table at all.
//
// Returning ErrUnsupported rather than an empty table is the whole point of
// this file. "I cannot look" and "nothing is locked" must never be the same
// answer.
type System struct {
	TablePath string
}

// Table always fails on this platform.
func (s System) Table() (*Table, error) { return nil, ErrUnsupported }

// Locate always fails on this platform.
func (s System) Locate(path string) (Target, error) { return Target{}, ErrUnsupported }
