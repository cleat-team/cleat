cleat#5299: per-tenant ceilings on stored history bytes and registered webhooks (review E3)

Read cleat#5299, the 2026-12-27 review finding it cites (review E3), `plugins/tenantquota/middleware.go` and `migrations.go` (the `tenant_quota` table keyed `(tenant_id, resource)`, and the ResourceWorkflowStarts middleware), `plugins/webhookingest/migrations.go` / `routes.go` / `host_functions.go` (the registered-webhook table), and the history tables (`workflow_events` and any compaction table) at your base.

**Today (READ the issue):** `plugins/tenantquota` limits workflow starts per tenant; nothing limits webhooks or stored history bytes per tenant, and a tenant with no quota row is unmetered. clew's provisioning saga default quota is clew's change (out of scope here).

**For this task.** ONE PR to `develop`, READY, `Closes #5299`, branch `feature/cleat-5299-tenant-quota-history-webhooks`:

1. **A per-tenant ceiling on registered webhooks.** Count the tenant's existing registrations and refuse a new one over the ceiling with a clear error (name the limit). Say where the ceiling comes from (a config flag and/or a `tenant_quota` resource row — pick what fits the plugin and document it).
2. **A per-tenant ceiling on stored history bytes.** Define what is counted from the schema at your head (state it), how it is measured cheaply enough for the write path, and what happens at the ceiling (refuse the write or the start — state the rule; fail closed for a configured ceiling, never silently let it grow). A conservative default with an operator override (flag name) is expected.
3. **No change to existing start-rate metering:** `ResourceWorkflowStarts` behaviour and its fail-open rule stay as they are.
4. **Tests:** under-ceiling and refusal on each new limit; the counting definition; per-dialect SQL tests where the queries are dialect-specific (ephemeral containers, `-p 127.0.0.1::…`, one at a time, `docker rm -f -v` on every exit).
5. **Verify** (each command with its result line): targeted plugin/worker tests, per-dialect runs with only that dialect's DSN, the repo's tree-scanning guards, `gofmt -l`, `go vet ./...`, `go build ./...`, `bash scripts/lint.sh`, `scripts/check-changelog.sh origin/develop HEAD` (changelog fragment if user-visible; the new flag names go in `docs/reference/worker-config.md`).
6. **Not in scope:** clew's provisioning saga default quota (clew repo, T.9 / #1138); ceilings on payload volume or schedules unless trivial and named; changing the tenantquota plugin's start-rate semantics.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #5299` on its own line; body: the two limits, what is counted, where each ceiling is set, the refusal rules, each command with its result line, Deviations (or none), Not done, containers created (or none); every claim carries READ, MEASURED or UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
