---
section: fixed
---
- **A Go workflow's host-run defer drain now continues past a defer body that suspends (cleat#4183).** Before this
  change, in a defer segment or after a kill, the drain stopped at the first defer body that suspended (a durable
  sleep, say), and the defers registered before it were consumed without running: a lock not released, a charge not
  refunded. The workflow's own drain, after the workflow returns, still stops at a suspending body and finishes on
  resume. The rule every SDK follows is ABI.md §2.10c.
