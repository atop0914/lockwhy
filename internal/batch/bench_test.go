package batch

import (
	"fmt"
	"strings"
	"testing"

	"github.com/atop0914/lockwhy/internal/locks"
	"github.com/atop0914/lockwhy/internal/verdict"
)

// The generator is repeated here rather than shared: see the note in
// internal/verdict/bench_test.go.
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

// BenchmarkRun is the whole point of the package: a hundred targets answered
// from one table. The per-target cost is what matters here, so the table is
// parsed once, outside the timer, and the run is measured alone.
func BenchmarkRun(b *testing.B) {
	tbl, err := locks.Parse("bench", strings.NewReader(benchTable(10000)))
	if err != nil {
		b.Fatalf("parse: %v", err)
	}
	const targets = 100
	items := make([]Item, 0, targets)
	for i := 0; i < targets; i++ {
		items = append(items, Item{
			Path:   fmt.Sprintf("file-%d.lock", i),
			Target: locks.Target{Dev: locks.Dev{Major: 0, Minor: 0x81}, Inode: benchInode},
		})
	}
	q := Question{Asked: true, Want: verdict.Want{
		Class: locks.ClassPOSIX, Access: locks.AccessWrite, Span: verdict.WholeFile(),
	}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		answers := Run(tbl, items, q)
		if len(answers) != targets {
			b.Fatalf("answered %d targets, want %d", len(answers), targets)
		}
		if answers[0].Answer == nil || answers[0].Answer.Kind != verdict.Blocked {
			b.Fatalf("first answer = %+v, want blocked", answers[0].Answer)
		}
	}
}

// BenchmarkRunUnasked is the listing path: no question, so nothing is judged.
// It is here because the cheap path is the one that will be used in a loop over
// hundreds of files, and a regression there would be invisible in the others.
func BenchmarkRunUnasked(b *testing.B) {
	tbl, err := locks.Parse("bench", strings.NewReader(benchTable(10000)))
	if err != nil {
		b.Fatalf("parse: %v", err)
	}
	items := make([]Item, 0, 100)
	for i := 0; i < 100; i++ {
		items = append(items, Item{
			Path:   fmt.Sprintf("file-%d.lock", i),
			Target: locks.Target{Dev: locks.Dev{Major: 0, Minor: 0x81}, Inode: benchInode},
		})
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Run(tbl, items, Question{})
	}
}
