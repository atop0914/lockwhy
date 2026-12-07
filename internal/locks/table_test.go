package locks

import (
	"strings"
	"testing"
)

// realLines are copied verbatim from a container's /proc/locks, including the
// two OFD records the kernel prints with pid -1 and the blocked line the kernel
// prefixes with "->". They are documented as copied, not authored: a fixture
// that is invented has a habit of testing the parser against the author's
// assumptions instead of the kernel's output.
const realLines = `6: OFDLCK ADVISORY  READ -1 08:50:728082 1073741826 1073742335
14: POSIX  ADVISORY  WRITE 791 00:81:524949 0 EOF
15: FLOCK  ADVISORY  WRITE 791 00:81:524949 0 EOF
15: -> FLOCK  ADVISORY  WRITE 798 00:81:524949 0 EOF
`

func TestParseKeepsEveryFieldTheKernelPrinted(t *testing.T) {
	tbl, err := Parse("fixture", strings.NewReader(realLines))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got, want := len(tbl.Locks), 4; got != want {
		t.Fatalf("locks: got %d want %d", got, want)
	}

	ofd := tbl.Locks[0]
	if ofd.Class != ClassOFD {
		t.Errorf("class: got %q", ofd.Class)
	}
	if ofd.PID != NoOwner || ofd.HasOwner() {
		t.Errorf("OFD lock must carry no owner, got pid %d HasOwner=%v", ofd.PID, ofd.HasOwner())
	}
	if ofd.Access != AccessRead {
		t.Errorf("access: got %q", ofd.Access)
	}

	posix := tbl.Locks[1]
	if posix.Class != ClassPOSIX || posix.PID != 791 {
		t.Errorf("posix: got class %q pid %d", posix.Class, posix.PID)
	}
	if got, want := posix.Dev.String(), "0:129"; got != want {
		t.Errorf("dev: got %q want %q", got, want)
	}
	if got, want := posix.Inode, uint64(524949); got != want {
		t.Errorf("inode: got %d want %d", got, want)
	}
	if !posix.EndIsEOF || posix.Start != 0 {
		t.Errorf("range: got %d..%d EOF=%v", posix.Start, posix.End, posix.EndIsEOF)
	}
	if got, want := posix.Range(), "0..EOF"; got != want {
		t.Errorf("Range: got %q want %q", got, want)
	}

	waiter := tbl.Locks[3]
	if !waiter.Blocked {
		t.Fatalf("fourth line is a waiter, parsed as holder")
	}
	if waiter.WaitsOn != 15 {
		t.Errorf("WaitsOn: got %d want 15", waiter.WaitsOn)
	}
	if waiter.PID != 798 {
		t.Errorf("waiter pid: got %d", waiter.PID)
	}
}

// A waiter and its holder share an id. Collapsing by id would delete the
// waiter, which is the only line that says someone is stuck.
func TestWaiterIsNotCollapsedIntoItsHolder(t *testing.T) {
	tbl, err := Parse("fixture", strings.NewReader(realLines))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	var holders, waiters int
	for _, lk := range tbl.Locks {
		if lk.ID != 15 {
			continue
		}
		if lk.Blocked {
			waiters++
		} else {
			holders++
		}
	}
	if holders != 1 || waiters != 1 {
		t.Fatalf("id 15: got %d holders %d waiters, want 1 and 1", holders, waiters)
	}
}

func TestOnInodeFiltersByDeviceAndInode(t *testing.T) {
	tbl, err := Parse("fixture", strings.NewReader(realLines))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	got := tbl.OnInode(Dev{Major: 0, Minor: 129}, 524949)
	if len(got) != 3 {
		t.Fatalf("on 0:129/524949: got %d records, want 3", len(got))
	}
	for _, lk := range got {
		if lk.Inode != 524949 {
			t.Errorf("returned a lock on inode %d", lk.Inode)
		}
	}

	// Same inode number, different device: must not match. Inode numbers are
	// only unique within a filesystem.
	if other := tbl.OnInode(Dev{Major: 8, Minor: 50}, 524949); len(other) != 0 {
		t.Errorf("inode matched across devices: got %d records", len(other))
	}
	// An unset device must collect nothing rather than everything on 0:0.
	if zero := tbl.OnInode(Dev{}, 524949); len(zero) != 0 {
		t.Errorf("zero device matched %d records", len(zero))
	}
}

func TestParseRejectsWhatItCannotAccountFor(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "unknown class",
			in:   "1: FUTURELOCK ADVISORY WRITE 1 00:81:5 0 EOF\n",
			want: "unknown lock class",
		},
		{
			name: "unknown access",
			in:   "1: FLOCK ADVISORY APPEND 1 00:81:5 0 EOF\n",
			want: "unknown access",
		},
		{
			name: "truncated",
			in:   "1: FLOCK ADVISORY WRITE 1 00:81:5\n",
			want: "want at least 8 fields",
		},
		{
			name: "pid below -1",
			in:   "1: FLOCK ADVISORY WRITE -2 00:81:5 0 EOF\n",
			want: "below -1",
		},
		{
			name: "device without inode",
			in:   "1: FLOCK ADVISORY WRITE 1 00:81 0 EOF\n",
			want: "major:minor:inode",
		},
		{
			name: "non numeric end",
			in:   "1: FLOCK ADVISORY WRITE 1 00:81:5 0 END\n",
			want: "end",
		},
		{
			name: "id without colon",
			in:   "1 FLOCK ADVISORY WRITE 1 00:81:5 0 EOF\n",
			want: "not an id",
		},
		{
			name: "blocked marker with nothing after",
			in:   "1: ->\n",
			want: "want at least 8 fields",
		},
		{
			// Eight fields, so the "at least 8" check above passes, and every
			// field up to the start offset is present — only the end is gone.
			// A holder line cannot reach this shape: without the "->" marker
			// it has seven fields and stops at the count check. The marker
			// shifts every field one position right, which is why the guard
			// after the class has to be part of the parser rather than a
			// consequence of the minimum count.
			//
			// This is the exact shape a fuzz run found, and it did not produce
			// an error: the parser indexed past the end of the line and
			// panicked. A panic in a tool whose job is to explain an incident
			// is worse than a wrong answer — there is no report at all.
			name: "waiter stops after the start offset",
			in:   "1: -> FLOCK ADVISORY WRITE 1 00:81:5 0\n",
			want: "want 6 fields after the class",
		},
		{
			// A truncated read can glue two records together. Whether the seam
			// falls inside the last field or after it, the line must be
			// refused: absorbing the second record into Extra would leave the
			// inode whose record was lost reading as unlocked.
			name: "glued lines, no separator",
			in:   "1: FLOCK ADVISORY WRITE 1 00:81:5 0 EOF2: FLOCK ADVISORY WRITE 2 00:81:6 0 EOF\n",
			want: "end",
		},
		{
			name: "glued lines, space separated",
			in:   "1: FLOCK ADVISORY WRITE 1 00:81:5 0 EOF 2: FLOCK ADVISORY WRITE 2 00:81:6 0 EOF\n",
			want: "trailing",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tbl, err := Parse("fixture", strings.NewReader(tc.in))
			if err == nil {
				t.Fatalf("accepted %q as %+v", tc.in, tbl.Locks)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

func TestEmptyTableIsKnownEmptyNotKnown(t *testing.T) {
	tbl, err := Parse("fixture", strings.NewReader(""))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(tbl.Locks) != 0 {
		t.Fatalf("got %d locks from empty input", len(tbl.Locks))
	}
	if tbl.Known() {
		t.Fatalf("a table with zero lines reported Known() = true; an unread table would then look clean")
	}
	if got := tbl.OnInode(Dev{Major: 0, Minor: 129}, 1); got != nil {
		t.Fatalf("empty table returned %d records", len(got))
	}
}

func TestNilTableIsNotAnEmptyTable(t *testing.T) {
	var tbl *Table
	if tbl.Known() {
		t.Fatal("nil table reported Known() = true")
	}
	if got := tbl.OnInode(Dev{Major: 0, Minor: 129}, 1); got != nil {
		t.Fatalf("nil table returned %d records", len(got))
	}
}

// The kernel prints fl_end, which is the last byte of the range, not its
// length: a ten-byte lock at offset 0 arrives as "0 9". Every overlap rule
// built on this struct depends on that being the meaning of End, so it is
// pinned here rather than left in a comment.
func TestPrintedEndIsTheLastByteNotTheLength(t *testing.T) {
	tbl, err := Parse("fixture", strings.NewReader(`2: POSIX  ADVISORY  WRITE 792 00:81:524949 0 9`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	lk := tbl.Locks[0]
	if lk.Start != 0 || lk.End != 9 || lk.EndIsEOF {
		t.Fatalf("range: got start %d end %d eof %v, want 0/9/false", lk.Start, lk.End, lk.EndIsEOF)
	}
	if got, want := lk.End-lk.Start+1, int64(10); got != want {
		t.Fatalf("the record covers %d bytes, want %d", got, want)
	}
	if got, want := lk.Range(), "0..9"; got != want {
		t.Fatalf("Range: got %q want %q", got, want)
	}
}

// The maximum offset is always printed as EOF. A number there means this line
// is not the shape the parser was built for, and converting it to an exclusive
// end would overflow into a negative offset.
func TestMaximumOffsetWithoutEOFIsRefused(t *testing.T) {
	line := `2: POSIX  ADVISORY  WRITE 792 00:81:524949 0 9223372036854775807`
	if _, err := Parse("fixture", strings.NewReader(line)); err == nil {
		t.Fatal("accepted a range ending at the maximum offset without EOF")
	}
}
