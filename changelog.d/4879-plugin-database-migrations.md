---
section: changed
---
- **With `--plugin-db` set, plugin migrations and plugin schema verification run against the plugin database (cleat#4879).** `--plugin-db` used to choose only the runtime pool, and the worker refused it with `--migrate-only` and `--migrate-on-start`. The plugin database's cluster must be PostgreSQL 16 or later. `--migrate-only` with `--plugin-db` and `--plugin-migrate-db` now initialises the plugin database (its schema, history, registry and the runtime role's grants), and a start that serves refuses a plugin database whose runtime role can write the plugin history or registry, or `CREATE` in it. Nothing plugin-related runs against the engine database in that mode; without `--plugin-db` the one-database behaviour is unchanged. The option is not releasable yet.
