---
section: added
---
- **MySQL: the change feed has a retention sweeper, a retention setter and `reset-epoch`, and `cleatctl change-feed` works on MySQL (cleat#4553).** Migration 021 adds `change_feed_set_retention` and `change_feed_reset_epoch`; the worker's retention loop sweeps an enabled MySQL feed; `cleatctl change-feed set-retention` and `reset-epoch` act on the default tenant's database (`--schema=<database>` names another one), in whole days of retention. The feed still ships off on MySQL and `tiers.yaml` is unchanged: MySQL is not a supported dialect for the feed.
