//go:build linux

package locks

import (
	"fmt"
	"os"
	"syscall"
)

// DefaultPath is where the kernel prints its advisory lock table.
const DefaultPath = "/proc/locks"

// System is the only part of this package that talks to the kernel. Upper
// layers take a *Table, so every judgement about a lock can be tested against a
// fixture without a filesystem.
type System struct {
	// TablePath overrides DefaultPath. Tests point it at a fixture.
	TablePath string
}

func (s System) path() string {
	if s.TablePath != "" {
		return s.TablePath
	}
	return DefaultPath
}

// Table reads the kernel's lock table. A read failure is returned as an error:
// callers must not turn it into "no locks".
func (s System) Table() (*Table, error) {
	p := s.path()
	f, err := os.Open(p)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", p, err)
	}
	defer func() { _ = f.Close() }()
	return Parse(p, f)
}

// Locate resolves a path to the device and inode the lock table keys on.
//
// It follows symlinks, because bind() and flock() do: a lock on a symlink is a
// lock on its target.
func (s System) Locate(path string) (Target, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return Target{}, fmt.Errorf("stat %s: %w", path, err)
	}
	if st.Ino == 0 {
		return Target{}, fmt.Errorf("stat %s: kernel reported inode 0", path)
	}
	return Target{
		Path:  path,
		Dev:   SplitDev(uint64(st.Dev)),
		Inode: uint64(st.Ino),
	}, nil
}

// SplitDev decodes a dev_t into the major:minor pair the kernel prints in its
// lock table.
//
// The standard library has no Major/Minor (those live in x/sys/unix), and this
// project keeps a hard zero-dependency promise, so the encoding is decoded
// here. The layout is glibc's gnu_dev_major/gnu_dev_minor: 8 bits of minor and
// 12 bits of major in the low word, with the overflow bits in the high word.
// TestSplitDevRoundTrips pins it.
//
// It is exported because attributing a lock to a process needs the same
// decoding: /proc/<pid>/fd entries are stat'ed and matched against the table by
// device and inode, and two decoders that drifted apart would quietly stop
// matching.
func SplitDev(dev uint64) Dev {
	major := uint32(dev>>8) & 0xfff
	major |= uint32(dev>>32) &^ 0xfff
	minor := uint32(dev) & 0xff
	minor |= uint32(dev>>12) &^ 0xff
	return Dev{Major: major, Minor: minor}
}

// makeDev is the inverse of SplitDev. It exists so the decoder can be tested as
// a round trip instead of against numbers copied from one machine.
func makeDev(major, minor uint32) uint64 {
	dev := uint64(minor&0xff) | uint64(major&0xfff)<<8
	dev |= uint64(minor&^0xff) << 12
	dev |= uint64(major&^0xfff) << 32
	return dev
}
