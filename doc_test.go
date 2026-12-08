package lockwhy

import (
	"sort"
	"strings"
	"testing"

	"github.com/atop0914/lockwhy/internal/docs"
)

// The tree the gate reads. Every exemption is a sentence: a token listed here
// is one the gate would otherwise call a broken path or a missing flag, and the
// gate itself fails if an exemption stops matching anything.
var repository = docs.Repo{
	FS:         Repo,
	Readme:     "README.md",
	Docs:       "docs",
	FlagSource: "cmd/lockwhy",
	NotPaths: map[string]string{
		"ext2/ext3": "a pair of filesystem names in prose, not a path in this repository",
	},
	NotFlags: map[string]string{
		"-fuzz":     "go test's own flag, quoted while explaining why the search is not a gate",
		"-benchmem": "go test's own flag, quoted while saying how the benchmark numbers were taken",
		"--kill":    "a flag this tool deliberately does not have; naming it is how the refusal is written down",
	},
}

func TestDocumentationMatchesTheRepository(t *testing.T) {
	problems, err := docs.Check(repository)
	if err != nil {
		t.Fatalf("the documentation gate could not run at all: %v", err)
	}
	for _, p := range problems {
		t.Error(p.String())
	}
}

// A gate is only worth its green tick if it looked at something. These two
// counts are the smallest statements that prove it did: the embedding brought
// the documents in, and the flag reader found the flags rather than an empty
// list it could agree with.
func TestTheGateHasSomethingToRead(t *testing.T) {
	entries, err := Repo.ReadDir("docs")
	if err != nil {
		t.Fatalf("read embedded docs: %v", err)
	}
	var markdown []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".md") {
			markdown = append(markdown, e.Name())
		}
	}
	if len(markdown) < 2 {
		t.Fatalf("embedded %d document(s); the gate would pass on an empty docs directory", len(markdown))
	}

	flags, err := docs.FlagsFromSource(Repo, repository.FlagSource)
	if err != nil {
		t.Fatalf("read the flag definitions: %v", err)
	}
	want := []string{"batch", "interval", "json", "owners", "probe", "span", "tables", "want", "watch"}
	got := append([]string(nil), flags...)
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("flags read from source = %v, want %v: adding a flag is a documentation decision, so it lands here", got, want)
	}
}

// The embedded tree is the one the binary was built from, not the one on disk
// now. That is the right input for a test of that build, and it is worth
// stating: a document edited after the build is not what this test read.
func TestTheEmbeddedReadmeIsTheRealOne(t *testing.T) {
	body, err := Repo.ReadFile(repository.Readme)
	if err != nil {
		t.Fatalf("read embedded %s: %v", repository.Readme, err)
	}
	if len(body) < 4096 {
		t.Fatalf("embedded README is %d bytes: the embedding pulled in a stub", len(body))
	}
	for _, heading := range []string{
		"## Install", "## Status", "## Testing and fuzzing", "## Exit codes",
	} {
		if !strings.Contains(string(body), heading) {
			t.Errorf("the README no longer has %q: the gate would still pass, and a reader would miss it", heading)
		}
	}
}
