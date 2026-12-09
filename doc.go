// Package lockwhy is the module root, and it holds nothing but the tree the
// documentation gate reads.
//
// The gate compares the prose against the code: a path written in a document
// must exist, a flag the README offers must be defined, a numbered section must
// keep its number, and every document must be reachable from the README. That
// comparison needs the README, the documents, the flag definitions and the file
// tree - all at once, and none of them through the working directory.
//
// The working directory is the trap this avoids: a test binary built with
// `go test -c` and run from /tmp reads no relative path at all, and a check
// that reads nothing passes. This repository has paid for that lesson twice
// already (the schema gate and the source-level assertions), so the tree is
// embedded instead. What is embedded is the repository as it was when the
// binary was built, which is exactly what a test of that build should read.
package lockwhy

import "embed"

// Repo is the repository's own text: the README, the documents that the README
// promises, the command whose flags the documents name, the build file and the
// scripts the documents quote.
//
//go:embed README.md docs cmd/lockwhy internal Makefile scripts
var Repo embed.FS
