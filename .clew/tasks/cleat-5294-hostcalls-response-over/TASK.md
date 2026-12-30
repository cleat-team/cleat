hostcalls: measure the remaining L.response.over rows (plugin-call, plugin-call-streaming, durable-list-crons, fetch) and the 64 KiB durable-call variant

Read cleat#5294 in full. The mechanism cleat#5164 asked for exists: `Case.Limit`, the `$fill` generator, `limit` set and restored around a run, and `L.payload.at`, `L.payload.over` and `L.response.over` are written for every call whose host answer or argument the runner can size. These `L.response.over` rows are still not measured, each for a reason that is a harness gap, not the call:

- **`plugin-call` and `plugin-call-streaming`** — the runner's plugin registry is a fixed-size fake (`tests/hostcalls/runner/fakes.go`), so a case cannot make a plugin answer a response of a chosen size. Needs a fake plugin whose answer a case can size, with `$fill` legal in the new field.
- **`durable-list-crons`** — the answer is the engine's own list, so over the ceiling needs a schedule-then-list sequence that stores enough crons, or a smaller limit plus a fixture that creates them.
- **`fetch`** — `n/a` today because the guard's `Host` has no fetch answer block. Needs one, with `$fill` legal in it.
- **a 64 KiB `durable-call` variant** (`limit.bytes: 65536`) — derived, not measured, on the core SDKs whose output buffers are their own (rust, java, typescript).

Done when each is a case at its real identity with `L.response.over` credited, or a stated `n/a` whose reason is true.

**For this task.** ONE PR to `develop`, READY, `Closes #5294`, `Refs #5164`, `Refs #4193`, branch `feature/cleat-5294-hostcalls-response-over`.

1. **Read the harness first**: `tests/hostcalls/guard/` (`limits.go`, `credit.go`, `expected.go`, `calls.go`, `cases.go`, `applicability.go`), `tests/hostcalls/runner/fakes.go`, `tests/hostcalls/runner/fill.go`, `tests/hostcalls/calls.json` (the rows' outcomes), the existing K1 response-over cases (e.g. `tests/hostcalls/cases/durable-call.json` `call/response-over`, `durable-call-retry.json`, `durable-call-heartbeat.json`) and `tests/hostcalls/conformance_test.go`. For each of the six items, implement the harness capability named above and add the case (or extend an existing case file) at its real identity with `L.response.over` credited.
2. **Where an item truly cannot be measured**, change its `n/a` text so the reason is true (not "a harness gap") and say in the PR body why.
3. **Do not weaken the guard**: credit must come from a measured outcome; `known-failures.json` is not the place to hide a case.
4. **Verify** (each command with its result line): the hostcalls guard and conformance tests — find the exact commands in `.github/workflows/hostcalls.yml` and run them for the dialect(s) available locally (only that dialect's DSN; ephemeral container, removed on every exit path; read the skips); the aggregate (`tests/hostcalls/cmd/hostcalls-aggregate`); `go vet ./...`; `gofmt -l`; `bash scripts/lint.sh`; any new dialect-gated test needs its skip-ledger fragment before the first push. Tests only: no `changelog.d/` fragment unless a guard requires one (say so on its own line in the PR body).
5. **Not in scope:** the engine's host-call behaviour, `tests/hostcalls/calls.json` row identities (do not rename a row), `known-failures.json`, other L.* outcomes, Go/Python/TS/Rust/Java/C# SDK code outside `tests/hostcalls/`.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #5294` and `Refs #5164` / `Refs #4193` on their own lines; body: per item — the harness change and the case (or the true `n/a` and why), the commands run and their result lines, Deviations (or none), Not done; every claim carries READ, MEASURED or UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
