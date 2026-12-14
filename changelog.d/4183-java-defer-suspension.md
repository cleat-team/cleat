---
section: fixed
---
- **A Java workflow's host-run defer drain (`__cleat_run_deferred`) now continues past a defer body that suspends (cleat#4183).** Before this
  change, in a defer segment or after a kill, the drain stopped at the first defer body that suspended (a durable
  sleep, say), and the defers registered before it were consumed without running: a lock not released, a charge not
  refunded. The workflow's own drain still stops at a suspending body and finishes on resume. The rule every SDK
  follows is ABI.md §2.10c.
- **The generated Java wrapper's error handlers now return the suspension when a defer suspends (cleat#4183).** After a workflow body threw, a
  defer that then suspended was drained through the host's entry, which swallowed the suspension and returned the
  error code. The handlers now drain as the workflow's own drain does and return the suspension marker, so the
  defer finishes on the wake and the error is reported then. The engine already reported such a run as suspended,
  so the visible change is in what the wrapper returns to the host, not in the run's outcome.
