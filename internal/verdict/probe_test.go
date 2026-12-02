package verdict

import (
	"strings"
	"testing"
	"time"

	"github.com/atop0914/lockwhy/internal/locks"
	"github.com/atop0914/lockwhy/internal/probe"
)

var probeAt = time.Date(2026, 12, 2, 20, 33, 46, 0, time.UTC)

func probeIntent(w Want) probe.Intent {
	return probe.Intent{Class: w.Class, Access: w.Access, Start: w.Start, End: w.End,
		EndIsEOF: w.EndIsEOF}
}

func attemptOf(w Want, m probe.Mechanism, out probe.Outcome, code string) probe.Attempt {
	return probe.Attempt{Mechanism: m, Intent: probeIntent(w), Outcome: out, Called: true, Code: code, At: probeAt}
}

func evidenceOf(w Want, attempts ...probe.Attempt) probe.Evidence {
	return probe.Evidence{Intent: probeIntent(w), Attempts: attempts}
}

func hasPrefixReason(a Answer, prefix string) bool {
	return len(a.Reasons) > 0 && strings.HasPrefix(a.Reasons[0], prefix)
}

// The direction that must never happen. A record in the table is evidence that
// something refuses someone; a granted trial says the asker is allowed, which is
// exactly true when the asker is the holder.
func TestProbeCannotTurnBlockedIntoFree(t *testing.T) {
	w := wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:10")
	a := Judge(mustParse(t, posixW0to9), target(), w)
	if a.Kind != Blocked {
		t.Fatalf("fixture is not blocked: %v", a.Kind)
	}

	got := ApplyProbe(a, evidenceOf(w,
		attemptOf(w, probe.MechPOSIX, probe.Succeeded, ""),
		attemptOf(w, probe.MechOFD, probe.Succeeded, "")))

	if got.Kind != Blocked {
		t.Fatalf("a granted trial cleared a held lock: %v", got.Kind)
	}
	if !hasReason(got, "two witnesses disagree") {
		t.Fatalf("the disagreement was not explained: %v", got.Reasons)
	}
	for _, r := range got.Reasons {
		if strings.Contains(r, "free:") {
			t.Fatalf("a blocked answer printed a free sentence: %q", r)
		}
	}
}

// The one direction an attempt may move it, and the sentence that carries the
// verdict word has to move with it.
func TestProbeTurnsFreeIntoBlockedAndSaysWhy(t *testing.T) {
	w := wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:10")
	a := Judge(mustParse(t), target(), w)
	if a.Kind != Free {
		t.Fatalf("empty table is not free: %v", a.Kind)
	}

	got := ApplyProbe(a, evidenceOf(w, attemptOf(w, probe.MechPOSIX, probe.Refused, "EAGAIN")))

	if got.Kind != Blocked {
		t.Fatalf("a refused trial did not block: %v", got.Kind)
	}
	want := "blocked: no record in the table conflicts with [0,10), but the kernel refused a real " +
		"F_SETLK write [0,10) at 20:33:46; the table is older than the attempt, or the record that " +
		"refuses it is not one this table lists"
	if got.Reasons[0] != want {
		t.Fatalf("first sentence:\n got %q\nwant %q", got.Reasons[0], want)
	}
	for _, r := range got.Reasons {
		if strings.Contains(r, "free:") {
			t.Fatalf("the answer moved to blocked but still prints a free sentence: %q", r)
		}
	}
}

// An attempt that never reached the kernel, or that the kernel rejected for its
// own reasons, is not a refusal: the verdict must be exactly what the table said.
func TestProbeWithoutEvidenceChangesNothing(t *testing.T) {
	w := wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:10")
	notAsked := probe.Attempt{Mechanism: probe.MechPOSIX, Intent: probeIntent(w), Outcome: probe.Unproven,
		At: probeAt, Reason: "the file could not be opened for the attempt (permission denied)"}
	rejected := attemptOf(w, probe.MechPOSIX, probe.Unproven, "EBADF")

	for _, ev := range []probe.Evidence{
		evidenceOf(w, notAsked),
		evidenceOf(w, rejected),
		evidenceOf(w),
	} {
		free := ApplyProbe(Judge(mustParse(t), target(), w), ev)
		if free.Kind != Free {
			t.Fatalf("a trial with no evidence blocked a free file: %v (%v)", free.Kind, free.Reasons)
		}
		blocked := ApplyProbe(Judge(mustParse(t, posixW0to9), target(), w), ev)
		if blocked.Kind != Blocked {
			t.Fatalf("a trial with no evidence freed a held lock: %v", blocked.Kind)
		}
	}
}

// Unknown is not a weaker free: it is the answer that says this tool could not
// establish the context, and a trial must not be allowed to fill that in.
func TestProbeIsNotAppliedToAnUnknown(t *testing.T) {
	w := wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:10")
	a := Judge(nil, target(), w)
	if a.Kind != Unknown {
		t.Fatalf("an unread table is not unknown: %v", a.Kind)
	}

	// An attempt that somehow ran must not be shown beside an unknown verdict:
	// "granted" next to "unknown" reads as a free answer with a caveat.
	got := ApplyProbe(a, evidenceOf(w, attemptOf(w, probe.MechPOSIX, probe.Succeeded, "")))
	if got.Kind != Unknown {
		t.Fatalf("a granted trial turned an unknown into %v", got.Kind)
	}
	for _, r := range got.Reasons {
		if strings.HasPrefix(r, "probe:") {
			t.Fatalf("an unused attempt was still printed: %q", r)
		}
	}

	// The reason for not asking is printed, so the flag does not look ignored.
	got = ApplyProbe(a, probe.Evidence{Skipped: "the answer is unknown"})
	if !hasReason(got, "probe: not attempted, because the answer is unknown") {
		t.Fatalf("the missing trial was not explained: %v", got.Reasons)
	}
}

// Agreement is worth one sentence in both directions: it is the difference
// between an inference and a measurement.
func TestProbeAgreementIsStated(t *testing.T) {
	w := wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:10")

	blocked := ApplyProbe(Judge(mustParse(t, posixW0to9), target(), w),
		evidenceOf(w, attemptOf(w, probe.MechPOSIX, probe.Refused, "EAGAIN")))
	if !hasReason(blocked, "confirmed: a real attempt was refused as well") {
		t.Fatalf("a refusal beside a held record was not called confirmation: %v", blocked.Reasons)
	}
	if !hasPrefixReason(blocked, "blocked:") {
		t.Fatalf("the verdict sentence changed: %v", blocked.Reasons)
	}

	free := ApplyProbe(Judge(mustParse(t), target(), w),
		evidenceOf(w, attemptOf(w, probe.MechPOSIX, probe.Succeeded, "")))
	if !hasReason(free, "confirmed: the kernel granted a real attempt") {
		t.Fatalf("a granted trial beside an empty table was not called confirmation: %v", free.Reasons)
	}
	if !hasPrefixReason(free, "free:") {
		t.Fatalf("the verdict sentence changed: %v", free.Reasons)
	}
}

// The attempt's own lines are appended after the sentences that interpret them,
// and the side effect is admitted once, at the end.
func TestProbeLinesAreAppendedInOrder(t *testing.T) {
	w := wants(t, locks.ClassPOSIX, locks.AccessWrite, "0:10")
	got := ApplyProbe(Judge(mustParse(t), target(), w),
		evidenceOf(w, attemptOf(w, probe.MechPOSIX, probe.Succeeded, "")))

	var probeLines, sideLines int
	for i, r := range got.Reasons {
		switch {
		case strings.HasPrefix(r, "probe: "):
			probeLines++
		case strings.HasPrefix(r, "side effect: "):
			sideLines++
			if i < len(got.Reasons)-1 {
				t.Fatalf("the side effect sentence is not last: %v", got.Reasons)
			}
		}
	}
	if probeLines != 1 || sideLines != 1 {
		t.Fatalf("probe lines %d side effect lines %d: %v", probeLines, sideLines, got.Reasons)
	}
}
