# Expose validated lowering through the CLI on worker HTTP and all direct database targets.

**Parent:** cleat-4202-per-type-memory-limit

## Scope

Thread --max-memory-mb through deployRequest, preview, HTTP JSON/OpenAPI and definition writes. Switch WorkflowDef.MaxMemoryMB from the storage-only tag to json:"max_memory_mb,omitempty" in engine/store_types.go and add the matching field to WorkflowDefWire in the same change. Thread the request through CreateDefRequest. Omit the zero JSON property for older-worker compatibility. Accept the inclusive range 0 through math.MaxInt32 at the CLI and worker validation boundaries. Reject negatives and overflow before writing. For a positive request, detect language from the actual artifact, reject C# below 52 MiB with the measured startup reason, and reject a request above the applicable deploy cap. The C# row is the only measured minimum.

HTTP uses the receiving worker's effectiveLimits configuration. Direct PostgreSQL, MySQL and SQL Server targets have a DSN and use engine.DefaultWasmtimeMemoryLimitBytes as their deploy cap, currently 256 MiB. Apply the same language and range checks in direct mode before mutation. Document the direct-mode deviation in the CLI help and PR Deviations. A direct request can be accepted above a customized lower worker default and will then be clamped to that worker's default at execution. A direct request above the built-in cap is refused even when a worker is configured higher. List discovery or supply of the configured worker or fleet default for direct deployment, validation against it, and its policy-specific tests in the PR's Not done. Use the existing runtime clamp for all paths.

Apply storage's reset rule to all deploy targets in this slice. Omitted and explicit zero each persist zero on successful insert or same-byte metadata update. MySQL and SQL Server pass the value into DeployWorkflowDef. PostgreSQL direct deploy writes it in both the INSERT and the DO UPDATE SET of postgresDeployUpsert and binds it in the ExecContext arguments. Preserve the guarded replacement no-op, column-grant model, existing existence query and trigger-compatible receipt. Cover the new column in the narrow grants used by the PostgreSQL regression test and avoid broadening read privileges for the receipt.

Test negative and overflow rejection, C# 51/52 MiB, another language below 52 MiB, and HTTP refusal above a customized cap before a write. Test HTTP payload compatibility including older-server refusal of a nonzero request. On each direct dialect, prove a valid positive lowering persists, above-built-in and below-C#-minimum requests are refused before writes, and omitted and explicit zero independently reset an existing lowering on same-byte redeploy. Cover those reset cases through worker upload as well. Run TestTheMirrorMatchesItsStorageType and the PostgreSQL column-grant and trigger receipt regressions. Verify through a deploy-to-execution test that a stored lowering constrains the guest. Remove the C# minimum guard and the deploy cap guard separately and show their named refusal tests red, then restore green. The parent exclusions apply to this slice.

## Files

- cmd/cleat/main.go
- cmd/cleat/deploy_target.go
- cmd/cleat/deploy_target_direct.go
- cmd/cleat/deploy_target_http.go
- cmd/cleat-worker/definition_upload_fields.go
- cmd/cleat-worker/server.go
- cmd/cleat-worker/wire_core.go
- engine/store_types.go
- docs/reference/openapi.md
- Adjacent tests and narrowly scoped fixtures for the listed code
- changelog.d/4202-deploy.md
- scripts/skip-ledger.d/4202-deploy.tsv if required

## Coupling

- cleat-4202-per-type-memory-limit-core-metric LOOSE
- cleat-4202-per-type-memory-limit-native-metric LOOSE
- cleat-4202-per-type-memory-limit-storage TIGHT
- cleat-4202-per-type-memory-limit-runtime MEDIUM

## Verification and delivery

Target develop. Use Refs #4202 on its own line, a READY PR with Summary, Verification including the named red-before and restored green where applicable, Deviations (or none), and Not done. Keep commit trailers contiguous and last; merge is by the agent. Add an issue-specific changelog fragment for shipped changes and a skip-ledger fragment for any skips after inspecting per-dialect output. Before first push run current tree-scanning guards from .github/workflows/ci.yml, including skips, docs consistency, workflow and changelog guards. Test only in the private worktree, use ephemeral loopback ports and session-suffixed resources, remove only resources created by this session, and follow the parent's cache, network, and credential restrictions. Never close #4202 in a child PR.
