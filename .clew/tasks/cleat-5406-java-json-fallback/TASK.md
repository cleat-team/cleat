cleat#5406: Java SDK jsonParse/jsonStringify — decide and land a fallback error message for a bare err("")

Read cleat#5406 (split from #4062), `crates/cleat-java/src/main/java/cleat/HostCalls.java`: `jsonParse` (:3711) and `jsonStringify` (:3733) pass a bare length-0 error through `simpleTextResult` (:3519) — `packSimpleResult(1)` — so a real failure is `CleatResult.err("")`; `hostMessageOr` (:558) is the fallback helper the other wrappers use (grep its call sites), and `crates/cleat-java/src/test/java/cleat/SimpleResultLayoutTest.java` (`aJsonErrorFromTheHostIsBareSoItsMessageIsEmpty`, which now states the current behaviour).

**For this task.** ONE PR to `develop`, READY, `Closes #5406`, branch `feature/cleat-5406-java-json-fallback`:

1. **Decide and apply the fallback.** The issue asks whether the wrappers should substitute a fallback message so a caller does not get `err("")`. Decide it the way the issue's acceptance points (a fallback built with `hostMessageOr`, e.g. "jsonParse() failed" / "jsonStringify() failed" — pick the wording, note why, and keep the host's own message when there is one: `hostMessageOr(len, fallback)` returns the host text when len > 0). Apply it to both wrappers.
2. **Update the test.** `aJsonErrorFromTheHostIsBareSoItsMessageIsEmpty` (rename it to say what is now true): an empty host message yields the fallback; a non-empty one is kept verbatim; both wrappers covered.
3. **Verify** (each command with its result line): the Java test command the repo uses for `crates/cleat-java` (name it — the Gradle test task or the CI step), the full Java test suite; `make lint` (the parts the change triggers; clippy/ruff only if their trees changed); `scripts/pre-push-guards.sh` for the changed paths; the changelog guard (`python3 scripts/check-changelog-fragments.py`; a user-visible error-message change may need `changelog.d/5406-*.md` — say).
4. **Not in scope:** other hosts' JSON wrappers, the host side's bare error, #5405 (its own task), other #4062 notes (closed).

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push; never seek or print a credential. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #5406` on its own line; body: the decision and wording, each command with its result line, per-claim status (READ / MEASURED / UNMEASURED), Deviations (or none), Not done, containers created (or none).

CONTRACT.md is binding and wins where this file and it disagree.
