package jsonschema

import (
	"io/fs"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/atop0914/lockwhy/docs"
	"github.com/atop0914/lockwhy/internal/jsonreport"
)

// document is the real one, embedded. Reading it through the working directory
// would report "no differences" when the test runs where the file is not, which
// is the failure mode a gate must not have.
const document = "json-schema.md"

func check(t *testing.T, fsys fs.FS) Diff {
	t.Helper()
	diff, err := Check(fsys, document, reflect.TypeOf(jsonreport.Report{}))
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	return diff
}

func TestTheDocumentDescribesEveryField(t *testing.T) {
	diff := check(t, docs.FS)
	if !diff.Empty() {
		t.Fatalf("document and type disagree:\n  %s", strings.Join(diff.Problems(), "\n  "))
	}
}

// The document is the only place a consumer reads the field list from, so a row
// that names a field the code never emits is a promise the tool does not keep.
func TestAnExtraRowIsRefused(t *testing.T) {
	body := readDoc(t, docs.FS)
	edited := strings.Replace(string(body),
		"| exit_code |", "| exit_code_typo |", 1)
	if edited == string(body) {
		t.Fatal("the fixture edit did not apply; this test would pass without testing anything")
	}
	diff := check(t, fstest.MapFS{document: {Data: []byte(edited)}})
	if diff.Empty() {
		t.Fatal("a row for a field that does not exist was accepted")
	}
	if !contains(diff.Unknown, "exit_code_typo") {
		t.Errorf("unknown paths = %v, want exit_code_typo", diff.Unknown)
	}
	if !contains(diff.Undocumented, "exit_code") {
		t.Errorf("undocumented paths = %v, want exit_code (the row was renamed away)", diff.Undocumented)
	}
}

// The other direction: a field the code emits but the document omits is invisible
// to everyone who reads only the document.
func TestAMissingRowIsRefused(t *testing.T) {
	body := readDoc(t, docs.FS)
	edited := removeRow(string(body), "records[].raw")
	if edited == string(body) {
		t.Fatal("the fixture edit did not apply")
	}
	diff := check(t, fstest.MapFS{document: {Data: []byte(edited)}})
	if !contains(diff.Undocumented, "records[].raw") {
		t.Errorf("undocumented = %v, want records[].raw", diff.Undocumented)
	}
	if len(diff.Unknown) != 0 {
		t.Errorf("removing a row reported unknown paths: %v", diff.Unknown)
	}
}

// Fail closed: no document is an error, not a clean tree. A gate that passes when
// its input is missing is worse than none, because it is trusted.
func TestAMissingDocumentIsAnError(t *testing.T) {
	_, err := Check(fstest.MapFS{}, document, reflect.TypeOf(jsonreport.Report{}))
	if err == nil {
		t.Fatal("a missing document was reported as agreement")
	}
	if !strings.Contains(err.Error(), "json-schema.md") {
		t.Errorf("error does not name the document: %v", err)
	}
}

func TestADocumentWithNoTableIsAnError(t *testing.T) {
	_, err := Check(fstest.MapFS{document: {Data: []byte("# nothing here\n")}}, document,
		reflect.TypeOf(jsonreport.Report{}))
	if err == nil {
		t.Fatal("a document with no field table was accepted")
	}
}

func TestARowThatIsNotAPathIsAnError(t *testing.T) {
	body := "| field | type |\n|---|---|\n| exit_code | int |\n| see above | prose |\n"
	_, err := Check(fstest.MapFS{document: {Data: []byte(body)}}, document, reflect.TypeOf(jsonreport.Report{}))
	if err == nil {
		t.Fatal("a row that is not a field path was skipped instead of refused")
	}
}

func TestTheSameRowTwiceIsAnError(t *testing.T) {
	body := "| field | type |\n|---|---|\n| exit_code | int |\n| exit_code | int |\n"
	_, err := Check(fstest.MapFS{document: {Data: []byte(body)}}, document, reflect.TypeOf(jsonreport.Report{}))
	if err == nil {
		t.Fatal("a duplicated row was accepted, so the two copies could disagree")
	}
}

// The field names come from the struct tag and nowhere else. This asserts the
// extractor's convention on a type whose tags deliberately differ from its field
// names, so a refactor that starts reading Go names fails here.
func TestFieldPathsComeFromTheTags(t *testing.T) {
	type inner struct {
		Deep int `json:"deep"`
	}
	type sample struct {
		Renamed string   `json:"renamed"`
		Nested  inner    `json:"nested"`
		Ptr     *inner   `json:"ptr"`
		List    []inner  `json:"list"`
		PtrList []*inner `json:"ptr_list"`
		Skipped string   `json:"-"`
		Plain   string
	}
	got := FieldPaths(reflect.TypeOf(sample{}))
	want := []string{
		// An untagged exported field keeps its Go name, because that is the
		// name encoding/json would emit. Capitalised, it also cannot be
		// written as a table row - which is the loud failure this check wants
		// rather than a field that quietly does not match its document.
		"Plain", "list", "list[].deep", "nested", "nested.deep", "ptr", "ptr.deep",
		"ptr_list", "ptr_list[].deep", "renamed",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("paths = %v, want %v", got, want)
	}
}

func readDoc(t *testing.T, fsys fs.FS) []byte {
	t.Helper()
	body, err := fs.ReadFile(fsys, document)
	if err != nil {
		t.Fatalf("read %s: %v", document, err)
	}
	return body
}

func removeRow(body, path string) string {
	lines := strings.Split(body, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "| "+path+" |") {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func contains(set []string, want string) bool {
	for _, s := range set {
		if s == want {
			return true
		}
	}
	return false
}
