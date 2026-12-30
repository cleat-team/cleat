# Contract: cleat-5294-hostcalls-response-over (hostcalls harness: the remaining L.response.over rows measured, or a true n/a)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`tests/hostcalls/` (the guard, runner fakes/fill, `calls.json` outcome cells, `cases/*.json`, and the tests inside that directory). No `changelog.d/` fragment unless a guard requires one (tests-only; say so on its own line in the PR body).

**Not**: the engine, SDKs outside `tests/hostcalls/`, `known-failures.json`, row identities in `tests/hostcalls/calls.json`, other `L.*` outcomes. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- Each of the six items (plugin-call, plugin-call-streaming, durable-list-crons, fetch, the 64 KiB durable-call variant on rust/java/typescript — and any other row the issue names) is either a case at its real identity with `L.response.over` credited from a measured outcome, or an `n/a` with a true reason.
- The guard's credit comes from measurement; no case is hidden in `known-failures.json`; the runner fakes carry `$fill` only where a case needs it.
- The hostcalls test commands from `.github/workflows/hostcalls.yml` with their result lines; skips read; skip-ledger fragment before the first push if a dialect-gated test was added; `go vet ./...`; `gofmt -l`; `bash scripts/lint.sh`; only `tests/hostcalls/` changed.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- Use your own `git worktree`; never force-push. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## Other

- PR body: per item the harness change and the case (or the true `n/a`), each command with its result line, per-claim status, Deviations (or none), Not done. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5294-hostcalls-response-over` and nothing else. Merge is by the agent; never merge on red.
