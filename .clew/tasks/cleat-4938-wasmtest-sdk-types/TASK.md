cleat#4938: the Go SDK's wasmtest harness stops carrying engine types — an SDK-owned event type, and non-contract markers

**Scope, first line: `cleat/wasmtest`'s exported API. One SDK event type, the doc comments, and the tests that use them.**

## Why this task exists

`cleat/wasmtest` (the Go SDK's test harness) exports engine types: `H() *engine.Engine`, `Runtime() *engine.Runtime`, `WithPluginRegistry(*engine.PluginRegistry)`, `Execute(...) (string, []engine.EventRecord, error)`, `Replay(..., history []engine.EventRecord)`, and four in-memory store types documented as implementing engine storage interfaces. A test written against the harness depends on the engine's Go types, which a second implementation cannot serve — the exact leak #4882's statement names "the SDKs" as contract but does not resolve for this package.

## For this task

1. **An SDK-owned event type** for `Execute`/`Replay`, so a harness user never names `engine.EventRecord`: fields the harness contract actually needs (the event's payload identity and ordering), constructed from and compared with the engine type internally. Keep `Execute`'s string result and `Replay`'s history parameter shape as they are apart from the type change; a test that only reads the SDK type compiles.
2. **Declare the rest non-contract** in their doc comments (not removed): `H()`, `Runtime()`, and the four store fields — the harness offers them for advanced use at the database tier, with no stability promise; the supported harness surface is the SDK-typed one.
3. **Tests:** the existing `cleat/wasmtest` tests updated to the new type; one test that pins the SDK-side contract (a harness test written only with `cleat/…` types and this harness compiles and runs against the engine). Show its red-before.
4. Check the Go SDK's own docs (`cleat/README.md` or the SDK page) mention the harness; update the wording to match.

## Acceptance

- `go build ./...` and `go test ./cleat/...` (the SDK module) green; the engine module untouched except where the harness's internals need the type conversion.
- `Refs #4938`, `Refs #4930`. One changelog fragment: an SDK type replaces an engine type in the harness (breaking for harness users who named it; the only consumer is in-tree — state that).
- `grep` the SDK module for `engine\.` in exported signatures and show what remains, with the comment that covers each.

CONTRACT.md is binding and wins where this file and it disagree.
