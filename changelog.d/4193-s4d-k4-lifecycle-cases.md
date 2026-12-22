---
section: added
---
- **The cross-SDK host-call conformance suite now measures the lifecycle and state calls (cleat#4193).** Eight K4 case files cover
  `durable-continue-as-new`, `durable-defer`, `set-scope`, `durable-acquire-lock`, `durable-release-lock`, `set-query-state`,
  `durable-register-update-handler` and `durable-complete-update` on the Go and Python script guests: the value each answers and its recorded
  replay, a continuation that ends the run, a contended lock that is recorded and not a suspension, a virtual object another workflow holds,
  and the defer segment's refusal or answer. Their identities move from `listed` to `covered` in `tests/hostcalls/inventory.json`.
  `continue-as-new-versioned` stays pending on cleat#5190 (the Go SDK's generated import of `cleat_continue_as_new_versioned` takes an `i64` where
  the host registers an `i32`, so a Go guest that calls `ContinueAsNewWithVersion` cannot be instantiated) and `durable-defer-phase` on cleat#5192
  (no public binding a case can call). Nothing a workflow sees changes.
