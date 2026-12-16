# Contract: cleat#4647 S1c — sortable state keys, SQL Server

The base is current `develop` (includes S1a #5074). The PR targets `develop`. Slice S1c of `docs/design/order-by-state-key.md` §6 and §5.

## Scope

Deliver S1c only: SQL Server migration with the column (`ISJSON` check), `workflow_state_sort` side table (`nvarchar(64)` keys), `DENY INSERT, UPDATE` to `cleat_app_role`, the set-based trigger (count before type, `DATALENGTH`, the UTF-8 cut as measured — the design's expression is UNMEASURED and must be measured and settled); the gate and upsert; the `workflow_defs` `AFTER UPDATE` declaration trigger; `mssqlWorkflowChildTables` and cleanup lists; retry wrapping; reference docs where named; fragments. Acceptance families 1-6, 7 (SQL Server line), 10, 11, 12, 13, 15 of §6 with their known-positives red for the stated reason.

## Files

- Per design §6 S1c: `migrations/mssql/**`, `engine/` SQL Server store/projection code and tests, `mssqlWorkflowChildTables`/cleanup lists, `docs/reference/` where named, `scripts/skip-ledger.d/` fragments, `changelog.d/4647-s1c-*.md`.
- **Not:** PostgreSQL migration (S1a), MySQL migration (S1b), S3 listing/cursor/sharding, S4 sealed window, `docs/design/order-by-state-key.md`.

## Tests and safety

- SQL Server dialect-gated tests run with only the SQL Server DSN; read skips; add skip-ledger fragments for every skipping test. Each family has its known-positive red for the stated reason; report unrun mutations UNMEASURED with reason. Measure and record the trigger UTF-8 cut (CHAR vs VARCHAR semantics on this SQL Server version).
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback SQL Server containers on unused ports, removed on exit; never print or copy credentials.
- Reviewers read: migration and trigger semantics against §5.1/§5.4/§5.6, the set-based trigger and UTF-8 cut, `DENY`/privilege setup, declaration trigger, retry wrapping, cleanup list, and that PG/MySQL and S3/S4 work is absent.

## Other

- `Refs #4647` on its own line; READY, not draft; body with family/KP matrix, migration/privilege summary including the measured UTF-8 cut, Deviations (or none), Not done; changelog fragment `changelog.d/4647-s1c-*.md`. Commits end with trailers contiguous and last; merge is by the agent.
