# Complete exact guest-memory observations for native Wasmtime components, subject to verifying a supported runtime interface or obtaining an owner decision on the dependency scope.

**Parent:** cleat-4202-per-type-memory-limit

## Scope

Use the core metric child's observeGuestLinearMemory hook. Inspect pinned v48 component/instance.h and store.h and the corresponding local Wasmtime sources if present. The public component instance API exposes functions and the store limiter has a static byte cap, with no public accessor identified for private core memories. Verify any candidate using a component with a private known-growing memory, a Python or C# component, and a trap path. Report exact terminal byte counts before store close, defining and testing unique-memory accounting if more than one memory exists, with no double counting of imported aliases. Keep existing ABI, pooling, and store lifetime intact. Remove the native recorder and show its test red, then restore green. If the pinned API cannot support exact coverage, produce concrete binding/dependency options and escalate for a scope decision before editing build dependencies, rewriting guests or treating partial coverage as complete. The task's fixtures prove instrumentation correctness, with no workload measurement campaign.

## Files

- engine/component_cgo.go
- Adjacent tests and narrowly scoped fixtures for the listed code
- changelog.d/4202-native-metric.md
- scripts/skip-ledger.d/4202-native-metric.tsv if required

## Coupling

- cleat-4202-per-type-memory-limit-core-metric TIGHT
- cleat-4202-per-type-memory-limit-storage LOOSE
- cleat-4202-per-type-memory-limit-runtime LOOSE
- cleat-4202-per-type-memory-limit-deploy LOOSE

## Verification and delivery

Target develop. Use Refs #4202 on its own line, a READY PR with Summary, Verification including the named red-before and restored green where applicable, Deviations (or none), and Not done. Keep commit trailers contiguous and last; merge is by the agent. Add an issue-specific changelog fragment for shipped changes and a skip-ledger fragment for any skips after inspecting per-dialect output. Before first push run current tree-scanning guards from .github/workflows/ci.yml, including skips, docs consistency, workflow and changelog guards. Test only in the private worktree, use ephemeral loopback ports and session-suffixed resources, remove only resources created by this session, and follow the parent's cache, network, and credential restrictions. Never close #4202 in a child PR.
