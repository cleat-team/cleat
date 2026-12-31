# Contract: cleat-5299-tenant-quota-history-webhooks (per-tenant ceilings: history bytes and webhooks)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `plugins/tenantquota/middleware.go`
- `plugins/tenantquota/plugin.go`
- `plugins/tenantquota/migrations.go`
- `plugins/webhookingest/migrations.go`
- `plugins/webhookingest/routes.go`
- `plugins/webhookingest/host_functions.go`
- `plugins/webhookingest/plugin.go`
- `cmd/cleat-worker/config.go`
- `docs/reference/worker-config.md`
- **Not**: clew repo files; `ResourceWorkflowStarts` semantics; payload-volume or schedule ceilings unless the PR names them as trivial; migrations in `migrations/` (plugin migrations live in their plugin). Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- Both ceilings exist, are per-tenant, have a named default and an operator override, refuse with a clear error naming the limit, and never silently let usage grow past the ceiling.
- What "stored history bytes" counts is defined from the schema and measured cheaply enough for the write path.
- Existing start-rate quota behaviour (fail-open on an unreadable row) is unchanged.
- Tests cover under-ceiling and refusal; per-dialect SQL runs with only that dialect's DSN; guards; `gofmt -l`; `go vet ./...`; `go build ./...`; `bash scripts/lint.sh`; `scripts/check-changelog.sh origin/develop HEAD`.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #5299` on its own line; body: what changed, the counting definition, each command with its result line, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5299-tenant-quota-history-webhooks` and nothing else. Merge is by the agent; never merge on red.
