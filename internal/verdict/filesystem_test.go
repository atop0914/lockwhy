package verdict

import (
	"errors"
	"strings"
	"testing"

	"github.com/atop0914/lockwhy/internal/fsinfo"
	"github.com/atop0914/lockwhy/internal/locks"
	"github.com/atop0914/lockwhy/internal/probe"
)

func info(magic int64) fsinfo.Info { return fsinfo.Classify(magic) }

const (
	magicTmpfs = 0x01021994
	magicV9FS  = 0x01021997
	magicNFS   = 0x6969
)

// The direction rule, stated first because everything else follows from it: a
// filesystem may take an answer away, never give one back.
func TestFilesystemOnlyEverRemovesAFree(t *testing.T) {
	free := Judge(mustParse(t), target(), wants(t, locks.ClassFlock, locks.AccessWrite, "0:EOF"))
	if free.Kind != Free {
		t.Fatalf("fixture should be free, got %v", free.Kind)
	}
	for _, fs := range []fsinfo.Info{
		info(magicV9FS),
		info(magicNFS),
		info(0xbeefcafe),
		fsinfo.Failed(errors.New("EACCES")),
	} {
		got := ApplyFilesystem(free, fs)
		if got.Kind == Free {
			t.Fatalf("%s: free survived; the whole point is that it cannot", fs.Label())
		}
		if got.Kind != Unknown {
			t.Fatalf("%s: got %v want unknown", fs.Label(), got.Kind)
		}
	}
}

// A filesystem the rules were measured on must pass through sentence for
// sentence. A caveat printed on overlayfs and tmpfs too would train readers to
// skip caveats, and then the one that matters goes unread.
func TestMeasuredFilesystemChangesNothing(t *testing.T) {
	tbl := mustParse(t, flockWrite)
	free := Judge(tbl, target(), wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:EOF"))
	blocked := Judge(tbl, target(), wants(t, locks.ClassFlock, locks.AccessWrite, "0:EOF"))

	for _, tc := range []struct {
		name string
		in   Answer
	}{
		{"free", free},
		{"blocked", blocked},
	} {
		got := ApplyFilesystem(tc.in, info(magicTmpfs))
		if got.Kind != tc.in.Kind {
			t.Fatalf("%s: kind changed from %v to %v", tc.name, tc.in.Kind, got.Kind)
		}
		if len(got.Reasons) != len(tc.in.Reasons) {
			t.Fatalf("%s: reasons grew from %d to %d: %q", tc.name, len(tc.in.Reasons), len(got.Reasons), got.Reasons)
		}
		for i := range got.Reasons {
			if got.Reasons[i] != tc.in.Reasons[i] {
				t.Fatalf("%s: reason %d rewritten:\n got %q\nwant %q", tc.name, i, got.Reasons[i], tc.in.Reasons[i])
			}
		}
		if len(got.By) != len(tc.in.By) {
			t.Fatalf("%s: records changed", tc.name)
		}
	}
}

// On a merged filesystem the free verdict must go, and the sentence has to say
// which mechanism took it: otherwise the reader learns "unknown" and nothing
// about where to look next.
func TestMergedFilesystemRefusesToCallItFree(t *testing.T) {
	free := Judge(mustParse(t), target(), wants(t, locks.ClassFlock, locks.AccessWrite, "0:EOF"))
	got := ApplyFilesystem(free, info(magicV9FS))
	if got.Kind != Unknown {
		t.Fatalf("got %v want unknown", got.Kind)
	}
	if !hasReason(got, "v9fs") {
		t.Fatalf("the sentence must name the filesystem: %q", got.Reasons)
	}
	if !hasReason(got, "POSIX record") {
		t.Fatalf("the sentence must say what the kernel does there: %q", got.Reasons)
	}
	if len(got.By) != 0 {
		t.Fatalf("an unknown answer carries blockers: %+v", got.By)
	}
	for _, r := range got.Reasons {
		if strings.HasPrefix(r, "free:") {
			t.Fatalf("an unknown answer kept its free wording: %q", r)
		}
	}
}

// A refusal stands on a merged filesystem: the record is real. What has to go
// is any confidence that the two spaces are separate.
func TestMergedFilesystemKeepsABlockedAndSaysWhatItCosts(t *testing.T) {
	blocked := Judge(mustParse(t, posixW0to9), target(), wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:EOF"))
	if blocked.Kind != Blocked {
		t.Fatalf("fixture should be blocked, got %v", blocked.Kind)
	}
	got := ApplyFilesystem(blocked, info(magicV9FS))
	if got.Kind != Blocked {
		t.Fatalf("blocked became %v; the direction rule forbids making an answer more optimistic", got.Kind)
	}
	if len(got.By) != len(blocked.By) {
		t.Fatalf("the refusing records were dropped: %+v", got.By)
	}
	if !hasReason(got, "v9fs") {
		t.Fatalf("the refusal must disclose the filesystem: %q", got.Reasons)
	}
	if !strings.Contains(got.Reasons[0], "blocked") {
		t.Fatalf("the first sentence must still carry the verdict word: %q", got.Reasons[0])
	}
}

// An unrecognised magic is not a filesystem to be trusted either: this project
// has measured overlayfs, tmpfs and the rest of the table, and nothing else.
func TestUnverifiedFilesystemRefusesToCallItFree(t *testing.T) {
	free := Judge(mustParse(t), target(), wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:EOF"))
	got := ApplyFilesystem(free, info(0xbeefcafe))
	if got.Kind != Unknown {
		t.Fatalf("got %v want unknown", got.Kind)
	}
	if !hasReason(got, "0xbeefcafe") {
		t.Fatalf("the hex magic must appear, not a guess at a name: %q", got.Reasons)
	}
	if !hasReason(got, "never measured") {
		t.Fatalf("the sentence must say why: %q", got.Reasons)
	}
}

// When statfs fails there is nothing to name. The answer still cannot be free,
// and the report must carry the reason statfs gave.
func TestUnreadableFilesystemRefusesToCallItFree(t *testing.T) {
	free := Judge(mustParse(t), target(), wants(t, locks.ClassFlock, locks.AccessWrite, "0:EOF"))
	got := ApplyFilesystem(free, fsinfo.Failed(errors.New("permission denied")))
	if got.Kind != Unknown {
		t.Fatalf("got %v want unknown", got.Kind)
	}
	if !hasReason(got, "permission denied") {
		t.Fatalf("the statfs error must be quoted: %q", got.Reasons)
	}
}

// An answer that was already unknown has nothing to lower, and piling a second
// explanation on it would make the first one harder to find.
func TestFilesystemIsNotAppliedToAnUnknown(t *testing.T) {
	lease := Judge(mustParse(t), target(), wants(t, locks.ClassLease, locks.AccessRead, "0:EOF"))
	if lease.Kind != Unknown {
		t.Fatalf("lease fixture should be unknown, got %v", lease.Kind)
	}
	got := ApplyFilesystem(lease, info(magicV9FS))
	if got.Kind != Unknown {
		t.Fatalf("kind changed to %v", got.Kind)
	}
	if len(got.Reasons) != len(lease.Reasons) {
		t.Fatalf("reasons grew: %q -> %q", lease.Reasons, got.Reasons)
	}
}

// The probe runs before this adjustment, so the combined order has to keep the
// direction rule: a probe that turned free into blocked is not undone here.
func TestProbeThenFilesystemKeepsTheRefusal(t *testing.T) {
	w := wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:EOF")
	answer := ApplyProbe(Judge(mustParse(t), target(), w), evidenceOf(w,
		attemptOf(w, probe.MechPOSIX, probe.Refused, "EAGAIN")))
	if answer.Kind != Blocked {
		t.Fatalf("probe should have blocked, got %v", answer.Kind)
	}
	got := ApplyFilesystem(answer, info(magicV9FS))
	if got.Kind != Blocked {
		t.Fatalf("the merged filesystem undid the probe's refusal: %v", got.Kind)
	}
}
