//go:build linux

package fsinfo

import (
	"os"
	"syscall"
	"testing"
)

// Lookup must report what statfs actually said, not what the table would like
// it to be. The comparison makes its own Statfs call instead of going through
// Classify a second time, so a table entry that drifted from the kernel shows up
// here rather than at somebody's 2am investigation.
func TestLookupReportsTheMagicStatfsGave(t *testing.T) {
	dirs := []string{t.TempDir()}
	for _, extra := range []string{"/dev/shm", "."} {
		if st, err := os.Stat(extra); err == nil && st.IsDir() {
			dirs = append(dirs, extra)
		}
	}
	if len(dirs) < 2 {
		// Not a skip: the point of the test is comparing two filesystems, and
		// a machine with only one cannot answer the question it asks.
		t.Fatalf("only %d directory to compare; this test needs a second filesystem", len(dirs))
	}
	for _, dir := range dirs {
		var st syscall.Statfs_t
		if err := syscall.Statfs(dir, &st); err != nil {
			t.Fatalf("statfs %s: %v", dir, err)
		}
		got := Lookup(dir)
		if got.Magic != int64(st.Type) {
			t.Errorf("%s: Lookup read magic 0x%x, statfs said 0x%x", dir, got.Magic, int64(st.Type))
		}
		if !got.Known() {
			t.Errorf("%s: a readable directory must not report a problem: %q", dir, got.Problem)
		}
		if label := got.Label(); label == "" || label == "filesystem unknown" {
			t.Errorf("%s: no name for a filesystem that was read (%q)", dir, label)
		}
	}
}

// A path that does not exist has no filesystem, and the answer must not look
// like one that does.
func TestLookupOfAMissingPathCannotClaimAFilesystem(t *testing.T) {
	got := Lookup(t.TempDir() + "/absent")
	if got.Class != Unverified {
		t.Fatalf("class: got %s want unverified", got.Class)
	}
	if got.Known() {
		t.Fatalf("a failed statfs claims to be known: %+v", got)
	}
	if got.Label() != "filesystem unknown" {
		t.Fatalf("label: %q", got.Label())
	}
}
