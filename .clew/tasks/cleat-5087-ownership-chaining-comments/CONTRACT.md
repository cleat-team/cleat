# Contract: cleat-5087-ownership-chaining-comments

No serial hold: comment-only changes to two SQL Server migration files and the multi-tenancy reference; no executable SQL, no Go source expected. No migration.

## Scope

- #5087 as the task text says. One PR.

**Not:** executable migration SQL, family 7 test behaviour, other multi-tenancy.md counts.

## Files

- `migrations/mssql/046_workflow_state_sort.sql` (comments only — do not change executable SQL), `migrations/mssql/031_the_change_feed_is_written_by_a_trigger.sql` (comments only), `docs/reference/multi-tenancy.md`;
- `engine/testutil/mssql_row_disappearance.go` only if the cited lines (:112-117) moved and the citation must be corrected (comment only), or a new measurement test beside the existing engine tests if the issue's follow-up needs one (name it in the PR);
- a skip-ledger fragment or any guard baseline/allowlist file only if the repo's tree-scanning guards require one for this change (name it in the PR body);
- one `changelog.d/` fragment.

Anything else it needs, name it in the PR body.

## Tests and safety

Run the repo's tree-scanning and migration guards, and any test that reads the migration files; the measurement on one fresh SQL Server 2022 container (`-p 127.0.0.1::…`, removed with `docker rm -f -v` on every exit path). State in the PR body what container you created and that it is gone. The shared machine rules apply: no `go clean -cache`/`-modcache` or prune; kill only a PID you started; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work; never print or log a credential or secret.

## PR

READY; `Closes #5087` on its own line, `Refs #5085`, `Refs #4647`; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5087-ownership-chaining-comments`; merge by the agent; never merge on red.
