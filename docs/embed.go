// Package docs carries this repository's documentation into the test binary.
//
// The schema gate has to read docs/json-schema.md, and it must not do that
// through the working directory: `go test -c` followed by running the binary
// from /tmp reads nothing, and a check that reads nothing passes. Embedding the
// file makes the check independent of where the test runs.
package docs

import "embed"

// FS holds the documents that are checked against code.
//
//go:embed json-schema.md
var FS embed.FS
