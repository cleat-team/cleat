# Persist the workflow definition request across all supported dialects and expose an exact tenant-scoped reader for workers.

**Parent:** cleat-4202-per-type-memory-limit

## Scope

Add a non-null signed INT default 0 with nonnegative constraint, using each dialect's schema and migration conventions. Add WorkflowDef.MaxMemoryMB int and an optional WorkflowMemoryLimitReader exposing LoadWorkflowMaxMemoryMB(ctx context.Context, defName string, defVersion int) (int, error). Implement on all production stores and tenant-scoped wrappers that serve executions, with explicit tenant and exact version. On a sharded store consult the designated definition shard as authority and return its read error or miss, without accepting a stale wider replica value. Audit write ordering and note any partially replicated definition that must retry until repaired. Preserve compaction's history-only LoadWorkflowConfig signature. Carry the request in matching definition projections, insert arms and upsert arms including alternate query shapes. Same-byte metadata writes update it; existing guarded replacement no-op does not. Copies with a definition source retain its value. Library materialization starts at zero and reinstall retains any existing value because library.members has no field. The separate direct PostgreSQL CLI SQL belongs to the deploy child.

Prove migration defaults for pre-existing rows, zero/nonzero round trips and resetting to zero, tenant/version isolation, same-byte redeploy and guarded no-op, and safe failure on designated-shard read error/miss with a stale replica. Run each dialect in isolation; preserve grants and ordinary upsert receipts.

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
