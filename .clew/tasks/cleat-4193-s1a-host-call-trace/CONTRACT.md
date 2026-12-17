# Contract: cleat#4193 S1a — the engine's test-only host-call trace option

The base is current `develop`. The PR targets `develop`. Read issue cleat#4193 and `docs/design/cross-sdk-conformance.md` in full, especially §5.4 (the trace option, brackets, `suspends`, `ReturnsWord`, `flag_sources`), §3.6 (templates), §3.8 (`returns_word`), and the §8 S1a slice row before planning. The S1a row and §5.4 are the specification. Note: PR #5118 (cleat#4202 core-metric) may merge while you work and touches `engine/executor.go` and `engine/backend_wasmtime.go`; if your branch is then behind `develop`, merge `develop` before your first push.

## Scope

- The engine test-only trace option: the callback with `identity`, `bracket`, `refused`, `stop`, `suspends`, `answer`, `abi_code`, `handle_in`, `pair_out`/`pair_in`, and the `drain host` / `end` engine events; hooks at the sites the S1a row names (top of `DurableLog`, `setDeferDrain`, core wrapper, dispatcher decision/result decode, `writeResult`/`writeOut`, component `setResultString`/`setResultCallOutcome` payload, `goComponentCallback`, `setResultCallOutcome`'s suspended branch, `setResultU64` and its signed sibling for the `ReturnsWord` set).
- The `stop` source derivation done twice (ABI layout and returned value with `go/ast`; layout type from `python-sdk/wit/cleat.wit`), agreeing or failing by identity with both answers; the reusable classifier; `flag_sources`; `engine/testdata/hostcalltrace/returns_word.json` and fixture sources; run-time record of the identity each suspended branch fired for.
- Tests exactly as the S1a row names them, with its named falsifications and controls; with the option unset no hook allocates and nothing changes.
- **Not:** S0, S1b-1, any guest or case file, the runner, the real-tree agreement check (S1b-2), other SDKs, the design document.

## Files

`engine/` hook sites and option (e.g. `engine/durablecalls.go`, `engine/wasmtime_hostbudget.go`, `engine/component_cgo.go`, `engine/component_callbacks.go`, `engine/children.go`, `engine/helpers.go`, plus any other the row names), a new `engine/` test file, `engine/testdata/hostcalltrace/returns_word.json` and its fixture sources, `changelog.d/4193-s1a-*.md` (or a `no-changelog:` line if the guard classifies it differently). Nothing else without a recorded deviation.

## Tests and safety

- Record red-before per test, the observed falsification lines the row asks for, and the mutation evidence. Run the tree-scanning guards the repo names (testdata fixtures, t.Skip and doc-claim guards that targeted tests miss) before the first push; if any test skips, read the skips per dialect and add its `scripts/skip-ledger.d/` fragment.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Reviewers read: hooks against the S1a row and §5.4, the two stop derivations and their agreement, `flag_sources`, the controls (`durable-run-detached` positive, `durable-sleep` negative, packed-stop positive, plain-u64 control), the inert-with-option-unset claim, and each falsification's outcome.

## Other

- `Refs #4193` on its own line; READY PR; body with summary, verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.
