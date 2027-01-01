# Contract: cleat-4034-routed-sha-midbody (the ROUTED guard exits 1 on a ROUTED line that is not a comment's first line)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `scripts/check-pr-routed-sha.py` (the detection logic, the message, the `--self-test` cases)
- `changelog.d/4034-*.md` only if the repo's changelog-fragments guard requires a fragment
- **Not**: `.github/workflows/ci.yml` (no flag change), the whole-body detection, other guards, `scripts/check-closing-*`.

- Run `python3 scripts/check-changelog-fragments.py` (do not edit it); it names the fragment or exemption.

## Reviewer hot spots

- Exit 1 only when a non-first line matching `^ROUTED\b` with a 40-hex sha exists and no first-line ROUTED comment exists; not-yet-routed stays exit 0; mid-sentence "ROUTED" stays exit 0; `--require-routed` unchanged.
- The message names the comment id and line number and says re-post with ROUTED as the first line.
- Self-tests cover the #4030 shape, the negative FINAL quote and the not-yet-routed case; the mutant (revert) makes the #4030 case pass again, restored.
- Evidence: `--self-test` result lines, the script on a #4030-like fixture, `scripts/pre-push-guards.sh`, changelog guard. Every claim READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #4034` on its own line; body: the change, each command with its result line, per-claim status, the mutant, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-4034-routed-sha-midbody` and nothing else. Merge is by the agent; never merge on red.
