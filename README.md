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

Ask whether a lock of yours would be granted, and the answer names the space it
had to look in:

```
$ lockwhy -want posix:write db.lock
db.lock  (device 0:129, inode 527982)
  want POSIX WRITE [0,EOF)
  free: no record in the byte-range lock space conflicts with [0,EOF)
  ignored: 1 record sits in the other lock space (FLOCK); a flock and a byte-range lock do not conflict
```

That `free` is the point of the tool. A held `flock` does not stop your `fcntl`
lock, and saying otherwise sends people hunting for a process that cannot be the
cause.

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

Day 2 of 12. It reads the table, and it answers whether a lock you are about to
take would be refused, in which lock space, by which records. Ranges are
compared as half-open intervals (`-span 0:10` is ten bytes) against records
printed the way the kernel prints them, where the second number is the last
locked byte.

Not yet: naming the holder's process and reverse-looking it by `fd`, byte-range
algebra beyond overlap, an opt-in probe, the wait-for graph, and per-filesystem
differences.

See `docs/design.md` for the measurements this is built on, and for what the
tool deliberately refuses to do.

## Exit codes

| code | meaning |
|---|---|
| 0 | with `-want`: the lock would be granted. Without it: the table was read and reported |
| 1 | with `-want`: the lock would be refused |
| 2 | usage: wrong arguments, or the path cannot be resolved |
| 3 | no answer: the table could not be read, this platform has none, or the question cannot be judged |

Code 3 is the important one. A tool that exits 0 after failing to read the table
tells you a file is unlocked when it is not.
