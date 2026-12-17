# Contract: cleat#4385 - SQL Server deadlock graph capture from CI and retry visibility

The base is current `develop`. The PR targets `develop`. Read issue cleat#4385, `.github/workflows/multi-db-ci.yml`, the SQL Server retry helper (`withRollbackGuaranteedRetry`) and its tests before planning.

## Scope

- Add a CI step after the SQL Server test step with `if: always()` that runs the issue's system_health ring-buffer query against the SQL Server container and uploads the output as an artifact, printing the count of deadlock graphs even on a green run.
- Make `withRollbackGuaranteedRetry` retries visible (counter or log line per retry) with a test.
- **Not:** PostgreSQL/MySQL deadlock retries, fixing the deadlock itself, DBCC TRACEON or an XE file target unless the chosen approach requires it (record why).

## Files

`.github/workflows/multi-db-ci.yml`, the SQL Server retry helper file and its test, `changelog.d/4385-*.md` if production code changes, `scripts/skip-ledger.d/*.tsv` if any test skips.

## Tests and safety

- Test the retry visibility; exercise the query syntax against a SQL Server if a local one is available, else record UNMEASURED for the extraction step with the issue's measured query cited. No `$RANDOM`.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Review phases read and think; a claim needing a run is the implementer's to show in the PR body.
- No `$RANDOM`, no live internet; if any test skips, read the skips per dialect and add the `scripts/skip-ledger.d/*.tsv` fragment. Before the first push run the tree-scanning guards the repo names (they catch testdata fixtures, t.Skip and doc claims that targeted tests miss).
## Other

- `Refs #4385` on its own line; READY PR; body with summary, verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.
