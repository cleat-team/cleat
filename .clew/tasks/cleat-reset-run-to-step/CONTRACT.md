cleat#1985: reset a run to step N as a new run that replays the old history (fork is a follow-up)

serial-after: cleat-wire-types-and-openapi

Serial hold satisfied: cleat-wire-types-and-openapi merged 2026-12-31 08:34Z (e75c77726a6a). This task edits `engine/store_lifecycle.go`, `cmd/cleat-worker/api_admin.go` / a new api_admin_reset.go and `cmd/cleat-worker/routes.go` / `routes_core.go`; preflight re-run at dispatch.

## Scope

- Design: confirm how compaction bounds N (verify the threshold claim); choose the link (`reset_from` or `continued_from`); decide whether a schema change is needed (pin **PG 037 / MY 031 / MS 052** if genuinely needed; next free after the S5 slices' PG 035–036 / MS 050–051; re-check numbers at dispatch).
- Implement the operator reset verb: copy events `0..N-1`, recompute chained checksums, link, close old as `terminated` with `error_op='reset'` and bumped generation (settled run left as is), new run `ready` replaying to N, queue holders moved in the same transaction, dropped post-N signals/promises/children counted and reported, refusals for retention-removed history and N inside a compacted prefix, `callerOwnsTarget` auth.
- Tests on all three dialects with restricted roles; mutants where practical; docs (`docs/operations/admin-api.md`, CLI reference); changelog.

**Not:** fork, carrying over post-N state, changing retention/compaction policy, other admin verbs.

## Files

`engine/store_lifecycle.go`, `engine/store_promises.go`, the queue-holder store files, `engine/compaction.go` only for a read helper (name it), the admin route/handler files `cmd/cleat-worker/api_admin.go` or a new `cmd/cleat-worker/api_admin_reset.go` (name it) plus one new test file under cmd/cleat-worker (name it), route registration files `cmd/cleat-worker/routes.go` and `cmd/cleat-worker/routes_core.go` (name any other in the PR), a new CLI verb file under cmd/cleatctl or cmd/cleat only if one is added (name it), new migration files `migrations/postgres/037_*.sql`, `migrations/mysql/031_*.sql`, `migrations/mssql/052_*.sql` only if needed (name them), `docs/operations/admin-api.md`, the CLI reference doc if one is added, their tests, scripts/skip-ledger.d/ and scripts/skip-baseline.txt only if a new skip is unavoidable (add before the first push, name it), `changelog.d/1985-reset-run.md`. Anything else it needs, name it in the PR body.

## Tests and safety

Run per dialect with only that dialect's DSN using the restricted roles (one ephemeral container at a time, `docker rm -f -v` on every exit path); read the skips, add skip-ledger fragments before the first push; the targeted `engine`/worker tests, the migration chain tests if a migration is added, the repo's tree-scanning guards, `gofmt -l`, `go vet ./...`, `go build ./...`. Mutants where practical, red before and restored. State the containers created and that each is gone. Shared machine rules: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print/copy credentials; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Closes #1985` on its own line; `Refs #1973`, `Refs #1975`; body Summary, Verification (each command with its result line), Deviations (or none), Not done, containers created (or none); every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-reset-run-to-step`; merge is by the agent; never merge on red.
