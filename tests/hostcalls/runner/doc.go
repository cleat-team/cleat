//go:build cgo

// Package runner executes conformance scripts through the real engine and the real Wasmtime backend and turns what happened into the shapes the guard
// reads: the raw dispatch trace, keyed fakes for the child and promise boundaries with write logs, seeds read back through every engine read the
// runner makes, the bracket probe, the replay modes and the D0 template comparison.
//
// Every file in this package is built only with cgo. Without it NewWasmtimeBackend is a stub that returns an error, so a runner that compiled there
// would measure nothing. Measured 2026-12-17 with CGO_ENABLED=0: `./...` patterns (go build, vet, list, test) skip the package and exit 0, so the
// tree-wide commands CLAUDE.md and .goreleaser.yml describe still exit 0 and scripts/check-test-only-code.sh still passes; naming the package
// (`go test ./tests/hostcalls/runner/`) fails with "build constraints exclude all Go files". That skip is silent, so a CGO-off `go test
// ./tests/hostcalls/...` is a green that ran none of this package: CLAUDE.md's rule that an engine result needs CGO on applies to it.
//
// Nothing here talks to a database. The stores are in-memory fakes that answer an unknown id as Postgres does, so there is no DSN, no TestDB, and no
// test in this package may skip.
package runner
