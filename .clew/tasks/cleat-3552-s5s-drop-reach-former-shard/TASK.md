cleat#3552 S5s: drop's reach beside a former shard (test-only)

## Why this task exists

Slice S5s of `docs/design/tenant-provisioning-api.md` §Q5 and §10 — a test-only slice pinning a limit of the plain tenant drop: a former shard B's rows are not reached by a drop on A.

## For this task (design §10 S5s)

Implement the *Drop on A beside a former shard B* PostgreSQL test exactly as the design's S5s row states: A is the engine database of an unsharded worker and holds tenant T (provisioned there); B stands for the other shard of a released sharded store over `[B, A]` — as the owner, by hand SQL in the columns the released store writes (say so), B holds T's schedule `P` enabled and one non-terminal run of T whose id hashes to B. Known-positive first: read B and see `P` enabled and the run. Then suspend T on A and drop it through `auth.TenantStore` on A as the worker's runtime role. Assert: the drop succeeds and is not refused for unsettled runs (B's run is not counted); A holds no row of T and a tombstone; B still holds `P` enabled and the run. Include the skip-ledger fragment the design requires and state the limit it pins (a change making A's drop reach B turns it red).

Files: the PostgreSQL test file(s) the design names (under `auth/` / `engine/` as the design points), `scripts/skip-ledger.d/<test-name>.tsv`, `no-changelog: test-only` unless the design says otherwise. Not: any production code change, other slices, `docs/design/**`.

## Acceptance

- `Refs #3552` on its own line; READY PR; the test runs green on PostgreSQL with only that DSN and the runtime role, with its skip-ledger fragment; the known-positive and assertions as stated; PR body with Deviations (or none) and Not done.
- CONTRACT.md is binding.
