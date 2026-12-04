//go:build linux

package fsinfo

import "syscall"

// Lookup reads the filesystem type of the filesystem that holds path.
//
// It returns an answer instead of an error on purpose. "The type could not be
// read" is one of the three classes, and a caller forced to handle an error
// here would be tempted to carry on with the local rules — which is the failure
// this package exists to prevent.
func Lookup(path string) Info {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return Failed(err)
	}
	return Classify(int64(st.Type))
}
