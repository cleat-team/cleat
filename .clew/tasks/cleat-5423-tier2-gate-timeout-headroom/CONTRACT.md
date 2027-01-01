# Contract: cleat-5423-tier2-gate-timeout-headroom (the Tier 2 Gate's go test has a timeout with headroom, guarded)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `scripts/tier2-gate.sh` (the `go test` invocation ~:390 and its comment)
- `tiers.yaml` (the Tier 2 Gate entries ~:913-918)
- the tier-script self-test or guard test the repo keeps for `scripts/tier*.sh` (name it; add a case there)
- `changelog.d/5423-*.md` only if `scripts/check-changelog.sh origin/develop HEAD` requires a fragment
- **Not**: `tests/csharp/**` test content, `.github/workflows/csharp-tier2.yml`, required checks or branch protection, `go.mod`.

## Reviewer hot spots

- The chosen fix (timeout headroom or split/order) is justified from the issue's numbers; the comment and `tiers.yaml` say the same thing; a timeout can no longer cut tests silently on a green gate.
- A guard makes dropping or shortening the timeout go red (mutant shown red, restored).
- Evidence: `bash -n`, the script tests, the gate invocation on `tests/csharp` with its wall time (or UNMEASURED with the reason).
- Every claim carries READ / MEASURED / UNMEASURED; no secret in a test, log or the PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #5423` on its own line; body: the change, each command with its result line, per-claim status, the mutant, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5423-tier2-gate-timeout-headroom` and nothing else. Merge is by the agent; never merge on red.
