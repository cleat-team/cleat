//go:build cgo

// Package runner executes conformance scripts through the real engine and the real Wasmtime backend and turns what happened into the shapes the guard
// reads: the raw dispatch trace, keyed fakes for the child, promise, signal, update, schedule_store, fetch and plugin boundaries with access logs,
// seeds read back through every engine read the runner makes, the bracket probe, the replay modes, the D0 template comparison, and the leg that runs
// a case's tuples through an SDK's script guest: build.go builds the Go guest, leg.go runs a tuple and applies the `unsupported` and credit rules,
// optable.go is the op table with its surface check, loghandler.go is the `log` boundary's one recorder, and stores.go holds the signal and update
// fakes. The schedule_store, fetch and plugin fakes are in fakes.go with the child and promise stores; a case selects any of them with its
// host.stores list, and none is present by default, which is how a case observes the engine's no-store refusal for those six K1 identities. The
// same list selects the concurrency-key store (`lock`, also implied by any `lock:` seed), omits the promise store (`no-promise-store`), and turns
// on the claim fake's late-answer shape (`claim-late`: the first claim answers `found:false`, so the engine's claim/register/re-claim loop runs).
//
// The `wake` mode (wake.go) runs a case's script twice against ONE set of stores: fresh, then again over the history the fresh run wrote once the
// case's wake block has settled the promise, child or signal it suspended on, and advanced the clock if it says so. It is the one mode whose two
// halves share their fakes, because the settlement is what the replay has to see. A wake case states `replay.expect: "wake"` and its second half's
// effects in `replay.effects`.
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
