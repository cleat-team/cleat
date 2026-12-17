# Contract: cleat#4202 - per-workflow-type memory limit (metric + lowering)

The base is current `develop`. The PR targets `develop`. Read issue cleat#4202 and `docs/design/per-workflow-type-memory-limit.md` in full (§4, §5, §6, §8, §9 and the owner decisions recorded on the issue 2026-12-17) before planning.

## Scope

- Guest-memory metric: per-execution guest linear-memory size histogram (peak) labelled by workflow name and language (design §8).
- Lowering a type's limit: `workflow_defs.max_memory_mb` column on all three dialects, `cleat deploy --max-memory-mb N`, the optional `PerExecution` interface seam (no `WasmBackend` change), the deploy-time minimum check (C# 52 MiB only measured; no unmeasured rows), request 0 -> operator default, refuse at deploy above the default or below the measured minimum, clamp at run time to the default.
- **Not:** operator ceiling flag, tenant_settings memory maximum, raising above the default, per-run tier, the aggregate guard (§7 is later), changing `--memory-soft-limit`.

## Files

`migrations/postgres/033_workflow_type_max_memory.sql`, `migrations/mssql/048_workflow_type_max_memory.sql`, `migrations/mysql/030_workflow_type_max_memory.sql` (names may vary; keep the numbers), `engine/*` files the design §6 names for workflow_defs (`store_deployment.go`, `mssql_deployment.go`, `mssql_library.go`, `mssql_schedules.go`, `mysql_ops.go`, `store_library.go`, `store_types.go`, `store_interface.go`, `db.go`, `compaction.go`), `engine/run_limits.go`, `engine/backend.go`, `engine/backend_wasmtime.go`, `cmd/cleat/deploy_target.go`, `cmd/cleat/deploy_target_direct.go`, `cmd/cleat/deploy_target_http.go`, `cmd/cleat/main.go`, `cmd/cleat-worker/definition_upload_fields.go`, `cmd/cleat-worker/server.go`, `cmd/cleat-worker/wire_core.go`, `monitoring/prometheus/metrics.go`, docs/reference/openapi.md if wire fields change, their tests, `changelog.d/4202-*.md`, `scripts/skip-ledger.d/*.tsv` if any test skips.

## Tests and safety

- Metric test (histogram observed on execution, labels workflow name and language) and deploy/run-time resolution tests (0 default; lower used; above default refused at deploy and clamped at run time; below C# minimum refused). Mutate each guard (drop the recorder, skip the clamp, drop the minimum check) and show the named test red; restore green. Run the tree-scanning guards before the first push.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Review phases read and think; a claim needing a run is the implementer's to show in the PR body.
- No `$RANDOM`, no live internet; if any test skips, read the skips per dialect and add the `scripts/skip-ledger.d/*.tsv` fragment. Before the first push run the tree-scanning guards the repo names (they catch testdata fixtures, t.Skip and doc claims that targeted tests miss).
## Other

- `Refs #4202` on its own line; READY PR; body with summary, verification (red-before per guard), Deviations (or none), Not done; changelog fragment; commits end with trailers contiguous and last; merge is by the agent.
