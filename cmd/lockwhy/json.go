package main

import (
	"encoding/json"
	"io"

	"github.com/atop0914/lockwhy/internal/jsonreport"
)

// writeJSON writes the one object a -json run is allowed to put on stdout.
//
// Every byte on that stream belongs to the object, so a caller can pipe it
// straight into a parser: no banner, no hint, no progress line. Anything that is
// not the object goes to stderr, where the text report's errors already go.
func writeJSON(w io.Writer, rep jsonreport.Report) error {
	enc := json.NewEncoder(w)
	// A path or a task name may contain & or <; escaping them into \u0026
	// would make the output correct but unreadable for no gain outside HTML.
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(rep)
}

// writeJSONLine writes one object on one line, which is the form a batch takes.
//
// The objects are the same document a single-target run writes - built by the
// same builder - and only the indentation is dropped, because a document that
// spans five lines cannot be read as a stream of one line per target.
func writeJSONLine(w io.Writer, rep jsonreport.Report) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(rep)
}

// reportJSON builds and writes the machine-readable form of one run.
//
// It takes the answer that was already judged, probed and lowered for its
// filesystem: this function must never be the place a second verdict is formed.
func reportJSON(w io.Writer, in jsonreport.Input) error {
	return writeJSON(w, jsonreport.Build(in))
}
