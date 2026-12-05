// Package jsonschema keeps the documented shape of the JSON document and the
// struct tags that produce it in agreement.
//
// The check runs in both directions, because only one direction is caught by
// ordinary use: a field the code emits but the document never mentions is
// invisible until somebody reads the document and concludes the field does not
// exist, and a field the document promises but the code never emits is a
// consumer's nil pointer in production. So a run reports both, and a missing or
// unreadable document is an error rather than "nothing to check" — a gate that
// passes when its input is gone is not a gate.
package jsonschema

import (
	"bufio"
	"fmt"
	"io/fs"
	"reflect"
	"regexp"
	"sort"
	"strings"
)

// Diff is what a check found. Both lists are sorted, so a failure reads the same
// way on every machine.
type Diff struct {
	// Undocumented are paths the type produces that the document never names.
	// A consumer reading only the document will not know they exist.
	Undocumented []string
	// Unknown are paths the document names that no struct tag produces. A
	// consumer that reads them gets nothing, and believes it got null.
	Unknown []string
}

// Empty reports whether the document and the type agree.
func (d Diff) Empty() bool { return len(d.Undocumented) == 0 && len(d.Unknown) == 0 }

// Problems renders the diff as sentences, empty when there is nothing to say.
func (d Diff) Problems() []string {
	var out []string
	for _, p := range d.Undocumented {
		out = append(out, "the document does not describe "+p)
	}
	for _, p := range d.Unknown {
		out = append(out, "the document describes "+p+", which no field produces")
	}
	return out
}

// Check compares the table in name against the JSON paths typ produces.
//
// An error means the comparison could not be made at all - the document is
// missing, has no field table, or has a row that is not a path. None of those is
// "no differences": they are the gate failing closed.
func Check(fsys fs.FS, name string, typ reflect.Type) (Diff, error) {
	body, err := fs.ReadFile(fsys, name)
	if err != nil {
		return Diff{}, fmt.Errorf("read %s: %w", name, err)
	}
	documented, err := Paths(body)
	if err != nil {
		return Diff{}, fmt.Errorf("%s: %w", name, err)
	}
	return Compare(documented, FieldPaths(typ)), nil
}

// Compare is the set comparison, separated from the reading so that both halves
// can be tested with a literal input.
func Compare(documented, produced []string) Diff {
	in := func(set []string, want string) bool {
		for _, s := range set {
			if s == want {
				return true
			}
		}
		return false
	}
	var d Diff
	for _, p := range produced {
		if !in(documented, p) {
			d.Undocumented = append(d.Undocumented, p)
		}
	}
	for _, p := range documented {
		if !in(produced, p) {
			d.Unknown = append(d.Unknown, p)
		}
	}
	sort.Strings(d.Undocumented)
	sort.Strings(d.Unknown)
	return d
}

// pathShape is the only shape a field row may take: a name, then any number of
// nested names or array markers.
var pathShape = regexp.MustCompile(`^[a-z][a-z0-9_]*(\[\]|\.[a-z][a-z0-9_]*)*$`)

// Paths reads the field names out of a document's tables.
//
// Every table row is a field row except the header and the separator under it.
// Nothing is skipped because it looked like prose: a row the parser silently
// ignored would be a field nobody checks, which is the failure this gate is
// built to prevent.
func Paths(body []byte) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	scanner := bufio.NewScanner(strings.NewReader(string(body)))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for lineNo := 1; scanner.Scan(); lineNo++ {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cell := firstCell(line)
		if cell == "" || cell == "field" || isSeparator(cell) {
			continue
		}
		if !pathShape.MatchString(cell) {
			return nil, fmt.Errorf("line %d: %q is not a field path", lineNo, cell)
		}
		if seen[cell] {
			// Two rows for one path disagree the moment one of them is
			// edited, and the duplicated row hides the other.
			return nil, fmt.Errorf("line %d: %q is described twice", lineNo, cell)
		}
		seen[cell] = true
		out = append(out, cell)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read document: %w", err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("the document has no field table, so this check would pass without looking at anything")
	}
	return out, nil
}

func firstCell(line string) string {
	line = strings.TrimPrefix(line, "|")
	first, _, _ := strings.Cut(line, "|")
	return strings.TrimSpace(first)
}

func isSeparator(cell string) bool {
	if cell == "" {
		return false
	}
	for _, r := range cell {
		if r != '-' && r != ':' {
			return false
		}
	}
	return true
}

// FieldPaths lists every JSON path a type produces, in the shape the document
// uses: nested objects as a.b, arrays of objects as a[].b.
//
// The name comes from the struct tag and nowhere else. A test that listed the
// same names by hand would be a second copy of the shape, and the two copies
// would agree on a mistake.
func FieldPaths(t reflect.Type) []string {
	var out []string
	collect(t, "", &out)
	sort.Strings(out)
	return out
}

func collect(t reflect.Type, prefix string, out *[]string) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		name := jsonName(field)
		if name == "" {
			continue
		}
		path := name
		if prefix != "" {
			path = prefix + "." + name
		}
		*out = append(*out, path)
		elem := field.Type
		for elem.Kind() == reflect.Pointer {
			elem = elem.Elem()
		}
		switch elem.Kind() {
		case reflect.Struct:
			collect(elem, path, out)
		case reflect.Slice, reflect.Array:
			inner := elem.Elem()
			for inner.Kind() == reflect.Pointer {
				inner = inner.Elem()
			}
			if inner.Kind() == reflect.Struct {
				collect(inner, path+"[]", out)
			}
		}
	}
}

// jsonName is the name encoding/json would use: the tag's first element, the
// field name when there is no tag, and nothing at all for "-".
func jsonName(field reflect.StructField) string {
	if !field.IsExported() {
		return ""
	}
	tag := field.Tag.Get("json")
	if tag == "-" {
		return ""
	}
	name, _, _ := strings.Cut(tag, ",")
	if name == "" {
		return field.Name
	}
	return name
}
