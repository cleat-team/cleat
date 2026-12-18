# Contract: cleat#1381 — WASI preview 2 allowlist with default-fatal on the component path

The base is current `develop`. The PR targets `develop`. Read cleat#1381 in full (2026-11-18 owner decision; 2026-11-23 measurement; #1300), `engine/wasi_policy.go`, `engine/wasi_policy_wasmtime.go`, `engine/wasi_policy_wazero.go`, the component wiring in `engine/component_cgo.go` and `engine/component_callbacks.go`, and `engine/wasmtime_wasi_determinism.go` before planning.

## Scope

- A preview-2 allowlist with default-fatal on the component path: every `wasi:*` interface/function a component guest can import classified deterministic / intercepted / fatal in a table with reasoning comments matching the preview-1 table's shape; unlisted is fatal. Refusal observable at instantiation (unresolvable import naming the interface) or trap on call — state which and why.
- Keep shipped Python and C# guests working (`wasi:clocks/monotonic-clock` deterministic; shipped cli/io interfaces allowed as demanded).
- Tests: offered/allowed-set guard that turns red when the offered set changes; default-fatal refusal for an unlisted interface; positive tests that the shipped Python and C# fixtures still run; run the real fixtures.
- Fix the stale synthetic-counter header comment in `engine/wasmtime_wasi_determinism.go` (per the 2026-11-23 correction).
- **Not:** preview-1 behaviour beyond the shared policy shape; #1300's work; new preview-2 capabilities; a new design document (table comments + PR carry the decisions).

## Files

`engine/wasi_policy.go`, `engine/wasi_policy_wasmtime.go`, `engine/wasi_policy_wazero.go`, `engine/component_cgo.go`, `engine/component_callbacks.go`, `engine/wasmtime_wasi_determinism.go`, new and existing engine test files for this policy, `changelog.d/1381-*.md`. Other files only if a deviation says why.
serial-after: cleat-4202-per-type-memory-limit

The line above is the preflight allowance only for the parked 4202 parent task's broad `engine/*` pattern (4202 is parked by the owner's 2026-12-18 defer decision and touches no WASI or component file). Do not hold on other 4202 files.

## Tests and safety

- Run the offered-set guard, the refusal test and the real Python and C# component fixture tests; per-dialect DSN rules for any DB-backed test (only that DSN, read skips, add `scripts/skip-ledger.d/` fragments); red-before/mutation evidence where a test can go red (default-fatal removed; an unlisted interface allowed); run the repo's tree-scanning guards before the first push. Report unrun checks UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Review phases read and think; a claim needing a run is the implementer's to show in the PR body.
- No `$RANDOM`; deterministic fixtures.

## Other

- `Refs #1381` on its own line; READY PR; body with summary, verification, Deviations (or none), Not done; changelog fragment per repo policy; commits end with trailers contiguous and last; merge is by the agent.
