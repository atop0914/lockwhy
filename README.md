# lockwhy

Explain a file lock: which lock space it lives in, which process holds it, and
which bytes it covers — read from the only place that knows, the kernel's own
lock table.

```
$ lockwhy /var/lib/app/db.lock
/var/lib/app/db.lock  (device 0:127, inode 524609)
  FLOCK   WRITE pid 77             0..EOF
  FLOCK   WRITE pid 81             0..EOF  (waiter, queued behind #14)
  2 record(s): 1 holding, 1 waiting
```

A lock nobody owns is said plainly, because that is a real answer and not a gap:

```
  OFDLCK  READ  no owning process 1073741826..1073742335
```

## Why this exists

`lsof` answers "who has this file open". It does not answer "who holds the lock,
of which kind, on which bytes", which is the question you actually have when
`flock` returns `resource temporarily unavailable`.

`/proc/locks` has the answer in a form nobody can read at 2am:

```
15: FLOCK  ADVISORY  WRITE 791 00:81:524949 0 EOF
15: -> FLOCK ADVISORY WRITE 798 00:81:524949 0 EOF
```

Two lines share an id because one is the holder and one is the waiter queued
behind it. The device is hexadecimal, split across two fields that mean nothing
without knowing how `dev_t` is encoded. The length is the word `EOF`. And a lock
that belongs to an open file description rather than to a process is printed
with pid `-1`, which looks like missing data and is not.

## The rule most advice gets wrong

**On a local Linux filesystem, `flock()` and `fcntl()` locks on the same file do
not conflict.** They live in separate lock spaces. A program that "holds the
lock" with `flock` will not stop a program that locks the same file with
`fcntl`/`F_SETLK`.

`OFD` locks (`F_OFD_SETLK`) are the exception: they share a lock space with
POSIX byte-range locks, so those two do conflict, while `flock` stays out of the
way.

This project does not take that on trust. `TestFlockAndPOSIXAreSeparateLockSpaces`
takes a real `flock` in a helper process, takes a real POSIX write lock in the
test process, and asserts that both records appear on the same inode in the
kernel's table. If a kernel or a filesystem ever changes the rule, that test
fails instead of the tool quietly giving the wrong answer.

## Install

```
go install github.com/atop0914/lockwhy/cmd/lockwhy@latest
```

No third-party modules. On anything other than Linux the binary builds and then
refuses with a non-zero exit: there is no portable lock table, and an empty one
would be indistinguishable from "nothing is locked".

## Status

Day 1 of 12. It reads and reports. It does not yet judge whether a lock will
block *you* — that needs the lock-space rules and the byte-range algebra, and
both arrive with their own tests. Until then the output is what the kernel said,
with the fields decoded and the words spelled out.

See `docs/design.md` for the measurements this is built on, and for what the
tool deliberately refuses to do.

## Exit codes

| code | meaning |
|---|---|
| 0 | the table was read and the records for this file were reported |
| 2 | usage: wrong arguments, or the path cannot be resolved |
| 3 | no answer: the table could not be read, or this platform has none |

Code 3 is the important one. A tool that exits 0 after failing to read the table
tells you a file is unlocked when it is not.
