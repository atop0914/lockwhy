//go:build linux

package owner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"syscall"

	"github.com/atop0914/lockwhy/internal/locks"
)

// defaultProcRoot is where the kernel keeps the process table.
const defaultProcRoot = "/proc"

// System is the only implementation that talks to a kernel.
//
// Everything that decides what a name or a scan means lives in owner.go, so
// this file only reads: it opens no file the user asked about, so attributing a
// lock never changes the thing being measured.
type System struct {
	// ProcRoot overrides /proc. Tests point it at a fixture; nothing else
	// should, because a fixture procfs answers about processes that do not
	// exist.
	ProcRoot string
}

func (s System) root() string {
	if s.ProcRoot != "" {
		return s.ProcRoot
	}
	return defaultProcRoot
}

// PIDs lists the process directories visible here.
func (s System) PIDs() ([]int, error) {
	root := s.root()
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", root, err)
	}
	out := make([]int, 0, len(entries))
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			// thread-self, sys, and every other non-numeric entry.
			continue
		}
		if !e.IsDir() {
			continue
		}
		out = append(out, pid)
	}
	sort.Ints(out)
	return out, nil
}

// Comm reads the task name the kernel holds for a pid.
//
// A missing file is reported as fs.ErrNotExist and a permission problem as
// fs.ErrPermission, because the caller has to tell "this pid is gone" from
// "this pid would not tell us".
func (s System) Comm(pid int) (string, error) {
	p := filepath.Join(s.root(), strconv.Itoa(pid), "comm")
	b, err := os.ReadFile(p)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", p, err)
	}
	return string(b), nil
}

// FDs lists a process's descriptors and the file each one points at.
//
// A descriptor that disappears between the directory read and the stat is
// skipped rather than counted as a hole: a closed descriptor holds no lock, so
// it cannot be the one that matched. Any other failure is a hole, because the
// descriptor we could not resolve might be the target.
func (s System) FDs(pid int) ([]FD, error) {
	dir := filepath.Join(s.root(), strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}
	out := make([]FD, 0, len(entries))
	for _, e := range entries {
		num, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		fd := FD{Num: num}
		var st syscall.Stat_t
		// Stat follows the magic link into the file it points at, which is
		// what makes an unlinked-but-open file still matchable.
		if err := syscall.Stat(filepath.Join(dir, e.Name()), &st); err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EBADF) {
				// The descriptor was closed while the directory was being
				// walked. It points at nothing, so it cannot be the match.
				continue
			}
			fd.Err = err
		} else {
			fd.Dev = locks.SplitDev(uint64(st.Dev))
			fd.Inode = uint64(st.Ino)
		}
		out = append(out, fd)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Num < out[j].Num })
	return out, nil
}

// Namespace identifies the pid namespace this /proc belongs to.
func (s System) Namespace() (string, error) {
	p := filepath.Join(s.root(), "self", "ns", "pid")
	link, err := os.Readlink(p)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", p, err)
	}
	return link, nil
}
