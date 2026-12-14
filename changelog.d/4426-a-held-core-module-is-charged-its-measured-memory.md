---
section: changed
---
- **A held core module (Go) is charged the linear memory it measured at its wait, not the table's 24 MiB (cleat#4426).** The resident-memory budget now charges a
  held run its guest's linear-memory size at `sleep`, `await_signals`, `wait_for_event` or `await_promise`, plus 1 MiB for the store and session. An idle Go guest
  measured about 4.75 MiB, so the same budget holds several times as many idle runs; a guest holding 16 MiB is charged about 21.5 MiB, so a worker with big
  guests holds fewer than the table allowed. Components (Python, C#) keep their table figure. The eviction policy and the budget's default are unchanged.
