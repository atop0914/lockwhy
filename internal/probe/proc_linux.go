//go:build linux

package probe

import (
	"errors"
	"fmt"
	"io"
	"syscall"
	"time"

	"github.com/atop0914/lockwhy/internal/locks"
)

// fcntlOFDSetLK is F_OFD_SETLK. The standard library declares it only for
// loong64, s390x and riscv64, where it is 0x25; the command number does not
// depend on the architecture, so it is declared here for the platforms that
// lack it. A wrong value would come back as EINVAL, which this file classifies
// as "asked wrong" rather than as a conflict, so the mistake cannot be mistaken
// for a measurement.
const fcntlOFDSetLK = 0x25

// System takes trial locks.
//
// It is the only code in this program that changes a kernel object while
// answering a question, and it does so on the file the user named. Every exit
// path closes the descriptor, which is also what guarantees the lock cannot
// outlive the attempt: flock and OFD locks belong to the description, and a
// POSIX lock is dropped when any descriptor on the file is closed.
type System struct {
	// Path must be the file the report is about. A trial on another inode
	// would answer about that inode.
	Path string
	// Now is the clock, injectable so a captured report can be compared in a
	// test instead of being read for a timestamp.
	Now func() time.Time
}

// Try asks for the lock and gives it straight back.
func (s System) Try(m Mechanism, in Intent) Attempt {
	a := Attempt{Mechanism: m, Intent: in, Outcome: Unproven, At: clockOf(s.Now)}

	// A length of zero means "to the end of the file" to fcntl, so the
	// conversion has to happen once, here. A negative length is a real fcntl
	// feature that extends the range backwards from Start, so a request this
	// encoder cannot express must be refused rather than turned into a
	// question about different bytes.
	length, ok := lengthOf(in)
	if !ok {
		a.Reason = "the request does not describe a range this call can ask about"
		return a
	}

	flags := syscall.O_RDONLY
	if m != MechFlock && in.Access == locks.AccessWrite {
		// A write lock needs a descriptor open for writing. flock does not:
		// LOCK_EX on a read-only descriptor is legal, which is why a flock
		// trial still works on a file the user cannot write.
		flags = syscall.O_RDWR
	}
	fd, err := syscall.Open(s.Path, flags, 0)
	if err != nil {
		// The question never reached the kernel. This is the case that must
		// not be reported as a refusal: EACCES from open and EACCES from
		// fcntl mean different things, and only the second one is about
		// other holders.
		a.Reason = fmt.Sprintf("the file could not be opened for the attempt (%v)", err)
		return a
	}

	a.Called = true
	if err := takeLock(fd, m, in, length); err != nil {
		a.Code = errnoName(err)
		if isConflict(err) {
			a.Outcome = Refused
		} else {
			a.Reason = "the kernel rejected the call itself, so this says nothing about who holds a lock"
		}
		_ = syscall.Close(fd)
		return a
	}

	a.Outcome = Succeeded
	relErr := releaseLock(fd, m, in, length)
	if cerr := syscall.Close(fd); relErr == nil && cerr != nil {
		relErr = cerr
	}
	a.ReleaseErr = relErr
	return a
}

// lengthOf converts the half-open request into the length fcntl wants, where
// zero means "to the end of the file and any growth after it".
func lengthOf(in Intent) (int64, bool) {
	if in.EndIsEOF {
		return 0, true
	}
	if in.Start < 0 || in.End <= in.Start {
		return 0, false
	}
	return in.End - in.Start, true
}

func takeLock(fd int, m Mechanism, in Intent, length int64) error {
	if m == MechFlock {
		how := syscall.LOCK_SH
		if in.Access == locks.AccessWrite {
			how = syscall.LOCK_EX
		}
		return syscall.Flock(fd, how|syscall.LOCK_NB)
	}
	typ := int16(syscall.F_RDLCK)
	if in.Access == locks.AccessWrite {
		typ = int16(syscall.F_WRLCK)
	}
	return syscall.FcntlFlock(uintptr(fd), fcntlCommand(m), &syscall.Flock_t{
		Type:   typ,
		Whence: io.SeekStart,
		Start:  in.Start,
		Len:    length,
	})
}

func releaseLock(fd int, m Mechanism, in Intent, length int64) error {
	if m == MechFlock {
		return syscall.Flock(fd, syscall.LOCK_UN)
	}
	return syscall.FcntlFlock(uintptr(fd), fcntlCommand(m), &syscall.Flock_t{
		Type:   int16(syscall.F_UNLCK),
		Whence: io.SeekStart,
		Start:  in.Start,
		Len:    length,
	})
}

func fcntlCommand(m Mechanism) int {
	if m == MechOFD {
		return fcntlOFDSetLK
	}
	return syscall.F_SETLK
}

// isConflict reports whether an error from the locking call means "something is
// in the way".
//
// POSIX allows either EAGAIN or EACCES for that condition, and both arrive here
// only after a successful open, so neither can be a permission problem with the
// file. Everything else the call can return (EBADF for a descriptor that cannot
// carry the requested access, EINVAL for a command the kernel does not have,
// ENOLCK for an exhausted kernel) is a statement about the call, not about other
// holders, and must stay out of the verdict.
func isConflict(err error) bool {
	return errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EACCES)
}

// errnoName renders the symbol a reader can look up, falling back to the number
// so an errno this list has never seen still prints something actionable.
func errnoName(err error) string {
	var e syscall.Errno
	if !errors.As(err, &e) {
		return err.Error()
	}
	switch e {
	case syscall.EAGAIN:
		return "EAGAIN"
	case syscall.EACCES:
		return "EACCES"
	case syscall.EBADF:
		return "EBADF"
	case syscall.EINVAL:
		return "EINVAL"
	case syscall.ENOLCK:
		return "ENOLCK"
	case syscall.EPERM:
		return "EPERM"
	case syscall.EISDIR:
		return "EISDIR"
	case syscall.ENOENT:
		return "ENOENT"
	}
	return fmt.Sprintf("errno %d", int(e))
}
