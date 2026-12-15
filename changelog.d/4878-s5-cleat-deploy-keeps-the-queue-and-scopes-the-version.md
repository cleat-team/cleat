---
section: changed
---
- **`cleat deploy` on PostgreSQL now keeps a definition's queue on redeploy unless `--task-queue` is passed, reads the next version from the tenant's own rows, and refuses to connect while `PQGO_DEBUG` is set (cleat#4878).** Before, a redeploy rewrote the queue to `default`, and the next-version read saw every tenant's versions on a connection that bypasses row-level security. An explicit empty `--task-queue` is refused. A connection string `cleat deploy` cannot parse now fails before the artefact is read, with fixed text instead of the driver's message, dry runs included. Unset `PQGO_DEBUG` to deploy: the PostgreSQL driver prints the connection settings, password included, while it is set.
