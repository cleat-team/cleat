cleat#5405: measure recordEventPersisted after a failed CompleteCallIntent — is the session stopped at its next fresh call?

Read cleat#5405 (split from #4315; shape 2, UNMEASURED), cleat#4160 and #4315 for the premise (a failed write of a recorded event sets `eventWriteFailure`, which `stopBeforeNewWork` reads at the NEXT fresh call), `engine/callintent.go` (`freshCallWithIntent`, `CompleteCallIntent`), `engine/event_write_failure_counter.go` and `engine/engine.go` (where `eventWriteFailure` is set and read), `engine/executor.go` (the recorded-event write path), and the existing tests for the failure counter / intent write.

**The question.** `recordEventPersisted` does no flush. If `CompleteCallIntent` fails after the call was dispatched, `freshCallWithIntent` returns an error to the guest; nothing has measured whether anything sets `eventWriteFailure` on that path.

**For this task.** ONE PR to `develop`, READY, `Closes #5405`, branch `feature/cleat-5405-recordeventpersisted-probe`:

1. **Write the measurement test** the issue describes: known-positive first (the same next fresh call after an ordinary failed flush is refused), then fail `CompleteCallIntent` after dispatch on a `WriteAheadIntent` call, make the next fresh call, and read whether it is refused. Record the result in the PR body and post it on the issue.
2. **Fix if the answer is no.** If the next fresh call is NOT refused, set the failure the next fresh call sees on that path (the smallest change), with a mutant (revert) red then restored. If it IS refused, pin it with the test and say the measurement is the deliverable.
3. **Verify** (each command with its result line): the new test and the touched package tests (`go test ./engine -run …` — name them; the package if quick enough, else the named subset), `make lint` (go vet, parts triggered), `scripts/pre-push-guards.sh` for the changed paths, the changelog guard (`python3 scripts/check-changelog-fragments.py`; a test-only change may be exempt — say).
4. **Not in scope:** #5406 (the Java JSON fallback, its own task), other #4315/#4062 notes (closed), the intent write's own semantics beyond the failure flag.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push; never seek or print a credential. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #5405` on its own line; body: the measurement (known-positive and the probe) and its result, the fix if any, each command with its result line, per-claim status (READ / MEASURED / UNMEASURED), the mutant, Deviations (or none), Not done, containers created (or none).

CONTRACT.md is binding and wins where this file and it disagree.
