---
section: added
---
- **SQL Server: the change feed has a retention sweeper, a retention setter and `reset-epoch`, and `cleatctl change-feed` works on SQL Server (cleat#4553).** Migration 032 adds `admin.change_feed_set_retention` and `admin.change_feed_reset_epoch`; the worker's retention loop sweeps an enabled SQL Server feed, for its own tenant and for every served tenant; `cleatctl change-feed set-retention` and `reset-epoch` act on the database the `--db` DSN names, which holds every tenant (`--schema` is refused). The feed still ships off on SQL Server and `tiers.yaml` is unchanged: SQL Server is not a supported dialect for the feed. The application role can run both procedures for every tenant of the database.
