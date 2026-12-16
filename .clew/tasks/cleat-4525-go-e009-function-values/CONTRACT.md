# Contract: cleat#4525 — Go E009: local closures and named functions used as values

The base is current `develop`. The PR targets `develop`. Read issue cleat#4525 in full and `internal/closure/closure.go` (the E009 site ~:715-745 and the closure walk), `internal/callgraph`, `internal/closure/closure_test.go`, and `docs/reference/error-codes.md` before planning.

## Scope

- Change the Go closure analysis so calls through local variables assigned only function literals in the same function are allowed (their bodies are already walked), and functions referenced as values inside the closure are added to the analysed reachable set (RTA-style, as Python's vet does). Keep E009 for function values that come from outside the analysed packages (and keep the existing PluginCaller exemption). Choose the smallest sound implementation; only move the call graph to SSA/VTA if the plan shows the smaller change is unsound.
- Docs: fix E009's listed severity in `docs/reference/error-codes.md` (it fails the build, exit 1) and rewrite the E009 section for the narrowed rule.
- Tests in `internal/closure`: new shapes allowed (local closure through local closure; named function as value and as argument); forbidden calls in newly reachable bodies are caught with their own error code (e.g. E003 for `time.Now`), not silently passed; outside-package function values still E009; method values; deliberate update of the existing E009 test. Record each new assertion's red-before.
- **Not:** changing the runtime or ABI, the Python/other-SDK analyzers, the E009 PluginCaller exemption, unrelated closure errors (E001–E021).

## Files

`internal/closure/*.go` (analyzer and tests), `internal/callgraph/*` if needed, `docs/reference/error-codes.md`, `changelog.d/4525-*.md`.

## Tests and safety

- No `$RANDOM`; deterministic fixtures; if any test skips, add a `scripts/skip-ledger.d/` fragment and follow the per-dialect rule (none expected — this is analyzer-only). Report any mutants run or UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Review phases read and think; a claim needing a run is the implementer's to show in the PR body.

## Other

- `Refs #4525` on its own line; READY PR; body with summary, verification (red-before), Deviations (or none), Not done; changelog fragment; commits end with trailers contiguous and last; merge is by the agent.
