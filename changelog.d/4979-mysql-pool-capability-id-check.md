---
section: fixed
---
- **MySQL's pool capability record accepted an empty `capability_id`, which PostgreSQL and SQL Server refused (cleat#4979).** Migration 026 created `registered_capabilities` without the `ck_registered_capabilities_id` length check that PostgreSQL 028 and SQL Server 043 carry. MySQL migration 031 adds it, `CHAR_LENGTH(capability_id) BETWEEN 1 AND 128`. The migration fails, and deletes nothing, on a pool that already holds an empty id; the workers' own writer only records ids starting with `call.`, so no such row was expected.
