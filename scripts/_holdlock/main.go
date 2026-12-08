// Command _holdlock takes a real lock on a file and holds it until its stdin
// closes. It exists for the README rehearsal: every claim in the README about a
// held lock has to be checked against a lock the kernel really holds, and a
// shell cannot take an fcntl lock.
//
// The directory is named with a leading underscore so that `go build ./...` and
// `go test ./...` never see it: this is a fixture, not part of the program, and
// the rehearsal compiles it by name.
//
// Usage:
//
//	_holdlock flock PATH
//	_holdlock posix PATH START LEN
//
// It prints "ready" on stdout once the lock is held, so a caller can wait for
// the lock rather than sleep and hope.
package main

import (
	"fmt"
	"io"
	"os"
	"syscall"
	"unsafe"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: _holdlock flock|posix PATH [START LEN]")
		os.Exit(2)
	}
	mode, path := os.Args[1], os.Args[2]
	// O_RDWR because a write lock needs a descriptor that could write, and
	// O_CREAT because the rehearsal names its fixtures before they exist.
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT, 0o600)
	if err != nil {
		fail("open %s: %v", path, err)
	}
	defer syscall.Close(fd)

	switch mode {
	case "flock":
		if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
			fail("flock: %v", err)
		}
	case "posix":
		start, length := int64(0), int64(0)
		if len(os.Args) < 5 {
			fail("posix needs START and LEN")
		}
		if _, err := fmt.Sscan(os.Args[3], &start); err != nil {
			fail("start %q: %v", os.Args[3], err)
		}
		if _, err := fmt.Sscan(os.Args[4], &length); err != nil {
			fail("length %q: %v", os.Args[4], err)
		}
		fl := syscall.Flock_t{
			Type:   syscall.F_WRLCK,
			Whence: io.SeekStart,
			Start:  start,
			Len:    length,
		}
		if err := syscall.FcntlFlock(uintptr(fd), syscall.F_SETLK, &fl); err != nil {
			fail("F_SETLK %d+%d: %v", start, length, err)
		}
	case "ofd":
		// An OFD lock is the same struct with F_OFD_SETLK, which the syscall
		// package does not name on amd64 (its value is 37 here; loong64 and the
		// other new ports number it 0x25 as well). See docs/design.md.
		const fOFDSetlk = 37
		fl := syscall.Flock_t{
			Type:   syscall.F_WRLCK,
			Whence: io.SeekStart,
			Start:  0,
			Len:    0,
		}
		if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), fOFDSetlk, uintptr(unsafe.Pointer(&fl))); errno != 0 {
			fail("F_OFD_SETLK: %v", errno)
		}
	default:
		fail("unknown mode %q", mode)
	}

	fmt.Println("ready")
	// The lock is released by closing the descriptor, which happens when this
	// process exits; waiting for stdin keeps it held without a sleep.
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "_holdlock: "+format+"\n", args...)
	os.Exit(1)
}
