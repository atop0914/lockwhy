// Package fsinfo says which filesystem a path lives on, and how far this
// project's measured lock rules reach there.
//
// Every rule in this repository was measured on a local Linux filesystem
// (overlayfs and tmpfs, docs/design.md section 9). That matters because a
// filesystem may merge the two lock spaces: on a filesystem that implements
// flock() by taking a byte-range lock, the kernel prints a held flock as a
// POSIX record. On such a filesystem this tool's flagship answer — "a held
// flock does not refuse your fcntl lock" — is not merely imprecise, it is wrong
// in the one direction that ends an investigation: the file reads as free while
// somebody holds it.
//
// So the filesystem type is part of the answer, not decoration, and the verdict
// consults it. There are three classes and the zero value is the least
// trusting one:
//
//	Measured    — the rules were measured on this type; answers stand as read.
//	Merged      — the type is known to fold the two lock spaces into one, so
//	              "free" is never an answer this tool will give.
//	Unverified  — no rules were measured on this type (an unrecognised magic
//	              included), so "free" is refused for the same reason.
//
// Nothing here may guess a name: an unrecognised magic is printed as its
// hexadecimal value, because a plausible-looking wrong name is worse than an
// obviously unread one.
package fsinfo

import "fmt"

// Class is how much of this project's measured rules apply to a filesystem.
type Class int

const (
	// Unverified is a filesystem whose lock rules were never measured here.
	// It is the zero value so that an Info nobody filled in cannot claim the
	// local rules apply.
	Unverified Class = iota
	// Measured is a filesystem the rules were measured on.
	Measured
	// Merged is a filesystem where flock and byte-range locks share one
	// space, so the kernel's records cannot tell the two apart.
	Merged
)

func (c Class) String() string {
	switch c {
	case Measured:
		return "measured"
	case Merged:
		return "merged"
	}
	return "unverified"
}

// Info is what could be learned about the filesystem holding a path.
type Info struct {
	// Magic is the statfs type field. Zero when it could not be read.
	Magic int64
	// Name is the filesystem name for a known magic, the hexadecimal magic for
	// an unknown one, and empty when statfs itself failed.
	Name string
	// Class is how much of the measured rules apply.
	Class Class
	// Problem says why the type is not known. Empty when it is.
	Problem string
}

// Filesystem magic numbers. They are the kernel's fs_type values, which is what
// statfs reports and what `stat -f -c %T` prints a name for.
const (
	magicOverlayFS = 0x794c7630
	magicTmpfs     = 0x01021994
	magicV9FS      = 0x01021997
	magicExt       = 0xef53
	magicXFS       = 0x58465342
	magicBtrfs     = 0x9123683e
	magicNFS       = 0x6969
	magicFuse      = 0x65735546
)

// table is the whole classification, in one place, so that "which filesystems
// does this tool trust" can be read without following code paths.
//
// ext2, ext3 and ext4 share one magic, so the entry is named "ext" rather than
// picking one: the magic cannot tell them apart and a report that claimed ext4
// would be inventing a detail.
var table = []Info{
	{Magic: magicOverlayFS, Name: "overlayfs", Class: Measured},
	{Magic: magicTmpfs, Name: "tmpfs", Class: Measured},
	{Magic: magicExt, Name: "ext", Class: Measured},
	{Magic: magicXFS, Name: "xfs", Class: Measured},
	{Magic: magicBtrfs, Name: "btrfs", Class: Measured},

	// Measured on this machine (docs/design.md 9.2): a held flock appears in
	// the table as a POSIX record, so the two spaces are one.
	{Magic: magicV9FS, Name: "v9fs", Class: Merged},
	// NFS emulates flock with byte-range locks on the server. Not measured
	// here (no NFS mount was available), which is exactly why it is Merged
	// rather than trusted: the merge is the part that would hurt.
	{Magic: magicNFS, Name: "nfs", Class: Merged},

	// A FUSE daemon answers for itself; nothing about its locking can be
	// inferred from the local filesystems.
	{Magic: magicFuse, Name: "fuse", Class: Unverified},
}

// Classify maps a statfs magic to its name and class.
func Classify(magic int64) Info {
	for _, t := range table {
		if t.Magic == magic {
			return t
		}
	}
	return Info{Magic: magic, Name: fmt.Sprintf("0x%x", magic), Class: Unverified}
}

// Failed is the answer when the type could not be read at all.
func Failed(err error) Info {
	return Info{Class: Unverified, Problem: fmt.Sprintf("statfs failed: %v", err)}
}

// Unsupported is the answer on a platform with no statfs.
func Unsupported(platform string) Info {
	return Info{Class: Unverified,
		Problem: fmt.Sprintf("this platform (%s) has no statfs, so the filesystem type cannot be read", platform)}
}

// Label is the phrase the report prints beside the device and inode.
func (i Info) Label() string {
	if i.Name == "" {
		return "filesystem unknown"
	}
	return i.Name
}

// Known reports whether the type was read, as opposed to failing to be.
//
// A name is required as well as the absence of a problem: the zero Info has
// neither, and an unset field must not be able to claim the local rules apply.
func (i Info) Known() bool { return i.Problem == "" && i.Name != "" }

// Why says why the type is not known. It is only meaningful when Known is
// false, and it never returns an empty string, because "could not be
// identified ()" would be worse than no sentence at all.
func (i Info) Why() string {
	if i.Problem != "" {
		return i.Problem
	}
	return "the filesystem type was not read"
}
