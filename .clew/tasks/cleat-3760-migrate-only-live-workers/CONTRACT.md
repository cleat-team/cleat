# Contract: cleat-3760-migrate-only-live-workers (the binary refuses a stop-first migration while live workers show recent heartbeats)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleat-worker/config.go` (`--migrate-only` flag/help and the new override flag)
- `cmd/cleat-worker/main.go` (the `migrating` block and the new preflight, beside `pluginDatabasePreflight`)
- `engine/worker_registry.go` and, if the registry read or the migration runner needs a small addition, the engine file it lives in (name it); the stop-first rule source (the migration set or a release marker — name the file(s))
- the new tests: the preflight unit test and the per-dialect tests (existing worker-registry/migration test files or new ones — name them)
- `docs/operations/upgrading.md`, `changelog.d/3760-*.md`
- `scripts/skip-ledger.d/3760-*.md` only if a conditional skip or fixture triggers one
- **Not**: existing migrations (no edits), `charts/cleat/**`, the plugin migration path beyond what the issue asks, `go.mod`.

- Run `python3 scripts/check-changelog-fragments.py` (do not edit it); it names the fragment or exemption.

## Reviewer hot spots

- The stop-first rule comes from the migration set or a release marker (not a version guess), is documented, and an additive release is unaffected.
- The preflight runs before the migrator changes anything (the `pluginDatabasePreflight` pattern): negative control shows the schema unchanged; known-positives (no live rows, stale-only rows, override flag, additive release) migrate.
- All three dialects run the negative control; the staleness threshold and the explicit override flag are named in help and docs; a crashed worker's stale row does not block forever.
- Mutants: preflight disabled → negative control red; always stop-first → additive case red; restored. `make lint` parts, `scripts/pre-push-guards.sh`, the changelog guard. Every claim READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #3760` on its own line; body: the rule designed and where it lives, the flag and threshold, each command with its result line (per dialect), per-claim status, the mutants, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-3760-migrate-only-live-workers` and nothing else. Merge is by the agent; never merge on red.
