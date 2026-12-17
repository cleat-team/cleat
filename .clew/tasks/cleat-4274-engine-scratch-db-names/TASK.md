cleat#4274 Engine tests use fixed server-level scratch-database names, so two full engine suites cannot share one server

Issue cleat#4274 (read in full): engine test helpers pick fixed server-level database names and one fixed login role, so two go test ./engine/ processes on one database server drop each other's shard databases: newRealShards(t, "...") literals (26 call sites), bootstrapScratchDB, testutil.SuiteTestDB(t, "<suite>") using cleat_test_<suite>, and the fixed role cleat_3647_app in a_cancelled_call_that_sets_the_session_context_is_not_seen_by_the_next_pool_use_test.go:63. -p 1 does not help (cross-process).

Fix per the issue's possible directions: derive each scratch name from the DSN database or append a per-process token to every fixed name and drop by that exact name in t.Cleanup (or make the helpers take a server-level advisory lock so a second process waits); make the fixed login role unique per run; and add a guard test that greps newRealShards(t, " and bootstrapScratchDB(t, " call sites (and SuiteTestDB/suiteDatabaseName literals) so new fixed names cannot land. Show the guard red on the current tree (or a mutated copy with a literal) and green after; run two full engine suites concurrently against one server and record the result. Do not weaken cleanup assertions; drop only names this run created.

## Acceptance
- `Refs #4274` on its own line; READY PR; body with summary, verification (red-before, concurrent-suite run), Deviations (or none), Not done; changelog per repo policy (test-only may carry a no-changelog line); skip-ledger fragments for any skipping test; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
