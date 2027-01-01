# Contract: cleat-4837-web-toolchain-upgrade (bisect the failing web-toolchain group, pin the compatible set, rebuild the committed bundle)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `web/package.json`, `web/package-lock.json`
- `web/vite.config.ts`, `web/vitest.config.ts`, `web/svelte.config.js`, `web/tsconfig.json`
- `web/src/**` tests or sources only where the bump forces a change (name each with its reason)
- `web/README.md` (the recorded toolchain set if it lists versions)
- `cmd/cleat-worker/web/dist/**` (the rebuilt committed bundle — built in the container per web/README.md:213-248)
- `scripts/markdown-links-known-failures.txt` only if the README lines the ledger pins move (name the entry)
- `changelog.d/4837-*.md` if `scripts/check-changelog-fragments.py` requires a fragment
- **Not**: `cleat-team/cleat-ui`, clew's `packages/ui`, `.github/dependabot.yml` (#4836), other dependency groups, `go.mod`, the dashboard's behaviour, `cmd/cleat-worker/*.go` unless a changed Go test is forced (say why).

## Reviewer hot spots

- The PR body carries the measured bisect: which move(s) turn the tests red, the failing error verbatim, and the pinned combination (newest green), with the lockfile versions at the head.
- The committed bundle was rebuilt in the `node:22-bookworm-slim` container, its byte-for-byte reproduction on develop's set is shown first, and CI's `Committed bundle matches its source` check passes on the PR.
- `Closes #4837` appears only when the bumped set is green; otherwise the pair is named and the issue stays open.
- No test weakening; config changes only what the bump forces and each is named.
- Evidence: the four npm commands before/after in the container, the bundle check, the Go tests that embed the bundle, `make lint` (parts triggered), `scripts/pre-push-guards.sh`, the changelog guard. Every claim READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Build `web/` only in the container web/README.md names, never on the host.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #4837` on its own line only if a bumped set is green; body: the bisect, the pinned set, each command with its result line, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-4837-web-toolchain-upgrade` and nothing else. Merge is by the agent; never merge on red.
