# Contract: cleat-5390-idle-tenant-polling (do no per-tenant sweep work for an idle tenant)

## Files

- `cmd/cleat-worker/setup.go`
- `cmd/cleat-worker/rotating_schedules.go`
- `engine/store_defer_phase.go`
- `engine/store_lifecycle.go`
- `engine/db.go`
- **Not**: retention, compaction or lease-timeout changes; new indexes or tables unless the PR says why one is required; the fairness rotation outside these loops; `engine/base.go` unless the PR names the change. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- Idle tenants issue no (or bounded) per-tenant statements per tick; busy tenants still get every statement within the same interval bounds.
- The skip predicate is a superset of what the statements would act on — a skipped tenant has no row the statement would change.
- The before/after statement counts are measured (command + result line), and any N=100 number is either measured or labelled UNMEASURED.
- Targeted tests; per-dialect store runs with only that dialect's DSN; tree-scanning guards; `gofmt -l`, `go vet ./...`, `go build ./...`.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #5390` on its own line; body: approach, before/after counts, each command with its result line, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5390-idle-tenant-polling` and nothing else. Merge is by the agent; never merge on red.
