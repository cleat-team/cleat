---
section: added
---
- The worker can select a dedicated PostgreSQL database for plugins with
  `--plugin-db` and validate separate migration credentials with
  `--plugin-migrate-db` (cleat#4879). The plugin database must be distinct
  from the engine database and on the same cluster. The feature remains
  unreleasable until S3–S6 complete.
