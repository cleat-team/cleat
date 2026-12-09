cleat#4857: a run whose plugin dependency no worker registers is released a bounded number of times, then fails naming the missing plugins — never re-queued for ever

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task adds ONE column in each dialect (`migrations/postgres/`, `migrations/mysql/`, `migrations/mssql/` — the next free number at your head; migration-adding tasks are SERIAL, one in flight: re-confirm against the open-PR and running-task state and stop and say so if the number is taken) and edits `cmd/cleat-worker/setup.go` (`checkPluginDeps`, `releaseForAnotherWorker`/`returnToQueueAfter`, the claim path that reads the count), the lease-release path in `engine/store_lifecycle.go` (and its MySQL/SQL Server counterparts), their tests, and one `changelog.d/` fragment. It must not run beside another migration-adding task, beside #4526's PR while it is open (it changes the plugin-deps flow), or beside any task changing `cmd/cleat-worker/setup.go` or the three stores' release paths: if you find one open when you start, stop and say so.**

## Why this task exists

cleat#4857 (found while building cleat#4526): when a worker claims a run and `checkPluginDeps` (`cmd/cleat-worker/setup.go:10396-10421`) finds a plugin the workflow's binary names and the worker lacks, the worker releases the run with backoff — `releaseForAnotherWorker(..., "plugin_check")` (`:9663-9679`) → `returnToQueueAfterBackoff` (`:9745-9778`) → `ReleaseWorkflow(..., now+max(unservableBackoff, at))` (`:9762`), default backoff 5 s (`:9601-9608`). cleat#1710 chose that on purpose: in a mixed-version pool another worker may have the plugin. **If no worker in the pool has it, nothing ever runs the workflow and nothing ever fails it** — the run cycles for ever, one claim per backoff, and the only trace is a throttled WARN (`unservableWarnEvery`, `:9780-9803`, per-worker in memory). Before cleat#4526 such a run was claimed and failed at the first call to the missing plugin, which named it.

**The counter has to be persisted, and today nothing is.** Read at your head and quote: `ReleaseWorkflow`'s UPDATE (`engine/store_lifecycle.go:1599-1605` and the MySQL/SQL Server equivalents) sets only `status`, `assigned_to = NULL`, `next_wake_at`; there is no `release_reason` and no `released_until` anywhere, and `reclaim_count` exists but is incremented only by the reapers (`store_lifecycle.go:2122,2225`; `mysql_lifecycle.go:1269,1362`; `mssql_operations.go:72,193`). `unservableWarned` is a per-worker map and cannot bound anything.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4857` on a line of its own, whose body says "Closes nothing."**

1. **The persisted count (one column per dialect, additive):** a consecutive-`plugin_check`-release counter on the run's lease row, incremented **in the same UPDATE** that releases the run **only when the reason is `plugin_check`**, and reset when the run is claimed and passes the check (say where exactly — the claim path that clears it must be named and tested). Every other release reason must leave it untouched. The store change goes in all three dialects (the release UPDATE or a reason-taking variant: say which you chose and why).
2. **The bound:** after **N consecutive `plugin_check` releases** (state N in the PR; N=12 is one minute at the 5 s default — justify your number) the worker **fails the run terminally** with an error naming every missing plugin `checkPluginDeps` reports, through the normal failure path so the history and the audit carry it. No new escalation kind; no silent drop. The backoff schedule itself does not change.
3. **Tests, each falsified by a named mutant (red test names in the PR body), on a real store:**
   - a worker missing a named plugin releases N times and the **(N+1)th claim fails the run** with the missing plugin's name in the error and in the history. **Mutant: no counter (release for ever) → red.**
   - a run claimed successfully after some releases **resets** the count. **Mutant: counter never reset (a healthy run eventually fails) → red.**
   - a release for another reason (`history_decrypt`, compaction state) **does not increment**. **Mutant: count every release → red.**
   - the WARN throttle and `cleat_workflow_releases_total` still behave as today (name the existing test that pins them).
4. **Per-dialect runs** for every test over `registeredBackends`: only that DSN set, skips read, the 4-line `scripts/skip-ledger.d/` fragment in the same commit; migrations on fresh databases in all three dialects with the numbers recorded; `scripts/check_migration_numbers.py`, `scripts/check-migration-versions.sh`, `scripts/check-skips.sh` before the first push.
5. **One `changelog.d/` fragment** (`fixed:` — a run no worker can serve now fails with its missing plugin named, instead of cycling).

**Not for this task:** cleat#1710's decision to release for another worker (unchanged for the first N); cleat#4526's build stamping; the reapers' `reclaim_count`; the unservable backoff value; any other release reason's semantics; any `cleatctl` surface.

## Acceptance

- The count persists across releases and workers, increments only for `plugin_check`, and resets on a successful claim; the N+1th claim fails with the missing plugins named and recorded; the backoff and the metric are unchanged; every mutant is red and named.
- Migrations run on fresh databases in all three dialects; per-dialect runs and skip-ledger fragments present.
- `gofmt`, `go vet`, the touched packages' tests, the guards.
- What the task asks for is built, or the PR says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
