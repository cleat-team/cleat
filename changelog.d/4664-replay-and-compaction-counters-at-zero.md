---
section: fixed
---
- **The replay-step, replay-divergence, replay-checksum and compaction-deletion counters were missing from a worker's scrape until their first event (cleat#4664).**
  `cleat_replay_steps_total`, `cleat_replay_failures_total`, `cleat_replay_checksum_failures_total` and `cleat_compaction_events_deleted_total` are now exported at 0
  from startup, residency on or off, so "none yet" reads as 0 rather than as an absent family. The replay-steps zero is a series without `def_name`.
