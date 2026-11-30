package owner

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/atop0914/lockwhy/internal/locks"
)

// fakeProc is a /proc that fails on purpose. Every rule in this package is a
// decision about what to do when a read fails, so the fake has to be able to
// produce each failure exactly: absent process, denied process, unreadable
// descriptor, and a clock that runs out.
type fakeProc struct {
	pids    []int
	pidsErr error
	comms   map[int]string
	commErr map[int]error
	fds     map[int][]FD
	fdErr   map[int]error
	ns      string
	nsErr   error
	// onFD runs after each descriptor table is answered, which is how the
	// deadline test moves the clock.
	onFD func()
}

func (f *fakeProc) PIDs() ([]int, error)       { return f.pids, f.pidsErr }
func (f *fakeProc) Namespace() (string, error) { return f.ns, f.nsErr }

func (f *fakeProc) Comm(pid int) (string, error) {
	if err, ok := f.commErr[pid]; ok {
		return "", err
	}
	if c, ok := f.comms[pid]; ok {
		return c + "\n", nil
	}
	return "", fmt.Errorf("read /proc/%d/comm: %w", pid, fs.ErrNotExist)
}

func (f *fakeProc) FDs(pid int) ([]FD, error) {
	defer func() {
		if f.onFD != nil {
			f.onFD()
		}
	}()
	if err, ok := f.fdErr[pid]; ok {
		return nil, err
	}
	return f.fds[pid], nil
}

var testDev = locks.Dev{Major: 0, Minor: 129}

func TestNameOfReadsTheKernelName(t *testing.T) {
	fsys := &fakeProc{comms: map[int]string{791: "nginx"}}
	n := NameOf(fsys, 791)
	if n.State != NameKnown {
		t.Fatalf("state: got %v want NameKnown", n.State)
	}
	if n.Comm != "nginx" {
		t.Fatalf("comm: got %q want %q (the trailing newline must not travel with it)", n.Comm, "nginx")
	}
	if a, ok := n.Annotation(); !ok || a != "(nginx)" {
		t.Fatalf("annotation: got %q ok=%v", a, ok)
	}
	if lines := n.Lines(); len(lines) != 0 {
		t.Fatalf("a plain name needs no explanation: %q", lines)
	}
}

// A pid that is absent and a pid that refuses to be read are two different
// facts, and the reader acts differently on each.
func TestNameOfSeparatesAbsentFromUnreadable(t *testing.T) {
	fsys := &fakeProc{
		comms:   map[int]string{2: "kthreadd"},
		commErr: map[int]error{3: fmt.Errorf("read /proc/3/comm: %w", fs.ErrPermission)},
	}
	if n := NameOf(fsys, 1); n.State != NameNotListed {
		t.Errorf("absent pid: state %v want NameNotListed", n.State)
	}
	if n := NameOf(fsys, 3); n.State != NameUnreadable {
		t.Errorf("denied pid: state %v want NameUnreadable", n.State)
	}
}

// The kernel's -1 is an answer, not a gap. Rendering it as an empty name, a
// dash, or a failed lookup would all be inventions.
func TestNameOfNoOwnerIsAnAnswer(t *testing.T) {
	n := NameOf(&fakeProc{}, locks.NoOwner)
	if n.State != NameNoProcess {
		t.Fatalf("state: got %v want NameNoProcess", n.State)
	}
	if _, ok := n.Annotation(); ok {
		t.Fatal("a lock with no owning process must not render a name")
	}
	if len(n.Lines()) != 0 {
		t.Fatalf("the record line already says no process owns it: %q", n.Lines())
	}
}

// A task name comes from the kernel and can hold anything. A newline in it would
// split the report line into a record that is not a record.
func TestNameAnnotationKeepsHostileNamesOnOneLine(t *testing.T) {
	cases := []struct {
		comm string
		want string
	}{
		{"Web Content", "(Web Content)"},
		{"we\nird", `("we\nird")`},
		{"paren)", `("paren)")`},
		{"tab\there", `("tab\there")`},
	}
	for _, tc := range cases {
		n := Name{PID: 5, State: NameKnown, Comm: tc.comm}
		got, ok := n.Annotation()
		if !ok {
			t.Fatalf("%q: no annotation", tc.comm)
		}
		if got != tc.want {
			t.Errorf("%q: got %s want %s", tc.comm, got, tc.want)
		}
		if strings.ContainsAny(got, "\n\t") {
			t.Errorf("%q: annotation still breaks the line: %q", tc.comm, got)
		}
	}
}

// An empty task name is a real kernel answer. Omitting it would leave the reader
// unable to tell it from a name that was never read.
func TestEmptyTaskNameIsStated(t *testing.T) {
	n := Name{PID: 7, State: NameKnown, Comm: ""}
	if _, ok := n.Annotation(); ok {
		t.Fatal("empty parentheses would read as a name and say nothing")
	}
	lines := n.Lines()
	if len(lines) != 1 || !strings.Contains(lines[0], "empty") {
		t.Fatalf("an empty task name must be stated: %q", lines)
	}
}

func TestScanFindsTheProcessHoldingTheFile(t *testing.T) {
	fsys := &fakeProc{
		pids:  []int{10, 11, 12},
		comms: map[int]string{12: "python3"},
		fds: map[int][]FD{
			10: {{Num: 0, Dev: testDev, Inode: 99}},
			11: {{Num: 3, Dev: locks.Dev{Major: 8, Minor: 1}, Inode: 5}},
			12: {{Num: 4, Dev: testDev, Inode: 555}, {Num: 9, Dev: testDev, Inode: 555}},
		},
		ns: "pid:[4026531836]",
	}
	s := ScanFor(fsys, testDev, 555, DefaultLimits())
	if s.State != ScanFound {
		t.Fatalf("state: got %v want ScanFound (%v)", s.State, s.Lines())
	}
	if !s.Complete() {
		t.Fatalf("a clean walk is complete: %v", s.Lines())
	}
	if len(s.Matches) != 1 || s.Matches[0].PID != 12 {
		t.Fatalf("matches: %+v", s.Matches)
	}
	if got := s.Matches[0].FDs; len(got) != 2 || got[0] != 4 || got[1] != 9 {
		t.Fatalf("descriptors: %v want [4 9]", got)
	}
	lines := strings.Join(s.Lines(), " ")
	if !strings.Contains(lines, "pid 12 (python3) fd 4,9") {
		t.Fatalf("the sentence should name the process and its descriptors: %q", lines)
	}
	if !strings.Contains(lines, "this does not prove which") {
		t.Fatalf("listing descriptors must not be presented as identifying the holder: %q", lines)
	}
}

// An inode number is only unique inside one filesystem. Matching on it alone
// would attribute a lock to a process that has a different file open.
func TestScanIgnoresTheSameInodeOnAnotherDevice(t *testing.T) {
	fsys := &fakeProc{
		pids: []int{20},
		fds: map[int][]FD{
			20: {{Num: 5, Dev: locks.Dev{Major: 8, Minor: 1}, Inode: 555}},
		},
	}
	s := ScanFor(fsys, testDev, 555, DefaultLimits())
	if s.State != ScanNothing {
		t.Fatalf("state: got %v want ScanNothing (%v)", s.State, s.Lines())
	}
}

// A zero device would match the anonymous device: the same class of mistake as
// matching on the inode alone, one layer down.
func TestScanRefusesAZeroDevice(t *testing.T) {
	fsys := &fakeProc{
		pids: []int{20},
		fds:  map[int][]FD{20: {{Num: 5, Dev: locks.Dev{}, Inode: 555}}},
	}
	s := ScanFor(fsys, locks.Dev{}, 555, DefaultLimits())
	if s.State != ScanIncomplete {
		t.Fatalf("state: got %v want ScanIncomplete", s.State)
	}
	if len(s.Matches) != 0 {
		t.Fatalf("a zero device matched something: %+v", s.Matches)
	}
	if s.Err == nil {
		t.Fatal("refusing a zero device must say why")
	}
}

// Processes exit while the walk is running; on a busy machine that is the
// normal case, not an anomaly. An exited process has no descriptors left, so it
// is not a gap — and counting it as one would mark almost every walk incomplete.
func TestScanIgnoresAProcessThatExitsMidWalk(t *testing.T) {
	fsys := &fakeProc{
		pids:  []int{60, 61},
		fds:   map[int][]FD{60: {{Num: 3, Dev: testDev, Inode: 555}}},
		fdErr: map[int]error{61: fmt.Errorf("read /proc/61/fd: %w", fs.ErrNotExist)},
		ns:    "pid:[4026531836]",
	}
	s := ScanFor(fsys, testDev, 555, DefaultLimits())
	if s.State != ScanFound || !s.Complete() {
		t.Fatalf("state %v complete %v: an exited process is not a hole (%q)", s.State, s.Complete(), s.Lines())
	}
	if s.Gone != 1 {
		t.Fatalf("gone: got %d want 1", s.Gone)
	}

	// The same thing with nothing found: still an absence, still complete.
	fsys.fds = map[int][]FD{60: {{Num: 3, Dev: testDev, Inode: 99}}}
	if s := ScanFor(fsys, testDev, 555, DefaultLimits()); s.State != ScanNothing || !s.Complete() {
		t.Fatalf("state %v complete %v: an exited process cannot make an absence unproven", s.State, s.Complete())
	}
}

// One process we were not allowed to read is enough to make "nothing found"
// untrue: that process is exactly the one that might hold the lock.
func TestDeniedProcessMakesTheScanIncomplete(t *testing.T) {
	fsys := &fakeProc{
		pids:  []int{30, 31},
		fds:   map[int][]FD{30: {{Num: 3, Dev: testDev, Inode: 99}}},
		fdErr: map[int]error{31: fmt.Errorf("read /proc/31/fd: %w", fs.ErrPermission)},
		ns:    "pid:[4026531836]",
	}
	s := ScanFor(fsys, testDev, 555, DefaultLimits())
	if s.State != ScanIncomplete {
		t.Fatalf("state: got %v want ScanIncomplete", s.State)
	}
	if s.Complete() {
		t.Fatal("a denied process cannot be a complete scan")
	}
	lines := strings.Join(s.Lines(), " ")
	if !strings.Contains(lines, "permission denied") {
		t.Fatalf("the gap must name its cause: %q", lines)
	}
	if strings.Contains(lines, "no process visible") {
		t.Fatalf("a denied process was reported as an absence: %q", lines)
	}
	if !strings.Contains(lines, "not an empty one") {
		t.Fatalf("the report must refuse the empty reading: %q", lines)
	}
}

// A descriptor that could not be resolved could be the one. Calling the scan
// complete would turn a hole into evidence.
func TestUnresolvedDescriptorMakesTheScanIncomplete(t *testing.T) {
	fsys := &fakeProc{
		pids: []int{40},
		fds: map[int][]FD{40: {
			{Num: 3, Dev: testDev, Inode: 99},
			{Num: 4, Err: errors.New("permission denied")},
		}},
	}
	s := ScanFor(fsys, testDev, 555, DefaultLimits())
	if s.State != ScanIncomplete || s.Complete() {
		t.Fatalf("state %v complete %v: an unresolved descriptor is a hole", s.State, s.Complete())
	}
	if !strings.Contains(strings.Join(s.Lines(), " "), "1 descriptor(s) could not be resolved") {
		t.Fatalf("the hole must be counted: %q", s.Lines())
	}
}

func TestScanStopsAtTheProcessBudget(t *testing.T) {
	fsys := &fakeProc{
		pids: []int{1, 2, 3, 4, 5},
		fds:  map[int][]FD{},
	}
	s := ScanFor(fsys, testDev, 555, Limits{MaxProcs: 2})
	if s.Complete() {
		t.Fatal("a truncated walk is not complete")
	}
	if s.Procs != 2 {
		t.Fatalf("examined %d process(es) want 2", s.Procs)
	}
	if !strings.Contains(s.Truncated, "first 2 of 5") {
		t.Fatalf("truncation must say how much was skipped: %q", s.Truncated)
	}
	if s.State != ScanIncomplete {
		t.Fatalf("state: got %v want ScanIncomplete", s.State)
	}
}

// The clock is injected so this can be a real assertion instead of a sleep.
// Reading the clock never moves it; only work does.
type stepClock struct {
	t    time.Time
	step time.Duration
}

func (c *stepClock) Now() time.Time { return c.t }

func (c *stepClock) advance() { c.t = c.t.Add(c.step) }

func TestScanStopsAtTheTimeBudget(t *testing.T) {
	clock := &stepClock{t: time.Unix(1000, 0), step: 3 * time.Second}
	fsys := &fakeProc{
		pids: []int{1, 2, 3},
		fds:  map[int][]FD{},
		ns:   "pid:[4026531836]",
	}
	fsys.onFD = clock.advance // each process costs one tick
	s := ScanFor(fsys, testDev, 555, Limits{MaxTime: 2 * time.Second, Now: clock.Now})
	if s.Procs != 1 {
		t.Fatalf("examined %d process(es) want 1 before the deadline", s.Procs)
	}
	if !strings.Contains(s.Truncated, "time budget") {
		t.Fatalf("truncation must name the budget: %q", s.Truncated)
	}
	if s.State != ScanIncomplete {
		t.Fatalf("state: got %v want ScanIncomplete", s.State)
	}
}

// Finding something before running out of budget is still an answer, but a
// shorter one, and the report has to say so.
func TestFoundBeforeTheDeadlineIsStillIncomplete(t *testing.T) {
	clock := &stepClock{t: time.Unix(1000, 0), step: 1 * time.Second}
	fsys := &fakeProc{
		pids:  []int{1, 2, 3, 4},
		comms: map[int]string{1: "python3"},
		fds:   map[int][]FD{1: {{Num: 3, Dev: testDev, Inode: 555}}},
	}
	fsys.onFD = clock.advance
	s := ScanFor(fsys, testDev, 555, Limits{MaxTime: 2 * time.Second, Now: clock.Now})
	if s.State != ScanFound {
		t.Fatalf("state: got %v want ScanFound", s.State)
	}
	if s.Complete() {
		t.Fatal("a scan that ran out of time is not complete")
	}
	lines := strings.Join(s.Lines(), " ")
	if !strings.Contains(lines, "only among these if the gaps are empty") {
		t.Fatalf("a partial list must not be presented as the list: %q", lines)
	}
}

func TestScanWithNoProcessesSaysSoAboutTheNamespace(t *testing.T) {
	fsys := &fakeProc{pids: nil, ns: "pid:[4026531836]"}
	s := ScanFor(fsys, testDev, 555, DefaultLimits())
	if s.State != ScanNothing {
		t.Fatalf("state: got %v want ScanNothing", s.State)
	}
	lines := strings.Join(s.Lines(), " ")
	if !strings.Contains(lines, "pid:[4026531836]") {
		t.Fatalf("an absence must be scoped to the namespace that was walked: %q", lines)
	}
	if !strings.Contains(lines, "disagreeing") {
		t.Fatalf("a live lock with no descriptor is a contradiction, not a verdict: %q", lines)
	}
	if strings.Contains(lines, "nobody holds the lock") && !strings.Contains(lines, "not a verdict") {
		t.Fatalf("the report must not conclude that nobody holds the lock: %q", lines)
	}
}

// A failed walk must not read as an empty one.
func TestScanThatCannotStartSaysItDidNotRun(t *testing.T) {
	fsys := &fakeProc{pidsErr: errors.New("read /proc: permission denied")}
	s := ScanFor(fsys, testDev, 555, DefaultLimits())
	if s.State != ScanIncomplete {
		t.Fatalf("state: got %v want ScanIncomplete", s.State)
	}
	lines := strings.Join(s.Lines(), " ")
	if !strings.Contains(lines, "did not run") {
		t.Fatalf("the report must say the lookup never happened: %q", lines)
	}
	if !strings.Contains(lines, "cannot say") {
		t.Fatalf("a failed lookup must not answer the question either way: %q", lines)
	}
}

func TestScanNotRunHasNothingToSay(t *testing.T) {
	var s Scan
	if s.State != ScanNotRun {
		t.Fatalf("zero state: got %v want ScanNotRun", s.State)
	}
	if lines := s.Lines(); len(lines) != 0 {
		t.Fatalf("an unattempted scan must stay silent: %q", lines)
	}
}

func TestVerifyConfirmsAHolder(t *testing.T) {
	fsys := &fakeProc{fds: map[int][]FD{50: {
		{Num: 3, Dev: testDev, Inode: 555},
		{Num: 4, Dev: testDev, Inode: 777},
	}}}
	v := Verify(fsys, 50, testDev, 555, DefaultLimits())
	if v.State != OpenYes {
		t.Fatalf("state: got %v want OpenYes", v.State)
	}
	if len(v.FDs) != 1 || v.FDs[0] != 3 {
		t.Fatalf("descriptors: %v want [3]", v.FDs)
	}
	if lines := v.Lines(); len(lines) != 0 {
		t.Fatalf("a confirmation needs no caveat: %q", lines)
	}
}

// The interesting case: the table says this pid holds a lock, and the process
// does not even have the file open. A lock cannot outlive its descriptor, so one
// of the two witnesses is out of date.
func TestVerifyReportsTheDisagreement(t *testing.T) {
	fsys := &fakeProc{fds: map[int][]FD{50: {{Num: 3, Dev: testDev, Inode: 777}}}}
	v := Verify(fsys, 50, testDev, 555, DefaultLimits())
	if v.State != OpenNo {
		t.Fatalf("state: got %v want OpenNo", v.State)
	}
	lines := strings.Join(v.Lines(), " ")
	if !strings.Contains(lines, "cannot outlive") {
		t.Fatalf("the sentence must give the rule that makes this a contradiction: %q", lines)
	}
	if !strings.Contains(lines, "namespace") {
		t.Fatalf("a pid from another namespace is one of the two readings: %q", lines)
	}
}

// The same inode number on another filesystem is a different file. Verify is
// the second witness on a named holder, so a false confirmation here would
// vouch for the wrong process in the most reassuring possible way.
func TestVerifyIgnoresTheSameInodeOnAnotherDevice(t *testing.T) {
	fsys := &fakeProc{fds: map[int][]FD{50: {
		{Num: 3, Dev: locks.Dev{Major: 8, Minor: 1}, Inode: 555},
	}}}
	v := Verify(fsys, 50, testDev, 555, DefaultLimits())
	if v.State != OpenNo {
		t.Fatalf("state: got %v want OpenNo: a different device is a different file", v.State)
	}
}

// A target that was never identified must not be confirmed against an fd whose
// device is also zero: that is the anonymous device, and it is not this file.
func TestVerifyRefusesAnUnidentifiedTarget(t *testing.T) {
	fsys := &fakeProc{fds: map[int][]FD{50: {{Num: 3, Dev: locks.Dev{}, Inode: 555}}}}
	if v := Verify(fsys, 50, locks.Dev{}, 555, DefaultLimits()); v.State != OpenUnknown || v.Err == nil {
		t.Fatalf("zero device: state %v err %v, want OpenUnknown with a reason", v.State, v.Err)
	}
	if v := Verify(fsys, 50, testDev, 0, DefaultLimits()); v.State != OpenUnknown || v.Err == nil {
		t.Fatalf("zero inode: state %v err %v, want OpenUnknown with a reason", v.State, v.Err)
	}
	if v := Verify(fsys, locks.NoOwner, testDev, 555, DefaultLimits()); v.State != OpenUnknown || v.Err == nil {
		t.Fatalf("negative pid: state %v err %v, want OpenUnknown with a reason", v.State, v.Err)
	}
}

// An unreadable descriptor table is not a "no": the descriptor we could not read
// could be the one pointing at the file.
func TestVerifyRefusesToConcludeFromAHole(t *testing.T) {
	fsys := &fakeProc{
		fds:   map[int][]FD{50: {{Num: 3, Err: errors.New("stat: permission denied")}}},
		ns:    "pid:[4026531836]",
		fdErr: map[int]error{},
	}
	v := Verify(fsys, 50, testDev, 555, DefaultLimits())
	if v.State != OpenUnknown {
		t.Fatalf("state: got %v want OpenUnknown", v.State)
	}
	if len(v.Lines()) != 0 {
		t.Fatalf("no claim was made, so nothing needs qualifying: %q", v.Lines())
	}

	fsys.fdErr[50] = fmt.Errorf("read /proc/50/fd: %w", fs.ErrPermission)
	if v := Verify(fsys, 50, testDev, 555, DefaultLimits()); v.State != OpenUnknown {
		t.Fatalf("a denied table: state got %v want OpenUnknown", v.State)
	}
}
