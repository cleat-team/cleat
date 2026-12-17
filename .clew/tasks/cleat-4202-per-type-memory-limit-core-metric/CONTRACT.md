# Ship the workflow guest linear-memory histogram on the core Wasmtime path and expose a backend recording hook for native components.

**Parent:** cleat-4202-per-type-memory-limit

## Scope

Register cleat_workflow_guest_linear_memory_bytes with workflow_name and language and byte buckets covering 52 and 256 MiB. Establish a per-invocation observer on the execution context, wired from the worker metric collector, using the claimed definition name and Wasmtime detected language. Provide a backend helper observeGuestLinearMemory(ctx, language, bytes) where language uses the existing detection representation and bytes is uint64. Native callers use the same helper and labels. In wasmtimeBackend.Execute, read DataSize from the live guest export after the final guest/host cleanup and before the store closes. Sample successful, trapping and suspended invocations with readable memory. A held invocation contributes once when it exits and replay contributes a new sample. Document which core export is sampled and which multi-memory cases lack coverage in a comment at the histogram registration in monitoring/prometheus/metrics.go. Use the live memory size for each observation.
 
Test through actual execution with a known grow, assert histogram family, count, byte sum and both labels, and cover trap and held resume. Remove the observation call and show the histogram assertion red, then restore green.

## Files

- monitoring/prometheus/metrics.go
- engine/backend_wasmtime.go
- engine/executor.go
- cmd/cleat-worker/setup.go
- Adjacent tests and narrowly scoped fixtures for the listed code
- changelog.d/4202-core-metric.md
- scripts/skip-ledger.d/4202-core-metric.tsv if required

## Coupling

- cleat-4202-per-type-memory-limit-native-metric TIGHT
- cleat-4202-per-type-memory-limit-storage LOOSE
- cleat-4202-per-type-memory-limit-runtime TIGHT
- cleat-4202-per-type-memory-limit-deploy LOOSE

## Verification and delivery

Target develop. Use Refs #4202 on its own line, a READY PR with Summary, Verification including the named red-before and restored green where applicable, Deviations (or none), and Not done. Keep commit trailers contiguous and last; merge is by the agent. Add an issue-specific changelog fragment for shipped changes and a skip-ledger fragment for any skips after inspecting per-dialect output. Before first push run current tree-scanning guards from .github/workflows/ci.yml, including skips, docs consistency, workflow and changelog guards. Test only in the private worktree, use ephemeral loopback ports and session-suffixed resources, remove only resources created by this session, and follow the parent's cache, network, and credential restrictions. Never close #4202 in a child PR.
