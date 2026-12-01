---
section: changed
---
- **An update's promise settled only after its completion was written to the run's history (cleat#4662).** It used to be settled whatever that write did, so
  during a database outage a caller could be told "resolved" for a completion the history did not hold, and a store that refused the write for good ended the run after
  the caller had its answer. Now a failed write stops the run until it is written, and the replay settles the promise from the recorded answer; if the completion can never
  be written the run fails and the promise is rejected. In an outage a caller waits for recovery (seconds, or about a reclaim timeout when the worker is lost) instead of
  being answered at once. Runs with `--no-per-step-flush` or no database settle as before.
