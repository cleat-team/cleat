---
section: added
---
- **The cross-SDK host-call conformance suite now measures the waits (cleat#4193).** Six K2 case files cover `durable-sleep`,
  `durable-await-signals`, `durable-await-child`, `durable-await-all-children`, `durable-await-any-child` and `durable-await-promise` on the Go and
  Python script guests: the value each answers and its recorded replay, the timeout rows (a timeout of zero or less does not wait, the largest value
  still waits), the suspension and its wake, the defer rule's `g1`/`g2`/`h` scaffold, and the defer segment's answer. Their identities move from `listed`
  to `covered` in `tests/hostcalls/inventory.json`, except Python's three child awaits, which stay `listed pending` on cleat#4537's mechanism with
  their `g1` and `h` tuples in `tests/hostcalls/known-failures.json`, and the two `wait_for_event` imports, which stay pending on cleat#5181 and
  cleat#5183. The host-call trace of a component `durable-await-promise` dispatch now records the value the host handed the guest as its answer,
  as the core ABI's does; nothing a workflow sees changes.
