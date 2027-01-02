cleat#3724: a sharded worker's normal start verifies every shard's schema version, not only the first shard's — a behind or ledger-less shard is refused by name

Read cleat#3724 (the limit: a normal start runs `verifySchema` against the first shard's database only; the other shards get a runner only to check the foreign chain (`refuseForeignChain`) and, under `--migrate-only`/`--migrate-on-start`, to migrate; `docs/reference/worker-config.md` and `CHANGELOG` for cleat#3718 already state the limit; the measured unmigrated-non-first-shard failure), `cmd/cleat-worker/main.go` (the migrate-or-verify step and how each shard's DB and runner are built), `cmd/cleat-worker/schema_verify.go`, `cmd/cleat-worker/shard_migration_target.go`, and `docs/sharding.md` (the old `psql`-loop limitation: a shard built that way has no migration ledger and is not adopted; documented, sharding is EXPERIMENTAL — cleat#3725 was closed as that limitation).

**The decision (owner, 2027-01-02): verify every shard at a normal start.** For every shard, a normal start checks that the shard's schema is not behind this binary, the same way the first shard is checked today; a shard whose schema is behind is refused with an error naming the shard and its version. A shard with **no migration ledger** (built with the old `psql` loop) is refused with an error that names the shard and the documented limitation (say what the migrator returns for it and make the message say it) — do not silently accept it.

**For this task.** ONE PR to `develop`, READY, `Closes #3724`, branch `feature/cleat-3724-sharded-schema-verify`:

1. **Verify every shard at normal start.** Run the schema verification for each shard's own database (and dialect), not just the first; keep the existing foreign-chain refusal and the `--migrate-only`/`--migrate-on-start` paths unchanged in behaviour. Name the function/where the loop lives.
2. **Messages.** A behind or ledger-less shard fails the start with an error naming the shard (and version/limitation); quote the messages.
3. **Tests.** A normal start with a non-first shard (a) migrated and current → starts; (b) behind → refused naming the shard; (c) empty/ledger-less → refused naming the shard and the limitation. Use the repo's sharded-worker test fixtures (read `cmd/cleat-worker/a_migrate_only_migrates_every_shard_test.go` for how shards are set up).
4. **Docs.** Update `docs/reference/worker-config.md` (`--shards-file`) and `docs/sharding.md` wherever they state the first-shard-only limit; say what the new check does.
5. **Verify** (each command with its result line): the new tests and the shard tests in `cmd/cleat-worker`; `go vet ./cmd/cleat-worker/`; `make lint` (parts triggered); `scripts/pre-push-guards.sh` for the changed paths; `python3 scripts/check-changelog-fragments.py` (a user-visible start refusal likely needs `changelog.d/3724-*.md` — say).
6. **Not in scope:** the migrator package (cleat-ports), `--migrate-only`/`--migrate-on-start` behaviour, the schema-ahead warning path, ledger adoption for old-`psql` shards, other startup checks.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push; never seek or print a credential. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #3724` on its own line; body: where the per-shard check runs, the messages, the three cases' results, each command with its result line, per-claim status (READ / MEASURED / UNMEASURED), Deviations (or none), Not done, containers created (or none).

CONTRACT.md is binding and wins where this file and it disagree.
