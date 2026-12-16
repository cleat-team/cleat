# Contract: cleat#4647 S1b — sortable state keys, MySQL

The base is current `develop` (includes S1a #5074). The PR targets `develop`. Slice S1b of `docs/design/order-by-state-key.md` §6 and §5.

## Scope

Deliver S1b only: MySQL migration with the column, `workflow_state_sort` side table, `AFTER INSERT`/`AFTER UPDATE` triggers with `OLD`-based reconcile and `FOR SHARE` probes; the store gate and column-naming upsert replacing the 400 `ErrSortableStateKeysUnsupported` refusal; the `workflow_defs` `BEFORE UPDATE` declaration trigger (§5.1); retry wrapping; MySQL cleanup lists; reference docs the design names for S1b; fragments. Acceptance families 1-3, 5, 6, 10, 11, 12 (MySQL immutability and atomicity), 13, 14, 15 of §6 with their named known-positives red for the stated reason.

## Files

- Per design §6 S1b: `migrations/mysql/**`, `engine/` MySQL store/projection code and tests, the shared cleanup-list line, `docs/reference/` where named, `scripts/skip-ledger.d/` fragments, `changelog.d/4647-s1b-*.md`.
- **Not:** PostgreSQL migration (S1a), SQL Server migration (S1c), S3 listing/cursor/sharding, S4 sealed window, `docs/design/order-by-state-key.md`.

## Tests and safety

- MySQL dialect-gated tests run with only the MySQL DSN; read skips; add skip-ledger fragments for every skipping test. Each family has its known-positive red for the stated reason; report unrun mutations UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback MySQL containers on unused ports, removed on exit; never print or copy credentials.
- Reviewers read: migration and trigger semantics against §5.1/§5.4/§5.6, the `OLD`-based reconcile and `FOR SHARE` probes, declaration immutability trigger, retry wrapping, cleanup list, and that PG/SS and S3/S4 work is absent.

## Other

- `Refs #4647` on its own line; READY, not draft; body with family/KP matrix, migration/privilege summary, Deviations (or none), Not done; changelog fragment `changelog.d/4647-s1b-*.md`. Commits end with trailers contiguous and last; merge is by the agent.
