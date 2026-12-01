---
section: added
---
- **The change feed is written by the database, off by default (cleat#4553).** On PostgreSQL, migration 016 installs triggers that write one feed row per transaction that changes a run (creation, a status change, a state change, deletion), and `finalize_workflow_status` gains an optional eleventh parameter, the sealed-state digest, so an unchanged sealed state is not recorded again; a call with ten arguments still works. Nothing changes for any run until an operator calls `admin.change_feed_enable`. `cleatctl reseal-payloads` now covers the feed's copy of a run's state. Migration 015 makes `admin.change_feed_enable` and `admin.change_feed_disable` refuse, instead of emptying the feed, when the switch row is missing. There is no way to read the feed yet.
