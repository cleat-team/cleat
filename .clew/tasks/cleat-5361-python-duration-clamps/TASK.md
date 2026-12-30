Python SDK: clamp the remaining duration-shaped u64 imports (retry intervals, heartbeat interval, promise TTL, schedule delay) so a negative value traps nowhere

Read cleat#5361 and its parent cleat#5186 (#5358 fixed `sleep_ms`). The same uncatchable `OverflowError` (`wit_dylib_pop_u64`: "can't convert negative int to unsigned") remains for the other duration-shaped `u64` imports in `python-sdk/wit/cleat.wit`, which `python-sdk/cleat_sdk/host_calls.py` passes unclamped at `96e96e04` (re-derive each line — the issue's table is a guide):

| WIT import | field | SDK call site |
|---|---|---|
| `durable-call-with-retry` | `initial-interval-ms`, `max-interval-ms` | `call_with_retry`: `retry.initial_interval_ms`, `retry.max_interval_ms` passed to `_import_cleat_call_retry` (~:1932-1934) |
| heartbeat | `heartbeat-interval-ms` | `call_with_heartbeat`: `heartbeat_interval_ms` passed to `_import_cleat_call_heartbeat` (~:1990) |
| `durable-create-promise` | `ttl-ms` | `create_promise` (~:2692): `_import_cleat_create_promise(..., ttl_ms or 0)` — `ttl_ms or 0` is still negative for a negative int |
| `durable-schedule-invoke` | `delay-ms` | `schedule_invoke` (~:3695): `_import_cleat_schedule_invoke(service, operation, req_str, delay_ms)` raw |

**For this task.** ONE PR to `develop`, READY, `Closes #5361`, branch `feature/cleat-5361-python-duration-clamps`.

1. **Clamp at the call that reaches the host**, the way `sleep_ms` and `_host_timeout_ms` already do: `max(x, 0)` at each of the five values (read the sleep fix at `HostCalls.sleep_ms`: `_import_cleat_sleep(max(timeout_ms, 0))`, and `_host_timeout_ms`). Verify every WIT duration-shaped `u64` the SDK passes is now clamped or deliberately excepted with a reason (the `durable-acquire-lock` `ttl-ms` is `s64` — not affected). Update the docstrings: "0 or less … completes/expires at once" or whatever the host does with 0 — read the host's handling of 0 for each call (a 0-ms retry interval, a 0-ms promise TTL, a 0-ms delay) and state it, don't guess. If a 0 has a different meaning for one of them (e.g. a TTL of 0 meaning "no TTL"), the issue allows refusing a negative with a catchable error instead — say which you did for each and why.
2. **Tests** reading what the host is given, as `python-sdk/tests/test_a_negative_sleep_completes_at_once.py` does: monkeypatch `_import_cleat_call_retry`, `_import_cleat_call_heartbeat`, `_import_cleat_create_promise`, `_import_cleat_schedule_invoke` with fakes that raise `OverflowError("can't convert negative int to unsigned")` on a negative, and assert the host sees 0 (or the catchable error is raised) for a negative and the unchanged value for a positive. One test per call (or a parametrised set), in a new test file beside the sleep test (name it). Mutation: remove one clamp → its test fails with the trap.
3. **Verify** (each command with its result line): `cd python-sdk && pytest -q` (find the repo's target in `python-sdk/Makefile`/`pyproject.toml`; run the SDK tests and the wasm-side test only if the repo does); the tree-scanning guards (`bash scripts/lint.sh`); `gofmt`/`go vet` not needed (Python-only). One `changelog.d/5361-<slug>.md` (`section: fixed`, follow `changelog.d/README.md`).
4. **Not in scope:** the WIT, the host/engine side, the Go/TS/Rust/Java/C# SDKs, `sleep_ms` (already clamped), `_host_timeout_ms`.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #5361` on its own line; body: each of the five fields and what it now does for a negative (and for 0), the tests and mutant, each command with its result line, Deviations (or none), Not done; every claim carries READ, MEASURED or UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
