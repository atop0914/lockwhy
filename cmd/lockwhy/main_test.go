//go:build linux

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func runFor(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func tempFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "app.lock")
	if err := os.WriteFile(p, []byte("payload"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	return p
}

func TestNoArgumentsIsUsage(t *testing.T) {
	code, _, errOut := runFor(t)
	if code != exitUsage {
		t.Fatalf("exit: got %d want %d", code, exitUsage)
	}
	if !strings.Contains(errOut, "usage: lockwhy") {
		t.Fatalf("stderr misses usage: %q", errOut)
	}
}

func TestTwoPathsIsUsage(t *testing.T) {
	code, _, _ := runFor(t, "a", "b")
	if code != exitUsage {
		t.Fatalf("exit: got %d want %d", code, exitUsage)
	}
}

func TestMissingPathIsUsageNotUnknown(t *testing.T) {
	code, _, errOut := runFor(t, filepath.Join(t.TempDir(), "absent"))
	if code != exitUsage {
		t.Fatalf("exit: got %d want %d (a path that does not exist is a usage error)", code, exitUsage)
	}
	if !strings.Contains(errOut, "stat") {
		t.Fatalf("stderr should say what failed: %q", errOut)
	}
}

// An unreadable table must not become "no locks": that is the failure mode this
// whole project is arranged to avoid.
func TestUnreadableTableIsUnknown(t *testing.T) {
	p := tempFile(t)
	code, out, errOut := runFor(t, "-tables", filepath.Join(t.TempDir(), "absent"), p)
	if code != exitUnknown {
		t.Fatalf("exit: got %d want %d", code, exitUnknown)
	}
	if strings.Contains(out, "no records") {
		t.Fatalf("unreadable table was rendered as an unlocked file: %q", out)
	}
	if !strings.Contains(errOut, "not the same as") {
		t.Fatalf("stderr must separate the two answers: %q", errOut)
	}
}

func TestCorruptTableIsUnknown(t *testing.T) {
	p := tempFile(t)
	bad := filepath.Join(t.TempDir(), "locks")
	if err := os.WriteFile(bad, []byte("1: FUTURELOCK ADVISORY WRITE 1 00:81:5 0 EOF\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	code, _, errOut := runFor(t, "-tables", bad, p)
	if code != exitUnknown {
		t.Fatalf("exit: got %d want %d", code, exitUnknown)
	}
	if !strings.Contains(errOut, "unknown lock class") {
		t.Fatalf("stderr should name the reason: %q", errOut)
	}
}

func TestHeldLockIsReportedWithItsOwner(t *testing.T) {
	p := tempFile(t)
	fd, err := syscall.Open(p, syscall.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = syscall.Close(fd) }()
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("flock: %v", err)
	}

	code, out, errOut := runFor(t, p)
	if code != exitOK {
		t.Fatalf("exit: got %d want %d (stderr %q)", code, exitOK, errOut)
	}
	if !strings.Contains(out, "FLOCK") {
		t.Fatalf("output has no FLOCK record: %q", out)
	}
	if !strings.Contains(out, "pid "+strconv.Itoa(os.Getpid())) {
		t.Fatalf("output does not name this process as the owner: %q", out)
	}
	if !strings.Contains(out, "0..EOF") {
		t.Fatalf("output does not show the range: %q", out)
	}
	if strings.Contains(out, "no owning process") {
		t.Fatalf("a flock has a pid; the report claimed otherwise: %q", out)
	}
}

func TestUnlockedFileSaysWhatItDoesNotCover(t *testing.T) {
	p := tempFile(t)
	code, out, errOut := runFor(t, p)
	if code != exitOK {
		t.Fatalf("exit: got %d want %d (stderr %q)", code, exitOK, errOut)
	}
	if !strings.Contains(out, "no records") {
		t.Fatalf("output should say there are no records: %q", out)
	}
	if !strings.Contains(out, "taken afterwards") {
		t.Fatalf("output must say what a clean read does not cover: %q", out)
	}
}

func TestDevAndInodeAreShown(t *testing.T) {
	p := tempFile(t)
	_, out, _ := runFor(t, p)
	if !strings.Contains(out, "inode ") {
		t.Fatalf("output should name the inode the table is keyed on: %q", out)
	}
	if !strings.Contains(out, "device ") {
		t.Fatalf("output should name the device: %q", out)
	}
}
