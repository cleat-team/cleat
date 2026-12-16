# Contract: cleat#4878 S6 — deploy-target verification

The base is current `develop` (includes S1, S2, S3, S4 and S5). The PR targets `develop`. Slice S6 of `docs/design/deploy-targets.md` §10 is the specification.

## Requirement

- Verify through the CLI: deploy to fresh databases on all three dialects and through a worker with a tenant key; field persistence, custom queues, two-tenant isolation, conflict preservation.
- Schema coverage: compare properties emitted by the HTTP CLI's encoder with `components.schemas.CreateDefRequest.properties` from generated `/api/openapi.json`; use the actual encoder with all supported fields set in the CLI fixture and generate the schema with the worker harness; assert the emitted set is covered (the schema also declares legacy `entry_points`).
- Tests no-skip where CI can run them (dialect tests per DSN only), skip-ledger fragments for anything that skips; production defects found are findings in the PR body/follow-up, not silent production edits.

## Files

- Tests/fixtures/scripts named by the design under `cmd/cleat/` / `tests/`; `scripts/skip-ledger.d/` fragments if any; `changelog.d/` only if a fragment is required (otherwise `no-changelog: tests only`).
- **Not:** production code, S7 docs, `docs/design/**`.

## Tests and safety

- Run per dialect with only that DSN, read skips; record CI job reach; ephemeral loopback containers on unused ports removed on exit; never print/copy credentials; never prune/clean caches; never delete files this task did not create.

## Other

- `Refs #4878`, `Refs #4930`; READY PR; body with verification matrix, CI reach, Deviations (or none), Not done. Commits end with trailers contiguous and last; merge is by the agent.
