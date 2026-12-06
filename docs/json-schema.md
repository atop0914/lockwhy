# The shape of `-json`

One run writes one object to stdout, and nothing else goes there. Errors still go
to stderr, and the exit code keeps the meaning it has without the flag.

The schema exists for one reason: a consumer must be able to tell **"measured, and
the answer was empty"** from **"not measured"**. So no field is ever absent. The
fields that can be unmeasured are `null`, and `0` or `""` always means the run
looked and found that value. A consumer that reads a missing field as "fine" is
reading `null` here, and `null` is never fine.

```json
{
  "schema_version": 1,
  "kind": "blocked",
  "counts": { "records": 2, "holding": 1, "waiting": 1 },
  "records": [ { "role": "conflict", "class": "POSIX", "pid": 0, "end": 9 } ]
}
```

`schema_version` describes this table. `version` describes the binary. They change
for different reasons: a release changes one, a field changing meaning changes the
other, and a consumer pins the first.

`-batch` writes the same object, once per target, one object per line (NDJSON):
the indentation is dropped and nothing else changes, which a test asserts by
decoding a batch line and a single run of the same file and requiring them to be
equal. Each line carries its own `target`, `exit_code` and `reasons`, so a
consumer can handle a line without the ones around it. There is no batch-level
object — the batch's exit code is the worst line's `exit_code`, and a summary
object would be a second place for the same fact.

`-watch` does not write documents at all: a change stream would need a schema of
its own, and refusing `-json` is more honest than inventing one. Loop `-batch
-json` and compare the objects if that is what you need.

## The table

The table below is the whole contract, and it is the only table in this document:
the gate that keeps it honest reads every row that starts with `|` and refuses a row
that is not a field path. A row that was quietly skipped would be a field nobody
checks.

| field | type | null means |
|---|---|---|
| schema_version | int | never null: the version of this shape |
| version | string | never null: the binary's version, `unknown` when the build carries none |
| kind | string: free, blocked, unknown | null: no lock question was asked and the table question was answered. It is not `free` |
| exit_code | int | never null: the exit code this run returned, repeated here so a captured file carries it |
| target | object | never null |
| target.path | string | never null: the path as the user typed it |
| target.device | string | never null: `0:0` when the device could not be determined |
| target.inode | int | never null: `0` when the inode could not be determined |
| filesystem | object | never null |
| filesystem.name | string | null: statfs failed, so the type was not read. An unrecognised magic is not null; its name is the same number in hex |
| filesystem.class | string: measured, merged, unverified | never null: how far the measured lock rules reach here |
| filesystem.magic | int | null: statfs failed. Otherwise the number statfs returned, including a magic this tool has no name for |
| filesystem.known | bool | never null: true when the type was read |
| filesystem.problem | string | null: the type was read. Non-null says why it was not |
| table | object | never null |
| table.source | string | never null: `/proc/locks`, or the path given to `-tables` |
| table.lines | int | null: the table was not read. `0` means it was read and was empty |
| want | object | null: no `-want` was given, or the run could not read the table before a request existed |
| want.class | string: FLOCK, POSIX, OFDLCK, LEASE | never null |
| want.access | string: READ, WRITE | never null |
| want.span | string | never null: half-open, `[0,10)` or `[0,EOF)` |
| want.start | int | never null |
| want.end | int | null: the request runs to EOF, which is not an offset |
| want.end_is_eof | bool | never null |
| counts | object | never null |
| counts.records | int | null: the table was not read, or the file's device is unknown so no record can be matched. `0` means it was read and this inode had no record |
| counts.holding | int | null for the same reasons as counts.records |
| counts.waiting | int | null for the same reasons as counts.records |
| records | array | null: the table was not read. `[]` means it was read and there was nothing to list |
| records[].role | string: conflict, other-space, waiter, lease, holding, listed | never null: what this record did in the answer; `listed` when no question was asked |
| records[].class | string: FLOCK, POSIX, OFDLCK, LEASE | never null: the kernel's own word |
| records[].mode | string: ADVISORY, MANDATORY | never null: for a lease this is ACTIVE or BREAKING, and it is not interpreted |
| records[].access | string: READ, WRITE, RW | never null: the kernel's own word |
| records[].pid | int | never null. `-1` is the kernel saying no process owns this lock, which is an answer and not a gap |
| records[].blocked | bool | never null: true for a waiter, which has not acquired its lock |
| records[].waits_on | int | null: this record holds the lock rather than queueing |
| records[].device | string | never null |
| records[].inode | int | never null |
| records[].start | int | never null: the first byte |
| records[].end | int | null: the record says EOF. A number is the last byte it covers, exactly as the kernel printed it, so a ten-byte lock at 0 is `9` |
| records[].end_is_eof | bool | never null |
| records[].range | string | never null: the range as the kernel spells it |
| records[].line | int | never null: the line in the table this record came from |
| records[].raw | string | never null: the line itself |
| records[].owner | object | null: `-owners` was not given, so nothing was looked up |
| records[].owner.state | string: known, no_process, not_listed, unreadable, not_looked_up | never null |
| records[].owner.name | string | null: no name was read. An empty string is a name the kernel holds and prints as empty |
| records[].owner.error | string | null: the lookup did not fail |
| records[].owner.witness | object | null: no second check was made, because a waiter holds nothing yet or the record names no process |
| records[].owner.witness.state | string: confirmed, disagrees, unknown | never null |
| records[].owner.witness.fds | array | null: the check could not be made. `[]` means every descriptor was read and none pointed at this inode |
| records[].owner.witness.error | string | null: the check did not fail |
| reasons | array of string | null: no question was asked. Otherwise the first sentence carries the verdict word, and the rest are the caveats the text report prints |
| warnings | array of string | null: nothing qualifies this run as a whole |
| owners | object | never null |
| owners.attempted | bool | never null: false when `-owners` was not given |
| owners.procs_read | int | null: no descriptor walk ran. Otherwise a sum over the walks, so a process counts once per walk, not once per machine |
| owners.procs_denied | int | null for the same reason as owners.procs_read |
| owners.procs_broken | int | null for the same reason as owners.procs_read |
| owners.error | string | null: every walk saw every process it was allowed to see |
| owners.scans | array | null: `-owners` was not given. `[]` means it was given and no record needed a walk |
| owners.scans[].device | string | never null |
| owners.scans[].inode | int | never null |
| owners.scans[].state | string: found, nothing, incomplete | never null. `nothing` is a statement about one pid namespace, not about the machine |
| owners.scans[].namespace | string | null: the namespace could not be read, so the walk's scope cannot be named |
| owners.scans[].procs_read | int | never null: how many processes this walk read |
| owners.scans[].procs_denied | int | never null: how many it could not read for lack of permission |
| owners.scans[].procs_broken | int | never null: how many it could not read for other reasons |
| owners.scans[].gone | int | never null: processes that exited during the walk. They are not a gap |
| owners.scans[].unresolved | int | never null: descriptors that could not be resolved, each of which could have been the one |
| owners.scans[].problem | string | null: the walk saw everything it was allowed to. Non-null is the sentence saying what it did not see |
| owners.scans[].matches | array | never null: `[]` when nothing was found |
| owners.scans[].matches[].pid | int | never null |
| owners.scans[].matches[].name | string | null: the process was visible but its name was not read |
| owners.scans[].matches[].fds | array of int | never null: the descriptors on this inode |
| probe | object | never null |
| probe.attempted | bool | never null: true only when a locking call was actually made |
| probe.skipped | string | null: an attempt was made. Non-null says why none was |
| probe.side_effect | string | null: nothing was put to the kernel, so there was no effect to state |
| probe.foreign_table | bool | never null: true when the table came from a file while the attempt used the named path |
| probe.attempts | array | null: nothing was asked |
| probe.attempts[].mechanism | string: flock, F_SETLK, F_OFD_SETLK | never null |
| probe.attempts[].span | string | never null: half-open |
| probe.attempts[].access | string: READ, WRITE | never null |
| probe.attempts[].outcome | string: granted, refused, no evidence | never null. Only `refused` means the kernel declined |
| probe.attempts[].called | bool | never null: whether the locking call itself was made |
| probe.attempts[].errno | string | null: the call succeeded, or was never made |
| probe.attempts[].reason | string | null: the outcome explains itself. Non-null explains `no evidence` |
| probe.attempts[].release_error | string | null: the release call succeeded. Non-null is a defect worth reporting; the descriptor is closed right after, which drops the lock |
| probe.attempts[].at | string | null: the attempt carries no instant, which no real attempt does |

## What this document is not

The wait graph stays in the text report. `records[].waits_on` and
`records[].pid` are enough for a consumer to rebuild a queue, but the sentences
that say what one instant of a table can and cannot mean are prose, and this
document does not pretend they are fields.

A `null` is never an invitation to substitute a default. If a field matters to
your decision and it is null, the decision has no answer from this run.
