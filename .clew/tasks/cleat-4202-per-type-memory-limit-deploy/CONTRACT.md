# Expose validated lowering via the CLI and worker upload and resolve how direct database deploy obtains the applicable operator default.

**Parent:** cleat-4202-per-type-memory-limit

## Scope

Thread --max-memory-mb through deployRequest, preview, HTTP JSON/OpenAPI and definition writes. Omit the zero JSON property for older-worker compatibility, and treat omitted or explicit zero on current servers as a reset to default. Reject requests outside the signed INT range; for positive requests reject above the applicable operator default and reject C# below 52 MiB after detecting the uploaded artifact language, naming the measured startup reason. Use the worker effectiveLimits configuration source for HTTP validation and validate before any write. Use only the C# minimum row. On direct targets, the DSN has no authority for the worker flag. Obtain an owner decision on the authoritative source and its fleet semantics before enabling nonzero direct deploys. Until that decision, positive direct requests fail closed before mutation with a message directing deployers to worker HTTP mode. A hard-coded 256 MiB cap is incorrect for customized workers. Document this coverage gap if phased delivery is approved. Once authorized, plumb the validated value through the MySQL/SQL Server store target and the PostgreSQL postgresDeployUpsert insert/conflict args, preserving column-grant compatibility, the existence query, and the trigger-compatible receipt. Do not add a new ceiling, tenant setting or per-run policy. For HTTP, document that validation uses the receiving worker's default and execution is capped by each worker.

Test omitted and explicit zero, signed-int overflow/negative, C# 51/52 MiB, another language below 52, custom cap including over-cap rejection before write, HTTP payload and older-server OpenAPI refusal for a nonzero request, and direct validation and persistence under the authorized policy on all dialects. Verify via deploy-to-execution integration that an accepted lowering actually constrains the guest. Remove the C# minimum guard and then the deploy cap guard separately and show their named refusal tests red, then restore green.

## Files

- cmd/cleat/main.go
- cmd/cleat/deploy_target.go
- cmd/cleat/deploy_target_direct.go
- cmd/cleat/deploy_target_http.go
- cmd/cleat-worker/definition_upload_fields.go
- cmd/cleat-worker/server.go
- cmd/cleat-worker/wire_core.go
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
