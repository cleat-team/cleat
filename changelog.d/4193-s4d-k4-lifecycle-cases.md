---
section: added
---
- **The cross-SDK host-call conformance suite now measures the lifecycle and state calls (cleat#4193).** Ten K4 case files cover
  `durable-continue-as-new`, `continue-as-new-versioned`, `durable-defer`, `durable-defer-phase`, `set-scope`, `durable-acquire-lock`, `durable-release-lock`, `set-query-state`,
  `durable-register-update-handler` and `durable-complete-update` on the Go and Python script guests: the value each answers and its recorded
  replay, a continuation that ends the run, a contended lock that is recorded and not a suspension, a virtual object another workflow holds,
  and the defer segment's refusal or answer. Their identities move from `listed` to `covered` in `tests/hostcalls/inventory.json`.
  `continue-as-new-versioned` is measured on both: the Go SDK's generated import of `cleat_continue_as_new_versioned` took an `i64` where the host
  registers an `i32`, and later in this release it was aligned to the host's `i32` (cleat#5190), so Go no longer declares the identity as an expected
  gap. `durable-defer-phase` is covered too, on a public binding added later in this release (cleat#5192). Nothing a workflow sees changes.
