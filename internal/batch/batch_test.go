package batch

import (
	"embed"
	"strings"
	"testing"

	"github.com/atop0914/lockwhy/internal/fsinfo"
	"github.com/atop0914/lockwhy/internal/locks"
	"github.com/atop0914/lockwhy/internal/probe"
	"github.com/atop0914/lockwhy/internal/verdict"
)

var testDev = locks.Dev{Major: 129, Minor: 5}

// overlay is a filesystem the rules were measured on, so a free answer stays
// free. Using an unverified one here would let every "free" assertion pass for
// the wrong reason.
var overlay = fsinfo.Info{Magic: 0x794c7630, Name: "overlayfs", Class: fsinfo.Measured}

func posix(pid int, ino uint64) locks.Lock {
	return locks.Lock{
		ID: 7, Class: locks.ClassPOSIX, Mode: "ADVISORY", Access: locks.AccessWrite,
		PID: pid, Dev: testDev, Inode: ino, Start: 0, EndIsEOF: true,
	}
}

// tableWith is the one reading every assertion below is made from.
func tableWith(lks ...locks.Lock) *locks.Table {
	return &locks.Table{Source: "/proc/locks", Locks: lks, Lines: len(lks)}
}

func item(ino uint64) Item {
	return Item{
		Path:   "target",
		Target: locks.Target{Path: "target", Dev: testDev, Inode: ino},
		Where:  overlay,
	}
}

func wantWrite() Question {
	return Question{
		Want:  verdict.Want{Class: locks.ClassPOSIX, Access: locks.AccessWrite, Span: verdict.WholeFile()},
		Asked: true,
	}
}

func kinds(t *testing.T, answers []Answer) []string {
	t.Helper()
	out := make([]string, len(answers))
	for i, a := range answers {
		if a.Answer == nil {
			out[i] = "none"
			continue
		}
		out[i] = a.Answer.Kind.String()
	}
	return out
}

// Four targets, one table. The blocked one must be blocked, the untouched one
// free, and the one whose path could not be resolved unknown - all from the
// same reading.
func TestOneTableAnswersEveryTarget(t *testing.T) {
	tbl := tableWith(posix(4242, 11))
	items := []Item{item(11), item(12)}
	missing := Item{Path: "gone", Problem: "stat gone: no such file or directory"}
	items = append(items, missing)

	answers := Run(tbl, items, wantWrite())
	got := kinds(t, answers)
	want := []string{"blocked", "free", "unknown"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("target %d: got %s want %s (all: %v)", i, got[i], want[i], got)
		}
	}
}

// The reverse assertion for "a bad target only spoils itself": the failure
// sentence must belong to the failed target, and the neighbours must be
// untouched. A batch that turned every answer unknown because one path was a
// typo would be useless exactly when it is needed.
func TestABadTargetDoesNotDamageItsNeighbours(t *testing.T) {
	tbl := tableWith(posix(4242, 11))
	items := []Item{
		{Path: "gone", Problem: "stat gone: no such file or directory"},
		item(11),
		item(12),
	}
	answers := Run(tbl, items, wantWrite())

	if answers[1].Answer.Kind != verdict.Blocked {
		t.Fatalf("the locked target became %s because a neighbour failed", answers[1].Answer.Kind)
	}
	if !strings.Contains(answers[1].Answer.Reasons[0], "blocked") {
		t.Fatalf("the blocked target lost its own reason: %q", answers[1].Answer.Reasons[0])
	}
	if answers[2].Answer.Kind != verdict.Free {
		t.Fatalf("the free target became %s", answers[2].Answer.Kind)
	}
	if !strings.Contains(answers[0].Answer.Reasons[0], "gone") {
		t.Fatalf("the failed target's reason does not name it: %q", answers[0].Answer.Reasons[0])
	}
	for _, other := range []string{answers[1].Answer.Reasons[0], answers[2].Answer.Reasons[0]} {
		if strings.Contains(other, "gone") {
			t.Fatalf("a neighbour's reason mentions the failed target: %q", other)
		}
	}
}

// A zero device is the shape a failed lookup leaves behind, and matching 0:0
// against the table would attribute an unrelated file's locks to this one.
func TestAnUnresolvedTargetIsNeverMatchedAgainstDeviceZero(t *testing.T) {
	anonymous := posix(4242, 11)
	anonymous.Dev = locks.Dev{}
	tbl := tableWith(anonymous)
	items := []Item{{Path: "gone", Problem: "stat gone: no such file or directory"}}

	answers := Run(tbl, items, wantWrite())
	if answers[0].Answer.Kind != verdict.Unknown {
		t.Fatalf("got %s want unknown: a zero device must not collect records", answers[0].Answer.Kind)
	}
	if len(answers[0].Answer.By) != 0 {
		t.Fatalf("the failed target collected %d record(s) from device 0:0", len(answers[0].Answer.By))
	}
}

func TestWorstRanksUnknownAboveBlockedAboveFree(t *testing.T) {
	blocked := Answer{Answer: &verdict.Answer{Kind: verdict.Blocked}}
	free := Answer{Answer: &verdict.Answer{Kind: verdict.Free}}
	unknown := Answer{Answer: &verdict.Answer{Kind: verdict.Unknown}}
	noQuestion := Answer{}

	cases := []struct {
		name    string
		answers []Answer
		want    verdict.Kind
	}{
		{"all free", []Answer{free, free}, verdict.Free},
		{"one blocked", []Answer{free, blocked}, verdict.Blocked},
		{"unknown outranks blocked", []Answer{blocked, unknown}, verdict.Unknown},
		{"no verdicts at all", []Answer{noQuestion, noQuestion}, verdict.Free},
		{"a verdict outranks no verdict", []Answer{noQuestion, blocked}, verdict.Blocked},
	}
	for _, c := range cases {
		if got := Worst(c.answers); got != c.want {
			t.Errorf("%s: got %s want %s", c.name, got, c.want)
		}
	}
}

// Without -want there is no verdict, and inventing "free" would answer a
// question nobody asked.
func TestNoQuestionLeavesNoVerdict(t *testing.T) {
	answers := Run(tableWith(posix(4242, 11)), []Item{item(11)}, Question{})
	if answers[0].Answer != nil {
		t.Fatalf("a listing run produced a %s verdict", answers[0].Answer.Kind)
	}
}

// A listing run must not print "no records" for a table that was never read:
// that is the single most dangerous sentence this tool can emit.
func TestAnUnreadTableIsUnknownEvenWithoutAQuestion(t *testing.T) {
	answers := Run(nil, []Item{item(11)}, Question{})
	if answers[0].Answer == nil {
		t.Fatal("an unread table produced no answer at all")
	}
	if answers[0].Answer.Kind != verdict.Unknown {
		t.Fatalf("got %s want unknown", answers[0].Answer.Kind)
	}
	if !strings.Contains(answers[0].Answer.Reasons[0], "was not read") {
		t.Fatalf("the reason does not say the table was missing: %q", answers[0].Answer.Reasons[0])
	}
}

// The trial lock runs after the table has been judged, so the callback sees a
// verdict to decide on, and a refusal is able to move free to blocked.
func TestTheProofIsAskedWithTheJudgedAnswer(t *testing.T) {
	tbl := tableWith(posix(4242, 11))
	var sawKind verdict.Kind
	probed := item(11)
	probed.Probe = func(a verdict.Answer) *probe.Evidence {
		sawKind = a.Kind
		return &probe.Evidence{Attempts: []probe.Attempt{{
			Mechanism: probe.MechPOSIX,
			Outcome:   probe.Refused,
			Called:    true,
			Code:      "EAGAIN",
		}}}
	}
	answers := Run(tbl, []Item{probed}, wantWrite())

	if sawKind != verdict.Blocked {
		t.Fatalf("the callback saw %s; the table's own verdict must be formed first", sawKind)
	}
	if answers[0].Evidence == nil {
		t.Fatal("the evidence was dropped instead of carried")
	}
	if answers[0].Answer.Kind != verdict.Blocked {
		t.Fatalf("a refusal measured by the kernel left the answer at %s", answers[0].Answer.Kind)
	}
}

// The package's own sources, embedded so the assertion below does not depend on
// the working directory: `go test -c` and a test binary run from /tmp would
// otherwise scan nothing and pass.
//
//go:embed batch.go
var sources embed.FS

// One table, N answers. The guarantee is structural: this package cannot read a
// table, so it cannot read a second one. If someone later adds a convenience
// helper that opens the table per target, every answer in a batch would come
// from a different instant and the code would still look correct.
func TestThisPackageCannotReadASecondTable(t *testing.T) {
	body, err := sources.ReadFile("batch.go")
	if err != nil {
		t.Fatalf("read embedded source: %v", err)
	}
	if len(body) < 1000 {
		t.Fatalf("embedded %d bytes: this assertion would pass on an empty file", len(body))
	}
	forbidden := []string{"locks.System", "locks.Parse", "os.Open", "syscall.", ".Table()"}
	for _, call := range forbidden {
		if strings.Contains(string(body), call) {
			t.Errorf("batch.go contains %s: a batch must answer from the one table it was given", call)
		}
	}
}
