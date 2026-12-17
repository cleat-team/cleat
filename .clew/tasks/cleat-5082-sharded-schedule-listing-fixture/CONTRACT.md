# Contract: cleat#5082 - [B, A] sharded topology for the schedule listing test

The base is current `develop`. The PR targets `develop`. Read issue cleat#5082, `cmd/cleat-worker/a_schedule_listing_never_marks_test.go`, `docs/design/tenant-provisioning-api.md` (the S5p row), the sharded factory helpers under `engine/` and the existing skip-ledger fragment before planning.

## Scope

- Build the leg on `engine`'s sharded factory over `[B, A]` with B as shard 0 and the enabled schedule written through the partial-failure path (`SetScheduleEnabled` leaving it on B), or rename the test and its skip-ledger fragment to what it measures (record the decision and, if renamed, the topology as Not done).
- Keep the asserted substance: A, served by an unsharded new worker, never marks while a peer backend holds an enabled schedule.
- A rename updates both the test name and the `scripts/skip-ledger.d/` fragment name and regex.
- **Not:** changing the production schedule-listing behaviour; the design document.

## Files

`cmd/cleat-worker/a_schedule_listing_never_marks_test.go`, the `scripts/skip-ledger.d/test-schedule-listings-never-mark-with-legacy-sharded-postgres-worker.tsv` fragment (renamed if the test is), `changelog.d/5082-*.md` or a `no-changelog:` line per repo policy, plus any test helper the sharded fixture needs.

## Tests and safety

- Run the test (PostgreSQL, loopback container on an unused port if needed); record red-before/clean as today; if the test skips without a DSN, its skip-ledger fragment must match the new name/regex. Deterministic, no `$RANDOM`.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Review phases read and think; a claim needing a run is the implementer's to show in the PR body.
- No `$RANDOM`, no live internet; if any test skips, read the skips per dialect and add the `scripts/skip-ledger.d/*.tsv` fragment. Before the first push run the tree-scanning guards the repo names (they catch testdata fixtures, t.Skip and doc claims that targeted tests miss).
## Other

- `Refs #5082` on its own line; READY PR; body with summary, verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.
