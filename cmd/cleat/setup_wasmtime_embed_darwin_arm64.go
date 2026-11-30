//go:build cleat_embed_wasmtime

package main

import _ "embed"

// The release build fills wasmtime_embedded/ (scripts/wasmtime-archive.sh embed). This file compiles only for darwin/arm64, so a
// binary carries its own platform's library and none of the other three (cleat#4609).

//go:embed wasmtime_embedded/macos-aarch64.tar.gz
var embeddedWasmtimeTarball []byte

//go:embed wasmtime_embedded/macos-aarch64.manifest
var embeddedWasmtimeManifest string

func init() {
	embeddedWasmtime = &embeddedLib{platform: "macos-aarch64", tarball: embeddedWasmtimeTarball, manifest: embeddedWasmtimeManifest}
}
