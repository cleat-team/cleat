---
section: changed
---
- **A run whose recorded events keep failing to persist is now bounded (cleat#4167).** After cleat#4166 such a run was suspended for 5 seconds and
  retried with no backoff and no end, costing one claim per 5 seconds until an operator stepped in. The count of consecutive segments that ended in a failed
  event write is now stored on the run (`write_failure_suspends`, added by an additive migration per dialect: PostgreSQL 026, MySQL 023, SQL Server 034),
  read back by the claim, and set to zero by the first segment that ends clean. The wait doubles from 5 seconds to a ceiling of 5 minutes, and the 20th
  consecutive failed segment (about 70 minutes of waiting) fails the run, through its defer segment, with an error that starts
  `event_write_failures_exhausted: write_failure_suspends reached 20 (limit 20)` and carries `error_op` `event_write`. A new metric,
  `cleat_event_write_suspends_total{state}` (`retrying`, `exhausted`, `uncounted`), says what the bound did; `uncounted` means the store holding the run
  cannot count, and that run is retried without a bound as before. A refused quota write is a different class and is unchanged.
