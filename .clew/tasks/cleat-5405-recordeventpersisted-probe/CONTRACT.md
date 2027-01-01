# Contract: cleat-5405-recordeventpersisted-probe (measure recordEventPersisted after a failed CompleteCallIntent; fix if the next fresh call is not refused)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/callintent.go`, `engine/event_write_failure_counter.go`, `engine/engine.go` only where the measurement shows a fix is needed (name each; any other engine file the fix needs, name it in the PR)
- the new test (an existing engine event-write/intent test file or a new one — name it)
- `scripts/skip-ledger.d/5405-*.md` only if a conditional skip or fixture triggers one
- `changelog.d/5405-*.md` only if the repo's changelog-fragments guard requires a fragment
- **Not**: `crates/cleat-java/**` (#5406 is its own task), other #4315/#4062 notes, the intent write's semantics beyond the failure flag.

- Run `python3 scripts/check-changelog-fragments.py` (do not edit it); it names the fragment or exemption.

## Reviewer hot spots

- Known-positive first (an ordinary failed flush → the next fresh call is refused), then the CompleteCallIntent-failure probe; the result is recorded in the PR body and on the issue either way.
- If not refused: the fix is the smallest one, the mutant (revert) red then restored; if refused: the test pins it.
- Evidence: the named Go test lines, `make lint` parts, `scripts/pre-push-guards.sh`, the changelog guard. Every claim READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #5405` on its own line; body: the measurement and result, the fix if any, each command with its result line, per-claim status, the mutant, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5405-recordeventpersisted-probe` and nothing else. Merge is by the agent; never merge on red.
