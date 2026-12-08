#!/bin/sh
# Rehearse the README: run the commands it shows, against real locks, and gate on
# their exit codes.
#
# Why this exists. Every command in the README was written by hand after the code
# worked, and nothing checked them again. A flag can be renamed, an exit code can
# change, and the document keeps promising the old behaviour until somebody tries
# it during an incident. This script tries it, on every run of `make readme`.
#
# The assertion is the exit code, never the text. Reports are allowed to change
# their wording; the exit code is the contract the README's own table describes
# (0 granted / 1 refused / 2 usage / 3 no answer), and a script that grepped for
# a sentence would either freeze the prose or pass on a reworded report.
#
# What it does not do: the README's examples use illustrative paths
# (/var/lib/app/db.lock) and transcripts of other machines' output. Those cannot
# be run. Each case below is the README's *command form* against a fixture, and
# the fixtures are real files with real locks held by a real process.
#
# The fixtures live on tmpfs because the tool refuses to give a verdict on
# filesystems where flock and byte-range locks are one space; a rehearsal that
# ran on 9p would be asserting against "unknown" all day.
set -u

root=$(cd "$(dirname "$0")/.." && pwd)

# Two directories, because they have two different requirements. The binaries
# must live where they can be *executed*: /dev/shm is mounted noexec in most
# containers, which would fail the rehearsal for a reason that has nothing to do
# with the README. The fixtures must live on a filesystem this tool will give a
# verdict on: tmpfs, not the 9p mount this repository is usually built from.
bindir=$(mktemp -d "${TMPDIR:-/tmp}/lockwhy-readme-bin.XXXXXX") || exit 1
fixturedir=${LOCKWHY_REHEARSAL_DIR:-}
if [ -z "$fixturedir" ]; then
	for candidate in /dev/shm /tmp; do
		if [ -d "$candidate" ] && [ -w "$candidate" ]; then
			fixturedir=$candidate
			break
		fi
	done
fi
if [ -z "$fixturedir" ]; then
	echo "readme: no writable fixture directory" >&2
	exit 1
fi
work=$(mktemp -d "$fixturedir/lockwhy-readme.XXXXXX") || exit 1
cleanup() {
	[ -n "${holdpid:-}" ] && kill "$holdpid" 2>/dev/null
	[ -n "${watchpid:-}" ] && kill "$watchpid" 2>/dev/null
	exec 3>&- 4>&- 2>/dev/null
	chmod -R u+w "$work" 2>/dev/null
	rm -rf "$work" "$bindir"
}
trap cleanup EXIT INT TERM

cd "$root" || exit 1
echo "readme: building the binary and the lock fixture"
if ! go build -o "$bindir/lockwhy" ./cmd/lockwhy; then
	echo "readme: the command does not build" >&2
	exit 1
fi
if ! go build -o "$bindir/_holdlock" ./scripts/_holdlock/main.go; then
	echo "readme: the lock fixture does not build" >&2
	exit 1
fi
bin=$bindir/lockwhy
hold=$bindir/_holdlock

failures=0
checks=0
seen=" "
out=""
rc=0

fail() {
	failures=$((failures + 1))
	echo "FAIL  $1"
	if [ -n "${2:-}" ]; then
		echo "      $2"
	fi
	if [ -n "${out:-}" ]; then
		echo "$out" | sed 's/^/      | /'
	fi
	if [ -s "$work/stderr" ]; then
		sed 's/^/      ! /' "$work/stderr"
	fi
}

# run takes the command to run; the exit code and output are left in rc and out.
run() {
	out=$("$@" 2>"$work/stderr")
	rc=$?
	seen="$seen$rc "
}

# expect NAME CODE [NEEDLE...]
expect() {
	name=$1
	want=$2
	shift 2
	checks=$((checks + 1))
	if [ "$rc" -ne "$want" ]; then
		fail "$name: exit $rc, want $want"
		return
	fi
	for needle in "$@"; do
		if ! echo "$out" | grep -qF -- "$needle"; then
			fail "$name: the report does not say \"$needle\""
			return
		fi
	done
	echo "ok    $name  (exit $rc)"
}

# expect_err NAME NEEDLE...: some refusals are sentences on stderr, and the
# README quotes them. A refusal that exits 2 for the right reason but says
# nothing about which reason would leave the reader guessing.
expect_err() {
	name=$1
	shift
	checks=$((checks + 1))
	for needle in "$@"; do
		if ! grep -qF -- "$needle" "$work/stderr"; then
			fail "$name: stderr does not say \"$needle\""
			return
		fi
	done
	echo "ok    $name"
}

# hold takes a lock with the fixture and waits until it is really held. The
# descriptor passed in is the gate: closing it closes stdin of the fixture, which
# exits and releases the lock, so nothing here depends on a sleep being long
# enough.
hold_lock() {
	gate=$1
	shift
	mkfifo "$gate" || return 1
	eval "exec 3<>\"$gate\""
	"$hold" "$@" <"$gate" 3>&- >"$work/hold.out" 2>&1 &
	holdpid=$!
	tries=0
	while [ "$tries" -lt 50 ]; do
		if grep -q ready "$work/hold.out" 2>/dev/null; then
			return 0
		fi
		sleep 0.1
		tries=$((tries + 1))
	done
	echo "readme: the fixture never took its lock: $(cat "$work/hold.out" 2>/dev/null)" >&2
	return 1
}

release_lock() {
	eval "exec 3>&-"
	wait "$holdpid" 2>/dev/null
	holdpid=""
}

# --- the fixture files ------------------------------------------------------
# Two files so that a lock on one cannot be mistaken for a lock on the other.
plain=$work/plain.lock
locked=$work/locked.lock
ranged=$work/ranged.lock
: >"$plain"
: >"$locked"
: >"$ranged"

# Precondition: a fresh file on this filesystem must be one this tool can answer
# about. On a filesystem it folds to unknown (9p, NFS) every case below would be
# asserting the wrong thing, and reporting that as a failure would teach the
# reader to ignore this script.
run "$bin" -want posix:write "$plain"
if [ "$rc" -ne 0 ]; then
	echo "readme: this filesystem gives no verdict, so the rehearsal cannot run here" >&2
	echo "$out" >&2
	exit 1
fi

# --- the README's commands, in the order the README shows them ---------------

# "lockwhy /var/lib/app/db.lock": a file with a held flock lists the record.
if hold_lock "$work/gate-flock" flock "$locked"; then
	# Two holders would be a different case; one holder is what the example shows.
	run "$bin" "$locked"
	expect "listing a file with a held flock" 0 "FLOCK" "record(s)"

	# "lockwhy -want flock -owners db.lock": blocked by the flock.
	run "$bin" -want flock -owners "$locked"
	expect "asking for the flock someone holds" 1 "blocked"

	# The rule the README exists for: the flock does not stop a byte-range lock.
	run "$bin" -want posix:write "$locked"
	expect "posix request while a flock is held stays free" 0 "free" "ignored"

	# A waiter only exists when someone is queued; the holder is named, which is
	# what "queued behind" is derived from.
	run "$bin" -want flock "$locked"
	expect "flock request against a real holder" 1
	release_lock
fi

# "lockwhy -want posix:write -span 0:EOF db.lock": a real fcntl lock on ten bytes.
if hold_lock "$work/gate-posix" posix "$ranged" 0 10; then
	run "$bin" -want posix:write -span 0:EOF "$ranged"
	expect "posix request over a held byte range" 1 "blocked on [0,10)"

	# "lockwhy -json ...": one object on stdout, same exit code.
	run "$bin" -json -want posix:write -span 0:10 "$ranged"
	expect "the same question in JSON" 1 '"kind": "blocked"'
	if ! echo "$out" | head -c 1 | grep -q '{'; then
		fail "the JSON report does not start with an object"
	fi
	release_lock
fi

# "-probe": the kernel is asked, and the report says what it did.
run "$bin" -probe -want posix:write -span 10:20 "$plain"
expect "a trial lock on free bytes" 0 "probe: F_SETLK" "side effect"

# A batch is one instant: the missing path spoils only its own answer, and the
# worst answer is the exit code.
run "$bin" -batch -want posix:write "$plain" "$plain" "$work/missing.lock"
expect "a batch with one unresolvable path" 3 "unknown: this target was not looked up"

run "$bin" -batch -json -want posix:write "$plain" "$plain"
expect "a batch in JSON" 0
lines=$(echo "$out" | grep -c '^{')
if [ "$lines" -ne 2 ]; then
	fail "the NDJSON batch wrote $lines line(s), want 2"
fi

# Usage errors: the README's exit-code table says 2 is a bad invocation.
run "$bin"
expect "no arguments" 2

run "$bin" -span 0:10 "$plain"
expect "a range with no question" 2
expect_err "a range with no question" "needs -want"

# No answer: a table that cannot be read is 3, and never "no locks".
run "$bin" -tables "$work/absent.lock" -want flock "$plain"
expect "a table that cannot be read" 3
expect_err "a table that cannot be read" "this is not the same as"

# "lockwhy -watch -want flock -interval 2s app.lock": the first line is what was
# found, and a change prints one more. The interval is shortened here: the
# README's two seconds are a readability choice, not a promise about the code.
watchfile=$work/watched.lock
: >"$watchfile"
"$bin" -watch -want flock -interval 1s "$watchfile" >"$work/watch.out" 2>"$work/watch.err" &
watchpid=$!
sleep 1
if hold_lock "$work/gate-watch" flock "$watchfile"; then
	sleep 2
	release_lock
	sleep 1.5
fi
kill -TERM "$watchpid" 2>/dev/null
wait "$watchpid"
watchrc=$?
checks=$((checks + 1))
if [ "$watchrc" -ne 0 ]; then
	fail "watch: exit $watchrc after SIGTERM, want 0"
else
	first=$(head -n 1 "$work/watch.out")
	changes=$(grep -c 'was ' "$work/watch.out" || true)
	if ! echo "$first" | grep -q "first observation"; then
		fail "watch: the first line does not say it is the first observation" "$first"
	elif [ "$changes" -lt 2 ]; then
		fail "watch: $changes change line(s); the lock was taken and released" "$(cat "$work/watch.out")"
	else
		echo "ok    watch reports the lock appearing and going away  (exit 0)"
	fi
fi
watchpid=""

# --- the exit-code table, exercised ------------------------------------------
for code in 0 1 2 3; do
	checks=$((checks + 1))
	case "$seen" in
	*" $code "*) ;;
	*)
		fail "exit code $code is documented in the README and no case produced it"
		;;
	esac
done

echo
if [ "$failures" -ne 0 ]; then
	echo "readme: $failures of $checks case(s) failed"
	exit 1
fi
echo "readme: $checks case(s) passed"
