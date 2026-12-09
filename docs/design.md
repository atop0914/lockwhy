# Design

What this tool is allowed to claim, and the measurements that set the limits.

## 1. The table is the only witness

The kernel keeps one advisory lock entry per held lock, keyed by device and
inode, and prints it in `/proc/locks`. Nothing else enumerates who holds what:
`lsof` lists open files, not locks, and a file description can be open without
holding anything.

Two properties of the printed form shape everything here:

- The key is **device + inode**, not a path. Inode numbers are only unique
  within a filesystem, so matching on the number alone collects locks from
  unrelated files. `Table.OnInode` compares both, and refuses a zero device
  rather than letting it match the anonymous device.
- A holder line and its waiters **share one id**. Collapsing by id would delete
  the waiter, which is the line that says someone is stuck.

## 2. Three facts, measured before any code was written

All three were produced in a `golang:1.25` container on overlayfs. They are
recorded with the observation, not with a citation, because two of them
contradict what is commonly written about them.

### 2.1 `flock` and POSIX locks do not conflict

A process held `LOCK_EX` with `flock`, then a second file descriptor on the same
file took `F_SETLK` with `F_WRLCK`. It succeeded, and the table showed both:

```
14: POSIX  ADVISORY  WRITE 791 00:81:524949 0 EOF
15: FLOCK  ADVISORY  WRITE 791 00:81:524949 0 EOF
```

The same process taking `flock` twice on the same file *does* conflict
(`resource temporarily unavailable`), so the fields are not being ignored.

**Consequence:** a report that says "a `flock` is held, so your `fcntl` lock
will fail" is wrong. The lock space has to be part of the answer.

### 2.2 OFD locks share a lock space with POSIX locks

With a POSIX write lock already held on `[0, EOF)`, `F_OFD_SETLK` on
`[100, 110)` of the same file failed with `resource temporarily unavailable`.
`OFDLCK` and `POSIX` records are therefore one space; `FLOCK` is the other.

**Consequence:** the two spaces are not "flock vs everything else". The model
needs three classes folded into two spaces:

| class | space |
|---|---|
| `FLOCK` | flock |
| `POSIX` | byte-range |
| `OFDLCK` | byte-range |

### 2.3 An OFD lock has no owning process

```
6: OFDLCK ADVISORY  READ -1 08:50:728082 1073741826 1073742335
```

`-1` is not a missing field. The lock belongs to an open file description, and
the kernel has no pid to name. It is also not recoverable by guessing: the
holder can only be found by scanning `/proc/*/fd` for an open description of
that inode, and that scan can be refused by permissions.

**Consequence:** "no owning process" is a complete answer and must be printed as
one. Substituting the reading process's pid, or a dash-means-unknown
placeholder, would invent a fact.

### 2.4 A lease cannot be measured here

`F_SETLEASE` returned `EINVAL` on overlayfs, so no `LEASE` line could be
captured. The parser therefore recognises the class name, does not interpret
its `Mode` field (which reads `ACTIVE`/`BREAKING` on kernels that print leases,
not `ADVISORY`/`MANDATORY`), and does not apply the field-count rule to it.

This is a recorded gap, not a guess: when a lease fixture can be captured, the
line shape gets pinned by a test and this section gets a fifth measurement.

## 3. Failure is the whole design

The tool's worst possible output is `free` when the truth is `unknown`. A user
who is told "nothing holds this file" stops looking, so every gap has to be
loud:

| situation | answer |
|---|---|
| table unreadable | error, exit 3 — never an empty table |
| a line does not parse | the whole table is refused — one lost line makes a held inode read as unlocked |
| trailing fields on a non-lease line | refused: a glued read (two records on one line) and a kernel that grew a column look the same, and absorbing them would hide a lost record |
| unknown class or access word | refused |
| pid below -1 | refused |
| platform without a table | `ErrUnsupported`, exit 3 |
| `end` before `start` | refused |
| `end` at the maximum offset without `EOF` | refused — the kernel prints `EOF` there, and the exclusive end would overflow |
| a pid the table named is not in `/proc` | two readings are printed (exited, or another pid namespace) — never "no holder" |
| a descriptor table could not be read | the walk is reported incomplete — never "nothing has it open" |

`Table.Known()` exists so a caller can distinguish "read an empty table" from
"read nothing". An empty read is not a clean bill of health.

## 4. Layers

```
cmd/lockwhy          argv, exit codes, text
internal/verdict     would this request be refused? pure, no OS calls
internal/probe
  probe.go           what one attempt established; pure, no syscalls
  proc_linux.go      the only place that takes a lock
  proc_other.go      compiles everywhere, refuses everywhere
internal/owner
  owner.go           who is this pid, and does it still have the file open?
                     pure, no OS calls
  proc_linux.go      the only place that reads /proc
  proc_other.go      compiles everywhere, refuses everywhere
internal/locks
  table.go           parse a table; pure, no OS calls, no syscall import
  proc_linux.go      the only place that touches the kernel: open, stat
  proc_other.go      compiles everywhere, refuses everywhere
```

`table.go` imports nothing from `syscall`, which is what lets every parsing and
filtering rule be tested against a fixture. The kernel-facing surface is
`System`, whose `TablePath` field points tests at fixture files.

`owner` follows the same split for the second question. `owner.go` decides what
a failed read means and can only do so through a `ProcFS` interface, so every
failure path — absent process, denied process, unresolvable descriptor, running
out of budget — is a table-driven test against a fake that fails on purpose.
`proc_linux.go` only lists and reads.

`verdict` takes a parsed table and answers a question about it. It opens
nothing, so its tests can be table-driven, and the tests that do use a real
kernel do so through the CLI, where a helper process holds a real lock.

`probe` follows the same split, with one difference that matters: it is the only
package that changes a kernel object. `probe.go` decides what an attempt
established and can only do so through an `Attempter` interface, so "the file
could not be opened", "the kernel rejected the call", "the kernel refused the
lock" and "the lock was taken and given back" are all table-driven tests.
`proc_linux.go` only makes the calls.

The device decoder is local (`splitDev`) because the standard library has no
`Major`/`Minor` and the project has a zero-dependency promise. It is pinned by a
round-trip property test rather than by numbers copied from one machine.

## 5. The lock-space verdict

### 5.1 Two spaces, three classes

| what the table calls it | which space it competes in |
|---|---|
| `FLOCK` | flock |
| `POSIX` | byte-range |
| `OFDLCK` | byte-range |
| `LEASE` | unmeasured — not judged |

A held `FLOCK` therefore leaves the byte-range answer alone, and a held
`POSIX` or `OFDLCK` record leaves the flock answer alone. Folding the three
classes into one space produces the popular but wrong sentence "your `fcntl`
lock will fail because something holds a `flock`". Section 2.1 is the
measurement; `TestFlockOnlyBlocksFlock` is the assertion; and the CLI test takes
a real flock in a helper process and requires the byte-range verdict to stay
free.

### 5.2 A range ends on its last byte, not after it

Measured 2026-11-29 with a POSIX write lock of length 10 at offset 0:

```
1: POSIX  ADVISORY  WRITE 57 00:7f:527704 0 9
```

The kernel prints `fl_end`, which is *inclusive*: the record covers bytes 0
through 9. Reading that `9` as an exclusive end shifts every overlap test by one
byte, and does it in the direction that reports a locked byte as free — asking
about `[9,10)` would come back free while a lock covers byte 9.

So the request is expressed half-open (`-span 0:10` is ten bytes) and converted
to the kernel's printed form in exactly one function. Two assertions keep it
honest:

- a fixture test pins the meaning of the field (`0 9` is ten bytes), and
- the CLI test holds a real `[0,10)` lock and requires `9:10` to be blocked and
  `10:20` to be free.

The parser refuses a printed end at the maximum offset, because the kernel
prints `EOF` for that and the conversion to an exclusive end would otherwise
overflow into a negative offset.

Adjacent ranges do not overlap: `[0,10)` and `[10,20)` are one file split in
two. Read-read is the only combination that does not conflict; a held write lock
refuses both readers and writers.

#### A length of zero means "to the end of the file"

`fcntl` reads `l_len == 0` as "from `l_start` to the end of the file, and to
whatever the file grows to afterwards". It is not an empty range, and it is not
a one-byte range.

So `-span 5:5` is rejected as a usage error instead of being rewritten to
`5:EOF`. Rewriting it would answer a different question than the one asked, and
the caller would never find out that their "select nothing" had been read as
"select everything from byte 5". The same reasoning applies one layer down: a
record whose printed end is the maximum offset is refused by the parser rather
than converted, because the kernel prints `EOF` for that case and the
conversion would overflow.

EOF is carried as +∞ through the range algebra rather than as a large number. A
`Span` with `EndIsEOF` set still has `End == 0`, and any function that reads that
zero as an offset turns "the whole file" into "one byte at the start" — the
direction that reports locked bytes as free.

### 5.3 What a verdict assumes, and what it therefore cannot say

- **Who is asking.** The answer is for a request from another process or
  another open file description. A process re-locking what it already holds is
  not refused, and no table says who will ask next. Every verdict says so.
- **One instant.** The table is read once. A lock taken afterwards is not in the
  answer, and a table that changes during the read could tear: a single read has
  no way to notice. That gap is recorded rather than papered over, and a
  double-read consistency check is a candidate for the watch work.
- **Nothing is probed.** No lock is taken to find out (that arrives, opt-in, in
  a later day), so the answer is what the table says and not what a `bind`-style
  experiment would prove.

### 5.4 Everything that cannot be judged becomes Unknown

| situation | answer |
|---|---|
| table was not read | `Unknown`, and the text says it is not "no locks" |
| the file's device could not be decoded | `Unknown` — matching the inode alone would collect strangers |
| the request is for a lease | `Unknown` — no lease could be captured here, so its rules are unmeasured |
| a waiter is queued with no visible holder in its space | `Unknown` — a queued request proves a holder exists, so the read is incomplete |
| the request itself is malformed | usage error, except when it reaches `Judge`, which answers `Unknown` |

The waiter rule is per space. A queued flock is not evidence about the
byte-range space, and a checker that mixed them would refuse to answer a
question the flock cannot affect.

Waiters are never counted as holders. They are printed separately, because "you
are queued behind #15" and "you hold #15" are different facts, and only the
second one refuses anybody.

### 5.5 Which bytes are in the way

"Blocked: 3 records conflict" answers a question nobody asked. The question is
which bytes of my request are refused, who refuses them, and what is left that I
can still have. Answering it needs set arithmetic over ranges, not a predicate.

Three functions, all pure, all in `internal/verdict/span.go`:

| function | meaning |
|---|---|
| `Intersect(a, b)` | the bytes two ranges share, or "none" |
| `Merge(spans)` | the same bytes, with runs that touch joined and empty ones dropped |
| `Subtract(base, cuts...)` | what is left of `base`, ascending and neither overlapping nor touching |

`overlap` — the predicate the verdict itself uses — is now defined as "Intersect
found something", so the adjacency rule has exactly one home.

Four decisions are worth recording, because each of them is a way to print a
false sentence:

- **Runs, not records.** A refused run is clipped to the request. A whole-file
  lock against a ten-byte question refuses ten bytes; printing the record's own
  range would tell the reader the rest of the file is unavailable too.
- **One process's touching records are one run; two processes' are not.** Merging
  across holders would attribute sixty bytes to a process that holds ten. The
  report therefore groups by the pid the kernel printed and joins only within a
  group, and the groups are re-sorted by offset so the line reads in file order.
- **An empty answer is an empty list, never a zero-length run.** `[10,10)` reads
  as a free byte, which is the opposite of what an empty result means. `Merge`
  and `Subtract` drop such ranges on sight, even though the parser cannot
  produce one: `Span` is exported.
- **Nothing is printed unless it was computed.** `Partition` returns `ok == false`
  for a free answer, an unknown answer, and for the self-contradictory case of a
  blocked answer whose records do not touch the request. The report prints no
  byte line at all in those cases. An empty free list beside a refusal reads as
  "nothing is left"; an empty blocked list reads as "you can have it after all".

The free runs are printed in the notation `-span` accepts, so they can be pasted
back:

```
blocked on [0,10) by pid 791; blocked on [20,30) by pid 794; free on [10,20), [30,EOF)
```

`TestFreeRunsCanBeAskedBack` holds two real locks, reads the runs out of the
rendered text rather than out of the numbers that produced them, and asks the
kernel about each one again. That is the assertion this section is worth having.

## 6. Who is pid 791

### 6.1 The name is a second read, taken later

`/proc/locks` prints a number, and two things follow from that:

- The number only means something **inside the pid namespace the table was read
  in**. A table captured in a container and read on the host names different
  processes, and nothing in the table records which namespace it came from.
- The read happens **after** the table was read. The process can exit in
  between, and then `/proc/<pid>` is simply not there.

So ownership is opt-in (`-owners`) and never presented as if it came from the
table. When the table came from `-tables`, the report says the names came from
this machine's `/proc` instead, because a captured record plus a local name is
exactly the combination that invents an owner.

### 6.2 Three certainties, and one contradiction

| what the second read found | what the report says |
|---|---|
| `comm` readable | the name, on the record line: `pid 791 (nginx)` |
| `/proc/<pid>` absent | both readings, spelled out: it exited after the table was read, or the pid belongs to another namespace |
| `comm` refused | that the name was not read — never an empty name or `?` |
| descriptor table readable, no descriptor on the inode | that the two witnesses disagree, with the rule that makes it a disagreement: a lock cannot outlive its descriptor |
| descriptor table refused | nothing at all: no claim was made, so there is nothing to qualify |

The last row is deliberate. A caveat printed on every unverified name would train
the reader to skip caveats, and the report never says the verification happened,
so silence is not a claim.

An empty task name is a real kernel answer and is stated as one: an empty pair of
parentheses would read as "no name" when the truth is "a name that happens to be
empty". A name that would break the line — a newline, a parenthesis — is printed
quoted, because replacing the offending bytes would print a name the kernel never
held.

`comm` is a label on a **thread**, and `/proc/<pid>/comm` is the thread group
leader's. A program may give every thread its own name, but the pid in the table
is the thread group, so the leader's name is the one that answers "which
process" — and a report that said "pid 791 (ioworker-3)" would be answering a
question the table did not ask. The label is what it is; nothing here pretends a
renamed worker thread is the process.

The same fact catches anything that *sets* a name. `prctl(PR_SET_NAME)` renames
the thread that calls it, and Go runs a goroutine wherever the scheduler likes,
so a test helper that renamed "itself" sometimes renamed a worker and left
`/proc/self/comm` reading the binary's name — measured here: from a worker
thread, prctl leaves `/proc/self/comm` at `pc3` while `/proc/thread-self/comm`
carries the new name. Writing `/proc/<pid>/task/<pid>/comm` names the leader
from any thread; the tests do that and read it back, so a name that did not
land is an error naming both values instead of an assertion failing somewhere
downstream.

### 6.3 For a lock with no process, the question changes

`-1` is a complete answer: no process owns this lock. What a reader then wants is
not a name but **which descriptors on this inode exist at all**, since an OFD lock
lives on an open file description and a description stays alive only while some
descriptor references it. That is a walk of `/proc`, not a lookup, and its result
has three shapes:

| walk result | what the report says |
|---|---|
| descriptors found, walk complete | the list, plus "the holder is one of these, though this does not prove which" — an open descriptor is where the lock lives, not proof that this descriptor holds it |
| descriptors found, walk incomplete | the same list, scoped: the holder is only among these if the gaps are empty |
| nothing found, walk complete | that no process in that namespace has the inode open, and that this **contradicts** a live OFD lock — the holder is outside the namespace or the table is stale. Two witnesses disagreeing is not a verdict |
| walk incomplete | that the lookup is incomplete, with the gaps counted, and that an incomplete lookup is not an empty one |

The third row is the one worth keeping: an OFD lock with no descriptor anywhere
visible cannot be silently reported as "nobody holds it", because the two
observations cannot both be true, and the tool does not get to pick which one to
believe.

### 6.4 A walk is bounded, and its bounds are holes

The walk has three budgets — processes, descriptors, and wall time (2 s) — because
`/proc` on a busy machine is unbounded work. Hitting any of them makes the result
`ScanIncomplete`, not `ScanNothing`: the processes it skipped are exactly the ones
that might hold the lock. The same applies to a descriptor that could not be
resolved.

Two things are deliberately *not* holes: a descriptor that was closed mid-walk,
and a process that exited mid-walk. Neither can be holding a live description —
an exited process has no descriptors left, and if it passed one on, the receiving
process is still in the walk. Counting them would mark almost every walk on a
busy machine incomplete, which is the fastest way to teach a reader to skip the
caveat. This was found by running the suite under load: the first version called
an exiting process a gap, and the report degraded to "incomplete" while nothing
was actually missing.

Permission, on the other hand, is a real hole and cannot be waved away: on a
machine with more than one user, a non-root walk is **always** incomplete,
because other users' descriptor tables are refused. The honest answer there is
"the holder is among these only if the gaps are empty", with the gaps counted —
157 processes and 40 descriptors on a stock CI runner, as measured. A tool that
printed "nothing found" in that situation would be reporting its own blind spot
as a fact.

### 6.5 What `-owners` never changes

The exit code. It is a decoration on an answer, not a second answer: a blocked
lock stays `1` whether the name was read, refused, or the walk ran out of time.
Measured: the same OFD lock reported as `pid 119 (holdofd) fd 4` when run as
root, and as "the descriptor lookup is incomplete … gaps: 5 process(es) could not
be read (permission denied)" when run as uid 65534, both exiting `1`.

## 7. Why a trial lock is the last step, and not the first

The table is a written record. It is written by the kernel, which is the only
party that knows, but it is still a record of what was true when it was read —
and the question a user has is about *now*. `-probe` closes that gap by asking
the kernel directly: it opens the file, requests the lock, and gives it back.

It is the last step because it is the only step with a cost. Everything before it
reads. A trial takes a real lock on the user's file, and on a file whose whole
purpose is to be locked by someone, that is not a detail. So it is opt-in, it is
printed, and it is bounded: one attempt per mechanism, released immediately,
never repeated inside a run.

### 7.1 What a trial establishes, and what it cannot

A granted trial establishes one thing: at that instant, that request — that
class, that access, that range — would have been granted. A refusal establishes
that something refused it.

Neither establishes **who**. A refusal is an errno; the kernel does not say which
record stopped it. That is why the table comes first: the trial is a second
witness to the answer the table gave, not a replacement for it, and both are
printed with their own timestamps so a reader can see which one is older.

### 7.2 Three outcomes, not two

Most of the work in `probe.go` is refusing to call things refusals.

Measured on `golang:1.25` / overlayfs, before this was written:

| call | result |
|---|---|
| `F_WRLCK` on a descriptor opened `O_RDONLY` | `EBADF` |
| `open(dir, O_RDWR)` then a write lock | `EISDIR`, from the open |
| `flock(LOCK_EX)` on a descriptor opened `O_RDONLY` | succeeds |

The first two are the same *shape* as a refusal — a syscall returned an errno
instead of taking a lock — and neither is about other holders. The second one is
the trap worth naming: `EACCES` from `open` means "this process may not ask", and
`EACCES` from `F_SETLK` means "a conflicting lock exists". One errno, two
meanings, decided by which call produced it. So the three outcomes are:

- **refused** — the lock call, after a successful open, returned `EAGAIN` or
  `EACCES`. Only this outcome prints "would block".
- **no evidence** — never put to the kernel (the open failed), or put and
  rejected for its own reasons (`EBADF`, `EINVAL`, `ENOLCK`). The errno is named
  and disclaimed in the same breath.
- **granted** — taken, released, and nothing left behind.

The third row of the table is why a flock trial opens the file read-only: a
`flock` trial asks a question that does not require write access, so asking it
must not fail because the user could not write.

### 7.3 The direction rule

An attempt may move a verdict towards caution and never away from it. `free` plus
a refusal becomes `blocked`, and the sentence carrying the verdict word is
replaced rather than left behind. `blocked` plus a success stays `blocked`.

This is not timidity, it is the measured behaviour of the kernel. With this
process holding a POSIX write lock on `[0,10)`:

| attempt | result |
|---|---|
| `F_SETLK` write `[0,10)` from another descriptor in the same process | succeeds |
| `F_OFD_SETLK` write `[0,10)` from a new file description | `EAGAIN` |

A process is never refused a POSIX lock it already holds. So a granted trial
beside a record is the normal appearance of *you are the holder* — the most
common reason someone asks this question — and treating it as a stale record
would clear the very answer that explains their problem. The report says the two
witnesses disagree and lets the reader weigh it.

The same rule is why the two mechanisms are both tried for a byte range. They ask
one space from two sides, so an agreement is stronger than either attempt, and a
disagreement — one granted, one refused — is exactly what self-holding looks like
from inside. The report says so instead of picking a winner.

One more thing the trial does not do: run when the answer is already `unknown`.
An unknown verdict exists because the context could not be established, and a
single successful attempt would publish "free" with every caveat that made it
unknown stripped away. The report says the flag was seen and why nothing was
tried, which is the difference between "not asked" and "asked and got no answer".

### 7.4 The lock must not outlive the answer

The release is explicit — `LOCK_UN`, `F_UNLCK`, `F_OFD_SETLK` with `F_UNLCK` —
and then the descriptor is closed, which is what actually guarantees it: a flock
and an OFD lock belong to the description, and a POSIX lock is dropped when any
descriptor on the file is closed. A release that fails is therefore a defect to
report, not a leak to fear, and it gets its own sentence.

Two assertions hold this, both against the kernel rather than a fake: the table
is read again after a trial and must contain no record for the inode, and a flock
trial is run twice in the same process — a `flock` taken twice by one process
does conflict, so a leak would show up as a refusal on the second run.

## 8. One table draws one instant's queue

The table says who holds what. The question a stuck reader has is a relation:
who is ahead of me, and what is that process waiting for. That relation is not
a column — it is one convention, and the whole section rests on having measured
it rather than assumed it.

### 8.1 The convention, measured

A blocked record carries the id of the record it is queued behind, not its own
fresh id. Measured twice, with different classes and real processes:

| holder line | blocked line |
|---|---|
| `36: FLOCK ADVISORY WRITE 8 00:81:553674 0 EOF` | `36: -> FLOCK ADVISORY WRITE 12 00:81:553674 0 EOF` |
| `14: POSIX ADVISORY WRITE 750 00:81:553681 0 9` | `14: -> POSIX ADVISORY WRITE 756 00:81:553681 0 9` |

Same id, same class, same access, same range; the pid changes and is the
*waiter's*. So the edge is: waiter record → the holding record with the same id.
Nothing else is needed, and nothing else may be used: pairing by inode would
join two different queues on one file, and pairing by pid would make every
process its own predecessor.

The parser already refuses to trust this blindly. `WaitsOn` is stored apart from
`ID` so that a kernel which starts printing a different number shows up as a
mismatch. When it does, this layer draws no edge at all: an unmeasured shape
becomes `Unpaired` and the graph is incomplete, because choosing either number
would publish an edge nobody observed.

### 8.2 A node is a record, not an (id, pid)

The plan for this section said to key nodes on `Lock.ID` + `Lock.PID`. A
measurement killed that: two descriptors of the same file in one process, first
`flock` taken, second `flock` blocking —

```
1: FLOCK  ADVISORY  WRITE 786 00:81:554078 0 EOF
1: -> FLOCK  ADVISORY  WRITE 786 00:81:554078 0 EOF
```

Same id, same pid, two lines, and *this* is the case the feature exists to
report. Keyed on (id, pid) the holder and its waiter collapse into one node and
the self-wait disappears into a self-loop on an otherwise ordinary record.
Nodes are keyed by their position in the table instead, and the walk reports the
self-wait as its own outcome rather than as a loop of two.

It also settles what "process" means here: `/proc/locks` prints one pid per
thread group. A self-wait may be two threads, one of which holds the descriptor
the other is blocked on, in which case nothing is stuck. The report says so;
calling it a deadlock would be a guess dressed as a finding.

### 8.3 Four holes, four names

Every one of these could be filled by guessing, and each guess names the wrong
process:

| shape | name | what the report says |
|---|---|---|
| no holding record with that id | `NoHolder` | the queue is invisible; "no loop" says nothing about it |
| more than one | `AmbiguousHolder` | two records claim the id; neither is chosen |
| id ≠ the id it waits on | `Unpaired` | the convention changed; no edge drawn |
| holder named no process (OFD) | `PairedUnnamed` | the queue ends at an open file description |

`Graph.Complete` is true only when every blocked record was paired with exactly
one holding record. It is false for a nil table too: a table that was not read
must not produce a graph that claims to have looked.

### 8.4 A loop is not a deadlock

The walk reports `pid 285 -> pid 290 -> pid 285` and then says: as of this read
none of these requests can be granted, and one read says nothing about how long
this has lasted or how it ends. The word "deadlock" does not appear in the
package, the report, or the tests — a test asserts its absence from real output.

The distinction is not pedantry. At that instant the loop is real and neither
request can be granted: each is blocked, and each holds what the other needs.
What a single read cannot show is duration, whether a third party is about to
release something, or whether one of the processes is about to time out. Users
act on that difference by killing things, so the report states the instant and
declines the diagnosis.

Two smaller consequences of the same rule:

- A process queued for several locks is followed down one branch: the branch
  that closes a loop if any does, otherwise the smallest lock id. The count of
  branches not taken is printed on the step. Without the cycle preference, a
  loop reachable only through the second lock would be sorted away silently.
- A queue longer than sixteen hops is cut and said to be cut. Printing sixteen
  hops and stopping would read as "the queue ends here".

### 8.5 Empty, and what empty means

No queue section is printed when the file has no blocked record. That is not a
claim that nobody is waiting anywhere — this report is about one file — and an
empty chain is not evidence of anything. It is simply nothing to draw, and the
documentation says so instead of the report printing a sentence about silence.

The queue note in `-want` mode is narrower still. It appears only when the
request is refused, and only for requests already queued on *the record that
refuses it* (same id) with overlapping bytes. A queued request on a neighbouring
lock of the same file is not ahead of you, a request on adjacent bytes is not
ahead of you, and a waiter in the other lock space never competes with you at
all. Each of those is a test, because the natural implementation — "any waiter
on this inode" — overstates the queue three different ways.

## 9. Which filesystem the rules were measured on

Every rule in §2 was measured on a local Linux filesystem: overlayfs, and then
tmpfs when the two were compared. That is a smaller claim than it looks, and
the report now says so in its first line, because the reader's next question —
does this apply to me — is answered by the filesystem, not by the tool.

### 9.1 Three classes, and the zero value is the least trusting

| class | meaning | what a `free` becomes |
|---|---|---|
| `measured` | overlayfs, tmpfs, ext, xfs, btrfs | unchanged |
| `merged` | v9fs, nfs | `unknown` |
| `unverified` | everything else, including an unknown magic | `unknown` |

The class comes from the magic `statfs` reports, mapped in one table
(`internal/fsinfo`). An unrecognised magic is printed as its hexadecimal value.
Naming a guess — "probably zfs" — would be read as evidence that somebody
checked, which is the failure mode this project spends most of its code
avoiding.

`ext` is deliberately not `ext4`: ext2, ext3 and ext4 share one magic, so the
table cannot tell them apart and a report claiming ext4 would be inventing a
detail. Nobody else can name it either — util-linux prints `ext2/ext3` for the
same magic, while a mount table prints whatever the mount says (`ext4`). The
naming test therefore compares the *magic* with `stat -f -c %t` exactly, and
allows the name to differ only for `0xef53` and only against that written-down
list of aliases. Loosening the comparison for every filesystem would have hidden
a real disagreement.

That exception was not theoretical: the machine this was written on has no ext
filesystem at all, so the mismatch first appeared on the CI runner, whose
workspace is ext4.

### 9.2 The merge, measured on 9p rather than assumed from NFS

The folklore claim is about NFS: the server emulates `flock` with byte-range
locks, so the two spaces become one. No NFS mount was available here, and this
project does not write down what it has not watched. A 9p mount was available,
and it turns out to do exactly the same thing:

```
$ flock -x f1 -c 'sleep 3' &        # a real flock, held
$ grep ":12666373952245374 " /proc/locks
48: POSIX  ADVISORY  WRITE 92 00:6f:12666373952245374 0 EOF
```

There is no `FLOCK` word anywhere: the kernel recorded the `flock` as a POSIX
record. A shared `flock` comes back as `POSIX READ`, and an `F_OFD_SETLK` stays
`OFDLCK` with pid `-1`, so only the flock class moved.

That makes 9p `merged`, and it makes the flagship answer wrong there in the
dangerous direction: ask `-want flock` while somebody holds a `flock`, and the
table shows no `FLOCK` record, so a checker that only consults the table says
`free`. `ApplyFilesystem` therefore lowers a `free` on such a filesystem to
`unknown` and says why. A `blocked` stays `blocked`: the record that refuses you
is a record, whatever the filesystem folds.

The mechanism is filed by name, so a reader can tell which claim rests on a
measurement (9p, here) and which rests on documentation (NFS, not measured here).
Both are `merged` because the merge is the part that would hurt.

### 9.3 What the matrix asserts on each class

One test runs the same three pairings on every filesystem this machine can put a
file on — the temp dir, `/dev/shm`, and the working directory, which here is the
9p mount — and the expectation changes with the class:

| held | asking | `measured` | `merged` |
|---|---|---|---|
| POSIX write 0..9 | `-want posix:write -span 0:10` | blocked | blocked |
| OFD write | `-want posix:write` | blocked | blocked |
| `flock` exclusive | `-want flock` | blocked | **unknown** |
| `flock` exclusive | `-want posix:write` | free | **blocked** |

The last row is the merge seen from the other side, and asserting the local
answer everywhere would have made the test agree with the bug: on 9p a held
flock *is* a byte-range record, so the byte-range question is refused.

A filesystem that is neither class gets no `free` answer either. Which space a
`flock` lands in on an unmeasured filesystem is not something this project has
watched happen, and the direction rule (§7.3) does not allow guessing in the
optimistic direction.

### 9.4 Why the adjustment runs after the probe

A refused trial is a measurement; the table's silence is an inference. So the
order is table → probe → filesystem, and the last step can only take an answer
away. Reversing the last two would let a `free` that a real lock attempt had
already refused be replaced by "unknown" — a true statement that hides a fact
somebody paid a syscall to learn.

## 10. One judgement, two renderings

The JSON document is not a second answer path. It is the same answer, laid out for
a reader that cannot parse prose.

The rule is enforced structurally, not by discipline: `internal/jsonreport` is
handed an `verdict.Answer` that has already been judged, probed, and lowered for
its filesystem, and it has no way to produce another one. A test embeds the
package's own sources and fails if `verdict.Judge`, `ApplyProbe`, `ApplyFilesystem`,
`locks.Parse` or `probe.Run` appears in them. Two renderings of one answer can
only disagree about wording; two judgements can disagree about the answer, and the
disagreement would show up exactly where a reader compares a terminal with a CI
log.

### 10.1 What the document owes a consumer

A consumer's failure mode is worse than a human's. A person reading "no records"
asks what was read; a parser reading `"records": 0` concludes the file is unlocked
and moves on. So the shape has one rule, applied to every field that can be
unmeasured: **absence is `null`, and only `null`.**

- `counts` is three `null`s when the table was not read, and three numbers when it
  was. `0` is reserved for "read, and this inode has no record".
- `records` is `null` when the table was not read and `[]` when it was read and
  had nothing to show. The two are different sentences and different JSON.
- `-owners` did not run: `attempted: false` and every counter `null`. It ran and
  no walk was needed: `attempted: true`, counters still `null`, `scans: []`. A
  counter of `0` would claim a walk looked at no process, which no walk did.
- `-probe` on an `unknown` answer has `attempted: false` and a `skipped` sentence.
  It never carries an attempt, because the code that could take a trial lock is
  not reached with an answer whose content is "the context is missing" (§7.3).

This is why no field is tagged `omitempty`. `omitempty` maps "unmeasured" and
"empty" onto the same shape, which is the one distinction the document exists to
carry.

### 10.2 Schema version and program version are two facts

`version` says which build produced the object; `schema_version` says what the
object means. A consumer pins the second and reports the first. Folding them
together would make a patch release look like a breaking one, and a field changing
meaning look like nothing at all.

### 10.3 The document is checked, not trusted

`docs/json-schema.md` is a table of field paths, and `internal/jsonschema` compares
it with the paths the struct tags produce — in both directions, because each
direction fails differently: an undocumented field is invisible to the reader who
reads only the document, and a documented field that does not exist is a nil in
their code. The field names come from the tags and nowhere else, so there is no
second copy of the shape in a test to drift along with it.

The document is embedded rather than read from disk: `go test -c` followed by a
run from `/tmp` reads nothing, and a gate that finds nothing to check reports
agreement. A missing file, a document with no table, a row that is not a path, and
the same row twice are all errors, for the same reason.

## 11. Several targets, one instant; and a watch that stays quiet

### 11.1 Why a batch is not a loop

The incident that makes `-batch` necessary is never "check one file". It is a
directory of pid files, a cache directory, a lock beside the data file — and the
person checking them wants to know which one is the problem. Run three single
checks and you get three answers from three different readings of the table. The
conclusion "the second one was blocked while the first was free" may describe no
moment that ever existed, and acting on it sends someone to the wrong process.

So the guarantee is structural: `batch.Run` takes exactly one `*locks.Table`, and
a source-level assertion keeps the package from having any way to obtain another
(no `locks.System`, no `locks.Parse`, no `os.Open`, no `.Table()`). The CLI counts
its own readings in a test: three targets, one read.

Two more decisions follow from the same reasoning:

- **A failed target is an answer, not an abort.** `Locate` failing for one path
  leaves a zero device, which the table would match against `0:0` — the anonymous
  device — and attribute another file's locks to this one. So the item carries a
  `Problem` sentence, its answer is `Unanswered`, and the rest of the batch is
  answered as if it did not exist.
- **The same failure is a different code in the two modes.** Alone, an
  unresolvable path is a usage error: there is one argument and it is wrong. In a
  batch it is `unknown` per target, because the alternative is discarding the
  answers for every file that did resolve — exactly when a list of paths is most
  likely to hold a stale one. Both directions are asserted, so neither can drift.

The exit code is the worst answer, not the last one: `unknown` > `blocked` >
`free`. A caller that reads only the code should stop for the strongest reason to
stop. Usage errors never reach that ranking, because a malformed `-want` is
decided before any target is looked at.

NDJSON exists because a batch of documents has to be a stream: one object per
line, each produced by the same `jsonreport.Build` as a single-target run, with
only the indentation dropped. A test decodes both and requires the objects to be
deep-equal, so a batch cannot grow a field of its own.

### 11.2 A watch is a poll, and says so

`-watch` cannot see events, only the states it happened to look at. Three
sentences on stderr say exactly that before the first poll: it polls, it re-reads
the table every round, and a change between two rounds is invisible. The table is
read inside the poll for the same reason it is read once in a batch: a table
hoisted out of the loop would republish the first instant with a fresh timestamp.

Two rules make the output usable:

- **The first line is the answer as found.** A watch started on an already-blocked
  file that prints nothing looks exactly like a watch on a file that is fine —
  the failure mode this project exists to prevent, moved into a loop.
- **An unchanged round prints nothing.** Only `Kind` is compared: a different
  sentence about the same non-answer is not news, and a line every interval trains
  the reader to stop reading. Silence is therefore defined as "no change" and
  nothing else; the caveat that it is not "not measured" is in the first line,
  which is always printed.

Every line carries the moment it was observed. A line without one is read as
"now", and a ten-minute-old `blocked` acted on as current is the same class of
mistake as reporting `free`.

What `-watch` refuses is refused before the first poll, not accepted and ignored:
`-json` (a change stream has no schema; loop `-batch -json` instead), `-probe` (a
trial lock every interval would lock the file being watched — the tool would
become the thing it is measuring), `-owners` (a change line names an answer, not
its holders), and `-interval` without `-watch`.

## 12. What fuzzing can and cannot establish

### 12.1 The properties, and why these ones

Ten days of tests were shapes somebody thought of. A parser meets shapes nobody
thought of: other kernels, truncated reads, two records glued into one line. So
the table parser and the range arithmetic each grew a target that asks a property
for every input rather than an expected value for a chosen input.

What is asserted is deliberately the same three things the rest of the tool
already relies on, not a general "does not crash":

- **A failure leaves no table.** Half a table is worse than none: the record that
  was dropped is the one whose inode then reads as unlocked.
- **A success accounts for every non-empty line**, and every record re-parses
  from its own `Raw` text into the same record. A field assembled from anything
  other than the printed line fails the second half of that.
- **The arithmetic's expectations come from a byte model**, not from the code
  under test: `spanModel` is a 40-offset bitmap written from the definitions in
  `span.go`. An expectation computed by calling `Subtract` would agree with
  `Subtract` by construction and prove nothing — the same trap that let a `<`
  become `<=` without a test noticing.

Because the model's universe is small, the deterministic half runs *every* pair
of 20 ranges rather than a sample: 400 pairs, with `Subtract`, `Intersect` and
`Merge` each checked against the bitmap. Where exhaustive is affordable, "the
sample missed it" stops being a possible explanation.

### 12.2 What a first fuzz run already changed

The range target's first run failed on its own seed corpus, and it was right to.
`Span.String()` prints `[0,10)` — a reader's form — while `ParseSpan` reads
`0:10` — an argument's form. The plan for this day said "the printed form
round-trips through the parser", which is true of a value and a printer that were
designed as a pair, and false here. Two ways out: teach `ParseSpan` the bracketed
form, or state the distinction and assert it.

The second was chosen for this day: changing an input syntax to make a property
test pass is the property test deciding the interface. `TestPrintedSpanIsNotARequest`
now says out loud that `-span` does not accept what the report prints, so the
change cannot happen by side effect later — whoever wants it has to update the
usage line, the README and that assertion together.

The round-trip property still exists, with the second leg built by the test from
the parsed values. That is a stronger assertion than re-reading the printer's own
output, because it compares against an independent constructor: the numbers, the
`EOF` word, and their printed forms all have to survive separately.

### 12.3 Fuzzing is not a gate

`make fuzz` runs four targets for `FUZZTIME` (default 10s) and is **not** in CI.
A search that finds nothing new is not a failure, and a ten-second search in CI
would train people to treat it as one. What the make target *does* check is that
the search started at all: `go test -fuzz` prints an `execs:` line only after it
ran, so a target that was silently skipped fails the target instead of passing
quietly.

The same worry is why the fuzz bodies count their own executions and fail when
the count is zero under plain `go test`. An empty body passes every property it
was never asked. Under `-fuzz` the body runs in worker processes, so the counter
in the coordinator says nothing and that check stands down — `make fuzz` covers
that case.

The corpus under `internal/locks/testdata/fuzz/<Target>` and
`internal/verdict/testdata/fuzz/<Target>` holds inputs the ten-second searches
reached. Most are coverage shapes, and they run as seeds in CI's ordinary
`go test` — that is the reason to keep them. One of them is a crash
(`internal/locks/testdata/fuzz/FuzzParse/7d1f735f19ab09c5`): a waiter line that
stops after its start offset made the parser index one past the last field and
panic. It landed together with the guard that fixes it (§12.4).

### 12.4 A panic is the one failure this tool cannot have

The crash was an off-by-one in a guard, and it is worth writing down what made
it invisible for eleven days. `parseLine` rejects lines shorter than eight
fields, and a *holder* line that loses its end offset has seven — so the count
check always caught it first. A *waiter* line carries one extra field (`->`)
and reaches eight with the end still missing: long enough for the count check,
one field short for everything after it. The guard that exists to catch exactly
that was written as "five fields follow the class" when six do.

Every hand-written test had used holder lines for the truncation cases, because
that is the shape a real truncated read produces. The fuzzer does not know
which shape is realistic, so it wrote the one nobody had: a truncated *waiter*.

Why it matters more than a wrong answer: this program is run during an incident,
on a machine where something is holding a lock. A wrong `free` sends the reader
to the wrong place; a panic leaves them with no report and a stack trace that
says nothing about their file. That asymmetry is why the fuzz bodies assert "no
half table, no panic" before they assert any field value — and why the guard is
now stated in terms of the six fields it needs, with the field names in the
error, instead of a computed count nobody can check by reading.

## 13. What this deliberately does not do

- **No `--kill`.** Naming a holder is the job; removing it is not. A tool that
  can kill the wrong pid during an incident is a liability.
- **No lock-taking by default.** Probing changes the state being measured, so it
  is opt-in, it names the mechanism it used, it carries the time it ran, and it
  can only move the answer towards caution (§7). Nothing else in the program
  takes a lock, and there is exactly one place that can start a trial.
- **No `sysctl` advice.** The famous recipes (`tcp_tw_recycle`, mandatory
  locking) are either removed from modern kernels or dangerous.
- **No local rules on a filesystem where they were not measured.** NFS and 9p
  fold the two lock spaces into one, so `free` becomes `unknown` there and the
  report names the filesystem it read (§9). The merge itself was measured on 9p;
  for NFS the documentation says which claim is documentation.
- **No `mount` parsing.** The type comes from one `statfs` on the path the user
  named. A mount table would add "which mount wins" to the questions this tool
  can get wrong, and the answer is already available for the file in hand.
- **No field invented to fill the shape.** The JSON document has no `default`,
  no `-1 means unknown`, and no empty string standing in for a value that was
  never read. A shape that is always full is a shape whose holes nobody notices
  (§10.1).

## 14. What the fast paths cost

`make bench` prints these. They are recorded here and asserted nowhere: the
machine decides the answer, so an assertion on nanoseconds would fail on the next
laptop and teach everyone to skip the target.

Method: `golang:1.25` in Docker on an i7-11700, one core pair per benchmark as
the harness chooses, `-benchmem`. The table is **ten thousand records** on
distinct inodes, one in a hundred of them on the file being asked about — the
shape a busy machine produces, and the shape used by every number below. A
hundred-record table would have measured the allocator warming up.

| Benchmark | Time | Bytes/op | allocs/op | What it is |
|---|---|---|---|---|
| `ReadTable` | 6.79 ms | 13.6 MB | 20 050 | open, read and parse a 509 KB table |
| `Parse` | 6.57 ms | 13.6 MB | 20 048 | the parse half of the above |
| `OnInode` | 54.8 µs | 48.7 KB | 8 | find the records that name one device:inode |
| `Judge` | 81.7 µs | 147 KB | 34 | the whole verdict for one request |
| `JudgeFlock` | 73.5 µs | 117 KB | 29 | the same walk, answered `free` |
| `Partition` | 51.8 µs | 115 KB | 1 052 | 200 refusing records to blocked/free runs |
| `RecordSpan` | 2.81 ns | 0 | 0 | one record's inclusive end to a half-open span |
| `RecordRange` | 63.7 ns | 4 B | 1 | one record's `0..9` text |
| `Run` (100 targets) | 8.07 ms | 14.8 MB | 3 843 | one table, a hundred answers |
| `RunUnasked` (100) | 5.07 µs | 14.3 KB | 1 | the listing path: no judgement |

### 14.1 Three things the numbers say

**Reading the table is the cost, not parsing it.** 6.79 ms to read and parse,
6.57 ms to parse alone: the kernel's text and the 20 000 allocations dominate,
and a faster parser would buy about three percent. That is why §8 puts the read
inside `Poll` and nowhere else — the thing worth economising is how many times
the table is read, not how fast it is turned into records.

**A lookup is a walk.** `OnInode` takes 54.8 µs because `/proc/locks` has no
index: every record is compared. `Judge` is that walk plus building the answer,
which is why the two files' verdicts differ by ten microseconds and not by a
factor.

**A batch buys reads, not judgements.** `Run` for a hundred targets is 8.07 ms —
about one `Judge` each — while a hundred single runs would pay 6.79 ms of reading
a hundred times (0.68 s). The guarantee in §11 was never "faster"; it is "one
instant". It happens to be a hundred times faster as well, and the listing path
is 5 µs for the same hundred files because nothing is judged.

### 14.2 What a user actually waits for

One run on that table is about 7 ms, almost all of it the kernel generating
text. `-probe` adds two syscalls and a close, which is below the resolution of
anything a person notices. `-owners` is the only mode whose cost is not in the
table: it walks `/proc`, and §6's budgets (processes, descriptors, time) exist
because that walk is bounded by the machine, not by this code.

## 15. The release is a gate, not a day

Every gate in this repository up to section 14 asks whether the code works. On a
release day the question is different: **is the thing a user will install the
thing we just said we released?** Those two answers can disagree while every
test, every lint run and every cross-compile stays green, and the disagreement is
only ever visible on the artifact.

The failure this section exists for is recorded in a sibling project:
`portwhy v1.0.0` was tagged, released, documented, and its binary printed `dev`,
because `go install` never runs a Makefile and nobody had built the binary the
way the README tells people to build it. Nothing in the repository was wrong. The
artifact was.

### 15.1 Six assertions, and why each one is about the release

`make release-check` runs `scripts/release-check.sh`. Each assertion names a way
the *release* can be wrong:

| # | Assertion | The release-shaped failure it prevents |
|---|---|---|
| 1 | the worktree is clean | the tag points at code nobody else has |
| 2 | HEAD is an **annotated** tag | nothing to install by name, or no home for the notes |
| 3 | the CHANGELOG's first section is this version | the notes describe a different release than the tag |
| 4 | the artifact reports its version; a build with no version source does not claim it | the version came from somewhere other than the tag |
| 5 | `dev` and `main` are the same commit, and it is the tag | two answers to "what is released" |
| 6 | `deps=0` | the install line stops being one command |

Assertion 4 has two directions on purpose, and the second one had to be rewritten
after it failed. A binary that says `(devel)` means the injection was lost - the
portwhy failure, and easy to state. The reverse was written as "a plain build must
not claim the release", which is false: at a tagged commit a plain `go build`
reports `v1.0.0`, because Go stamps the main module's version from VCS. That is the
*second* source of 15.2 working as designed, not a leak in the first.

So the question "does the number come from the source instead of the tag" is asked
of a build that neither source could have told: `-buildvcs=false` removes the
stamping, no linker injection removes the first. If that build still names the
release, the number is a literal in the source and every build from every branch
wears it - the failure that looks correct. The gate's first version was wrong
about what it was testing, and running it is what showed that.

Every failure prints the value it saw. A bare `FAIL` sends the reader back to the
source to learn what the script already knew, which is how a gate becomes a
nuisance instead of evidence.

### 15.2 Two sources of one version

A release built by the Makefile is told its version on the command line, from
`git describe --tags --exact-match` - which answers only when HEAD *is* a tag,
exactly the question a release asks. A release installed as
`go install ...@v1.0.0` is built by the toolchain, which never runs this
Makefile, so the only version it knows is the module version in its own build
info. Injected first, recorded second, and both pass through one normalisation
(15.3).

The alternative - a literal version string in the source - is a second truth
about the version, free to disagree with the tag. The disagreement would surface
only in the one place nobody re-checks: on a machine that is not this one.

### 15.3 One spelling

A module version from `go install ...@v1.0.0` carries the tag's leading `v`. A
bare `1.0.0` arrives when someone injects the number without it. Printing both
spellings gives one release two names, and then the assertion that compares the
binary against the tag has to guess which one it is looking at. So a bare number
is given the prefix, in one function, and no caller has to remember where its
string came from.

`(devel)` is deliberately left alone. It is the toolchain saying "this is not a
release"; turning it into a version number would be inventing one, and a tool
whose whole design is "say what you actually know" cannot start by guessing its
own name.

### 15.4 What this gate cannot check

- **That the tag is on the remote.** It reads local refs. `git ls-remote` does
  that, and it is a step in the release procedure rather than a line in the
  script: a script that could not reach the network would have to decide whether
  unreachability is a failure, and either answer is wrong.
- **That the published release body matches the CHANGELOG section.** A human
  copies it. What is mechanised is the part that can be: that the top section is
  the version being released.
- **That the module a proxy serves is this commit.** The install line is checked
  by running it, against a proxy built from the tag when the public one is
  unreliable, and the report says which path was used.
- **That `main` is pushed.** Local refs again; same answer as the first point.

The gate is expected to be red before there is a tag. That is the evidence that
it checks something: on this release it was run first with no tag and reported
five of six failures, each naming the value it saw.
