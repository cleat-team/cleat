# Contract: cleat#5075 - 4647 S1a follow-ups

The base is current `develop`. The PR targets `develop`. Read issue cleat#5075, `docs/reference/openapi.md:184`, `migrations/postgres/031_a_declared_state_key_is_projected.sql:135-148`, the projection role-boundary test and the family matrix it cites before planning.

## Scope

- Clarify the openapi wording (stated `[]` is gated as well as a non-empty set).
- Add the automated regression test for the existing-tenant-role backfill DO loop (create a role / admin.tenant_roles row, re-apply the DO block, assert SELECT on workflow_state_sort and schema_migrations succeeds) or mark that arm UNMEASURED with the reason if not buildable.
- Record in this PR body's Deviations the out-of-contract files from #5074: `auth/tenant_store.go`, `scripts/entity-contract.tsv`, `scripts/migration-citation-baseline.txt`.
- **Not:** editing the committed migration SQL; changing the projection behaviour.

## Files

`docs/reference/openapi.md`, the test file beside the projection role-boundary test (under `auth/` or `engine/`; name it in the PR body), the family-matrix doc if you mark an arm UNMEASURED, `changelog.d/5075-*.md` or a `no-changelog:` line per repo policy.

## Tests and safety

- New test red-before: mutate/remove the DO loop's effect in the test fixture and show the new test fails; restore green. No `$RANDOM`.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Review phases read and think; a claim needing a run is the implementer's to show in the PR body.
- No `$RANDOM`, no live internet; if any test skips, read the skips per dialect and add the `scripts/skip-ledger.d/*.tsv` fragment. Before the first push run the tree-scanning guards the repo names (they catch testdata fixtures, t.Skip and doc claims that targeted tests miss).
## Other

- `Refs #5075` on its own line; READY PR; body with summary, verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.
