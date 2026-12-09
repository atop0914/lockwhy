package main

import (
	"fmt"
	"io"
	"runtime/debug"
	"strings"
)

// injectedVersion is the version a release build was told to carry, set by
// -ldflags "-X main.injectedVersion=v1.0.0". It is empty in a plain `go build`
// and in `go install`, which is why it cannot be the only source.
var injectedVersion string

// programVersion is the version this binary was built as.
//
// Two sources, in order, because they answer at different times. A release
// built by the Makefile is told its version on the command line. A release
// installed the way the README tells people to install it - `go install
// ...@v1.0.0` - is built by the toolchain itself, which never runs this
// repository's Makefile, so the only version it knows is the module version in
// its own build info. Taking the injected one first and the recorded one second
// is what makes both spellings of "the same release" print the same string.
//
// It is reported by `lockwhy version` and in the JSON document. Both places
// print one resolved value from this one function; a second resolution would be
// a second answer to "which build is this".
func programVersion() string {
	if v := strings.TrimSpace(injectedVersion); v != "" {
		return normalizeVersion(v)
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		return normalizeVersion(info.Main.Version)
	}
	return "unknown"
}

// normalizeVersion puts a version into the one spelling this program prints.
//
// A module version from `go install ...@v1.0.0` already carries the tag's
// leading v. A bare "1.0.0" arrives when someone injects the number without it,
// and printing both spellings is how a release ends up with two names: the tag
// says v1.0.0, the binary says 1.0.0, and an assertion that compares them has to
// guess which one it is looking at. The prefix is added here, once, so no caller
// has to remember which source it came from.
//
// "(devel)" is left alone: it is the toolchain saying "this is not a release",
// and turning that into a version number would be inventing one.
func normalizeVersion(v string) string {
	v = strings.TrimSpace(v)
	switch {
	case v == "":
		return "unknown"
	case v == "(devel)":
		return v
	case isNumberish(v):
		return "v" + v
	}
	return v
}

// isNumberish reports whether v is a version written without its prefix: digits,
// at least one dot, no leading v. A pseudo-version, a prefixed tag, and
// "(devel)" all fail this, which is what keeps the rule from touching them.
func isNumberish(v string) bool {
	if v[0] < '0' || v[0] > '9' {
		return false
	}
	return strings.Contains(v, ".")
}

// printVersion writes the line `lockwhy version` prints. The name is in the line
// because the line is often the only thing in a bug report: "v1.0.0" alone does
// not say which tool printed it.
func printVersion(w io.Writer) error {
	_, err := fmt.Fprintf(w, "lockwhy %s\n", programVersion())
	return err
}
