# Contract: cleat#3552 S5s — the drop's reach beside a former shard (test only)

The base is current `develop`. The PR targets `develop`. Slice S5s of `docs/design/tenant-provisioning-api.md` §10 and Q5.

## Requirement

- Add the test-only PostgreSQL case *Drop on A beside a former shard B* exactly per the design: A = engine database of an unsharded worker with provisioned tenant T; B = the other shard of a released sharded store over `[B, A]`, seeded as the owner with hand SQL in the columns the released store writes (state that in the test) holding T's schedule `P` enabled and one non-terminal run of T whose id hashes to B. Known-positive first: read B, see `P` enabled and the run. Suspend T on A and drop through the real `auth.TenantStore` on A as the worker's runtime role. Assert the drop succeeds and is not refused for unsettled runs; A holds no row of T and a tombstone; B still holds `P` enabled and the run.
- No production code change. Add the `scripts/skip-ledger.d/<test-name>.tsv` fragment naming PostgreSQL; state the pinned limit in a comment and PR body.

## Files

- The PostgreSQL test file(s) the design names, the skip-ledger fragment, `no-changelog: test-only` (or fragment if the design requires).
- **Not:** production code, other slices, `docs/design/**`.

## Tests and safety

- Run the new test on PostgreSQL with only the PostgreSQL DSN; read skips; the known-positive and all assertions above green. Run affected suites, tree-scanning guards, `git diff --check`.
- Shared machine: ephemeral loopback PostgreSQL only, removed on exit; never print or copy credentials; never prune/build-cache clean.

## Other

- `Refs #3552` on its own line; READY PR; body with the scenario, known-positive, assertions, Deviations (or none), Not done. Commits end with trailers contiguous and last; merge is by the agent.
