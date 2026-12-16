# Contract: cleat#3552 S5p — plugin handleList scan errors and never-marks legs

The base is current `develop`. The PR targets `develop`. Slice S5p of `docs/design/tenant-provisioning-api.md` §10 and the "Never-marks legs (S5p; real handlers)" section.

## Requirement

- Plugin `handleList` returns HTTP 500 with `{"error":"failed to list schedules"}` on a row scan error and on `rows.Err()`, on every dialect for every caller, instead of a partial 200 (replace the scan-error `continue`; add the `rows.Err()` check).
- Add the never-marks legs and partial-enumeration tests per the design: runtime roles only (`cleat_app` on PostgreSQL; SQL Server login in `cleat_app_role` only); direct header assertion with a test-only wrapper known-positive; four never-marks legs (PostgreSQL cleat_app; second active plugin database; SQL Server inspected worker beside an unverified peer; mixed-version legacy sharded worker on B); two partial-enumeration legs (scan error -> 500; `Err()` after zero rows -> 500). Both core and plugin listings on the never-marks legs answer 200 with no `X-Cleat-Schedules-Guarded` header.
- Mutations (n1), (n2), (c4), (c5) each turn their named leg red; restored tree green.
- Each test that can skip without a DSN adds its `scripts/skip-ledger.d/<test-name>.tsv` fragment naming only its dialect.

## Files

- Plugin schedule listing handler and tests, worker listing test fixtures/tests as the design names, `scripts/skip-ledger.d/` fragments, `changelog.d/3552-s5p-*.md`.
- **Not:** guarded drain (S5e), new routes or headers in production code, `docs/design/**`.

## Tests

- The legs/mutations above; dialect-gated tests run per dialect with only that DSN, read skips. Run affected suites, tree-scanning guards, `git diff --check`.

## Other

- `Refs #3552` on its own line; READY PR; body with leg/mutation matrix, dialogs, Deviations (or none), Not done; changelog fragment. Commits end with trailers contiguous and last; merge is by the agent.
