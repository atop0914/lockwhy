// Package docs turns "the prose still describes this program" into a gate that
// fails closed.
//
// The four rules are the four ways this repository's prose has actually gone
// wrong, or would go wrong silently:
//
//   - a document links to a path that a refactor moved or deleted, and the
//     reader follows a broken reference;
//   - a section number repeats or jumps, which makes a cross-reference
//     ("design section 9") point at the wrong section;
//   - the README offers a flag the program no longer has, or the program grows
//     a flag nobody can find;
//   - a document exists but nothing links to it, so it is written for nobody.
//
// Every one of those is a claim that can be checked by reading files, which is
// what this package does. What it must never do is pass because it could not
// read: a missing README, an empty docs directory, or an unreadable flag source
// is an error, not an empty problem list. A gate that reports "clean" when its
// input is gone is not a gate, and it is worse than no gate at all, because it
// is believed.
package docs

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Repo is everything the gate reads, named rather than assumed, so that a test
// can point it at a fixture tree and prove each rule fires.
type Repo struct {
	// FS is rooted at the repository root: it must contain the README, the
	// documents directory, and the flag source.
	FS fs.FS
	// Readme is the file at the root that users read first.
	Readme string
	// Docs is the directory of documents that the README is allowed to promise.
	Docs string
	// FlagSource is the directory holding the command's flag definitions.
	FlagSource string
	// NotPaths are inline code spans that look like repository paths and are
	// not. Each entry is a sentence explaining what the token really is, and a
	// stale entry is an error: an allowlist nobody prunes becomes the place
	// where the next broken reference hides.
	NotPaths map[string]string
	// NotFlags are inline code spans that look like this program's flags and
	// are somebody else's (`go test -fuzz`, for instance). Same staleness rule.
	NotFlags map[string]string
}

// Problem is one thing the prose says that the tree does not support.
type Problem struct {
	File string
	Line int
	// Rule is the rule that fired: path, heading, flag, undocumented, orphan.
	Rule string
	What string
}

func (p Problem) String() string {
	return fmt.Sprintf("%s:%d: %s: %s", p.File, p.Line, p.Rule, p.What)
}

// Check runs every rule and returns what it found.
//
// A returned error means the check could not be made at all - the README is
// missing or empty, the docs directory holds no markdown, the flag source
// defines no flags - and none of those is "no problems". The caller must fail
// on either, but the two are kept apart so a broken gate is never reported as
// broken prose.
func Check(r Repo) ([]Problem, error) {
	if r.FS == nil {
		return nil, fmt.Errorf("no repository to check")
	}
	readme, err := readDocument(r.FS, r.Readme)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(readme) == "" {
		return nil, fmt.Errorf("%s is empty: a documentation gate that checks nothing passes for any reason", r.Readme)
	}
	names, err := markdownFiles(r.FS, r.Docs)
	if err != nil {
		return nil, err
	}
	flags, err := FlagsFromSource(r.FS, r.FlagSource)
	if err != nil {
		return nil, err
	}

	g := &gate{repo: r, flags: flags, mentioned: map[string]bool{}}
	files := append([]string{r.Readme}, names...)
	for _, name := range files {
		body, err := readDocument(r.FS, name)
		if err != nil {
			return nil, err
		}
		lines := splitLines(body)
		g.checkPaths(name, lines)
		g.checkFlags(name, lines)
		g.checkHeadings(name, lines)
	}
	// After every document: this direction is about the README as a whole, and
	// a flag mentioned on its last page counts.
	g.reportUndocumented()
	g.checkOrphans(names)
	g.checkAllowlists(readme, names)
	if len(g.problems) == 0 && !g.looked {
		// Nothing was examined. That is a broken gate, not a clean tree.
		return nil, fmt.Errorf("the check examined nothing: no code span in %d document(s) was recognised", len(files))
	}
	return g.problems, nil
}

type gate struct {
	repo      Repo
	flags     []string
	problems  []Problem
	mentioned map[string]bool // flags the README names
	looked    bool            // at least one inline span was classified
}

func (g *gate) add(file string, line int, rule, what string) {
	g.problems = append(g.problems, Problem{File: file, Line: line, Rule: rule, What: what})
}

// checkPaths verifies that a path written in prose still exists.
//
// Only inline code spans are considered. Fenced and indented code blocks are
// skipped on purpose: they hold command transcripts and kernel output, where a
// path is a thing that was read at some point, not a promise about this tree.
func (g *gate) checkPaths(file string, lines []string) {
	for _, l := range scanSpans(lines) {
		p, ok := pathCandidate(l.text)
		if !ok {
			continue
		}
		g.looked = true
		if _, why := g.repo.NotPaths[p]; why {
			continue
		}
		if _, err := fs.Stat(g.repo.FS, p); err != nil {
			g.add(file, l.line, "path", fmt.Sprintf("%q does not exist in this repository", p))
		}
	}
}

// checkFlags keeps the README and the flag definitions in agreement, in both
// directions.
//
// One direction without the other is what leaves a tool with a flag nobody can
// find, or a README promising one that was renamed two refactors ago. Both are
// the same failure for the reader: the sentence and the program disagree.
func (g *gate) checkFlags(file string, lines []string) {
	for _, l := range scanSpans(lines) {
		for _, tok := range flagTokens(l.text) {
			g.looked = true
			if _, why := g.repo.NotFlags[tok]; why {
				continue
			}
			// The source declares names without the dash; the prose writes them
			// with it. The dash is the only difference the comparison may
			// ignore.
			if name := strings.TrimLeft(tok, "-"); !contains(g.flags, name) {
				g.add(file, l.line, "flag", fmt.Sprintf("%s is named here, and this program has no such flag", tok))
				continue
			}
			if file == g.repo.Readme {
				g.mentioned[tok] = true
			}
		}
	}
}

// reportUndocumented is called once, after every document has been read, so the
// answer is about the README as a whole rather than the first ten lines of it.
func (g *gate) reportUndocumented() {
	for _, f := range g.flags {
		if !g.mentioned["-"+f] {
			g.add(g.repo.Readme, 0, "undocumented",
				fmt.Sprintf("-%s is a real flag and the README never mentions it", f))
		}
	}
}

// headingNumber matches the only numbered form this repository uses.
var headingNumber = regexp.MustCompile(`^##\s+(\d+)\.\s`)

// checkHeadings requires a numbered document to number its sections 1, 2, 3.
//
// The numbering is load-bearing: design.md is cited by number from code
// comments and from other sections. A repeated number means one of the two
// citations now points at the other section, and nothing in a build would
// notice.
func (g *gate) checkHeadings(file string, lines []string) {
	type heading struct {
		line int
		num  int
		text string
	}
	var numbered []heading
	var unnumbered []heading
	for i, line := range lines {
		if !strings.HasPrefix(line, "## ") {
			continue
		}
		m := headingNumber.FindStringSubmatch(line)
		if m == nil {
			unnumbered = append(unnumbered, heading{line: i + 1, text: line})
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		numbered = append(numbered, heading{line: i + 1, num: n, text: line})
	}
	if len(numbered) == 0 {
		// A document that does not number its sections makes no promise about
		// their order, so there is nothing to check.
		return
	}
	g.looked = true
	for _, h := range unnumbered {
		g.add(file, h.line, "heading",
			"this document numbers its sections, and this heading has no number")
	}
	for i, h := range numbered {
		want := i + 1
		if h.num != want {
			g.add(file, h.line, "heading",
				fmt.Sprintf("expected section %d here and found section %d: a citation by number now points elsewhere", want, h.num))
		}
	}
}

// checkOrphans requires every document to be reachable from the README. A
// document nothing links to is written for nobody and rots without anyone
// noticing, which is the same as not having written it.
func (g *gate) checkOrphans(names []string) {
	readme, err := readDocument(g.repo.FS, g.repo.Readme)
	if err != nil {
		return // already reported by Check
	}
	for _, name := range names {
		if !strings.Contains(readme, name) {
			g.add(name, 0, "orphan", "nothing in "+g.repo.Readme+" refers to this document")
		}
	}
}

// checkAllowlists kills stale exemptions. An exemption that no longer matches
// anything is a sentence about a document that changed, and keeping it means
// the next token that lands on that spelling is excused for no reason.
func (g *gate) checkAllowlists(readme string, names []string) {
	all := readme
	for _, name := range names {
		body, err := readDocument(g.repo.FS, name)
		if err == nil {
			all += "\n" + body
		}
	}
	for tok := range g.repo.NotPaths {
		if !strings.Contains(all, "`"+tok+"`") {
			g.add(g.repo.Readme, 0, "stale-exemption",
				fmt.Sprintf("%q is exempted as not-a-path and no document mentions it any more", tok))
		}
	}
	for tok := range g.repo.NotFlags {
		if !strings.Contains(all, tok) {
			g.add(g.repo.Readme, 0, "stale-exemption",
				fmt.Sprintf("%q is exempted as not-a-flag and no document mentions it any more", tok))
		}
	}
}

// span is one inline code span and where it sits.
type span struct {
	line int
	text string
}

// scanSpans returns the inline code spans of a document, skipping code blocks.
//
// Inline spans are the only place this repository makes statements about its
// own tree. A fenced block is output: `/proc/locks` in a transcript is what the
// kernel printed, not a file the reader is expected to open.
func scanSpans(lines []string) []span {
	var out []span
	fence := false
	for i, line := range lines {
		trimmed := strings.TrimLeft(line, " ")
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = !fence
			continue
		}
		if fence {
			continue
		}
		if line != trimmed && len(line)-len(trimmed) >= 4 {
			// An indented block is a code block too, and holds the same kind
			// of transcript as a fenced one.
			continue
		}
		for _, s := range inlineSpans(line) {
			out = append(out, span{line: i + 1, text: s})
		}
	}
	return out
}

// inlineSpans splits a line on backticks, keeping the odd pieces.
func inlineSpans(line string) []string {
	var out []string
	parts := strings.Split(line, "`")
	for i := 1; i < len(parts); i += 2 {
		out = append(out, parts[i])
	}
	return out
}

var pathSegment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// pathCandidate reports whether an inline span is a claim about a path in this
// repository, and returns it without its trailing slash.
//
// The shape is deliberately narrow: a relative path of at least two segments,
// with no placeholder, wildcard, URL or absolute prefix. `/proc/locks` is not a
// claim about this repository and neither is `F_SETLK`; `internal/verdict` is.
func pathCandidate(text string) (string, bool) {
	s := strings.TrimSpace(text)
	if s == "" || strings.ContainsAny(s, " \t<>*@~()|$`'\"") {
		return "", false
	}
	if strings.HasPrefix(s, "/") || strings.Contains(s, "://") {
		return "", false
	}
	if !strings.Contains(s, "/") {
		return "", false
	}
	s = strings.TrimSuffix(s, "/")
	segments := strings.Split(s, "/")
	if len(segments) < 2 {
		return "", false
	}
	for _, seg := range segments {
		if !pathSegment.MatchString(seg) {
			return "", false
		}
	}
	return s, true
}

var flagShape = regexp.MustCompile(`^--?[a-z][a-z0-9-]*$`)

// flagTokens pulls the flags out of one span.
//
// A span counts as naming flags only when it starts with one. `go test -fuzz`
// also contains a flag-shaped word, and it belongs to the toolchain; the same
// rule that keeps that sentence out of the audit keeps a command transcript
// from being read as a promise about this program.
func flagTokens(text string) []string {
	fields := strings.Fields(text)
	if len(fields) == 0 || !flagShape.MatchString(fields[0]) {
		return nil
	}
	var out []string
	for _, f := range fields {
		f = strings.TrimSuffix(f, ",")
		if flagShape.MatchString(f) {
			out = append(out, f)
		}
	}
	return out
}

// FlagsFromSource reads the flag names a flag.FlagSet actually defines.
//
// Reading the source is the only way to answer this without running the
// program: `-h` prints to stderr with a usage prefix and no stable shape, and a
// hand-kept list of flag names would be a second copy of the truth, free to
// disagree with the first.
func FlagsFromSource(fsys fs.FS, dir string) ([]string, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("read flag source %s: %w", dir, err)
	}
	setters := map[string]bool{
		"String": true, "Bool": true, "Duration": true, "Int": true, "Int64": true,
		"Uint": true, "Uint64": true, "Float64": true, "StringVar": true,
		"BoolVar": true, "DurationVar": true, "IntVar": true, "Var": true,
	}
	var names []string
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		name := path.Join(dir, e.Name())
		src, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		file, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !setters[sel.Sel.Name] || len(call.Args) == 0 {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			v, err := strconv.Unquote(lit.Value)
			if err != nil || v == "" {
				return true
			}
			names = append(names, v)
			return true
		})
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("%s defines no flags, so the flag rule would pass without looking at anything", dir)
	}
	sort.Strings(names)
	return names, nil
}

func markdownFiles(fsys fs.FS, dir string) ([]string, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("read documents in %s: %w", dir, err)
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		out = append(out, path.Join(dir, e.Name()))
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s holds no markdown, so the check would pass without reading a document", dir)
	}
	sort.Strings(out)
	return out, nil
}

func readDocument(fsys fs.FS, name string) (string, error) {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", name, err)
	}
	return string(b), nil
}

// splitLines splits on newlines and drops a trailing carriage return, so a file
// that was checked out with the wrong line endings cannot make a heading stop
// matching its own pattern.
func splitLines(body string) []string {
	scanner := bufio.NewScanner(strings.NewReader(body))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var out []string
	for scanner.Scan() {
		out = append(out, strings.TrimSuffix(scanner.Text(), "\r"))
	}
	return out
}

func contains(set []string, want string) bool {
	for _, s := range set {
		if s == want {
			return true
		}
	}
	return false
}
