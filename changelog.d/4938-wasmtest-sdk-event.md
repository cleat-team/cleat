---
section: upgrade
---
- **The Go SDK's `wasmtest` harness uses `[]wasmtest.Event` for `Execute` and `Replay` (cleat#4938).** This breaks callers that explicitly use
  `[]engine.EventRecord` for harness history. The only known consumers are the in-tree cross-language and plugin-harness tests, which now use the
  SDK event type. The remaining engine-specific hooks are documented as outside the SDK contract.
