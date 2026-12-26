// Package capabilities embeds the database deployment tier's capability file form
// (deploy/capabilities/database.yaml) so the worker binary never reads the repo at
// runtime (cleat#4946 slice 1).
//
// It is a Go package beside the YAML rather than a `go generate` copy into contract/:
// the embed directive cannot reach outside its own directory, and a second copy would
// be another artefact for the closure guards to keep honest.
package capabilities

import _ "embed"

//go:embed database.yaml
var databaseYAML []byte

// Bytes returns the shipped file form. Parse it with contract.ParseAdvertisement.
func Bytes() []byte { return databaseYAML }
