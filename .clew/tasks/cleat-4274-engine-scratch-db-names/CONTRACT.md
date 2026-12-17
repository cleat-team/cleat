# Contract: cleat#4274 - unique scratch database names for engine tests

The base is current `develop`. The PR targets `develop`. Read issue cleat#4274, `engine/schema_bootstrap_test.go`, `engine/testutil/packagedb.go`, the `newRealShards`/`bootstrapScratchDB` helpers and their call sites, and the named role test before planning.

## Scope

- Make engine test scratch database names unique per process/run (derived from the DSN database or a per-process token) or serialize via a server-level advisory lock; drop only names this run created in `t.Cleanup`.
- Make the fixed login role (`cleat_3647_app` in its test) unique per run.
- Add a guard test scanning `newRealShards(t, "` and `bootstrapScratchDB(t, "` call sites and SuiteTestDB/suiteDatabaseName literals for fixed names; show it red against the current pattern and green after the fix.
- Run two full engine suites concurrently against one database server and record the result.
- **Not:** #4272 chaos harness database; production database naming; weakening cleanup assertions.

## Files

`engine/schema_bootstrap_test.go`, `engine/testutil/packagedb.go`, the `engine/*_test.go` files with newRealShards/bootstrapScratchDB/SuiteTestDB call sites, `engine/a_cancelled_call_that_sets_the_session_context_is_not_seen_by_the_next_pool_use_test.go`, the new guard test under `engine/`, `scripts/skip-ledger.d/*.tsv` if any test skips, `changelog.d/4274-*.md` or a `no-changelog:` line if test-only.

## Tests and safety

- Run the focused engine tests, then the two-suite concurrent check; deterministic, no `$RANDOM`; ephemeral loopback containers only if your test needs one.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Review phases read and think; a claim needing a run is the implementer's to show in the PR body.
- No `$RANDOM`, no live internet; if any test skips, read the skips per dialect and add the `scripts/skip-ledger.d/*.tsv` fragment. Before the first push run the tree-scanning guards the repo names (they catch testdata fixtures, t.Skip and doc claims that targeted tests miss).
## Other

- `Refs #4274` on its own line; READY PR; body with summary, verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.
