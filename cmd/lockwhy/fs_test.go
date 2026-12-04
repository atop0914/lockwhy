//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/atop0914/lockwhy/internal/fsinfo"
)

// filesystemDirs returns one directory per filesystem this machine can put a
// file on, so the same matrix runs everywhere it can actually run.
//
// /dev/shm is the plan's second filesystem (it is a tmpfs in the container).
// The working directory is here because on this machine it is a 9p mount --
// the only merged filesystem within reach -- and a branch that executes
// nowhere is a branch nobody has ever seen work. Each directory is created
// under a name the repository already ignores, and removed afterwards.
func filesystemDirs(t *testing.T) []string {
	t.Helper()
	dirs := []string{t.TempDir()}
	add := func(dir string, err error) {
		if err != nil {
			return
		}
		dirs = append(dirs, dir)
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
	}
	if st, err := os.Stat("/dev/shm"); err == nil && st.IsDir() {
		add(os.MkdirTemp("/dev/shm", "lockwhy"))
	}
	if wd, err := os.Getwd(); err == nil {
		cache := filepath.Join(wd, ".cache")
		if err := os.MkdirAll(cache, 0o755); err == nil {
			add(os.MkdirTemp(cache, "fsmatrix"))
		}
	}
	if len(dirs) < 2 {
		// Not a skip: the point of the test is comparing filesystems, and one
		// filesystem cannot answer the question it asks.
		t.Fatalf("only %d usable directory; this test compares filesystems", len(dirs))
	}
	return dirs
}

func fileIn(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "app.lock")
	if err := os.WriteFile(p, []byte("payload"), 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	return p
}

// The report has to name the filesystem it weighed, because the reader's next
// question is whether these rules apply to them. The name comes from the magic
// statfs reports, so this compares against statfs's own answer rather than
// against itself: the magic must agree exactly, and the name must agree with
// the name util-linux prints.
//
// One magic cannot satisfy the second check with a single word. ext2, ext3 and
// ext4 share 0xef53, so util-linux prints "ext2/ext3" while the report says
// "ext" -- see docs/design.md 9.1. The exception is written down here, as a
// list of names for that one magic, instead of loosening the comparison for
// every filesystem.
var sharedMagicAliases = map[int64][]string{
	0xef53: {"ext2/ext3", "ext4"}, // ext2/3/4 share one magic; a mount table says ext4
}

func TestReportNamesTheFilesystemItRead(t *testing.T) {
	statPath, statErr := exec.LookPath("stat")
	for _, dir := range filesystemDirs(t) {
		fs := fsinfo.Lookup(dir)
		p := fileIn(t, dir)

		code, out, errOut := runFor(t, p)
		if code != exitOK {
			t.Fatalf("%s: exit %d want %d (%q)", dir, code, exitOK, errOut)
		}
		if !strings.Contains(out, ", "+fs.Label()+")") {
			t.Fatalf("%s: the header does not name %q: %q", dir, fs.Label(), out)
		}

		if statErr != nil {
			// coreutils is not here; the statfs comparison above still ran.
			continue
		}
		raw, err := exec.Command(statPath, "-f", "-c", "%t %T", dir).Output()
		if err != nil {
			t.Fatalf("stat -f %s: %v", dir, err)
		}
		fields := strings.Fields(strings.TrimSpace(string(raw)))
		if len(fields) < 2 {
			t.Fatalf("stat -f %s printed %q", dir, raw)
		}
		magic, err := strconv.ParseUint(fields[0], 16, 64)
		if err != nil {
			t.Fatalf("stat -f %s printed magic %q: %v", dir, fields[0], err)
		}
		if int64(magic) != fs.Magic {
			t.Errorf("%s: report read magic 0x%x, stat -f says 0x%x", dir, fs.Magic, magic)
		}
		name := strings.Join(fields[1:], " ")
		if name == fs.Label() {
			continue
		}
		known := false
		for _, alias := range sharedMagicAliases[fs.Magic] {
			if alias == name {
				known = true
			}
		}
		if !known {
			t.Errorf("%s: report says %q, stat -f says %q", dir, fs.Label(), name)
		}
	}
}

// The matrix the plan asks for, run on every filesystem this machine has.
//
// The two spaces are separate only where that was measured. On a merged
// filesystem the kernel records a flock as a POSIX record, so the correct
// answer for a flock question is "unknown" -- never free, which is the whole
// reason this day exists.
func TestLockSpaceMatrixFollowsTheFilesystem(t *testing.T) {
	dirs := filesystemDirs(t)
	classes := map[fsinfo.Class]bool{}
	for i, dir := range dirs {
		fs := fsinfo.Lookup(dir)
		classes[fs.Class] = true
		t.Run(fmt.Sprintf("%s-%d", fs.Label(), i), func(t *testing.T) {
			// Both facts hold on every filesystem: a byte-range holder refuses
			// a byte-range request, and an OFD lock is in that same space.
			p := fileIn(t, dir)
			h := startHolder(t, p, "posix-write:0:10")
			func() {
				defer h.release()
				if code, out, _ := runFor(t, "-want", "posix:write", "-span", "0:10", p); code != exitBlocked {
					t.Fatalf("%s: POSIX vs a held POSIX lock: exit %d want %d (%q)", fs.Label(), code, exitBlocked, out)
				}
			}()

			p = fileIn(t, dir)
			ofd := startHolder(t, p, "ofd-write:0:0")
			func() {
				defer ofd.release()
				if code, out, _ := runFor(t, "-want", "posix:write", p); code != exitBlocked {
					t.Fatalf("%s: POSIX vs a held OFD lock: exit %d want %d (%q)", fs.Label(), code, exitBlocked, out)
				}
			}()

			p = fileIn(t, dir)
			flock := startHolder(t, p, "flock-ex")
			defer flock.release()

			switch fs.Class {
			case fsinfo.Measured:
				// The claim the tool is built on, measured on this very
				// filesystem: a held flock refuses a flock and not a
				// byte-range lock.
				if code, out, _ := runFor(t, "-want", "flock", p); code != exitBlocked {
					t.Fatalf("%s: flock vs a held flock: exit %d want %d (%q)", fs.Label(), code, exitBlocked, out)
				}
				code, out, _ := runFor(t, "-want", "posix:write", p)
				if code != exitOK {
					t.Fatalf("%s: POSIX vs a held flock: exit %d want %d (%q)", fs.Label(), code, exitOK, out)
				}
				if strings.Contains(out, "filesystem") || strings.Contains(out, "never measured") {
					t.Fatalf("%s: a measured filesystem grew a caveat: %q", fs.Label(), out)
				}
			case fsinfo.Merged:
				// Measured behaviour of a merged filesystem: the flock is
				// recorded in the byte-range space, so a POSIX question must
				// see it and a flock question must not answer free.
				if code, out, _ := runFor(t, "-want", "posix:write", p); code != exitBlocked {
					t.Fatalf("%s: POSIX vs a held flock on a merged filesystem: exit %d want %d (%q)",
						fs.Label(), code, exitBlocked, out)
				}
				code, out, _ := runFor(t, "-want", "flock", p)
				if code != exitUnknown {
					t.Fatalf("%s: flock vs a held flock on a merged filesystem: exit %d want %d (%q)",
						fs.Label(), code, exitUnknown, out)
				}
				if strings.Contains(out, "free:") {
					t.Fatalf("%s: a held flock was reported free: %q", fs.Label(), out)
				}
				if !strings.Contains(out, fs.Label()) {
					t.Fatalf("%s: the answer must name the filesystem: %q", fs.Label(), out)
				}
			default:
				// An unmeasured filesystem gets no free answer either; which
				// lock space a flock lands in there is not something this tool
				// has watched happen.
				code, out, _ := runFor(t, "-want", "flock", p)
				if code != exitUnknown {
					t.Fatalf("%s: flock on an unmeasured filesystem: exit %d want %d (%q)", fs.Label(), code, exitUnknown, out)
				}
				if strings.Contains(out, "free:") {
					t.Fatalf("%s: an unmeasured filesystem was called free: %q", fs.Label(), out)
				}
			}
		})
	}
	// At least one filesystem must have been measured, or this test never
	// exercised the claim the project is built on.
	if !classes[fsinfo.Measured] {
		t.Fatalf("no measured filesystem on this machine; the matrix proved nothing")
	}
	if len(classes) < 2 {
		t.Logf("every filesystem here is the same class; the merged and unmeasured branches were pinned by the verdict tests instead")
	}
}
