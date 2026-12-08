package locks

import (
	"fmt"
	"strings"
	"testing"
)

// benchTable builds a kernel table of n records, one per inode, with every
// hundredth record on benchInode.
//
// The shape is the one a busy machine produces: distinct inodes, distinct pids,
// small byte ranges. A benchmark on a hundred records measures the allocator's
// warm-up, not the parser.
const (
	benchInode = 524609
	benchDev   = "00:81"
)

func benchTable(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		inode := uint64(500000 + i)
		if i%100 == 0 {
			inode = benchInode
		}
		fmt.Fprintf(&b, "%d: POSIX  ADVISORY  WRITE %d %s:%d 0 9\n", i+1, 700+i, benchDev, inode)
	}
	return b.String()
}

// BenchmarkParse is the cost of turning one table's text into records: the step
// every single-target run pays before it can answer anything.
func BenchmarkParse(b *testing.B) {
	text := benchTable(10000)
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tbl, err := Parse("bench", strings.NewReader(text))
		if err != nil {
			b.Fatalf("parse: %v", err)
		}
		if len(tbl.Locks) != 10000 {
			b.Fatalf("parsed %d records, want 10000", len(tbl.Locks))
		}
	}
}

// BenchmarkOnInode is the lookup that decides which records are even about the
// file: it walks every record, so it costs what the table costs.
func BenchmarkOnInode(b *testing.B) {
	tbl, err := Parse("bench", strings.NewReader(benchTable(10000)))
	if err != nil {
		b.Fatalf("parse: %v", err)
	}
	dev := Dev{Major: 0, Minor: 0x81}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := tbl.OnInode(dev, benchInode); len(got) != 100 {
			b.Fatalf("matched %d records, want 100", len(got))
		}
	}
}

// BenchmarkRecordRange is the per-line rendering cost, called once per record in
// a report.
func BenchmarkRecordRange(b *testing.B) {
	tbl, err := Parse("bench", strings.NewReader(benchTable(1)))
	if err != nil {
		b.Fatalf("parse: %v", err)
	}
	rec := tbl.Locks[0]
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = rec.Range()
	}
}
