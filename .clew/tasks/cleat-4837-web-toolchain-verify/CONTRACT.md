# Contract: cleat-4837-web-toolchain-verify (Web Dashboard toolchain verified on develop; #4837 closed or the deliberate upgrade landed)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `web/package.json`, `web/package-lock.json` (only if an upgrade is needed)
- `web/vite.config.*`, `web/vitest.config.*`, `web/svelte.config.*`, `web/tsconfig.json`, `web/src/**` tests only where the upgrade forces a change (name each)
- `web/README.md` or `docs/ci-runner.md` (the verified toolchain-set note, if that is the deliverable)
- `changelog.d/4837-*.md` only if `scripts/check-changelog.sh origin/develop HEAD` requires a fragment
- **Not**: `cleat-team/cleat-ui`, clew's `packages/ui`, `.github/dependabot.yml` (#4836), other dependency groups, `go.mod`, the dashboard's behaviour.

## Reviewer hot spots

- The PR body quotes the lockfile versions at the head and each of `npm ci`, `npm run build`, `npm test`, `npm run check` with its result line; the open Dependabot state for `/web` is checked.
- `Closes #4837` appears only when the tests are green and the conflict is resolved; the evidence supports closing.
- If an upgrade landed: the conflicting pair is named, the compatible set pinned, the dashboard tests green, the mutant/negative not needed but the before/after versions quoted.
- `bash scripts/lint.sh`; every claim READ / MEASURED / UNMEASURED; no secret in a test, log or the PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #4837` on its own line only when the verification passes; body: versions, each command with its result line, the decision, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-4837-web-toolchain-verify` and nothing else. Merge is by the agent; never merge on red.
