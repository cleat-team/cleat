cleat#4979: MySQL's pool-capability table gets the length CHECK its sibling dialects carry, and the served-ids test gets a positive control

Read cleat#4979 (carried from PR #4976's review, cleat#4946 slice 3a), `migrations/mysql/026_the_pool_records_which_capabilities_a_worker_serves.sql` (columns at :21-27: `capability_id varchar(128) … NOT NULL`, PRIMARY KEY, `ck_registered_capabilities_state CHECK (state IN ('served','disabled'))` — no length/presence CHECK), the sibling migrations `migrations/postgres/028_…`, `migrations/mssql/043_the_pool_records_which_capabilities_a_worker_serves.sql` (the `CHECK (length(capability_id) BETWEEN 1 AND …)` they carry), MySQL's own precedent in `migrations/mysql/008_*.sql`, the MySQL migration series (`migrations/mysql/026`..`030` exist; the next number is 031) and how a MySQL-only follow-up migration is written (`migrations/mysql/021_…on_mysql.sql`), and `cmd/cleat-worker/served_calls_are_only_call_ids_test.go:34` (the served-ids filter test).

**The two findings.** (1) An empty `capability_id` is accepted on MySQL and only on MySQL — an integrity asymmetry across dialects. (2) `served_calls_are_only_call_ids_test.go`: the assertion that every returned id starts with `call.` is also true of a narrower filter, so a defect that silently drops served ids stays green; it needs a positive control and a red-before showing a narrower filter fails it.

**For this task.** ONE PR to `develop`, READY, `Closes #4979`, branch `feature/cleat-4979-mysql-poolcap-check`:

1. **The CHECK.** Do not edit the shipped `026` migration if the repo's rule is that an applied migration is never edited — add the next MySQL migration (e.g. `migrations/mysql/031_the_pool_capability_id_is_checked.sql`) that adds the same constraint PostgreSQL and SQL Server carry, with the same name/style the siblings use (`CHECK (length(capability_id) BETWEEN 1 AND 128)` — read the siblings' exact bound and mirror it; MySQL 8.0.16+ enforces CHECK, say which MySQL version the repo's dialect tests run on and that the constraint is enforced there). If the repo's migrations allow editing 026 instead (say why), that is acceptable.
2. **Test it on MySQL.** A dialect test that inserting an empty `capability_id` is refused on MySQL (and that a valid row is accepted); quote the result line, and show the test red before the migration and green after (mutant/migration reverted).
3. **The served-ids test.** Give `served_calls_are_only_call_ids_test.go` a positive control: fixture capability rows whose ids must survive the filter, asserted present; and show the red-before — a narrower filter (e.g. dropping one served id) fails the test now, where the old test stayed green. Quote the mutant run.
4. **Verify** (each command with its result line): the touched Go tests (`go test ./cmd/cleat-worker -run …`, the MySQL dialect harness the repo uses), `make lint` (the parts the change triggers: go vet, shellcheck if a script changed), `scripts/pre-push-guards.sh` for the changed paths (migration/skip-ledger guards — add a `scripts/skip-ledger.d/4979-*.md` fragment if a conditional skip or fixture triggers one), `python3 scripts/check-changelog-fragments.py` (add `changelog.d/4979-*.md` if required).
5. **Not in scope:** the other dialects' migrations (they already have it), the pool-capability algorithm, other slice-3 items, the served-calls filter's behaviour itself.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push; never seek or print a credential. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #4979` on its own line; body: the migration, the MySQL test result, the served-ids mutant, each command with its result line, per-claim status (READ / MEASURED / UNMEASURED), Deviations (or none), Not done, containers created (or none).

CONTRACT.md is binding and wins where this file and it disagree.
