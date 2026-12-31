cleat#5390: idle tenants cost ~2.2 statements/s each — do no per-tenant sweep work for a tenant with nothing to act on

Read cleat#5390, the clew measurement it cites (clew PR #1396, `docs/measurements/tenant-fairness/raw/cells/N100-k16-r1-idle.json`, rows N025/N050/N100-k16-r1,r2-idle in clew), and the code at your base.

**Measured by clew (READ the issue; the per-tick count is clew's MEASUREMENT):** with `cleat-worker --claim-tenants-per-tick=16 --concurrency=10` and no traffic, about 2.2 stmt/s per tenant — 60 / 113 / 218 stmt/s at 25 / 50 / 100 tenants, linear; T7's threshold is 50 stmt/s at N=100 (FAIL). Each rotation entry ran these ~once per 10 s: `ExpireDeferPhases` (`engine/store_defer_phase.go`), `ReapStaleInstances` and `StaleSetShape` (`engine/store_lifecycle.go`), plus `GetDueSchedules` (`engine/db.go`) once per 15 s per tenant. Loops: `reaperLoop` (`cmd/cleat-worker/setup.go`), `expireDeferPhases`, the reaper over other tenant stores, `dueSchedulesByTenant` (`cmd/cleat-worker/rotating_schedules.go`). A tenant with no live lease in a state they could act on and no enabled due schedule pays the same statements as a busy one.

**For this task.** ONE PR to `develop`, READY, `Closes #5390`, branch `feature/cleat-5390-idle-tenant-polling`:

1. **Do the issue's ask:** skip a tenant's lease-reclaim, heartbeat-stats and defer-phase statements when it has no live lease in a state they could act on (or batch across tenants), and skip `GetDueSchedules` when the tenant has no enabled schedule due — or back an idle tenant off. Pick the approach from the code at your head; state why.
2. **Keep the semantics:** a busy tenant's leases are still reaped, stale-set shape still read, defer phases still expired, and due schedules still delivered within the same interval bounds as today. Say how the skip is proven safe (the predicate is a superset of what the statement would act on).
3. **Prove it:** a test (or benchmark) that counts the statements per tick for an idle tenant vs a tenant with a live lease / a due schedule — a counting wrapper over the store or a DB-side counter — with the before/after numbers; if a full N=100 worker measurement is feasible, run it and give the T7 statement rate, otherwise state UNMEASURED with the per-tenant statement count you did measure.
4. **Verify** (each command with its result line): targeted `engine` and `cmd/cleat-worker` tests; per-dialect runs with only that dialect's DSN for any store query you change (ephemeral containers, `-p 127.0.0.1::…`, one at a time, `docker rm -f -v` on every exit); the repo's tree-scanning guards; `gofmt -l`, `go vet ./...`, `go build ./...`; mutants where practical.
5. **Not in scope:** changing retention, compaction or lease timeouts; a new index or table (say why if one proves required); a redesign of the fairness rotation outside these loops.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #5390` on its own line; body: the approach and why, the per-tick statement counts before/after, each command with its result line, Deviations (or none), Not done; every claim carries READ, MEASURED or UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
