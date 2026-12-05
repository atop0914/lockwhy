package main

import "runtime/debug"

// programVersion is the version this binary was built as: the module version a
// release carries, or the toolchain's own marker for a build from a working
// tree.
//
// It is reported in the JSON document and nowhere else. That is deliberate: the
// document also has a schema_version, and the two change for different reasons -
// a release changes one, a field changing meaning changes the other. Printing
// them side by side in a machine-readable object is how a consumer tells "this
// build is old" from "this shape is old".
func programVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" {
		return "unknown"
	}
	return info.Main.Version
}
