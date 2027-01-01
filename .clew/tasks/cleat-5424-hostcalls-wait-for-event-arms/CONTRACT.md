# Contract: cleat-5424-hostcalls-wait-for-event-arms (script-guest arms for wait-for-event on Python, C#, Java, Rust, TypeScript)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `tests/hostcalls/runner/optable.go`
- `tests/hostcalls/runner/leg.go`, `tests/hostcalls/runner/templates.go`, `tests/hostcalls/runner/wake.go` only if the new arms need them (name the change)
- `tests/hostcalls/testdata/guests/python/workflow.py`
- `tests/hostcalls/testdata/guests/java/src/main/java/com/cleat/hostcalls/ScriptGuest.java`
- `tests/hostcalls/testdata/guests/rust/src/lib.rs`
- `tests/hostcalls/testdata/guests/typescript/workflow.ts`
- `tests/hostcalls/testdata/guests/go/workflow.go` only if the plain case's Go side is needed (say why; Go's plain wait is a permanent departure)
- `tests/hostcalls/cases/durable-wait-for-event.json` (if missing) and any case file the guard requires
- `tests/hostcalls/inventory.json`, `tests/hostcalls/known-failures.json`, `tests/hostcalls/guard/check_test.go` (the #5424 line), `tests/hostcalls/guard/*.go` only as the guard rules require
- `python-sdk/cleat_sdk/host_calls.py` and its tests, `packages/cleat-csharp/src/Bindings/HostCalls.Wait.cs`, `crates/cleat-sdk/src/host_calls.rs`, `crates/cleat-java/src/main/java/cleat/HostCalls.java`, `packages/cleat-ts/host-calls.d/*.json` / `packages/cleat-ts/host-calls.json` only for the wait bindings the arms call (name each)
- `scripts/sdk-host-call-coverage-baseline.json` only through the script's own flow, `docs/design/cross-sdk-conformance.md`
- `scripts/skip-ledger.d/5424-*.md` only if a conditional skip or testdata fixture is added
- `changelog.d/5424-*.md` only if `scripts/check-changelog.sh origin/develop HEAD` requires a fragment
- **Not**: `engine/` wait semantics, #5185's child awaits, #5181's Go permanent departure, `tests/hostcalls/cases/durable-await-*.json`, other SDK bindings.

## Reviewer hot spots

- Every identity the task names has an arm and a measured case on its SDK; `listed pending … #5424` rows in the inventory are gone (moved to covered), the guard's #5424 exception is removed or still justified, #5181/#5185 entries untouched.
- The Python plain-wait mechanism is real (a scripted handler that actually waits), not a stub that answers without waiting.
- Each arm is proven by the suite; a mutant per SDK or representative arm is red then restored; the dialects the suite ran on are named.
- `bash scripts/lint.sh`; every claim READ / MEASURED / UNMEASURED; no secret in a test, log or the PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. **Data boundary (SECURITY.md):** no credential, token or key value in a test, a log or the PR body.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #5424` on its own line; body: the change per SDK, each command with its result line, per-claim status, the mutant, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5424-hostcalls-wait-for-event-arms` and nothing else. Merge is by the agent; never merge on red.
