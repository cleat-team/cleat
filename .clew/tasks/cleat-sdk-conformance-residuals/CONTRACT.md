cleat#5181/#5182/#5183/#5184/#5185/#5186: cross-SDK conformance residuals

## Scope

- **#5186:** Python `sleep_ms`/`sleep` clamp negative durations to 0 (same `max(ms,0)` as the waits); S4c `sleep/negative-duration-completes` case credits `L.timeout.neg` on Go and Python.
- **#5182:** per-ABI case value or relaxed `only_abi` so `L.timeout.wrap` is a shared case; credit the row.
- **#5183:** guard admits an export-level `inline` gate ahead of a claimed step (or slot corrected to `D0.refused`/`inline`, step claim dropped); runner wake settlement enqueues an update after the first poll so code-9 re-entry exists; resumable wait case credits its row.
- **#5181:** reachable plain `core:cleat_wait_for_event` binding on Go and Python, or a recorded decision that the identities are unreachable from the public surface; cases/inventory updated.
- **#5184:** correct `ABI.md` O1 / design §3.6 g1 and templates for the stop token and drain timeout word, or change the engine to stop in a drain for these two waits; Go and Python legs re-measured and credited.
- **#5185:** close cleat#4537 (stop source for the three child awaits on a component) and remove the six known-failures/pending entries, or record what remains and why.
- Docs (`docs/design/cross-sdk-conformance.md`, `ABI.md`), inventory/calls/known-failures, tests.

**Not:** the remaining unlisted slices of #4193, other SDK parity tasks, a suite redesign, migrations.

## Files

`tests/hostcalls/calls.json`, `tests/hostcalls/inventory.json`, `tests/hostcalls/known-failures.json`, `tests/hostcalls/cases/`, `tests/hostcalls/guard/`, `tests/hostcalls/runner/`, the hostcalls tests, `cleat/runtime_signals.go`, `python-sdk/cleat_sdk/host_calls.py` and its tests, `engine/wait_for_event.go`, `engine/wait_for_event_interrupt.go`, `engine/signaller.go`, `engine/promises.go`, `engine/component_callbacks.go`, `engine/durablecalls.go`, `engine/component_cgo.go` or the component host dispatch only if a stop source is added there (name it), `ABI.md`, `docs/design/cross-sdk-conformance.md`, scripts/skip-ledger.d/ and scripts/skip-baseline.txt only if a new skip is unavoidable (add before the first push, name it), `changelog.d/5181-conformance-residuals.md` only if the changelog rules count it. Anything else it needs, name it in the PR body.

## Tests and safety

Run the hostcalls runner across each affected SDK leg as the suite runs it (Go, Python, any other SDK whose binding changes); per-dialect DSN runs only with that dialect's DSN; read the skips, add skip-ledger fragments before the first push; the guard's tests; the repo's tree-scanning guards; `gofmt -l`, `go vet ./...`, `go build ./...`. Mutants where practical, red before and restored. The shared machine rules apply: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print/copy credentials; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Closes #5181`, `Closes #5182`, `Closes #5183`, `Closes #5184`, `Closes #5185`, `Closes #5186` on their own lines (fall back to `Refs` only for an item whose clearly named part stays Not done); `Refs #4193`; body Summary, Verification (each command with its result line), Deviations (or none), Not done; every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-sdk-conformance-residuals`; merge is by the agent; never merge on red.
