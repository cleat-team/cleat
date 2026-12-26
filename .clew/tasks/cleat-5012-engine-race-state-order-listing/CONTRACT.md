Engine Race Detector: TestStateOrderListing/postgres "projection-only first page" fails every run (cleat#5012)

## Scope

- Establish the cause (test isolation vs a projection-only state-order listing bug) with a reproduction under `-race` on PostgreSQL.
- Fix the cause: make the test/harness own its rows without weakening the assertions, or fix the listing/projection and add a red-before regression case.
- Verify the race-detector leg passes at the head (PostgreSQL only if the change is Postgres-specific; both dialects if shared code).

**Not:** unrelated Engine Race Detector failures (name them if present), other flaky tests, filter API redesign.

## Files

`engine/workflow_list_state_integration_test.go`, `engine/a_listing_orders_by_created_at_and_pages_by_a_keyset_test.go`, `engine/store_backends_test.go`, `engine/workflow_list_state.go`, `engine/workflow_list_state_sharded.go`, `engine/workflow_list_query.go`, `engine/store_events.go`, a new regression test `engine/state_order_projection_only_*_test.go` if needed, one `changelog.d/` fragment only if the repo's policy asks for one on a test-only change. No skip-ledger line is expected; if a new skip needs one, name the exact fragment file in the PR body. Anything else it needs, name it in the PR body.

## Tests and safety

Run with PostgreSQL (and SQL Server only if the change touches shared code), one ephemeral container at a time, named with the worktree and removed with `docker rm -f -v` on every exit path; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. The shared machine rules apply: never run `go clean -cache`/`-modcache` or prune; kill only a PID you started; never print or copy credentials; never delete files the task did not create.

## PR

READY; `Closes #5012` on its own line; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5012-engine-race-state-order-listing`; merge by the agent; never merge on red.
