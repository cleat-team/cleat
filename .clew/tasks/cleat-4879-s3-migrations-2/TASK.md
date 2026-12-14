cleat#4879 S3: target the plugin database for plugin migrations and verification (round 2)

## Why this task exists

Slice S3 of `docs/design/plugin-database-handle.md` §8 (design merged; S1 removed `CallContext.DB`; S2 added the two PostgreSQL DSN flags and plugin pool selection — both merged). S3 is the large middle of the chain: S4 (tenant drop), S5 (operator tools), S6 (verification) and S7 (docs) depend on it. Started early because of that chain.

## What changed from the previous run (plan-review round 3 findings)

The previous run (`cleat-4879-s3-migrations`; artifacts on disk under `task_state/cleat-4879-s3-migrations/artifacts/` and at `refs/clew/tasks/cleat-4879-s3-migrations`: `plan.md` 71 KB, `review-plan-round1..3-*.md`, `plan-reply.md`, `review-plan-reply.md`) reached a plan_review impasse at round 3: one reviewer PASS with five NITs, one reviewer BLOCKER x2 + SHOULD_FIX x2. The round-3 plan is the starting point; the plan this run writes must fix these findings, not repeat them, and keep what round 3 resolved (six round-2 blockers, both round-2 SHOULD_FIX).

1. **Verify-only boot must enforce effective read-only history/registry (BLOCKER).** The plan enforces read-only migration history and registry only inside the migration transaction, so a verify-only boot on a pre-seeded database still accepts effective runtime writes, and verification trusts history rows. S2's fixture `cmd/cleat-worker/plugin_db_boot_test.go:55-67` already uses a database provisioned in one-database mode, where `migrations/postgres/001_schema.sql:2995` gives `cleat_app` registry DML. Reuse the effective privilege check before serving whenever either protected relation exists, covering PUBLIC, inherited, column-level and SET-role grants. Add a verify-only refusal test after adding an indirect grant, and show migrate-only can still reconcile removable direct grants.
2. **Effective CREATE on the schema and database (BLOCKER).** The plan checks ownership but misses effective CREATE privileges: an existing database can grant CREATE on the configured schema to PUBLIC or a role `cleat_app` inherits while the login owns zero objects. Check effective CREATE on the managed schemas and database; add an existing-target refusal case with an indirect CREATE grant.
3. **SET ROLE on the serving path (SHOULD_FIX).** Sweep inheritance is checked on every boot but SET ROLE only during migration: an initialized database whose sweep grant is removed or changed to SET FALSE still boots, then every sweep fails (`engine/plugindb_tenant.go:296`). Validate SET on the serving path and cover a verify-only boot with a missing or SET-disabled grant; preserve a fresh-cluster migration path where engine migrations provision the roles first.
4. **Reserved keywords as schema names (SHOULD_FIX).** Lowercase reserved SQL keywords such as `select` pass validation and are then interpolated unquoted, so the migration fails parsing the SQL. Quote the identifier consistently in each SQL context or reject keywords that cannot be a bare schema identifier; add a keyword test.
5. **Plan volume and NITs.** The plan is large for the 240-minute limit (20+ subtests, 25+ mutations, three dialect runs, three commits): order the work so the `plugin` commit and its tests are green first, and record anything cut as Not done rather than dropping it silently. In the PR body name the S2 test assertions on `pluginDatabaseDSN` and the DSNs (`git grep -n pluginDatabaseDSN -- '*_test.go'`) that the `search_path=public` change updates; say the B0 `CREATE SCHEMA` guard is unmutated rather than passed; optionally carry the non-secret `*pq.Error` fields (`Table`, `Constraint`, `Schema`, `Routine`) in `describePluginMigrationFailure` with a sentinel test that the message field never appears.

## For this task (design §4, §5, §8 S3)

1. Implement S3 as the design states: plugin migrations and verification target the **plugin database**, with the bootstrap, grants, drift test, explicit initialization and adoption warning of §4.
2. Follow §4's ordering and rules; no engine-table migration changes; no plugin table or migration may target the engine database when the option is set, and the one-database case when it is unset stays as today.
3. Tests: the drift test, bootstrap/grants coverage and red-before for each new guard; dialect-gated tests run per dialect with only that DSN, skips read, skip-ledger fragment where needed.
4. If the design and the tree disagree on a point, record it as a Deviation or a finding in the PR body; do not edit the design doc and do not shape the code to hide the gap.

## Acceptance

- `Refs #4879`, `Refs #4930`. Targeted suites and tree-scanning guards green; `go build`/`go vet` clean.
- The body carries: what migrates where; bootstrap and grants; the drift test and red-before; the adoption warning; Deviations (or "none"); Not done.

CONTRACT.md is binding and wins where this file and it disagree.
