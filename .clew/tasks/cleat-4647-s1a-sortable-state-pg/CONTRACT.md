# Contract: cleat#4647 S1a — sortable state key declaration plumbing and PostgreSQL projection

The base is current `develop`. The PR targets `develop`. `docs/design/order-by-state-key.md` (merged #5055) is the specification; line numbers in it are as written on 2026-12-15, so re-read the current tree.

## Scope

Deliver slice S1a only, exactly as the design's §6 table specifies: shared declaration plumbing (deploy field, reply echo, `CreateDefRequest` OpenAPI field, validation, immutability including the PG `workflow_defs` declaration trigger, store migration gate, `cleatctl --sortable-state-key` and skip rule, writers-table re-census and multi-line `def_version` scan) plus the PostgreSQL migration (column/side table `workflow_state_sort`, RLS and policy, definer projection trigger pair with the `'{}'` guard, marker-table trigger with `lock_timeout`, REVOKEs and SELECT grants), READ COMMITTED pinning on every census transaction with dynamic and static pin tests, the declaring-deploy isolation refusal and startup WARN, `40P01` retry, PostgreSQL cleanup/lifecycle lists, reference docs and fragments. MySQL and SQL Server stores refuse a deploy that states `sortable_state_keys` with 400 `ErrSortableStateKeysUnsupported` (their migrations are S1b/S1c and must not be written here).

Acceptance families from §6 S1a: 1, 2, 3, 5 (PG), 6 (PG), 7, 8, 9, 10 (PG), 12, 13 (PG), 15 (PG), each with its named known-positive red for the stated reason. `order_by=state.<key>` stays a 400 until S3; do not implement listing parse/cursors, sharding or the sealed window (S3/S4).

## Files

- The design's §6 S1a files: `engine/`, `migrations/postgres/`, `cmd/cleat-worker/` (declaration/wire/startup where named), `cmd/cleatctl/`, `docs/reference/`, `scripts/skip-ledger.d/` fragments if any test skips, `changelog.d/4647-s1a-*.md`.
- **Not:** `migrations/mysql/**`, `migrations/mssql/**` (S1b/S1c), S3 listing code, S4 sealed window, `.github/workflows/**`, `docs/design/order-by-state-key.md`, a production default change.

## Tests and gates

- Family tests in design §6, each with its known-positive mutation shown red for the stated reason, plus the PG privilege/RLS/marker/migration assertions the design names. Dialect-gated tests: run per dialect with only that DSN, read the skips, add the skip-ledger fragment.
- Run affected Go suites, tree-scanning guards, census/version guards and `git diff --check`. Report unrun mutations as UNMEASURED with reason.

## Safety and review

- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; test databases use ephemeral loopback containers on ports not used by others and are removed on exit; never print or copy credentials.
- Reviewers read and reason: check the PG migration's triggers/grants/RLS/marker/lock_timeout against §5.4, READ COMMITTED pinning for every census writer including `finalizeWorkflowSegmentInner`, the MySQL/SQL Server refusal KP, immutability trigger, writers census completeness, and that S1b/S1c/S3/S4 work is absent.

## Other

- `Refs #4647` on its own line; READY, not draft; PR body with the family/KP matrix, dialect refusals, migration/privilege summary, Deviations (or none), Not done; changelog fragment `changelog.d/4647-s1a-*.md`. Public wording per CLAUDE.md; commits end with trailers contiguous and last; merge is by the agent.
