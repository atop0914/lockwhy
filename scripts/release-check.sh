#!/bin/sh
# Six assertions that only a release day can get wrong.
#
# Why this exists. Every other gate in this repository asks "does the code
# work?". On a release day the question is different: "is the thing a user will
# install the thing I just said I released?". Those two can disagree while the
# whole suite stays green - portwhy v1.0.0 went out with a binary that reported
# `dev`, because `go install` never runs a Makefile and nobody had built the
# binary the way the user would.
#
# So each assertion below names a way the release, not the code, can be wrong:
#
#   1. a dirty tree - the tag would point at code nobody else has;
#   2. no tag on HEAD, or a lightweight one - nothing to install by name, and no
#      place for the release notes to live;
#   3. a CHANGELOG whose top section is not this version - the notes describe a
#      different release than the tag;
#   4. a binary that cannot say which version it is - the one check that has to
#      be made on the artifact rather than the source;
#   5. dev and main on different commits - two answers to "what is released";
#   6. a third-party module - the install line stops being one command.
#
# Every failure prints the value it saw. "FAIL" alone sends the reader back to
# the source to find out what the script already knew.
#
# It is expected to fail before a tag exists. That is what makes it worth
# running then: a gate that has never been red has not been shown to check
# anything.
set -u

root=$(cd "$(dirname "$0")/.." && pwd) || exit 1
cd "$root" || exit 1

# git, with the ownership check out of the way. This repository is usually
# built and gated inside a container that is not the owner of the tree, and git
# then refuses the repository outright - which would read as a release problem
# when it is a "you ran me in the wrong place" problem. Kept to this wrapper so
# no assertion has to know about it.
g() { git -c safe.directory='*' "$@"; }

checks=0
failures=0

ok() {
	checks=$((checks + 1))
	echo "ok    $1"
}

bad() {
	name=$1
	shift
	checks=$((checks + 1))
	failures=$((failures + 1))
	echo "FAIL  $name"
	for line in "$@"; do
		echo "      $line"
	done
}

tmpdir=$(mktemp -d "${TMPDIR:-/tmp}/lockwhy-release.XXXXXX") || exit 1
cleanup() { rm -rf "$tmpdir"; }
trap cleanup EXIT INT TERM

# make runs `git describe` in a child shell, where the wrapper above cannot
# reach. The environment form of the same exception is what carries it there;
# without it a foreign-owned tree makes the Makefile's version default come out
# as "(devel)" and the artifact assertion fails for a reason that has nothing to
# do with the release.
GIT_CONFIG_COUNT=1
GIT_CONFIG_KEY_0=safe.directory
GIT_CONFIG_VALUE_0='*'
export GIT_CONFIG_COUNT GIT_CONFIG_KEY_0 GIT_CONFIG_VALUE_0

tag=$(g describe --tags --exact-match 2>/dev/null || true)
echo "release-check: HEAD is $(g rev-parse --short HEAD), tag is ${tag:-<none>}"
echo

# --- 1. the worktree ---------------------------------------------------------
dirty=$(g status --porcelain 2>&1)
if [ -n "$dirty" ]; then
	bad "the worktree is clean" \
		"a release is a commit: anything uncommitted here is not in the tag" \
		"$dirty"
else
	ok "the worktree is clean"
fi

# --- 2. the tag --------------------------------------------------------------
if [ -z "$tag" ]; then
	bad "HEAD is a tag" \
		"no tag points at HEAD, so there is nothing to install by version" \
		"git describe --tags --exact-match printed nothing"
else
	kind=$(g cat-file -t "$tag" 2>/dev/null || echo missing)
	if [ "$kind" != "tag" ]; then
		bad "the tag is annotated" \
			"$tag is a $kind object" \
			"a lightweight tag carries no message, so the release notes have nowhere to live"
	else
		ok "HEAD is the annotated tag $tag"
	fi
fi

# --- 3. the CHANGELOG --------------------------------------------------------
if [ ! -f CHANGELOG.md ]; then
	bad "CHANGELOG.md exists" "no CHANGELOG.md at the repository root"
elif [ -z "$tag" ]; then
	bad "the CHANGELOG's first section is the version being released" \
		"there is no tag, so there is no version to compare it against"
else
	top=$(grep -m1 '^## ' CHANGELOG.md || true)
	case "$top" in
	"## $tag" | "## $tag "*)
		ok "the CHANGELOG's first section is $tag"
		;;
	*)
		bad "the CHANGELOG's first section is the version being released" \
			"expected a level-2 heading starting with \"## $tag\"" \
			"found: ${top:-no level-2 heading at all}"
		;;
	esac
fi

# --- 4. the artifact ---------------------------------------------------------
# The assertion is made on a binary built the way the release builds it, because
# that is the only object a user ever sees. Two failures are possible and they
# are not the same: a binary that lost the injected version (says `(devel)`), and
# a repository that hardcodes one (every build wears the release number).
if [ -z "$tag" ]; then
	bad "the binary reports the version it was built as" \
		"there is no tag, so there is nothing to compare the binary against"
else
	if make build >"$tmpdir/build.log" 2>&1; then
		# No VERSION on the command line: the point is the build a release
		# actually performs, where the Makefile asks the tag itself. Passing
		# VERSION here would make this assertion about my own argument.
		reported=$(./bin/lockwhy version 2>&1)
		if [ "$reported" = "lockwhy $tag" ]; then
			ok "make build reports $tag, taken from the tag"
		else
			bad "the release build reports the version it was built as" \
				"make build, with the version taken from git describe --exact-match" \
				"expected: lockwhy $tag" \
				"the binary says: $reported"
		fi
	else
		bad "the release build reports the version it was built as" \
			"the release build did not run: make build" \
			"$(tail -n 5 "$tmpdir/build.log")"
	fi
	# The other direction, with the stamping turned off. At a tagged commit a
	# plain `go build` legitimately reports the tag - Go stamps the main
	# module's version from VCS, which is the second source this release
	# documents, not a leak in the first one. So "does the number come from the
	# source instead of the tag" can only be asked of a build that was told
	# nothing by either: -buildvcs=false removes the stamping, and no -ldflags
	# removes the injection. If that build still names the release, the number
	# is a literal in the source, and every build from every branch wears it.
	if go build -buildvcs=false -o "$tmpdir/plain" ./cmd/lockwhy >"$tmpdir/plain.log" 2>&1; then
		plain=$("$tmpdir/plain" version 2>&1)
		case "$plain" in
		"lockwhy $tag")
			bad "a build with no version of its own does not claim the release" \
				"built with -buildvcs=false and no injected version, it still reports $tag" \
				"so the number is a literal in the source, and any build would wear it"
			;;
		*)
			ok "a build with no version of its own says $plain, not $tag"
			;;
		esac
	else
		bad "a build with no version of its own does not claim the release" \
			"the unstamped build did not run" \
			"$(tail -n 5 "$tmpdir/plain.log")"
	fi
fi

# --- 5. the branches ---------------------------------------------------------
dev=$(g rev-parse --verify --quiet dev 2>/dev/null || true)
main=$(g rev-parse --verify --quiet main 2>/dev/null || true)
tagcommit=""
[ -n "$tag" ] && tagcommit=$(g rev-parse --verify --quiet "$tag^{commit}" 2>/dev/null || true)
if [ -z "$dev" ]; then
	bad "dev and main are the same commit" "there is no dev branch"
elif [ -z "$main" ]; then
	bad "dev and main are the same commit" \
		"there is no main branch" \
		"dev is $(echo "$dev" | cut -c1-7); a release with one branch has no stable ref to look at"
elif [ "$dev" != "$main" ]; then
	bad "dev and main are the same commit" \
		"dev  is $(echo "$dev" | cut -c1-7)" \
		"main is $(echo "$main" | cut -c1-7)"
elif [ -n "$tagcommit" ] && [ "$tagcommit" != "$dev" ]; then
	bad "the tag is the tip of dev" \
		"$tag points at $(echo "$tagcommit" | cut -c1-7)" \
		"dev is at $(echo "$dev" | cut -c1-7)"
else
	ok "dev == main == ${tag:-the same commit}"
fi

# --- 6. the dependency graph -------------------------------------------------
# Zero third-party modules is what makes the install line one command on a
# machine that has nothing but a Go toolchain. A release that quietly grew one
# dependency still builds here, and stops building there.
if deps=$(go list -m all 2>"$tmpdir/deps.log"); then
	n=$(printf '%s\n' "$deps" | tail -n +2 | wc -l | tr -d ' ')
	if [ "$n" != "0" ]; then
		bad "no third-party modules" \
			"$n module(s) beyond this one:" \
			"$(printf '%s\n' "$deps" | tail -n +2 | tr '\n' ' ')"
	else
		ok "deps=0"
	fi
else
	bad "no third-party modules" \
		"the module graph could not be listed" \
		"$(tail -n 5 "$tmpdir/deps.log")"
fi

echo
if [ "$failures" -ne 0 ]; then
	echo "release-check: $failures of $checks assertion(s) failed"
	exit 1
fi
echo "release-check: $checks assertion(s) passed"
