# Changelog

## v1.0.0 — 2026-12-09

First release. One question, answered from the only place that knows:

```
go install github.com/atop0914/lockwhy/cmd/lockwhy@v1.0.0
```

Why a file's lock cannot be taken — which lock space it lives in, which process
holds it, and which bytes it covers. Every section below ends with what it does
**not** establish, because a tool that overstates its evidence is worse than no
tool: the reader stops looking.

### The lock table, read once

`/proc/locks` is parsed in full — `FLOCK`, `POSIX`, `OFDLCK`, `LEASE`, holders and
waiters — and reported for one file. The table is read once per run, and both the
records and the queue behind them come from that one reading.

**Boundary.** It is one instant. A lock taken after the read is not in it, and the
report says so instead of leaving the reader to assume otherwise. A table with a
line that cannot be parsed is rejected whole: dropping one line would report a
locked inode as free, which is the one direction this tool must never err in.

### Two lock spaces, not one

`-want CLASS[:ACCESS]` answers whether your lock would be granted. `FLOCK` is its
own space; `POSIX` and `OFDLCK` share one. A held `flock` does not stop your
`fcntl` lock, and the report names the records it ignored for being in the other
space rather than hiding them.

**Boundary.** These three classes are the ones measured to cross (or not). `LEASE`
is recognised and never interpreted: `F_SETLEASE` returns `EINVAL` on overlayfs
here, so no lease fixture exists, and `ACTIVE`/`BREAKING` are not spelled as
`ADVISORY`/`MANDATORY`.

### Who holds it

`-owners` names the process behind a record, and for a lock the kernel attributes
to nobody it walks `/proc` for the descriptors that could hold it. Three
certainties are kept apart: a name that was read, a name that was not, and a walk
that did not finish.

**Boundary.** `pid -1` is a complete answer — an `OFD` lock belongs to an open file
description and no process owns it — not missing data. A named holder whose
descriptor table does not contain the file is reported as two witnesses
disagreeing, not as a conclusion. Pids are only comparable inside one pid
namespace, so a table read via `-tables` carries a note that the names came from
this machine.

### Bytes, not files

Requests and records are compared as half-open intervals, with `EOF` as positive
infinity. A refused request is split into the runs that are blocked — attributed
to a process — and the runs that are still free, printed in the notation `-span`
accepts so they can be pasted back.

**Boundary.** Adjacent is not overlapping, and there is exactly one place that
decides so. A record printed as `0..9` is ten bytes: the kernel prints the last
byte, the request counts bytes, and the conversion happens once.

### The trial lock

`-probe` asks the kernel the same question: open the file, take the requested
lock, release it. This is the only mode with a side effect, and the report carries
the mechanism, the instant, and what it did.

**Boundary.** It can only move an answer towards caution — a refusal turns `free`
into `blocked`, and a success never turns `blocked` into `free`. A failed attempt
is not a refusal: "I could not ask" and "somebody is holding it" are different
sentences, and only the second one may name a holder.

### The queue

When a request is blocked, the report says who is ahead of it, waiting on the same
record, overlapping its range. Chains are followed, and a cycle is drawn as a
cycle.

**Boundary.** One table draws one instant, so the report never says "deadlock" —
only "this is the wait graph at the moment the table was read". A waiter is not a
holder: it has not been granted anything yet, and counting it as a holder would
invent an owner.

### Which filesystem the answer holds on

Every report names the filesystem it read, in three grades: measured, merged (two
lock spaces folded into one), and unverified. On merged and unverified
filesystems a `free` becomes `unknown`; a `blocked` never changes.

**Boundary.** Measured means overlayfs, tmpfs, ext, xfs, btrfs. On 9p — including
the mount this repository is usually built from — a held `flock` is recorded as a
`POSIX` record, so the table alone would call the file free while somebody holds
it. NFS is in the merged grade by expectation, not by measurement.

### Machine-readable output

`-json` writes one document describing the same answer, with a `schema_version`
that moves for a different reason than the program version. Fields that were not
measured are `null`, never `0`.

**Boundary.** `null` is "not measured"; `0` is "measured, and empty". A document is
produced even when the table cannot be read, because emitting nothing would leave
a consumer holding the previous run's data with no signal. `-json` changes no
judgement and no exit code.

### Several files, and files that change

`-batch` answers a list of paths from one reading of the table, and `-watch` polls
and prints one line when an answer changes.

**Boundary.** One table, N answers: a batch is not a loop, and a cached table would
be two instants presented as one. A path that cannot be resolved spoils only its
own answer. A watch says what changed and nothing more — its first line is the
answer as found, silence means "unchanged", and a lock taken and released between
two rounds was never seen.

### Fuzzing, and the crash it found

Parsing and the interval algebra are fuzzed and property-tested: no crash, no half
table on failure, every accepted record re-parseable from its own text, and the
interval properties checked against an independently written model over an
exhausted set of ranges.

**Boundary.** Fuzzing establishes that no input crashes the parser, not that the
answers are right. The one crash it did find was a field-count guard that was
correct for a holder line and one field short for a waiter line — a shape no
hand-written truncation test had produced.

### The prose is checked too

Documentation is a kind of report, so the parts of it that can be mechanised are:
paths and flags in the prose are compared against the tree in both directions, and
the commands in the README are run against real locks with their exit codes
asserted.

**Boundary.** The gate reads only what can be read. A command transcript in a
fenced block is output from some machine, not a promise about this repository — so
a path that appears only in an example is checked by nobody.

### `lockwhy version`

The binary reports the version it was built as, from the tag when the release
build told it, and from its own build info when it was installed with
`go install ...@v1.0.0` — which never runs a Makefile, and is how a user actually
gets it.

**Boundary.** A build from a working tree says `(devel)`. It does not guess a
release number: a version that cannot be established is not a version.
