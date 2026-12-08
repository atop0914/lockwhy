//go:build linux

package locks

import (
	"os"
	"path/filepath"
	"testing"
)

// BenchmarkReadTable is the whole cost of one observation on this machine: open
// the table, read it, parse it. It is separated from BenchmarkParse because the
// two answers are different questions - a slow read is the kernel generating
// text, and no parser change will help it.
//
// It reads a file rather than /proc/locks so the number does not depend on what
// this machine happens to be doing during the benchmark; the file is the same
// ten thousand records the parser benchmark uses.
func BenchmarkReadTable(b *testing.B) {
	path := filepath.Join(b.TempDir(), "locks")
	if err := os.WriteFile(path, []byte(benchTable(10000)), 0o600); err != nil {
		b.Fatalf("write fixture: %v", err)
	}
	sys := System{TablePath: path}
	b.SetBytes(fileSize(b, path))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tbl, err := sys.Table()
		if err != nil {
			b.Fatalf("read: %v", err)
		}
		if len(tbl.Locks) != 10000 {
			b.Fatalf("read %d records, want 10000", len(tbl.Locks))
		}
	}
}

func fileSize(b *testing.B, path string) int64 {
	b.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		b.Fatalf("stat %s: %v", path, err)
	}
	return fi.Size()
}
