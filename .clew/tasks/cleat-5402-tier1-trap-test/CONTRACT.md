# Contract: cleat-5402-tier1-trap-test (the Tier 1 TestRealTrapIsStillLabelledATrap failure diagnosed and fixed)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/guest_error_not_trap_test.go` (the test and its partner; the fixtures it reads)
- the engine source the label path lives in, only if the diagnosis finds a real defect (`engine/executor.go`, the `resolveWasmTrap` site — name the file and the change in the PR)
- the Tier 1 shard script or workflow only if the diagnosis shows the shard's own invocation at fault (name it; no workflow change unless necessary)
- `changelog.d/5402-*.md` only if `scripts/check-changelog.sh origin/develop HEAD` requires a fragment
- **Not**: the Tier 1 Gate's report-only policy, other engine tests, `scripts/tier1*.sh` unless named above, `go.mod`.

## Reviewer hot spots

- The PR body quotes the failing run's own message and assertion (from the log of run 52911458686), states whether it reproduced at head and how (`-count`, load), and the diagnosis follows from that.
- A flake fix keeps the assertion that a genuine epoch trap is labelled (a mutant removing the label still fails the test); a real fix includes a regression test.
- Evidence: the touched tests' result lines, `go test ./engine` (or the exact package/subset run, named), the mutant, `bash scripts/lint.sh`.
- Every claim carries READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #5402` on its own line; body: the failing log's message quoted, the diagnosis, each command with its result line, per-claim status, the mutant, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5402-tier1-trap-test` and nothing else. Merge is by the agent; never merge on red.
