package docs

import (
	"strings"
	"testing"
	"testing/fstest"
)

// The fixture is deliberately small and deliberately clean: every test below
// changes exactly one thing, so a failure names the rule it broke instead of
// the whole document set.
func cleanTree() fstest.MapFS {
	return fstest.MapFS{
		"README.md": {Data: []byte(`# tool

Ask ` + "`-want`" + ` about a file, or read ` + "`docs/design.md`" + ` and
` + "`docs/schema.md`" + ` for the reasoning.

` + "```" + `
$ tool -want posix:write /var/lib/app/db.lock
` + "```" + `
`)},
		"docs/design.md": {Data: []byte(`# Design

## 1. The first thing

The verdict lives in ` + "`internal/verdict`" + `, which is a package.

## 2. The second thing

Nothing else.
`)},
		"docs/schema.md": {Data: []byte(`# Schema

No numbered sections here, so numbering is not this document's promise.
`)},
		"internal/verdict/verdict.go": {Data: []byte("package verdict\n")},
		"cmd/tool/main.go": {Data: []byte(`package main

import "flag"

func main() {
	fs := flag.NewFlagSet("tool", flag.ContinueOnError)
	_ = fs.String("want", "", "the question")
	_ = fs.Bool("json", false, "one object")
	_ = fs.Parse(nil)
}
`)},
		"cmd/tool/main_test.go": {Data: []byte(`package main

// A flag defined only in a test is not a flag the program has.
func Example() { fs := 0; _ = fs }
`)},
	}
}

func repoFor(tree fstest.MapFS) Repo {
	return Repo{FS: tree, Readme: "README.md", Docs: "docs", FlagSource: "cmd/tool"}
}

// The README above names one flag; the fixture program defines two, so the
// clean tree is not clean - and that is the undocumented rule firing. Keeping
// that out of every other test needs one extra mention, added here.
func cleanRepo() Repo {
	tree := cleanTree()
	tree["README.md"] = &fstest.MapFile{Data: []byte(`# tool

Ask ` + "`-want`" + ` about a file or ask for one object with ` + "`-json`" + `, or read
` + "`docs/design.md`" + ` and ` + "`docs/schema.md`" + ` for the reasoning.

` + "```" + `
$ tool -want posix:write /var/lib/app/db.lock
` + "```" + `
`)}
	return repoFor(tree)
}

func TestCleanTreeHasNoProblems(t *testing.T) {
	problems, err := Check(cleanRepo())
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if len(problems) != 0 {
		t.Fatalf("clean tree reported %d problem(s): %v", len(problems), problems)
	}
}

func TestABrokenPathIsReported(t *testing.T) {
	tree := cleanTree()
	tree["README.md"] = &fstest.MapFile{Data: []byte(`# tool

Ask ` + "`-want`" + ` and ` + "`-json`" + ` about ` + "`docs/design.md`" + `, ` + "`docs/schema.md`" + `,
and ` + "`internal/verdict`" + `. A reader may also want ` + "`internal/verdicts`" + `.
`)}
	problems, err := Check(repoFor(tree))
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if !hasRule(problems, "path", "internal/verdicts") {
		t.Fatalf("a path that does not exist was not reported: %v", problems)
	}
	if len(problems) != 1 {
		t.Fatalf("expected exactly the one broken path, got: %v", problems)
	}
}

// Not everything with a slash is a claim about this repository. If the rule
// fired on these the gate would be so noisy that it would be turned off.
func TestPathsThatAreNotPathsAreIgnored(t *testing.T) {
	tree := cleanTree()
	tree["README.md"] = &fstest.MapFile{Data: []byte(`# tool

Ask ` + "`-want`" + ` and ` + "`-json`" + `; read ` + "`docs/design.md`" + ` and ` + "`docs/schema.md`" + `.

The kernel prints them in ` + "`/proc/locks`" + `; a corpus lives under
` + "`internal/verdict/testdata/fuzz/<Target>`" + ` and a call is ` + "`flock()`" + `.

` + "```" + `
$ tool -want posix:write /var/lib/app/does-not-exist.lock
` + "```" + `
`)}
	problems, err := Check(repoFor(tree))
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if len(problems) != 0 {
		t.Fatalf("absolute paths, placeholders and fenced transcripts were read as claims: %v", problems)
	}
}

func TestSectionNumberingIsChecked(t *testing.T) {
	cases := []struct {
		name string
		doc  string
		want string
	}{
		{
			name: "a number is repeated",
			doc:  "# Design\n\n## 1. One\n\n## 2. Two\n\n## 2. Two again\n",
			want: "expected section 3 here and found section 2",
		},
		{
			name: "a number is skipped",
			doc:  "# Design\n\n## 1. One\n\n## 3. Three\n",
			want: "expected section 2 here and found section 3",
		},
		{
			name: "a numbered document grows an unnumbered heading",
			doc:  "# Design\n\n## 1. One\n\n## 2. Two\n\n## Appendix\n",
			want: "has no number",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tree := cleanTree()
			tree["docs/design.md"] = &fstest.MapFile{Data: []byte(tc.doc)}
			problems, err := Check(repoFor(tree))
			if err != nil {
				t.Fatalf("check: %v", err)
			}
			if !hasRule(problems, "heading", tc.want) {
				t.Fatalf("expected a heading problem containing %q, got: %v", tc.want, problems)
			}
		})
	}
}

func TestAFlagTheProgramDoesNotHaveIsReported(t *testing.T) {
	tree := cleanTree()
	tree["README.md"] = &fstest.MapFile{Data: []byte(`# tool

Ask ` + "`-want`" + ` and ` + "`-json`" + `, or ask for the whole queue with ` + "`-wait`" + `.
See ` + "`docs/design.md`" + ` and ` + "`docs/schema.md`" + `.
`)}
	problems, err := Check(repoFor(tree))
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if !hasRule(problems, "flag", "-wait") {
		t.Fatalf("a flag the program does not define was not reported: %v", problems)
	}
}

// The other direction, and the one no test would otherwise catch: a flag that
// exists and is documented nowhere.
func TestAFlagNobodyDocumentedIsReported(t *testing.T) {
	tree := cleanTree()
	tree["cmd/tool/main.go"] = &fstest.MapFile{Data: []byte(`package main

import "flag"

func main() {
	fs := flag.NewFlagSet("tool", flag.ContinueOnError)
	_ = fs.String("want", "", "the question")
	_ = fs.Bool("json", false, "one object")
	_ = fs.Duration("interval", 0, "how long to wait")
	_ = fs.Parse(nil)
}
`)}
	problems, err := Check(repoFor(tree))
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if !hasRule(problems, "undocumented", "-interval") {
		t.Fatalf("a flag the README never mentions was not reported: %v", problems)
	}
}

func TestADocumentNothingLinksToIsReported(t *testing.T) {
	tree := cleanTree()
	tree["docs/orphan.md"] = &fstest.MapFile{Data: []byte("# Orphan\n\nNobody links here.\n")}
	problems, err := Check(repoFor(tree))
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if !hasRule(problems, "orphan", "docs/orphan.md") {
		t.Fatalf("an unreachable document was not reported: %v", problems)
	}
}

// An exemption that no longer matches anything is a sentence about a document
// that has since changed, and it silently excuses the next token spelled that
// way.
func TestStaleExemptionsAreReported(t *testing.T) {
	repo := cleanRepo()
	repo.NotPaths = map[string]string{"gone/file": "no longer mentioned"}
	repo.NotFlags = map[string]string{"-legacy": "no longer mentioned"}
	problems, err := Check(repo)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if !hasRule(problems, "stale-exemption", "gone/file") {
		t.Fatalf("a stale path exemption was not reported: %v", problems)
	}
	if !hasRule(problems, "stale-exemption", "-legacy") {
		t.Fatalf("a stale flag exemption was not reported: %v", problems)
	}
}

// Fail closed: every one of these is a gate that cannot compare anything, and
// not one of them is "the prose is fine".
func TestTheGateFailsClosed(t *testing.T) {
	cases := []struct {
		name string
		make func() Repo
		want string
	}{
		{
			name: "no filesystem",
			make: func() Repo { return Repo{} },
			want: "no repository to check",
		},
		{
			name: "readme is missing",
			make: func() Repo {
				r := cleanRepo()
				r.Readme = "README.md"
				delete(r.FS.(fstest.MapFS), "README.md")
				return r
			},
			want: "read README.md",
		},
		{
			name: "readme is empty",
			make: func() Repo {
				r := cleanRepo()
				r.FS.(fstest.MapFS)["README.md"] = &fstest.MapFile{Data: []byte("  \n\n")}
				return r
			},
			want: "is empty",
		},
		{
			name: "the docs directory holds no markdown",
			make: func() Repo {
				r := cleanRepo()
				delete(r.FS.(fstest.MapFS), "docs/design.md")
				delete(r.FS.(fstest.MapFS), "docs/schema.md")
				// A directory with something else in it, so this case is about
				// an empty document set rather than about a missing directory.
				r.FS.(fstest.MapFS)["docs/notes.txt"] = &fstest.MapFile{Data: []byte("not markdown\n")}
				return r
			},
			want: "holds no markdown",
		},
		{
			name: "the docs directory is missing",
			make: func() Repo {
				r := cleanRepo()
				r.Docs = "doc"
				return r
			},
			want: "read documents in doc",
		},
		{
			name: "the flag source defines nothing",
			make: func() Repo {
				r := cleanRepo()
				r.FS.(fstest.MapFS)["cmd/tool/main.go"] = &fstest.MapFile{Data: []byte("package main\n\nfunc main() {}\n")}
				return r
			},
			want: "defines no flags",
		},
		{
			name: "the flag source cannot be parsed",
			make: func() Repo {
				r := cleanRepo()
				r.FS.(fstest.MapFS)["cmd/tool/main.go"] = &fstest.MapFile{Data: []byte("package main\n\nfunc main( {\n")}
				return r
			},
			want: "parse cmd/tool/main.go",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			problems, err := Check(tc.make())
			if err == nil {
				t.Fatalf("the gate reported %d problem(s) instead of failing: %v", len(problems), problems)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to mention %q", err, tc.want)
			}
			if len(problems) != 0 {
				t.Fatalf("a gate that could not run still returned problems: %v", problems)
			}
		})
	}
}

func TestFlagsAreReadFromSourceNotFromAList(t *testing.T) {
	tree := fstest.MapFS{
		"cmd/tool/main.go": {Data: []byte(`package main

import "flag"

func main() {
	fs := flag.NewFlagSet("tool", flag.ContinueOnError)
	_ = fs.String("alpha", "", "")
	_ = fs.Bool("beta", false, "")
	_ = fs.Duration("gamma", 0, "")
	_ = fs.Int("delta", 0, "")
	fs.Visit(func(f *flag.Flag) { _ = f })
	_ = fs.Parse(nil)
}
`)},
		"cmd/tool/main_test.go": {Data: []byte(`package main

func testOnly() { _ = 0 }
`)},
	}
	flags, err := FlagsFromSource(tree, "cmd/tool")
	if err != nil {
		t.Fatalf("read flags: %v", err)
	}
	if got := strings.Join(flags, ","); got != "alpha,beta,delta,gamma" {
		t.Fatalf("flags = %q, want alpha,beta,delta,gamma", got)
	}
}

// The scan has to reach every document and every span, or a broken reference
// could sit in the file the scanner gave up on.
func TestEveryDocumentIsScanned(t *testing.T) {
	tree := cleanTree()
	tree["docs/schema.md"] = &fstest.MapFile{Data: []byte(
		"# Schema\n\nSee `internal/verdict` and `internal/nope`.\n")}
	problems, err := Check(repoFor(tree))
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if !hasRule(problems, "path", "internal/nope") {
		t.Fatalf("a second document was not scanned: %v", problems)
	}
}

func hasRule(problems []Problem, rule, fragment string) bool {
	for _, p := range problems {
		// Some rules name the file (an orphan, a stale exemption) and others
		// name the token (a path, a flag), so both fields are searched.
		if p.Rule == rule && (strings.Contains(p.What, fragment) || strings.Contains(p.File, fragment)) {
			return true
		}
	}
	return false
}
