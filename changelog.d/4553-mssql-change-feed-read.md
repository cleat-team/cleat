---
section: added
---
- **A SQL Server store can read the change feed, and `GET /api/workflows/changes` on SQL Server answers `409 change_feed_disabled` rather than `501` (cleat#4553).**
  The position is the row's rowversion and the cursor's wire form is unchanged. The feed is still OFF on SQL Server and must stay off: nothing sweeps it there
  yet, so an enabled feed would grow without bound. See `docs/operations/change-feed.md`.
