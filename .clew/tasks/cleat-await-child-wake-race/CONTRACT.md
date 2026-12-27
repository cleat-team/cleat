cleat#3782: parent waiting on an already-finished child sleeps the 30 s fallback wake — diagnose and fix

serial-after: cleat-5142-di-5-runtime-coverage-predicate

Real serial hold: this task edits `engine/children.go` and the child-wait wake path, which the in-flight engine task or an open PR on `engine/` may edit; dispatch only after cleat-5142-di-5-runtime-coverage-predicate has merged and no open PR or in-flight task overlaps the files listed below. Re-run preflight at dispatch.

## Scope

- Diagnose the ordering gap from #3782 with file:line (child completes before the parent records `await_child`; the completion wake misses; the parent waits the 30 s fallback).
- Fix so a parent awaiting an already-finished child resumes at once (durable completion or registration-time check; ordering across worker claims stated); keep the 30 s fallback and poll defaults unchanged.
- Deterministic test reproducing the ordering (synchronized or fake clock), red before and green after, repeated enough to be credible; a mutant red both before and after.

**Not:** changing the 30 s fallback, other wait/wake bugs, #3779, migrations (none expected).

## Files

`engine/children.go`, the child-wait wake/completion files it calls (name each in the PR), `engine/durablecalls.go` only if the fix needs it, `engine/wait_for_event.go` only if child waits go through it, the new child-await tests (name them in the PR; do not edit existing engine test files in flight), the skip-ledger fragment and skip-baseline entry only if a new skip is unavoidable (add before the first push, name the file in the PR), `changelog.d/3782-await-child-wake.md`. Anything else it needs, name it in the PR body.

## Tests and safety

Run per dialect with only that dialect's DSN where a store is needed (one ephemeral `postgres:17-alpine` container at a time, `-p 127.0.0.1::…`, removed with `docker rm -f -v` on every exit path); read the skips, add skip-ledger fragments before the first push; the targeted `engine` tests, the repo's tree-scanning guards, `gofmt -l`, `go vet ./...`, `go build ./...`. Mutants where practical, red before and restored. State the containers created and that each is gone. Shared machine rules: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print/copy credentials; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Closes #3782` on its own line; `Refs #3779`; body Summary, Verification (each command with its result line), Deviations (or none), Not done, containers created (or none); every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-await-child-wake-race`; merge is by the agent; never merge on red.
