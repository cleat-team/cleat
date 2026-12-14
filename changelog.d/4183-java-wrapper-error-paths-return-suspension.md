---
section: fixed
---
- **The generated Java wrapper's error handlers now return the suspension when a defer suspends (cleat#4183).** After a workflow body threw, a
  defer that then suspended was drained through the host's entry, which swallowed the suspension and returned the
  error code. The handlers now drain as the workflow's own drain does and return the suspension marker, so the
  defer finishes on the wake and the error is reported then. The engine already reported such a run as suspended,
  so the visible change is in what the wrapper returns to the host, not in the run's outcome.
