package fsinfo

import (
	"errors"
	"testing"
)

// The three classes are not decoration: the verdict reads them to decide
// whether "free" may be said at all. A wrong table entry is a wrong answer for
// every file on that filesystem, so each known magic is pinned here.
func TestClassifyPinsEveryKnownFilesystem(t *testing.T) {
	cases := []struct {
		magic int64
		name  string
		class Class
	}{
		{0x794c7630, "overlayfs", Measured},
		{0x01021994, "tmpfs", Measured},
		{0xef53, "ext", Measured},
		{0x58465342, "xfs", Measured},
		{0x9123683e, "btrfs", Measured},
		{0x01021997, "v9fs", Merged},
		{0x6969, "nfs", Merged},
		{0x65735546, "fuse", Unverified},
	}
	for _, tc := range cases {
		got := Classify(tc.magic)
		if got.Name != tc.name || got.Class != tc.class {
			t.Errorf("magic 0x%x: got %q/%s want %q/%s", tc.magic, got.Name, got.Class, tc.name, tc.class)
		}
		if got.Magic != tc.magic {
			t.Errorf("magic 0x%x came back as 0x%x", tc.magic, got.Magic)
		}
		if got.Problem != "" {
			t.Errorf("magic 0x%x: a known type must not carry a problem: %q", tc.magic, got.Problem)
		}
	}
}

// tmpfs (0x01021994) and 9p (0x01021997) differ in the last digit and behave in
// opposite ways: one is measured and separate, the other prints a flock as a
// byte-range record. Confusing them would turn the dangerous answer into the
// trusted one.
func TestTmpfsAndV9FSAreNotTheSame(t *testing.T) {
	shm := Classify(0x01021994)
	nine := Classify(0x01021997)
	if shm.Name == nine.Name {
		t.Fatalf("tmpfs and v9fs share the name %q", shm.Name)
	}
	if shm.Class == nine.Class {
		t.Fatalf("tmpfs and v9fs share the class %s; one is measured, the other merges the spaces", shm.Class)
	}
}

// NFS and FUSE both turn up in containers and have nothing in common: NFS folds
// the two spaces into one, a FUSE daemon answers for itself.
func TestNFSAndFuseAreDifferentClasses(t *testing.T) {
	if nfs, fuse := Classify(0x6969), Classify(0x65735546); nfs.Class == fuse.Class {
		t.Fatalf("nfs and fuse are both %s; one merges the spaces and the other is unmeasured", nfs.Class)
	}
}

// An unrecognised magic must be printed as itself. A guessed name would be read
// as evidence that somebody checked this filesystem.
func TestUnknownMagicIsPrintedAsHexAndNotTrusted(t *testing.T) {
	got := Classify(0xbeefcafe)
	if got.Name != "0xbeefcafe" {
		t.Fatalf("name: got %q want the hex magic", got.Name)
	}
	if got.Class != Unverified {
		t.Fatalf("class: got %s want unverified", got.Class)
	}
	if got.Label() != "0xbeefcafe" {
		t.Fatalf("label: got %q", got.Label())
	}
}

// When statfs itself fails there is no name to print, and the report must not
// print an empty field that reads as "some unnamed local filesystem".
func TestFailedLookupSaysUnknownInsteadOfBlank(t *testing.T) {
	got := Failed(errors.New("permission denied"))
	if got.Known() {
		t.Fatalf("a failed lookup claims to be known: %+v", got)
	}
	if got.Label() != "filesystem unknown" {
		t.Fatalf("label: got %q", got.Label())
	}
	if got.Class != Unverified {
		t.Fatalf("class: got %s want unverified", got.Class)
	}
}

func TestUnsupportedPlatformIsUnverified(t *testing.T) {
	got := Unsupported("windows")
	if got.Class != Unverified || got.Known() {
		t.Fatalf("got %+v", got)
	}
	if got.Label() != "filesystem unknown" {
		t.Fatalf("label: %q", got.Label())
	}
}

// The zero value is what an unfilled Info looks like. It must be the least
// trusting class, or a forgotten field would grant the local rules.
func TestZeroInfoIsUnverified(t *testing.T) {
	var i Info
	if i.Class != Unverified {
		t.Fatalf("zero Info claims class %s", i.Class)
	}
	if i.Known() {
		t.Fatalf("zero Info claims the type was read")
	}
	if i.Label() != "filesystem unknown" {
		t.Fatalf("label: %q", i.Label())
	}
}

// Every entry in the table has to be usable on screen: a name, and a class that
// is one of the three.
func TestTableEntriesAreComplete(t *testing.T) {
	for _, e := range table {
		if e.Name == "" {
			t.Errorf("magic 0x%x has no name", e.Magic)
		}
		switch e.Class {
		case Measured, Merged, Unverified:
		default:
			t.Errorf("magic 0x%x has class %d, which is not one of the three", e.Magic, e.Class)
		}
		if e.Class == Unverified && e.Name[0] == '0' {
			t.Errorf("magic 0x%x is unverified but named like a hex fallback (%q)", e.Magic, e.Name)
		}
	}
}
