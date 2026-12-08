package verdict

import (
	"fmt"
	"strings"
	"testing"

	"github.com/atop0914/lockwhy/internal/locks"
)

// The generator is repeated here rather than shared with the other benchmark
// files: a package that exists only to be imported by benchmarks is a package
// in the module, and this module promises to have none.
//
// The table is the shape a busy machine produces - ten thousand records on
// distinct inodes, one in a hundred on the file being asked about - because a
// benchmark on a hundred records measures the allocator, not the judgement.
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

func benchParsed(b *testing.B, n int) *locks.Table {
	b.Helper()
	tbl, err := locks.Parse("bench", strings.NewReader(benchTable(n)))
	if err != nil {
		b.Fatalf("parse: %v", err)
	}
	return tbl
}

// BenchmarkJudge is the decision itself: one request, one table. The records on
// other files have to be walked past, which is why the table size is in the
// name of the number rather than in a footnote.
func BenchmarkJudge(b *testing.B) {
	tbl := benchParsed(b, 10000)
	target := locks.Target{Dev: locks.Dev{Major: 0, Minor: 0x81}, Inode: benchInode}
	want := Want{Class: locks.ClassPOSIX, Access: locks.AccessWrite, Span: WholeFile()}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ans := Judge(tbl, target, want)
		if ans.Kind != Blocked {
			b.Fatalf("kind = %v, want blocked", ans.Kind)
		}
	}
}

// BenchmarkJudgeFlock is the same walk for the other lock space: the answer is
// free, and this file's hundred byte-range records must not change it. If this
// number ever drifts far from BenchmarkJudge, one space is being consulted for
// a question about the other.
func BenchmarkJudgeFlock(b *testing.B) {
	tbl := benchParsed(b, 10000)
	target := locks.Target{Dev: locks.Dev{Major: 0, Minor: 0x81}, Inode: benchInode}
	want := Want{Class: locks.ClassFlock, Access: locks.AccessWrite, Span: WholeFile()}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ans := Judge(tbl, target, want)
		if ans.Kind != Free {
			b.Fatalf("kind = %v, want free", ans.Kind)
		}
	}
}

// BenchmarkPartition is the byte arithmetic behind "blocked on these bytes".
// Two hundred refusing records is the pessimistic shape: every one of them is a
// cut, and the free runs between them have to be produced by subtraction.
func BenchmarkPartition(b *testing.B) {
	const cuts = 200
	ans := Answer{Kind: Blocked, Want: Want{Span: WholeFile()}}
	for i := 0; i < cuts; i++ {
		ans.By = append(ans.By, locks.Lock{
			Class: locks.ClassPOSIX, Access: locks.AccessWrite, PID: 700 + i,
			Dev: locks.Dev{Major: 0, Minor: 0x81}, Inode: benchInode,
			Start: int64(i * 20), End: int64(i*20 + 9),
		})
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		refused, free, ok := ans.Partition()
		if !ok || len(refused) != cuts || len(free) != cuts {
			b.Fatalf("partition = %d refused, %d free, ok=%v", len(refused), len(free), ok)
		}
	}
}

// BenchmarkRecordSpan is the conversion the judgement runs per record: the
// kernel's inclusive last byte to the half-open interval the request uses.
func BenchmarkRecordSpan(b *testing.B) {
	rec := locks.Lock{Start: 0, End: 9}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = RecordSpan(rec)
	}
}
