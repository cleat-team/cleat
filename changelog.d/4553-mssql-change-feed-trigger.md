---
section: added
---
- **SQL Server writes change-feed rows from a trigger on `dbo.workflow_instances` (migration 031, cleat#4553).** When the feed is switched on, one row is written per transaction that changes a run, a tombstone on delete, and nothing for heartbeats, for claims of a run that owes no defer phase, or for an unchanged state. The feed stays off by default and nothing sweeps it yet. **Permissions:** the trigger runs as the writing principal, so from the moment 031 is applied any database principal that changes a run's status or state needs SELECT on `dbo.change_feed_meta`, and once the feed is on it also needs INSERT, SELECT and UPDATE on `dbo.workflow_changes` and `dbo.workflow_change_heads`; `cleat_app_role` already has all of them.
