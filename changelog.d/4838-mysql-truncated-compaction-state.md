---
section: fixed
---
- **On MySQL, a run compacted past 10,000 events could not be verified or compacted again (cleat#4838).** MySQL's `LoadCompactionState` replaced the state's `CompactedStep` with the `compaction_step` column, which holds the first retained step; past `DefaultMaxCompactedEvents` the state's value is lower by the truncated count, so the loaded first retained step pointed past the first row. `VerifyWorkflowEvents` reported "history starts at step N but its compaction state says the first retained step is N+truncated" and every later compaction refused the run. The loader now reads the state's own `compacted_step`, as PostgreSQL and SQL Server already did. Runs already truncated by an earlier release are repaired too.
