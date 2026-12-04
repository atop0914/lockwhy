//go:build !linux

package fsinfo

import "runtime"

// Lookup exists on every platform so the CLI compiles everywhere. It can only
// refuse: statfs is a POSIX interface with a different struct on every system,
// and there is no lock table to apply the answer to off linux anyway.
func Lookup(string) Info { return Unsupported(runtime.GOOS) }
