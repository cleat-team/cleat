---
section: added
---
- **`cleatctl change-feed set-retention <duration>` and `cleatctl change-feed reset-epoch` (cleat#4553, PostgreSQL only).** Two new operator functions, `admin.change_feed_set_retention` and `admin.change_feed_reset_epoch` (migration 017), and a command for each. `set-retention` takes a Go duration or whole days (`168h`, `7d`), refuses zero and negative values, and prints the value stored; the sweeper picks it up at its next sweep. `reset-epoch` gives the change feed a new epoch and empties its three tables in one transaction, without changing whether the feed is on, and is the step to run after a restore or a failover that lost commits. The 7-day default retention is a proposal that is not derived from any measurement, and the restore test remains unmeasured.
