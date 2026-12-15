cleat#3552: design the tenant provisioning API — create tenants on demand and act for many tenants (round 3)

**Scope, first line: one design note, `docs/design/tenant-provisioning-api.md`. No code.**

## Why this task exists

Owner decision D44 (2026-10-28): each clew org becomes its own cleat tenant. clew-service must create tenants on demand and act on behalf of many tenants. cleat supports neither well today: a tenant is created only by `cleat-worker --create-tenant --org` on PostgreSQL; there is no API route or `cleatctl` command; tenant API keys (`cleat_sk_`) each resolve to one tenant; operator keys are the only cross-tenant credential; `backendkit.Client` holds one API key and one tenant. The 2026-09-15 decision stands: a grouping grants visibility, never access.

## What changed from the previous run (plan-review round 3 findings)

The previous run (`cleat-3552-tenant-api-design-2`; artifacts under `task_state/cleat-3552-tenant-api-design-2/artifacts/` and at `refs/clew/tasks/cleat-3552-tenant-api-design-2`: `plan.md` 1,358 lines / 138 KB, `review-plan-round1..3-*.md`, replies; tree at `b19cc225`) reached a plan_review impasse at round 3: one reviewer SHOULD_FIX x2 + 4 NITs ("No BLOCKER"); one reviewer BLOCKER + SHOULD_FIX x2. The plan has converged on the earlier rounds (guarded cancel route, adoption sequence, force-fail, recovery key, schedule routes, reservation release all hold); the plan this run writes must fix these remaining findings, not repeat them, and keep every resolved point:

1. **`AdoptRecoveryKey` retry fence (BLOCKER).** `plan.md:695-704,1151-1168`: a repeated adoption overwrites its own successful result. After one replica promotes the permanent replacement and retires the recovery key, a duplicate call with the same recovery input reloads the newer record, sees a different `Current`, and deliberately CASes the revoked recovery key back into `Current`; the CAS succeeds because it expects the version just read, so the tenant has a live permanent key the app no longer holds, and the recovery issuance guard refuses a replacement (`auth/tenant_recovery_key.go:106-113`). Scope each recovery input to an authorized predecessor record version or a durable recovery attempt, recognize completed adoption on retry, and preserve an advanced record on a superseded attempt. Add S4b cases for duplicate delivery after promotion and a CAS loser that reloads after the winner completes.
2. **Held-back replay scenario still in the doc-bound steps (SHOULD_FIX).** `plan.md:586-588`: `EnsureAndConfirm` step 3 ends by describing S3 case (7) in prose (step 0 falls through on a `401` and the replay is then keyless), while the writing rules (`plan.md:1293-1296`) say the doc omits that scenario and the `Retiring` recovery walk. Mark that sentence held back or cut it to "no `Current`, or a definitive failure -> `ErrTenantKeyLost`"; check all of Q3 for any other sentence pairing a `401` on `Retiring` with a replay.
3. **Deletion of a lost-key tenant (SHOULD_FIX).** `plan.md:834-881`: Phase A lists runs, cancels them (`cancel-guarded`) and disables schedules with the tenant key, so a tenant whose key is lost (`ErrTenantKeyLost`) cannot be drained by the helper. State the outcome: `DrainTenant` returns `ErrTenantKeyLost` and sends nothing; the app completes the admin recovery first or hands the tenant to the operator path. Add one S5 case (key lost -> no cancel, no suspend, no `DELETE`).
4. **Stale `assigned_to` lease on a suspended tenant (SHOULD_FIX, both reviewers).** `plan.md:911-955` treats every populated `assigned_to` as a live claim and leaves the suspended operator handoff waiting for zero, but a worker can die while holding a run after suspension, and the cross-tenant reaper uses `forEachOtherTenantStore` (`cmd/cleat-worker/setup.go:7287-7295`, `cmd/cleat-worker/rotating_claim.go:278-305`), which excludes suspended tenants (`engine/tenant_list.go:76-80,110-114`). Check lease freshness using the dialect's reclaim rules, give the operator an explicit bounded path for a stale claim (e.g. `resume` for reclaim before attempting the drain again; do not skip the row forever), and include a worker-death case in S5.
5. **Schedule restoration across retries (SHOULD_FIX).** `plan.md:839-846,957-960` leaves schedule restoration undefined across retries: after the helper disables part of the list and exits on a transient error, a retry enumerates only those still enabled; if the callback saves that reduced list, back-out leaves the schedules the first attempt disabled off. Specify a durable restoration list scoped to the drain attempt that survives retries and partial failures, and test abandoning a drain after a partial disable and a retry. Update the back-out summary to include restoring schedules.
6. **NITs to take or decline in writing:** define `ErrDrainUnsupported` as "at least one cancel was sent and every reply was unguarded" (not vacuously true when only internal runs remain, where S5 case (e) expects `ErrDrainBlocked{Internal: 1}`); say a worker without the scheduler plugin answers `GET /schedules` with the family-miss 404, meaning "no plugin schedules", not a drain failure; the ~600-650-line doc in 70 minutes is tight — apply the cut order first if Q5 and Q3 pass 350 lines together.

## For this task

Design, with the existing tree read and cited by `file:line` (the 2026-10-28 map in the issue is a starting point, not a fact — re-check it), the six questions the issue asks:

1. **Provisioning API.** An operator-only route (and a `cleatctl` command, plus a backendkit helper) that creates a tenant on PostgreSQL and SQL Server (multi-tenancy is not supported on MySQL, D41), with its roles and RLS context, idempotently. Name what moves out of the worker's existing `--create-tenant` path and what the request and response carry.
2. **Credentials so one app can act for N tenants.** Price options (a) mint a tenant API key at creation, returned once, stored encrypted per customer (the coordinator's lean), (b) operator act-as tenant X, (c) a scoped app credential limited to the tenants it created. State plainly where (b) and (c) conflict with the 2026-09-15 decision and name the one decision the owner must make; design key rotation and revocation for the default option.
3. **backendkit.** A per-tenant client constructor or pool so an app picks its client per customer; the API's shape.
4. **Per-tenant setup an app needs after creation:** a webhook (#3538), a library install (#3540), quotas. Decide whether creation accepts a template or the app makes follow-up calls, with the reason.
5. **Deletion.** `drop_tenant` through the API, operator-only: what happens to in-flight runs, and whether it is confirmation-gated and two-step.
6. **Fairness at scale.** The rotating claim polls at most 16 tenants per tick, unweighted. State whether that is acceptable for N in the hundreds, or what has to change; a measurement may come later and is not part of this task.

Also: the routes' auth and named error modes (a tenant name already taken, a non-operator caller, an unsupported dialect); the slices with dependencies and rough sizes; the owner decisions collected in one table.

Label what you read as READ, what you argue as UNMEASURED. Do not implement and run no containers.

## Acceptance

- Every "today" statement cites `file:line` in the current tree.
- Each of the six questions has a recommendation, not a menu.
- The slice table has no slice that is "and then finish".
- Docs only: `no-changelog: docs only`. `Refs #3552`.

CONTRACT.md is binding and wins where this file and it disagree.
