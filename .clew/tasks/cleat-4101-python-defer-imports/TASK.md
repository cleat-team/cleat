cleat#4101: measure the remaining Python defer-segment imports and verify the part-3 refusal on a real store

Read cleat#4101 (including its 2026-11-18 correction), cleat#4079 part 3, the harnesses from #4087/#4090/#4093, and the code at your base: `python-sdk/cleat_sdk/host_calls.py` (the defer-segment stop rules), `python-sdk/tests/test_defer.py`, `test_defer_phase_method.py`, `test_defer_stop.py`, `docs/determinism.md` (the stop/refusal list).

**The issue's remaining work (READ the issue for the table):** the audit measured 30 of 38 Python `HostCalls` modes as the first call of a defer segment's body. Eight were not measured: `acquire_lock_ms`, `release_lock`, `await_promise_ms`, `list_crons`, `resolve_promise`, `reject_promise`, `reply_to_signal` (not a host import: an SDK method over `resolve_promise`), `extend_timeout` (not callable from a component). Part 3 (#4079) gave `resolve-promise` and `reject-promise` a typed `call-failure` result and a refusing host site; what remains is `acquire_lock_ms`, `release_lock`, `await_promise_ms`, `list_crons`, and **measuring that part 3's refusal holds on a real store**.

**For this task.** ONE PR to `develop`, READY, `Closes #4101`, branch `feature/cleat-4101-python-defer-imports`:

1. **For each remaining mode** (`acquire_lock_ms`, `release_lock`, `await_promise_ms`, `list_crons`; `resolve_promise`/`reject_promise` to verify the part-3 refusal; `reply_to_signal` follows `resolve_promise`; `extend_timeout` stated n/a), with a real store: make the call twice — once from an ordinary session (the control, proving the probe can see the effect) and once as the first call of a defer segment's body — and record what the store holds afterwards. Seed the row the effect would change before reading any result (a read against an empty table cannot fail).
2. **Record the results** in the PR body as the issue's table completed (mode, host import?, stop point?, refusal result on a real store), and add or update the tests that pin the measured behaviour — with a store-backed test for each mode that the probe shows an effect or a refusal; if a mode cannot be measured for a harness reason, say exactly why and name the follow-up.
3. **Docs:** if `docs/determinism.md`'s defer-segment list is wrong for any measured mode, correct it; if it is right, say so.
4. **Verify** (each command with its result line): the Python defer tests (name the runner: `pytest`/`unittest` as the suite uses); the store-backed run with only that dialect's DSN where a DB is involved (ephemeral container, `-p 127.0.0.1::…`, `docker rm -f -v` on every exit); the repo's tree-scanning guards; `bash scripts/lint.sh`; `scripts/check-changelog.sh origin/develop HEAD` (fragment only if user-visible).
5. **Not in scope:** the typed `durable-defer` signature, the kill path, the C# SDK, changing a stop point the measurements do not show to be wrong (say so if one looks wrong and leave it to a new issue).

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #4101` on its own line; body: the completed table with MEASURED results, each command with its result line, Deviations (or none), Not done, containers created (or none); every claim carries READ, MEASURED or UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
