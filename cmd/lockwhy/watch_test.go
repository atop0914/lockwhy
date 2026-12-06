//go:build linux

package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/atop0914/lockwhy/internal/locks"
	"github.com/atop0914/lockwhy/internal/verdict"
)

// gatedHold is the helper for the watch tests: it opens the file and takes
// nothing, then waits for a command on stdin, so the test decides the instant a
// lock appears or goes away instead of racing a sleep.
//
// Every command is acknowledged with its own word on stdout, which is what
// makes the assertions below deterministic: by the time the test continues, the
// kernel state it is about to observe has already changed.
func gatedHold(path string) {
	fd, err := syscall.Open(path, syscall.O_RDWR, 0)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "helper: open %s: %v\n", path, err)
		os.Exit(1)
	}
	if _, err := fmt.Println("ready"); err != nil {
		os.Exit(1)
	}
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		switch strings.TrimSpace(in.Text()) {
		case "lock":
			if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				_, _ = fmt.Fprintf(os.Stderr, "helper: lock: %v\n", err)
				os.Exit(1)
			}
			if _, err := fmt.Println("locked"); err != nil {
				os.Exit(1)
			}
		case "unlock":
			if err := syscall.Flock(fd, syscall.LOCK_UN); err != nil {
				_, _ = fmt.Fprintf(os.Stderr, "helper: unlock: %v\n", err)
				os.Exit(1)
			}
			if _, err := fmt.Println("unlocked"); err != nil {
				os.Exit(1)
			}
		case "quit":
			return
		}
	}
}

type gate struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
}

func startGate(t *testing.T, path string) *gate {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "LOCKWHY_GATE="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	out := bufio.NewReader(stdout)
	line, err := out.ReadString('\n')
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatalf("helper never reported ready: %v", err)
	}
	if got := strings.TrimSpace(line); got != "ready" {
		_ = cmd.Process.Kill()
		t.Fatalf("helper said %q, want ready", got)
	}
	return &gate{cmd: cmd, in: stdin, out: out}
}

// send asks the helper to change the kernel state and waits for it to say the
// change happened, so the next assertion cannot be a race.
func (g *gate) send(t *testing.T, command string) {
	t.Helper()
	if _, err := fmt.Fprintln(g.in, command); err != nil {
		t.Fatalf("send %q: %v", command, err)
	}
	want := map[string]string{"lock": "locked", "unlock": "unlocked"}[command]
	line, err := g.out.ReadString('\n')
	if err != nil {
		t.Fatalf("helper never acknowledged %q: %v", command, err)
	}
	if got := strings.TrimSpace(line); got != want {
		t.Fatalf("helper said %q for %q, want %q", got, command, want)
	}
}

func (g *gate) close() {
	_ = g.in.Close()
	_ = g.cmd.Wait()
}

func flockWrite(t *testing.T) verdict.Want {
	t.Helper()
	w, err := parseWant("flock", "0:EOF")
	if err != nil {
		t.Fatalf("parse want: %v", err)
	}
	return w
}

// The acceptance case: one line when the lock appears, one when it goes, and
// nothing in between while the same answer repeats.
func TestWatchPrintsOneLinePerChange(t *testing.T) {
	p := tempFile(t)
	g := startGate(t, p)
	defer g.close()

	// Parsed here, not inside the goroutine: a failure has to be reported on
	// the test's own goroutine.
	want := flockWrite(t)
	stop := make(chan struct{})
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	var errb bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- runWatch(watchRun{
			sys:      locks.System{},
			paths:    []string{p},
			want:     want,
			interval: 10 * time.Millisecond,
			stop:     stop,
		}, pw, &errb)
	}()
	lines := make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()

	// The state as found. A watch that started on a locked file and printed
	// nothing would look like a watch on a file that is fine.
	first := nextLine(t, lines)
	if !strings.Contains(first, "free") || !strings.Contains(first, "first observation") {
		t.Fatalf("first line is %q, want the state as found", first)
	}
	if !strings.Contains(first, p) {
		t.Fatalf("first line does not name the target: %q", first)
	}
	if _, err := time.Parse(time.RFC3339, strings.Fields(first)[0]); err != nil {
		t.Fatalf("first line has no parseable moment (%v): %q", err, first)
	}

	g.send(t, "lock")
	second := nextLine(t, lines)
	if !strings.Contains(second, "blocked") || !strings.Contains(second, "was free") {
		t.Fatalf("after the lock appeared: %q, want blocked (was free)", second)
	}

	// The same answer, over and over, must be silent: a watch that repeats
	// itself trains its reader to ignore it.
	select {
	case extra := <-lines:
		t.Fatalf("an unchanged answer was printed again: %q", extra)
	case <-time.After(200 * time.Millisecond):
	}

	g.send(t, "unlock")
	third := nextLine(t, lines)
	if !strings.Contains(third, "free") || !strings.Contains(third, "was blocked") {
		t.Fatalf("after the lock went away: %q, want free (was blocked)", third)
	}

	select {
	case extra := <-lines:
		t.Fatalf("a line was printed after the last change: %q", extra)
	case <-time.After(100 * time.Millisecond):
	}

	close(stop)
	select {
	case code := <-done:
		if code != exitOK {
			t.Fatalf("watch exited %d on a clean stop, want %d (stderr: %s)", code, exitOK, errb.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the watch did not stop")
	}
	if !strings.Contains(errb.String(), "this is polling") {
		t.Fatalf("the watch never said it polls: %q", errb.String())
	}
}

// nextLine waits for one line with a bound, so a watch that silently stops
// producing output fails as a timeout instead of hanging the suite.
func nextLine(t *testing.T, lines <-chan string) string {
	t.Helper()
	select {
	case line, ok := <-lines:
		if !ok {
			t.Fatal("the watch closed its output")
		}
		return line
	case <-time.After(5 * time.Second):
		t.Fatal("no line appeared within 5s")
	}
	return ""
}

// What a watch cannot do is decided before it starts, and each refusal is
// tested so none of them can quietly become "accepted and ignored".
func TestWatchRefusesWhatItCannotDo(t *testing.T) {
	p := tempFile(t)
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no question", []string{"-watch", p}, "-watch needs -want"},
		{"a trial lock every round", []string{"-watch", "-want", "flock", "-probe", p}, "-probe cannot be used with -watch"},
		{"json", []string{"-watch", "-json", "-want", "flock", p}, "-json cannot be used with -watch"},
		{"owners", []string{"-watch", "-owners", "-want", "flock", p}, "-owners cannot be used with -watch"},
		{"batch and watch", []string{"-batch", "-watch", "-want", "flock", p}, "-batch and -watch"},
		{"interval without watch", []string{"-interval", "2s", "-want", "flock", p}, "-interval only applies to -watch"},
		{"a zero interval", []string{"-watch", "-want", "flock", "-interval", "0s", p}, "-interval must be positive"},
	}
	for _, c := range cases {
		code, _, errOut := runFor(t, c.args...)
		if code != exitUsage {
			t.Errorf("%s: exit %d want %d (%q)", c.name, code, exitUsage, errOut)
			continue
		}
		if !strings.Contains(errOut, c.want) {
			t.Errorf("%s: stderr %q does not say %q", c.name, errOut, c.want)
		}
	}
}
