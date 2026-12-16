---
section: upgrade
---
- **Prepare PostgreSQL shards before enabling state-ordered listings (cleat#4647).**
  Each shard needs explicitly byte-ordered run ID columns and a validated run ID shape constraint.
  Follow the [shard setup instructions](docs/how-to/find-a-run.md#order-by-a-published-state-key).
