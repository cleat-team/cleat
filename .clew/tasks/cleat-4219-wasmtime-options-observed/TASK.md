cleat#4219: the wasmtime options built from flags are observed by tests where they can be, and the ones that cannot carry a decision in the comment — the instance timeout stops being deletable with all tests green

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/`'s wasmtime option construction (`wasmtimeOptionsFromFlags` and its comment) and adds tests beside the `main()`-applies-the-stock-flags test (#4217); one `changelog.d/` fragment only if production code changes. It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration, no container beyond the stock test database.**

## Why this task exists

cleat#4219 (measured by cleat-review3 on #4217 at `6b545df6`): `wasmtimeOptionsFromFlags` builds **seven** backend options from flags; #4217's test observes **two** — the memory limit (a real backend refuses a 260 MiB component under stock flags) and the two package-level globals. **The other five are observed by no test**: delete `engine.WithWasmtimeExecutionTimeout(*wasmInstanceTimeout)` and all 11 of the new tests still pass (`-v` confirmed). The same holds in principle for `WithWasmtimeInstructionLimit`, `WithWasmtimeDeferBudget`, `WithWasmtimeModuleCacheMaxEntries` and `WithWasmtimeModuleCacheMaxBytes`.

**Read at your head, and quote what you find:** `wasmtimeOptionsFromFlags` and every option it appends; the #4217 test and how it builds a real backend; the flags' parsing and the floor at #3922 (250 ms); the fence's error text (it names the configured duration); how fuel exhaustion surfaces; whether the backend exposes module-cache occupancy.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4219` on a line of its own, whose body says "Closes nothing."**

**Decide per option — a decision a reader can see, not an omission.** For each of the five:

1. **Observe it, or say why not.** For each option worth observing: a test that builds a real backend from `wasmtimeOptionsFromFlags` with (a) a known positive — stock flags give the stock behaviour; (b) a **negative control** with a different flag value that changes the observable (not merely the timing); (c) a **mutant** — delete or hard-code that option → the test red, named. The issue's guidance:
   - **`--wasm-instance-timeout`:** a spinning guest stopped by the epoch fence; use a short explicit flag value (the 250 ms floor) and assert **which error** ended the run, never how long it took (the fence's message names the configured duration — use that text as the negative control's handle). The repo's rule applies: do not widen a wall-clock timing assertion.
   - **`--wasm-instruction-limit`:** fuel; a loop that exhausts a small limit ends with the fuel error and does not with `0`.
   - **`--wasm-defer-budget`:** a defer segment longer than the budget; if it needs the worker-level kill test, say so and do the cheapest honest version.
   - **The two module-cache bounds:** only if the backend exposes occupancy; otherwise **do not fake a test** — record the decision in the options' comment ("this one is not observed by a test because …") so it is a choice, not a gap.
2. **The comment names every unobserved option** and why, in one sentence each; the observed ones say which test observes them.
3. **One `changelog.d/` fragment** only if production code changes (`none` if tests only — say which).

**Not for this task:** changing the default values or the flags' semantics; the memory-limit test #4217 already has; any migration; any other backend.

## Acceptance

- Every one of the seven options is either observed by a named test with a mutant, or named in the comment as deliberately unobserved with the reason; the timeout mutant (deleting the option) is demonstrated red; the negative controls change the observable, not the timing.
- `gofmt`, `go vet`, `go test ./engine/` (state the exact set), the guards; a test that needs a database follows the container rule.
- What the task asks for is built, or the PR says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
