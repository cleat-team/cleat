# Persist the workflow definition request across all supported dialects and expose an exact tenant-scoped reader for workers.

**Parent:** cleat-4202-per-type-memory-limit

## Scope

Add a non-null signed INT default 0 with nonnegative constraint, using each dialect's schema and migration conventions. Add WorkflowDef.MaxMemoryMB int with the temporary JSON tag json:"-", following the TaskQueue precedent in engine/store_types.go. Deploy owns the later tag change and the matching WorkflowDefWire field. Add an optional WorkflowMemoryLimitReader exposing LoadWorkflowMaxMemoryMB(ctx context.Context, defName string, defVersion int) (int, error). Implement on all production stores and tenant-scoped wrappers that serve executions, with explicit tenant and exact version. Return (0, nil) for an existing row with a zero request and (0, sql.ErrNoRows) for a missing row. On a sharded store, read only from the designated definition shard and propagate its read error or sql.ErrNoRows. Audit write ordering and note any partially replicated definition that must retry until repaired. Preserve compaction's history-only LoadWorkflowConfig signature. Carry the request in matching definition projections, insert arms and upsert arms including alternate query shapes. On successful inserts and same-byte metadata updates, write the request as supplied, with omitted and explicit zero both persisting zero to reset to the operator default. Preserve the existing guarded replacement no-op. Copies with a definition source retain its value. Library materialization starts at zero and reinstall retains any existing value because library.members has no field. Keep libraryInstallColumns and the library install SELECT and SET lists as they are. The guard in engine/an_install_copies_every_column_of_its_members_test.go derives shared columns from information_schema. Deploy applies the same reset rule to the separate PostgreSQL CLI upsert. cmd/cleatctl/deploy.go and cmd/deploy-workflow/main.go insert new versions and receive the column default.

Prove migration defaults for pre-existing rows, zero/nonzero round trips and resetting to zero, tenant/version isolation, same-byte redeploy and guarded no-op, and safe failure on designated-shard read error/miss with a stale replica. Run each dialect in isolation and preserve grants and ordinary upsert receipts. Run TestTheMirrorMatchesItsStorageType in cmd/cleat-worker against the storage-only change.

## Files

- migrations/postgres/033_workflow_type_max_memory.sql
- migrations/mssql/048_workflow_type_max_memory.sql
- migrations/mysql/030_workflow_type_max_memory.sql
- engine/store_types.go
- engine/store_interface.go
- engine/store_deployment.go
- engine/mssql_deployment.go
- engine/mysql_ops.go
- engine/store_library.go
- engine/mssql_library.go
- engine/mssql_schedules.go
- engine/sharded_store.go
- engine/sharded_store_defs.go
- Adjacent tests and narrowly scoped fixtures for the listed code
- changelog.d/4202-storage.md
- scripts/skip-ledger.d/4202-storage.tsv if required

## Coupling

- cleat-4202-per-type-memory-limit-core-metric LOOSE
- cleat-4202-per-type-memory-limit-native-metric LOOSE
- cleat-4202-per-type-memory-limit-runtime TIGHT
- cleat-4202-per-type-memory-limit-deploy TIGHT

## Verification and delivery

Target develop. Use Refs #4202 on its own line, a READY PR with Summary, Verification including the named red-before and restored green where applicable, Deviations (or none), and Not done. Keep commit trailers contiguous and last; merge is by the agent. Add an issue-specific changelog fragment for shipped changes and a skip-ledger fragment for any skips after inspecting per-dialect output. Before first push run current tree-scanning guards from .github/workflows/ci.yml, including skips, docs consistency, workflow and changelog guards. Test only in the private worktree, use ephemeral loopback ports and session-suffixed resources, remove only resources created by this session, and follow the parent's cache, network, and credential restrictions. Never close #4202 in a child PR.
