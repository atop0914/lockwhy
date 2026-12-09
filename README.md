# lockwhy

Explain a file lock: which lock space it lives in, which process holds it, and
which bytes it covers — read from the only place that knows, the kernel's own
lock table.

```
$ lockwhy /var/lib/app/db.lock
/var/lib/app/db.lock  (device 0:127, inode 524609, ext)
  FLOCK   WRITE pid 77             0..EOF
  FLOCK   WRITE pid 81             0..EOF  (waiter, queued behind #14)
  2 record(s): 1 holding, 1 waiting
```

A lock nobody owns is said plainly, because that is a real answer and not a gap:

```
  OFDLCK  READ  no owning process 1073741826..1073742335
```

`-owners` also says *who*. It reads `/proc`, so it is off until asked:

```
$ lockwhy -want flock -owners db.lock
db.lock  (device 0:129, inode 527982, ext)
  want FLOCK WRITE [0,EOF)
  blocked: 1 FLOCK record(s) in the flock lock space conflict with [0,EOF)
    FLOCK   WRITE pid 216 (nginx)   0..EOF
```

For the lock with no owning process, the same flag answers the question left over
— which descriptors on this file exist — and keeps what that does not prove:

```
    OFDLCK  WRITE no owning process  0..EOF
      descriptors on this inode: pid 119 (python3) fd 4
      an OFD lock belongs to an open file description, and a description stays
      alive only while some descriptor references it
      so the holder is one of these, though this does not prove which
```

Ask whether a lock of yours would be granted, and the answer names the space it
had to look in:

```
$ lockwhy -want posix:write db.lock
db.lock  (device 0:129, inode 527982, ext)
  want POSIX WRITE [0,EOF)
  free: no record in the byte-range lock space conflicts with [0,EOF)
  ignored: 1 record sits in the other lock space (FLOCK); a flock and a byte-range lock do not conflict
```

That `free` is the point of the tool. A held `flock` does not stop your `fcntl`
lock, and saying otherwise sends people hunting for a process that cannot be the
cause.

When part of the request is refused, the report says which bytes, by whom, and
what is left. The free runs are written in the same notation `-span` takes, so
they can be pasted back:

```
$ lockwhy -want posix:write -span 0:EOF db.lock
db.lock  (device 0:129, inode 527982, ext)
  want POSIX WRITE [0,EOF)
  blocked: 2 POSIX or OFDLCK record(s) in the byte-range lock space conflict with [0,EOF)
    POSIX   WRITE pid 791            0..9
    POSIX   WRITE pid 794            20..29
  blocked on [0,10) by pid 791; blocked on [20,30) by pid 794; free on [10,20), [30,EOF)
```

A run belonging to a lock with no owning process says so instead of printing
`-1`. The line appears only when the split was actually computed: a free or
unknown answer grows no byte list.

The queue is followed, not just counted. A blocked record is queued behind the
record whose id it carries, and that record's owner is the process in front of
it — so the report names a process instead of a lock id:

```
$ lockwhy /var/lib/app/db.lock
/var/lib/app/db.lock  (device 0:127, inode 524609, ext)
  FLOCK   WRITE pid 77             0..EOF
  FLOCK   WRITE pid 81             0..EOF  (waiter, queued behind #14)
  2 record(s): 1 holding, 1 waiting
  wait: pid 81 is queued for FLOCK WRITE 0..EOF behind pid 77
    pid 77 holds it and is not queued for anything else in this table
  this is the wait graph at the moment the table was read; a queue can drain or form after it
```

When the queue closes on itself the report draws the loop, and then refuses to
call it a deadlock:

```
  wait: pid 81 is queued for FLOCK WRITE 0..EOF behind pid 77
    pid 77 is itself queued for FLOCK WRITE 0..EOF (0:127:524610) behind pid 81
    loop: pid 77 -> pid 81 -> pid 77
    each is waiting for a lock the other holds. As of this read none of these requests
    can be granted; one read says nothing about how long this has lasted, or how it ends
```

That refusal is the point. One read of one table shows an instant; it cannot
show how long a loop has existed or whether something is about to release. A
process queued for a lock it holds itself is reported as its own shape, because
the kernel prints one pid per thread group and that may be two threads.

Asking for a lock that is refused also tells you where you would land:

```
  queue: 1 request(s) are already queued on this lock; yours would join behind them
```

Only requests queued on the very lock that refuses you, on overlapping bytes,
count. A waiter on a neighbouring lock, a waiter on adjacent bytes, and a waiter
in the other lock space are all *not* ahead of you, and none of them is counted.

`-probe` stops inferring and asks. It opens the file, takes the lock you named,
and releases it straight away:

```
$ lockwhy -probe -want posix:write -span 10:20 db.lock
db.lock  (device 0:127, inode 552462, ext)
  want POSIX WRITE [10,20)
  free: no POSIX or OFDLCK record in the byte-range lock space conflicts with [10,20)
  ...
  confirmed: the kernel granted a real attempt, so this is a measurement and not only
             an inference from the table
  probe: F_SETLK write [10,20) at 12:44:46 → granted, then released
  probe: F_OFD_SETLK write [10,20) at 12:44:46 → granted, then released
  side effect: this process briefly held a write lock on [10,20) of this file and
             released it; nothing was written and no other process was signalled
```

Two things it will not do. It will not turn a `blocked` into a `free`: the kernel
grants a lock to the process that already holds it, so a granted trial beside a
record means you are probably the holder, and clearing the record would be the
one mistake this tool exists to prevent. And it will not count a failed attempt
as a refusal — if the file cannot be opened, or the kernel rejects the call
itself, the answer is "no evidence" and the verdict is left exactly as the table
gave it.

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
go install github.com/atop0914/lockwhy/cmd/lockwhy@v1.0.0
```

`@latest` follows the newest tag; `@v1.0.0` pins this release, and the examples
in this README are v1.0.0's output. Either way the binary can say what it is:

```
$ lockwhy version
lockwhy v1.0.0
```

That line comes from the tag rather than from a string in the source. A build
from a working tree says `(devel)` instead of claiming a release it is not,
because a version that cannot be established is not a version.

No third-party modules. On anything other than Linux the binary builds and then
refuses with a non-zero exit: there is no portable lock table, and an empty one
would be indistinguishable from "nothing is locked".

## Status

v1.0.0, released 2026-12-09; what each capability does not establish is written
next to it in `CHANGELOG.md`. It reads the table, answers whether a lock you are
about to take would be refused (in which lock space, by which records, on which
bytes), names the processes involved or says which of the three reasons stopped
it, and follows the queue behind a lock to say who is ahead and what they are
waiting for. Ranges are compared as half-open intervals (`-span 0:10` is ten
bytes) against records printed the way the kernel prints them, where the second
number is the last locked byte. A refused request is split into the runs that are
blocked, attributed to a process, and the runs that are still free.

The same question can be asked about a list of files from one reading of the
table (`-batch`), or polled until the answer changes (`-watch`), and both have
JSON where a document makes sense.

The report also names the filesystem it read, because the rules above were
measured on local Linux filesystems and do not hold everywhere:

```
$ lockwhy -want flock db.lock
db.lock  (device 0:111, inode 12666373952245374, v9fs)
  want FLOCK WRITE [0,EOF)
  unknown: this file is on v9fs, where flock and byte-range locks are one space: the kernel
           records a flock as a POSIX record, so the table cannot tell your flock from
           somebody's fcntl lock, and "free" is not an answer this tool will give here
```

That `unknown` is the tool working. On a filesystem that folds the two spaces
into one (9p, NFS), a held `flock` is printed as a POSIX record, so the table
alone would report no `FLOCK` line and call the file free while somebody holds
it. A `blocked` is never lowered, and on a measured filesystem nothing is added:
a caveat printed everywhere is a caveat printed nowhere.

With `-probe` it also puts the question to the kernel: the requested lock is
taken and released, and the report carries the mechanism, the instant, and the
side effect. A refusal there is the only thing that can move an answer, and it
moves it towards caution. It runs before the filesystem adjustment, so a
refused trial is never replaced by a softer sentence.

Ownership has three certainties and the report keeps them apart: a name that was
read, a name that was not (the process is gone, or its `/proc` entry is not
readable), and a walk of `/proc` that found descriptors, found none, or did not
finish. A pid is only comparable inside one pid namespace, so a table read via
`-tables` is reported with a note that the names came from this machine.

## Testing and fuzzing

```
make              # gofmt, vet, go test
make race         # the same under -race
make build-check  # the five release targets
make fuzz         # four fuzz targets, FUZZTIME=10s each (not in CI)
make readme       # run the commands in this file against real locks
make bench        # the numbers in docs/design.md section 14
```

`go test` runs everything a review can read: hand-written tables for the range
arithmetic, every pair of twenty ranges checked against a byte model, and the
seeds under `internal/locks/testdata/fuzz/` and `internal/verdict/testdata/fuzz/`.
`make fuzz` is a search, not a gate — a ten-second
search that finds nothing new is not a failure, and putting one in CI would teach
everyone to read it as one. It does check that the search started: `go test
-fuzz` prints an `execs:` line only after it ran.

The fuzz targets assert properties rather than examples: a failed parse leaves no
table, a successful one accounts for every line it consumed, and each record
re-parses from its own printed text. The arithmetic is checked against a bitmap
built from the documented rules, so the expected value is never computed by the
function under test.

Two gates keep this file honest. A test compares it with the repository in both
directions — every path it names must exist, every section number must keep its
number, and every flag must be both real and documented — and it fails closed:
an unreadable README or an empty `docs/` is an error, never "nothing to check".
`make readme` then runs the commands this file shows against real files and real
locks, and gates on their exit codes, because the codes are the contract and the
prose is not.

## Machine-readable output

`-json` writes one object to stdout and nothing else, so it can be piped
straight into a parser. The exit code is unchanged, and stderr still carries only
errors.

```
$ lockwhy -json -want posix:write -span 0:10 db.lock
{
  "schema_version": 1,
  "version": "v1.0.0",
  "kind": "blocked",
  "exit_code": 1,
  "target": { "path": "db.lock", "device": "0:129", "inode": 527982 },
  "filesystem": { "name": "xfs", "class": "measured", "magic": 1314018114, "known": true, "problem": null },
  "counts": { "records": 2, "holding": 1, "waiting": 1 },
  "want": { "class": "POSIX", "access": "WRITE", "span": "[0,10)", "start": 0, "end": 10, "end_is_eof": false },
  "records": [
    {
      "role": "conflict", "class": "POSIX", "access": "WRITE", "pid": 640,
      "start": 0, "end": 9, "end_is_eof": false, "range": "0..9"
    }
  ],
  "reasons": [ "blocked: 1 POSIX or OFDLCK record(s) in the byte-range lock space conflict with [0,10)" ]
}
```

The one rule that matters: a field that was **not measured is `null`**, and `0`
or `""` always means the run looked and found that value. A table that could not
be read gives

```json
"kind": "unknown", "counts": { "records": null, "holding": null, "waiting": null }
```

and never `"records": 0`, because that is what a parser would read as "unlocked".

Gate a script on the code, not on the prose:

```sh
lockwhy -json -want posix:write db.lock | jq -r .kind    # free | blocked | unknown
```

`jq` is not required and not assumed: the document is plain JSON, one object per
run. `docs/json-schema.md` lists every field and what `null` means for it; a test
compares that table with the struct tags in both directions, so neither can drift
alone.

Not yet: a change stream in JSON. `-watch` is refused with `-json` on purpose
(see below); a consumer that needs documents in a loop can run `-batch -json`
and compare the objects itself, which is a shape that already exists and is
versioned.

### A batch is one instant

`-batch` answers several paths from **one** reading of the table:

```
$ lockwhy -batch -want posix:write app.lock cache.lock missing.lock
app.lock  (device 0:129, inode 527982, overlayfs)
  want POSIX WRITE [0,EOF)
  blocked: 1 POSIX or OFDLCK record(s) in the byte-range lock space conflict with [0,EOF)
    POSIX   WRITE pid 640            0..EOF

cache.lock  (device 0:129, inode 527984, overlayfs)
  want POSIX WRITE [0,EOF)
  free: no record in the byte-range lock space conflicts with [0,EOF)

missing.lock
  unknown: this target was not looked up: stat missing.lock: no such file or directory

3 target(s): 1 blocked, 1 free, 1 unknown
```

That is not a loop over single runs. Asking one file at a time means every answer
comes from a different reading of the table, and answers taken at different
instants can be assembled into a state the machine was never in — "this one was
locked while that one was free" may never have been true. A batch reads once and
answers N times, and `internal/batch` has no way to read a table at all: the
guarantee is in its signature, and a test keeps it there.

Each segment stands alone, so `grep app.lock` gives a complete answer. A path
that cannot be resolved spoils only its own answer:

- alone, a path that cannot be resolved is a **usage error** (exit 2), because
  the only argument is a typo;
- in a batch it is an **unknown answer** (exit 3), because failing the whole
  invocation would throw away the answers for the files that did resolve.

The exit code is the worst answer in the batch: `unknown` outranks `blocked`,
which outranks `free`. One file the tool cannot speak about is a better reason to
stop than one file that is blocked.

With `-json`, a batch writes one object per line (NDJSON), each of them the same
document a single-target run writes, from the same builder — only the indentation
is dropped so that a line is a line:

```
$ lockwhy -batch -json -want posix:write app.lock cache.lock | jq -r .kind
blocked
free
```

## Watching

`-watch` polls and prints one line when an answer changes:

```
$ lockwhy -watch -want flock -interval 2s app.lock
2026-12-06T20:41:02+08:00  free     app.lock  (first observation)
2026-12-06T20:41:09+08:00  blocked  app.lock  (was free)
2026-12-06T20:41:31+08:00  free     app.lock  (was blocked)
```

Three things it says about itself, on stderr, before the first poll: it polls,
it re-reads the table every round, and a lock taken and released between two
rounds is never seen. The first line is the answer **as found** — a watch started
on a file that is already blocked would otherwise print nothing and look like a
watch on a file that is fine. After that, silence means the answer is unchanged;
an unchanged round prints nothing, which is the only reading silence can honestly
carry.

Every line carries the moment it was observed, because a line without one is read
as "now", and acting on a ten-minute-old change is the same mistake as acting on
no change at all.

`-interval` is the only knob: it sets the wait between polls and defaults to one
second. It is refused without `-watch`, because a polling period on a run that
never polls is a flag the user believes is doing something.

What it refuses, rather than accepting and ignoring:

| flag | why |
|---|---|
| `-json` | a stream of changes has no document schema yet; loop `-batch -json` instead |
| `-probe` | a trial lock every interval would lock the file being watched |
| `-owners` | a change line names an answer, not its holders |

See `docs/design.md` for the measurements this is built on, and for what the
tool deliberately refuses to do.

## Exit codes

| code | meaning |
|---|---|
| 0 | with `-want`: the lock would be granted. Without it: the table was read and reported |
| 1 | with `-want`: the lock would be refused |
| 2 | usage: wrong arguments, or (with a single target) the path cannot be resolved |
| 3 | no answer: the table could not be read, this platform has none, or the question cannot be judged |

Code 3 is the important one. A tool that exits 0 after failing to read the table
tells you a file is unlocked when it is not.

`-owners` never changes a code. It decorates an answer with who is involved, so a
blocked lock stays `1` whether the name was read, refused, or the walk of `/proc`
ran out of time.

`-probe` can change a code in one direction only: a table that said `free` and a
kernel that refuses the trial is a `1`. It can never turn a `1` into a `0`.

`-json` changes no code at all. It is another rendering of the same answer, and
the document repeats the code in `exit_code` so a captured object carries it.
