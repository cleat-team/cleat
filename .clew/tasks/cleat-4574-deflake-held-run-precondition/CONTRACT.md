# Contract: cleat-4574-deflake-held-run-precondition (the held-run test's "run was not asleep" precondition under load)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleat-worker/a_terminated_held_run_does_not_act_test.go` (`runTerminatedWhileSleeping`, the precondition polling and its bounded wait, the sibling held-run tests if they share the tight wait)
- a helper test file beside it only if the wait helper lives there (name it)
- `scripts/skip-ledger.d/4574-*.md` only if a conditional skip or fixture triggers one
- `changelog.d/4574-*.md` only if the repo's changelog-fragments guard requires a fragment
- **Not**: the engine's residency/suspend/terminate behaviour, other flakes, the test's scenarios' assertions.

- Run `python3 scripts/check-changelog-fragments.py` (do not edit it); it names the fragment or exemption.

## Reviewer hot spots

- The PR body names the read/interval that is too tight and why a loaded machine misses it; the fix waits for the observable suspended state with a bounded poll (or reports UNMEASURED per the repo's convention) without silently passing.
- The assertion the test guards is unchanged and still catches the mutant (e.g. a settled run reaching its next call is red), restored.
- Evidence: the high `-count` under-load run (count and load stated), the package subset, `make lint` parts, `scripts/pre-push-guards.sh`, the changelog guard. Every claim READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #4574` on its own line; body: the wait logic read, the change, each command with its result line, per-claim status, the mutant, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-4574-deflake-held-run-precondition` and nothing else. Merge is by the agent; never merge on red.
