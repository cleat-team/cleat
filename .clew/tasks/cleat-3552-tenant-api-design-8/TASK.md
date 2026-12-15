cleat#3552: design the tenant provisioning API — create tenants on demand and act for many tenants (round 8)

**Scope, first line: one design note, `docs/design/tenant-provisioning-api.md`. No code.**

## Why this task exists

Owner decision D44 (2026-10-28): each clew org becomes its own cleat tenant. clew-service must create tenants on demand and act on behalf of many tenants. cleat supports neither well today: a tenant is created only by `cleat-worker --create-tenant --org` on PostgreSQL; there is no API route or `cleatctl` command; tenant API keys (`cleat_sk_`) each resolve to one tenant; operator keys are the only cross-tenant credential; `backendkit.Client` holds one API key and one tenant. The 2026-09-15 decision stands: a grouping grants visibility, never access.

The previous run (`cleat-3552-tenant-api-design-7`; artifacts under `task_state/cleat-3552-tenant-api-design-7/artifacts/` and at `refs/clew/tasks/cleat-3552-tenant-api-design-7`: `plan.md` 50 KB, `review-plan-round1..3-*.md`, replies; tree at `1f85b189`) reached a plan_review impasse at round 3: reviewer 1 PASS with 3 SHOULD_FIX + 3 NITs; reviewer 2 BLOCKER x2 + SHOULD_FIX. Read the CONTRACT's new **Contract revision (round 7)** first. The plan starts from revision 3 and must fix these findings, not repeat them:

1. **Manual repair can touch a replacement tenant (BLOCKER).** Reviewer finding, verbatim: "[BLOCKER] `artifacts/plan.md:205–215` prescribes an unguarded manual enable after a separate `drop-plan` incarnation check. The check can return I1, then I1 can be dropped and the ID reused before the enable executes. The core enable takes a schedule name and scoped store, with no incarnation comparison (`cmd/cleat-worker/server.go:3235–3241`), so the check does not preserve the round-5 zero-writes-to-I2 requirement. Remove the unsafe repair instruction or require an enforced incarnation guard that covers the entire write, including retries. Add a repair case that replaces I1 after the check and asserts zero writes to I2." Per the Contract revision.
2. **Guarded listing marker does not prove complete coverage (BLOCKER).** Reviewer finding, verbatim: "[BLOCKER] `artifacts/plan.md:381–396,452–462` treats a worker-local guarded-write capability as proof that the listing covers every active schedule backend and returned every row. In the mixed topology the plan contemplates, a marked worker can list an empty engine database while another worker uses a distinct plugin database holding an enabled schedule (`cmd/cleat-worker/main.go:1855` and `cmd/cleat-worker/server.go:3796`). Even on a co-located worker, the current plugin list skips scan failures and returns 200 without checking the iteration error (`plugins/scheduler/routes.go:163–178`). Either case can let Phase A cancel with a schedule that was enabled before the admitting list. Require evidence of complete coverage across active backends and set the marker only after successful full enumeration. Add cases for a marked worker with a second active plugin database and for a partial enumeration that would otherwise look empty. Both must yield zero cancels." Also reviewer 1: `handleList` skips a row it cannot scan (`continue`); answer `500` on scan error with a leg (no header-bearing 200, zero cancels) and a mutation restoring `continue`, or label the gap UNMEASURED beside the header rule.
3. **Real cost of rule 2(b) (SHOULD_FIX, reviewer 1).** Clause (b) needs both listings authoritative; sharded core list and `--plugin-db` plugin list are non-authoritative, so Phase A can never start for any tenant, including one with no schedules. State the real cost in Q5 step 1 and `UnguardedListings`; decide whether the narrowing is a new row in the owner-decision table ("No new owner decision arises" is not established); name the route those deployments use instead (the plain `DELETE`, still reachable, and its guarantee).
4. **Operator repair has no credential (SHOULD_FIX, reviewer 1).** `POST /api/schedules/{name}/enable` is `auth: authTenant` and the plugin `PUT` is a tenant route; there is no general operator act-as. Say whether the repair is the app's own operator using the tenant key from the app's `KeyStore` (and what a lost key does: the recovery route of step 5, incarnation-bound), or it silently relies on act-as; add the key to the repair's first step.
5. **Unchecked present-day claim at cutoff (SHOULD_FIX, reviewer 2).** A ready PR may not retain an unchecked present-day claim; list it as Not done does not satisfy the citation acceptance criterion. Rewrite/remove any surviving unsupported claim before READY, or report the deliverable incomplete if required.
6. **NITs to take or decline in writing:** on a uniform `501` topology say what the app does to abandon such a drain for good (it owns its store, state is its own) so the permanent restoring record's cost is bounded; remove plan-revision history from public PR wording; say which of steps 3/5 is dropped first if both run long (the cut; doc must still hold F1 and F2 in full).

The round-4 and earlier resolutions remain binding: stable tenant incarnation binding and ID-reuse prevention while an unfenced authorization can execute; one dropped-result path for 404 during the wait and on resume with (o7)/clock-only (o9); explicit route check order lock → clock/deadline (expired) → fence present → fence equal → unsettled with expired-and-fenceless (o6g)/S5d(h); bounded step 4 with named error leaving `restoring`; whole-span redaction and earlier findings; guarded cancel route, adoption sequence with `AdoptRecoveryKey` retry fence, force-fail, recovery key, schedule routes with durable restoration list across retries, reservation release, lost-key tenant deletion outcome, stale `assigned_to` bounded reclaim path, held-back replay scenario; back-out backward-clock bound/wait or server-side fence with S5(o6)/(o7); start-after-count cancel/suspend tenant-row lock serialization; `suspend-drained` in the provision allow-list with positive gate test + mutation; Phase A `409 tenant_suspended` reply behavior.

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
