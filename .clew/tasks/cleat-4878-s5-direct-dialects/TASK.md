cleat#4878 S5: direct deployment on MySQL and SQL Server (dialect detection, tenant scoping, conflict carry-forward)

## Why this task exists

Slice S5 of `docs/design/deploy-targets.md` §10 — the Large slice of the deploy-target chain. S1 (`task_queue` on `engine.WorkflowDef` and the three store upserts, #5052) and S3 (the target interface, #5051) are merged; S2 (wire parity) is running separately. S6 (verification) and S7 (docs) depend on S5. Today `cleat deploy` refuses MySQL and SQL Server; the design's §7 gives the direct path using the store `deploy-workflow` already exercises, in-process in `cmd/cleat`.

## For this task (design §10 S5, per §5 and §7)

1. **Dialects.** Reuse `detectNonPostgresDialect` (`cmd/cleat/db.go:68-80`); refuse `mysql://` with the supported MySQL DSN form because the driver expects its native DSN syntax (`cmd/cleatctl/dialect.go:90-100`). Put the driver opens in `openDialectDB` in `db.go` and have the AST guard require every `sql.Open` in `cmd/cleat` to be there (the existing PostgreSQL-only helper enforces its dialect restriction for other commands before delegating, `cmd/cleat/db_open_guard_test.go:14-40`). Both drivers are already root module dependencies; measure the binary size change.
2. **Target selection and validation** for a direct database target on all three dialects, preserving the existing PostgreSQL messages and exit codes where the design says (`cmd/cleat/main.go:1375-1383` wording included).
3. **Tenant scoping.** Scope version lookup and storage to the resolved tenant (PostgreSQL and SQL Server); MySQL has one tenant, and §5's refusal of a MySQL `--tenant` other than the database's is implemented.
4. **Plugin admission dialect.** Use the detected dialect in `engine.PluginNameRegistry` so MySQL reads `registered_plugins` and PostgreSQL/SQL Server use `admin.registered_plugins` (`engine/plugin_registry.go:38-50`, `cmd/deploy-workflow/main.go:246`); pass `ReplaceUnderOpenRuns` to the store's existing replacement check (`engine/store_deployment.go:309`, `engine/mysql_ops.go:1021`, `engine/mssql_deployment.go:477`).
5. **Conflict carry-forward.** The direct PostgreSQL upsert preserves `exposure`, `disabled_at`, `gc_eligible` and `input_validation_disabled` on conflict, while the store deploy upserts assign them (`engine/store_deployment.go:318-332`, `engine/mysql_ops.go:1027-1041`, `engine/mssql_deployment.go:498-513`). Add `CarryForwardOnConflict bool` with `json:"-"` to `WorkflowDef`: the direct store caller sets it; each upsert retains the matched row's four values when set and uses the payload on insert; writers using the zero-value option keep their existing store policy; the conflict arm leaves the four columns as they are at write time (no read-then-write-back).
6. **Error classes.** Both direct implementations use the same CLI failure classes: invalid target inputs `errTargetUnsupportedFlag`; unavailable database `errTargetUnreachable`; auth/permission refusal `errTargetAuthRefused`; plugin admission/invalid artefacts `errDeployRefused`; conflict `errTargetConflict`; transaction/scope/query/commit failures outside those `errTargetServerFault`. Preserve stage and driver/store cause with connection credentials removed.
7. **Declarations.** Update `tiers.yaml`'s CLI `cli_dialects` and the comment recording the 2026-08-09 "narrow the claim" decision (design §11).
8. **Tests:** dialect detection and refusals (including the `mysql://` refusal and the MySQL `--tenant` refusal); the AST guard; tenant scoping on PostgreSQL and SQL Server; plugin registry dialect; `CarryForwardOnConflict` set vs zero-value on all three dialects (an update of one column keeps the four values; a zero-value caller keeps today's policy); error class/stage mapping; binary size change recorded. Dialect-gated tests run per dialect with only that DSN, skips read, skip-ledger fragment.
9. If the design and the tree disagree, record it as a Deviation or finding in the PR body; do not edit the design doc.

## Not for this task

- S2 wire parity (running), S4 worker target (`--worker-url`/`CLEAT_API`), S6 verification, S7 docs.
- Changing the replacement rule, migrations, `.github/workflows/**`, `cmd/cleat-worker/**` (except nothing here needs it), the design doc.

## Acceptance

- `Refs #4878`, `Refs #4930`. Targeted suites, the OpenAPI/guard tests and tree-scanning guards green; each new assertion has its red-before.
- The body carries: the dialect matrix; the carry-forward rule; the error class table; the binary size change; Deviations (or "none"); Not done.
- Changelog fragment (`cleat deploy` is operator-visible).

CONTRACT.md is binding and wins where this file and it disagree.
