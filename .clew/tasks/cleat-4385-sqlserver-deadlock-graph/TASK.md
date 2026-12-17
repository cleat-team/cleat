cleat#4385 Capture the SQL Server deadlock graph from CI, and make silent retry victims visible

Issue cleat#4385 (read in full): one signal delivery in 96 on SQL Server CI was a deadlock victim; nothing stranded, but the deadlock graph is needed from a failing run. The system_health Extended Events ring buffer is on by default, so add to .github/workflows/multi-db-ci.yml a step after the SQL Server test step with `if: always()` that runs the issue's ring-buffer query via docker exec into the SQL Server container, uploads the output as an artifact, and prints how many graphs it found even on a green run. Also make withRollbackGuaranteedRetry's silent retries visible (a counter or a log line per retry, as the issue raises) with a test. Read the workflow and the retry helper before planning. Do not fail a green test run over the capture step; record UNMEASURED for extraction if no local SQL Server is available, citing the issue's measured query.

## Acceptance
- `Refs #4385` on its own line; READY PR; body with summary, verification, Deviations (or none), Not done; changelog fragment for the shipped retry counter/log if production code changes; skip-ledger fragments for any skipping test; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
