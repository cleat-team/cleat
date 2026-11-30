//go:build cleat_embed_wasmtime

package main

import _ "embed"

// The release build fills wasmtime_embedded/ (scripts/wasmtime-archive.sh embed). This file compiles only for darwin/amd64, so a
// binary carries its own platform's library and none of the other three (cleat#4609).

//go:embed wasmtime_embedded/macos-x86_64.tar.gz
var embeddedWasmtimeTarball []byte

//go:embed wasmtime_embedded/macos-x86_64.manifest
var embeddedWasmtimeManifest string

func init() {
	embeddedWasmtime = &embeddedLib{platform: "macos-x86_64", tarball: embeddedWasmtimeTarball, manifest: embeddedWasmtimeManifest}
}
