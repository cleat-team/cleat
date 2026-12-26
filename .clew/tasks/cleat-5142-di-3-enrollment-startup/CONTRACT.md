D-I task 3: non-co-located enrollment and startup checks, plugin target, all-target mark barrier (cleat#5142; Refs #5116, #3552)

## Scope

- Registry-aware worker mode (opt-in config; off by default): before registration, scheduler startup or readiness, verify the coverage evidence schema is readable by the runtime role and that no core migration is pending on ANY configured shard (secondary when shard 0 is current); refuse startup, no log-and-continue; split-plugin schema and identity checks run before enrollment and serving.
- Worker-side enrollment client plus a reference admission controller in a new package and command entry point, with a durable ledger outside the engine database backups, appending the ledger event before any mark write.
- All-target mark barrier: call `admin.record_schedule_coverage_mark` through `cleat_coverage_mark_writer` for every named engine database including shard 0, idempotent event ids, affected lineages, authority destination ids, sharded/split flag and scheduler destination id; partial commits survive and a retry commits the rest before serving opens; unresolved aliases are rejected or conservatively vetoed; no operator clearing path.
- Independently admitted plugin target for split (#4879 closed): enroll the plugin destination and mark every associated engine database before the separate scheduler or any serving endpoint opens.
- Tests named in the plan for the task-3 failure cases on both dialects with restricted roles; skip-ledger fragments; docs/design/schedule-coverage-guard.md updated where task 3's status is recorded.

**Not:** task 4 (generation lifecycle/recovery barrier), task 5 (runtime coverage predicate, listing header — stays unmarked), S5e/S5c/S5d/S5, #5143, the platform-side production managed profile, new migrations (none expected).

## Files

`cmd/cleat-worker/main.go`, `cmd/cleat-worker/config.go`, `cmd/cleat-worker/schema_verify.go`, `cmd/cleat-worker/shard_migration_target.go`, `cmd/cleat-worker/plugin_db.go`, `cmd/cleat-worker/plugin_db_checks.go`, `cmd/cleat-worker/sharded_factory.go`, new `cmd/cleat-worker/schedule_coverage_*.go`, `cmd/cleat-worker/schedule_coverage_*_test.go`, `cmd/cleat-worker/a_migrate_only_migrates_every_shard_test.go`, `cmd/cleat-worker/plugin_db_boot_test.go`, `cmd/cleat-worker/plugin_db_migrate_test.go`, `cmd/cleat-worker/plugin_db_runtime_role_test.go`, `cmd/cleat-worker/plugin_db_test.go`, new `internal/schedulecoverage/`, new `cmd/cleat-coverage-controller/`, new or edited `engine/schedule_coverage_*.go`, `docs/design/schedule-coverage-guard.md`, `docs/reference/worker-config.md`, `scripts/skip-ledger.d/`, `scripts/skip-baseline.txt`, `scripts/entity-contract.tsv`, `scripts/migration-citation-baseline.txt`, `cmd/cleatctl/coretables.go`, one `changelog.d/` fragment. Anything else it needs, name it in the PR body.

## Tests and safety

Run per dialect with only that dialect's DSN (ephemeral `postgres:17-alpine` and SQL Server container, `-p 127.0.0.1::…`, one at a time, removed with `docker rm -f -v` on every exit path), read the skips, add skip-ledger fragments before the first push, and run the repo's tree-scanning guards. The restricted runtime and mark-writer roles are used for the role legs; never a superuser stand-in. State in the PR body what containers you created and that each is gone. The shared machine rules apply: no `go clean -cache`/`-modcache` or prune; kill only a PID you started; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work; never print or log a credential or secret.

## PR

READY; `Refs #5142`, `Refs #5116`, `Refs #3552` on their own lines; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5142-di-3-enrollment-startup`; merge by the agent; never merge on red.
