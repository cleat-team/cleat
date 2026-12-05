---
section: added
---
- **MySQL now ships the change feed's counter, switch, three tenant tables and row triggers, with the feed OFF (cleat#4553).** Migration 018 creates
  `change_feed_switch`, `change_feed_counter`, `workflow_changes`, `workflow_change_heads` and `workflow_change_marks`, the `change_feed_capture`
  procedure and three row triggers on `workflow_instances`; `PublishQueryState` is now retried on a lock conflict, because the counter introduces the
  deadlock cycle the design describes. Nothing reads or sweeps the feed on MySQL and the route still answers `501`, so an enabled feed would grow
  without bound: do not switch it on outside a test. Creating the triggers needs the migration account to hold `SUPER` or the server to set
  `log_bin_trust_function_creators = 1`, which every worker that creates a tenant database re-runs this migration under.
