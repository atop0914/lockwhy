package main

import (
	"bytes"
	"strings"
	"testing"
)

// The one spelling this program prints. Two spellings of one release is not a
// cosmetic problem: the tag, the CHANGELOG and the assertion that compares them
// have to agree about which string names v1.0.0.
func TestNormalizeVersion(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"a module version keeps its prefix", "v1.0.0", "v1.0.0"},
		{"a bare number is given the prefix", "1.0.0", "v1.0.0"},
		{"a two-part number too", "1.0", "v1.0"},
		{"a pseudo-version is left alone", "v0.0.0-20261208120000-858d942c5adb", "v0.0.0-20261208120000-858d942c5adb"},
		{"the toolchain's marker is not a version", "(devel)", "(devel)"},
		{"no information is said plainly", "", "unknown"},
		{"whitespace is not a version either", "   ", "unknown"},
		{"surrounding whitespace is trimmed", " v1.0.0\n", "v1.0.0"},
		// A word that merely starts with a digit is not numberish; prefixing it
		// would turn a marker somebody chose into a version nobody released.
		{"a digit-leading word is not a version", "9p", "9p"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := normalizeVersion(c.in); got != c.want {
				t.Fatalf("normalizeVersion(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

// The line has to name the tool. "v1.0.0" alone in a bug report does not say
// which program printed it, and it is the only output this mode has.
func TestPrintVersionNamesTheTool(t *testing.T) {
	defer swapInjectedVersion("v1.0.0")()
	var out bytes.Buffer
	if err := printVersion(&out); err != nil {
		t.Fatalf("printVersion: %v", err)
	}
	if got, want := out.String(), "lockwhy v1.0.0\n"; got != want {
		t.Fatalf("printVersion wrote %q, want %q", got, want)
	}
}

// What a release build was told, it reports - and nothing else. The other
// source (the recorded module version) is empty in a test binary, so a version
// that ignored the injection would print "unknown" here.
func TestVersionReportsTheInjectedValue(t *testing.T) {
	defer swapInjectedVersion("v2.3.4")()
	var out, errOut bytes.Buffer
	if code := run([]string{"version"}, &out, &errOut); code != exitOK {
		t.Fatalf("exit: got %d want %d", code, exitOK)
	}
	if errOut.Len() != 0 {
		t.Fatalf("stderr should be empty: %q", errOut.String())
	}
	if !strings.Contains(out.String(), "v2.3.4") {
		t.Fatalf("the report does not carry the injected version: %q", out.String())
	}
}

// With nothing injected and nothing recorded, the honest answer is not a
// release number. A build that cannot say what it is must not guess.
func TestVersionWithoutAnySourceSaysUnknown(t *testing.T) {
	defer swapInjectedVersion("")()
	var out, errOut bytes.Buffer
	if code := run([]string{"version"}, &out, &errOut); code != exitOK {
		t.Fatalf("exit: got %d want %d", code, exitOK)
	}
	got := out.String()
	if strings.Contains(got, "v1.") || strings.Contains(got, "v0.") {
		t.Fatalf("the report invented a release number: %q", got)
	}
	if !strings.Contains(got, "lockwhy ") {
		t.Fatalf("the report does not name the tool: %q", got)
	}
}

// The subcommand is the bare word only. Two arguments are still two paths, and
// the count check that stops a report from covering only the first of several
// files must not be bypassed by a word that happens to be "version".
func TestVersionIsNotASwallowingSubcommand(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"version", "extra"}, &out, &errOut); code != exitUsage {
		t.Fatalf("exit: got %d want %d (two arguments are two paths)", code, exitUsage)
	}
	if strings.Contains(out.String(), "lockwhy ") {
		t.Fatalf("it answered a question about a file with a version line: %q", out.String())
	}
}

// With a flag in front, "version" is a path again - and a path that does not
// exist is a usage error, with nothing on stdout. This is the reverse of the
// rule above: the version line must not appear on a run that was asked about a
// file, or a script that checks `.version` would read a version for a file it
// never looked at.
func TestVersionWithAFlagIsAPath(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"-json", "version"}, &out, &errOut); code != exitUsage {
		t.Fatalf("exit: got %d want %d", code, exitUsage)
	}
	if out.Len() != 0 {
		t.Fatalf("stdout should be empty on a usage error: %q", out.String())
	}
	if !strings.Contains(errOut.String(), "version") {
		t.Fatalf("stderr should name what it could not find: %q", errOut.String())
	}
}

// swapInjectedVersion sets the build-time value for the duration of a test and
// returns the function that puts it back.
func swapInjectedVersion(v string) func() {
	old := injectedVersion
	injectedVersion = v
	return func() { injectedVersion = old }
}
