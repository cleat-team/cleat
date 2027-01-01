cleat#4837: verify the Web Dashboard toolchain on the current vite/vitest/svelte set and close the issue (or land the deliberate upgrade)

Read cleat#4837 (2026-12-07: Dependabot's web-toolchain group of three updates failed all 37 Web Dashboard tests with `Svelte error: invalid_bundler_config`; #4819 and #4820 were closed for that cycle; the ask is to find the conflicting pair, pin the compatible combination and land it with the dashboard tests green), `web/package.json` on `develop` (now `vite` ^8.4.0, `vitest` ^5.1.2, `svelte` ^5.59.2, `svelte-check` ^4.7.8, `@sveltejs/vite-plugin-svelte` ^7.3.2, `jsdom` ^31.0.1, `typescript` ^6.0.3), the web-toolchain group PRs that merged since (`git log --oneline origin/develop -- web/package.json`: #4451, #4640, #4641), the Web Dashboard CI job (grep `web` in `.github/workflows/ci.yml`) and any open Dependabot PRs for `web/` today (`gh pr list --repo cleat-team/cleat --state open`, Dependabot).

**Why this task.** The issue predates a series of successful grouped bumps that are now on `develop`; it may already be resolved (the ask was a deliberate upgrade and the tests passing) or a conflicting pair may still be blocking the next group. The owner asked for a re-plan of the failed `cleat-ui-npm-toolchain-upgrade` task (which targeted the separate cleat-team/cleat-ui repo — since released 0.2.2 and synced into clew's `packages/ui`), so this task is the cleat-repo item that remains.

**For this task.** ONE PR to `develop`, READY, branch `feature/cleat-4837-web-toolchain-verify`, `Closes #4837` only if the verification passes (otherwise keep it open and report):

1. **Verify on current `develop`** in `web/`: `npm ci && npm run build && npm test && npm run check`; quote the versions from `package-lock.json` at the head and each command's result line. Check `npm audit` (or the repo's advisory gate) and the open Dependabot alerts/PRs for `/web`: is any web-toolchain group still failing, and if so with what message.
2. **Decide:** if everything is green and no incompatible pair remains, the fix is resolved: close #4837 with the evidence in the PR body. If there is no code to change, land the minimal durable note (e.g. `web/README.md` recording the compatible set — svelte / plugin-svelte / vite / vitest / jsdom / undici move as a group — and the verified versions, plus the update procedure). If red or a group still fails: find the conflicting pair (the `invalid_bundler_config` message names it), pin the compatible combination and land the deliberate upgrade with the dashboard tests green (in scope: `web/package.json`, `web/package-lock.json`, the vite/vitest/svelte config, the tests the upgrade forces).
3. **Tests/verify** (each command with its result line): the `web/` build, test and check commands above after the change; `bash scripts/lint.sh`; `scripts/check-changelog.sh origin/develop HEAD` (a fragment `changelog.d/4837-*.md` if the change is user-visible — a dependency bump may be; say).
4. **Not in scope:** cleat-team/cleat-ui and clew's `packages/ui` copy (another repo, already at v0.2.2), Dependabot's grouping configuration (#4836), other dependency groups, the dashboard's behaviour.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push; never seek or print a credential. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #4837` on its own line only if the verification passes; body: the versions and each command's result line, the decision (resolved / upgrade landed), per-claim status (READ / MEASURED / UNMEASURED), Deviations (or none), Not done, containers created (or none).

CONTRACT.md is binding and wins where this file and it disagree.
