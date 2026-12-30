# Contract: cleat-ui-npm-toolchain-upgrade (cleat-ui upstream: vite 6.4.6, @sveltejs/vite-plugin-svelte 5.x, vitest 4.1.12 and transitives — clears the advisories clew's packages/ui copy carries at the next sync)

The base is cleat-ui `main` (github.com/cleat-team/cleat-ui), the PR targets cleat-ui `main` — not cleat-team/cleat. Nothing touches the cleat-team/cleat worktree, clew, or any tag/release.

## Files

In cleat-ui: `package.json`, `package-lock.json`, `vite.config.ts`, `vitest.config.ts`, `svelte.config.js`, `tsconfig.json`; and only the files under src or the tests a vite 6 / vitest 4 incompatibility forces (each named in the PR body with its reason).

**Not**: any cleat-team/cleat file, any cleat-team/clew file, tags or releases on cleat-ui, vite 7/8 or vitest 5 unless the smallest set cannot install cleanly, `overrides` without a stated reason, test weakening, behaviour changes or restyling. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- The probe (item 0) ran first and its exact outputs are quoted; if it was refused, nothing was changed and the refusal is reported.
- Lockfile versions at the pushed head meet each first-patched version (quote each); `@sveltejs/vite-plugin-svelte` peers with vite 6; `npm ci` installs cleanly.
- Any src/test/config edit is one the new majors forced, named in the PR body; no behaviour change, no test weakening.
- `npm ci && npm run build && npm test && npm run check`; `npm audit` before/after — each with its result line.
- The PR is on cleat-team/cleat-ui to `main` from `feature/cleat-ui-npm-toolchain-upgrade`; the cleat worktree is untouched; alert closure is stated UNMEASURED (needs the clew re-sync after a cleat-ui tag).

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- A test that waits has a bounded timeout and prints what it was waiting for; never sleeps to "let it settle".
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body: what changed and why; each command with its result line; per-claim status; Deviations (or none); Not done; `Refs clew#1275` as plain text (no closing reference).
- Commits end with a `Signed-off-by:` trailer, contiguous and last.
- Branch `feature/cleat-ui-npm-toolchain-upgrade` in cleat-ui and nothing else.
