cleat#4879 S3: target the plugin database for plugin migrations and verification

## Why this task exists

Slice S3 of `docs/design/plugin-database-handle.md` §8 (design merged; S1 removed `CallContext.DB`; S2 added the two PostgreSQL DSN flags and plugin pool selection — both merged). S3 is the large middle of the chain: S4 (tenant drop), S5 (operator tools), S6 (verification) and S7 (docs) depend on it. Started early because of that chain.

## For this task (design §4, §5, §8 S3)

1. Implement S3 as the design states: plugin migrations and verification target the **plugin database**, with the bootstrap, grants, drift test, explicit initialization and adoption warning of §4.
2. Follow §4's ordering and rules; no engine-table migration changes; no plugin table or migration may target the engine database when the option is set, and the one-database case when it is unset stays as today.
3. Tests: the drift test, bootstrap/grants coverage and red-before for each new guard; dialect-gated tests run per dialect with only that DSN, skips read, skip-ledger fragment where needed.
4. If the design and the tree disagree on a point, record it as a Deviation or a finding in the PR body; do not edit the design doc and do not shape the code to hide the gap.

## Acceptance

- `Refs #4879`, `Refs #4930`. Targeted suites and tree-scanning guards green; `go build`/`go vet` clean.
- The body carries: what migrates where; bootstrap and grants; the drift test and red-before; the adoption warning; Deviations (or "none"); Not done.

CONTRACT.md is binding and wins where this file and it disagree.
