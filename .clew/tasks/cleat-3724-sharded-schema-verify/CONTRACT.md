# Contract: cleat-3724-sharded-schema-verify (a sharded worker's normal start verifies every shard's schema version)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleat-worker/main.go` (the migrate-or-verify step and the per-shard runners)
- `cmd/cleat-worker/schema_verify.go` and `cmd/cleat-worker/shard_migration_target.go` only if the per-shard check needs a helper there (name it)
- a new test file in cmd/cleat-worker (e.g. `cmd/cleat-worker/a_normal_start_verifies_every_shards_schema_test.go`; name the one written); the existing shard test file only if it actually needs a change (name it; read `cmd/cleat-worker/a_migrate_only_migrates_every_shard_test.go` for fixtures)
- `docs/reference/worker-config.md` (`--shards-file`), `docs/sharding.md` (where the first-shard-only limit is stated)
- `scripts/skip-ledger.d/3724-*.md` only if a conditional skip or fixture triggers one
- `changelog.d/3724-*.md` only if the repo's changelog-fragments guard requires a fragment
- **Not**: the migrator package (cleat-ports), `--migrate-only`/`--migrate-on-start` behaviour, the schema-ahead warning path, ledger adoption for old-`psql` shards, other startup checks.

- Run `python3 scripts/check-changelog-fragments.py` (do not edit it); it names the fragment or exemption.

## Reviewer hot spots

- Every shard's schema is verified at a normal start against its own database; a behind shard and a ledger-less shard are both refused with errors naming the shard (and version/limitation); a current shard starts; the foreign-chain refusal and migrate paths are unchanged.
- The docs state the new behaviour and no longer claim first-shard-only; the changelog fragment/exemption as the guard says.
- Evidence: the new tests and the shard tests' result lines, `go vet`, `make lint` parts, `scripts/pre-push-guards.sh`, the changelog guard. Every claim READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #3724` on its own line; body: where the per-shard check runs, the messages, the three cases' results, each command with its result line, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-3724-sharded-schema-verify` and nothing else. Merge is by the agent; never merge on red.
