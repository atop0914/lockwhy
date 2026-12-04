package verdict

import (
	"fmt"

	"github.com/atop0914/lockwhy/internal/fsinfo"
)

// ApplyFilesystem lowers an answer for a filesystem where this project's rules
// were not measured, or where they are known not to hold.
//
// It is the second adjustment a table answer can receive, and like the probe it
// has exactly one allowed direction: free may become unknown, nothing may
// become free. On a merged filesystem that direction is not pedantry. The two
// spaces are one there, so the kernel prints a held flock as a POSIX record; a
// request for a flock then finds no FLOCK record and the table's silence is the
// silence of a lock that is right there. Answering free would send the reader
// away from the holder.
//
// A measured filesystem passes through untouched, sentence for sentence. A
// caveat printed everywhere is a caveat printed nowhere.
func ApplyFilesystem(a Answer, fs fsinfo.Info) Answer {
	if fs.Class == fsinfo.Measured {
		return a
	}
	switch a.Kind {
	case Free:
		return a.giveUp(freeRefusal(fs))
	case Blocked:
		a.reason("%s", blockedCaveat(fs))
	}
	return a
}

// freeRefusal is the sentence that replaces a free verdict. It names the
// filesystem and the mechanism, because the reader's next question is always
// "then where do I look".
func freeRefusal(fs fsinfo.Info) string {
	if !fs.Known() {
		return "the filesystem holding this file could not be identified (" + fs.Why() + "); " +
			"the lock rules differ between filesystems, so \"free\" here would be a guess about which rules apply"
	}
	if fs.Class == fsinfo.Merged {
		return fmt.Sprintf("this file is on %s, where flock and byte-range locks are one space: "+
			"the kernel records a flock as a POSIX record, so the table cannot tell your flock from somebody's "+
			"fcntl lock, and \"free\" is not an answer this tool will give here", fs.Name)
	}
	return fmt.Sprintf("this file is on %s, a filesystem this project has never measured; "+
		"the rules differ between filesystems, and \"free\" is not an answer it will give on one it has not checked", fs.Name)
}

// blockedCaveat decorates a refusal. The refusal itself stands: a record that
// conflicts is a record that conflicts, whatever the filesystem folds.
func blockedCaveat(fs fsinfo.Info) string {
	if !fs.Known() {
		return "the filesystem holding this file could not be identified (" + fs.Why() + "); " +
			"the records above are the kernel's, but the rules that made them a conflict were measured elsewhere"
	}
	if fs.Class == fsinfo.Merged {
		return fmt.Sprintf("this file is on %s, where the two lock spaces are one: a byte-range record there may "+
			"stand for a flock, and a flock answered as a flock may be somebody's fcntl lock", fs.Name)
	}
	return fmt.Sprintf("this file is on %s, a filesystem this project has never measured: the records above are "+
		"what the kernel printed, but the rule that made them conflict was not verified on this type", fs.Name)
}
