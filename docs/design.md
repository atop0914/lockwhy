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

`Table.Known()` exists so a caller can distinguish "read an empty table" from
"read nothing". An empty read is not a clean bill of health.

## 4. Layers

```
cmd/lockwhy          argv, exit codes, text
internal/locks
  table.go           parse a table; pure, no OS calls, no syscall import
  proc_linux.go      the only place that touches the kernel: open, stat
  proc_other.go      compiles everywhere, refuses everywhere
```

`table.go` imports nothing from `syscall`, which is what lets every parsing and
filtering rule be tested against a fixture. The kernel-facing surface is
`System`, whose `TablePath` field points tests at fixture files.

The device decoder is local (`splitDev`) because the standard library has no
`Major`/`Minor` and the project has a zero-dependency promise. It is pinned by a
round-trip property test rather than by numbers copied from one machine.

## 5. What this deliberately does not do

- **No `--kill`.** Naming a holder is the job; removing it is not. A tool that
  can kill the wrong pid during an incident is a liability.
- **No lock-taking by default.** Probing changes the state being measured. When
  a probe arrives it will be opt-in, will say which mechanism it used, and will
  carry the time it ran and the warning that the state may have moved since.
- **No `sysctl` advice.** The famous recipes (`tcp_tw_recycle`, mandatory
  locking) are either removed from modern kernels or dangerous.
- **No claims about NFS.** `flock` on NFS is emulated over POSIX locks by the
  server, which would merge the two spaces. That has not been measured here, so
  the report must not assert the local rule for a network filesystem.
