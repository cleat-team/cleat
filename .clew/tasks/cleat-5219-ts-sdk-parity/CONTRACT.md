TypeScript SDK parity fixes and decisions: random() shape, setScope ':' key, direct side-effect write, and recorded decisions for child/update/defer-phase public members (cleat#5219, #5250, #5243 TS part, #5200, #5201, #5239; Refs #4193)

serial-after: cleat-5197-rust-sdk-error-parity

Real serial hold: both edit `tests/hostcalls/inventory.json` and `tests/hostcalls/known-failures.json`; cleat-5197-rust-sdk-error-parity has merged (PR #5275, 2026-12-26T22:54:17Z, develop `739d8e48`), so this task runs now. Its Rust files are not touched here.

## Scope

- #5219: `ctx.random()` returns the shared `u64` shape (number or bigint — state the choice); the shape check refuses a string.
- #5250: `setScope` with a `:` in the instance key — round-trip correctly or refuse readably, pinned by a test.
- #5243 TypeScript part: a public direct side-effect write member + TypeScript `side-effect` arm, or a recorded inventory reason.
- #5200, #5201, #5239: add the small public member and run the case, or record permanent with the reason; no TypeScript identity left `listed pending`.

**Not:** Rust, Java, C# SDK code or their conformance rows; Intl (#5131); engine/host behaviour; `docs/design/` rewrites.

## Files

`packages/cleat-ts/index.ts`, `packages/cleat-ts/groups/*.ts` (children, updates, scope, random/side-effect sources) and their tests; `crates/cleat-js-plugin/src/lib.rs` only where the random/value or setScope path needs it and its tests; the TypeScript conformance guest arm under `tests/hostcalls/`; `tests/hostcalls/inventory.json`, `tests/hostcalls/known-failures.json`, `tests/hostcalls/cases/` only where a TypeScript row changes; any guard allowlist the repo keeps; one `changelog.d/` fragment. Anything else it needs, name it in the PR body.

## Tests and safety

Run the TypeScript SDK tests as the repo runs them, the hostcalls TypeScript leg per `docs/design/cross-sdk-conformance.md`, and the inventory / known-failure guard scripts. A known-failure row is removed only when its case is green at the head. The shared machine rules apply: no `go clean -cache`/`-modcache` or prune; kill only a PID you started; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work; no containers unless a test needs one you created and removed.

## PR

READY; `Closes #5219`, `Closes #5250`, `Closes #5200`, `Closes #5201`, `Closes #5239` on their own lines, `Refs #5243`, `Refs #4193`; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5219-ts-sdk-parity`; merge by the agent; never merge on red.
