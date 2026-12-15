cleat#3552: design the tenant provisioning API — create tenants on demand and act for many tenants (round 9)

**Scope, first line: one design note, `docs/design/tenant-provisioning-api.md`. No code.**

## Why this task exists

Owner decision D44 (2026-10-28): each clew org becomes its own cleat tenant. clew-service must create tenants on demand and act on behalf of many tenants. cleat supports neither well today: a tenant is created only by `cleat-worker --create-tenant --org` on PostgreSQL; there is no API route or `cleatctl` command; tenant API keys (`cleat_sk_`) each resolve to one tenant; operator keys are the only cross-tenant credential; `backendkit.Client` holds one API key and one tenant. The 2026-09-15 decision stands: a grouping grants visibility, never access.

The previous run (`cleat-3552-tenant-api-design-8`; artifacts under `task_state/cleat-3552-tenant-api-design-8/artifacts/` and at `refs/clew/tasks/cleat-3552-tenant-api-design-8`: `plan.md` 120 KB, `review-plan-round1..3-*.md`, replies; tree at `6e34bcc9`) reached a plan_review impasse at round 3: reviewer 1 PASS with 2 SHOULD_FIX + 4 NITs; reviewer 2 BLOCKER + SHOULD_FIX. Read the CONTRACT's new **Contract revision (round 8)** first. The plan starts from revision 6 and must fix these findings, not repeat them:

1. **Legacy pre-registry sharded workers can still fire while a new worker marks its listing authoritative (BLOCKER).** Reviewer finding, verbatim: "[BLOCKER] `artifacts/plan.md:668–670, 726–731, 1098–1110` allows authoritative replies during a mixed-version deployment with a released, pre-registry sharded worker. An unsharded new worker on shard A can see an empty registry and empty local schedules while the old worker already polls shard B, where an enabled schedule remains. Replication at create does not guarantee identical copies: `engine/sharded_store.go:394–404,1400–1405` applies enable changes shard by shard and returns on the first error, and `:1407–1425` reads due schedules across shards. The upgrade note in D-I does not change the header predicate, so both replies can be authoritative and Phase A can cancel despite incomplete coverage under CONTRACT.md:10. Make S5 release or guarded admission contingent on a mechanism that excludes these legacy workers, or withhold the marker where that exclusion cannot be established. Add a mixed-version case with an empty registry, a schedule already enabled on B, and zero authoritative headers and cancels." Per the Contract revision.
2. **Rollout cost understated: S5r permanently marks shard databases (SHOULD_FIX, reviewer 2).** Finding: `artifacts/plan.md:642–644, 739–748, 1085–1090` ties permanent loss of guarded admission to the future `--plugin-db` release, but S5r itself permanently marks every shard touched by a registry-aware sharded worker, including a database later used unsharded; state that cost in Q5 step 1, `UnguardedListings` and D-H separately from the later `--plugin-db` cost.
3. **Coverage read handle and role (SHOULD_FIX, reviewer 1).** Finding: §4.2's coverage function never says which DB handle `ScheduleCoverage` reads `admin.schedule_backends` through, and the §4.4a/§4.4b positive controls do not say which role runs them. A read error means "never mark", so a handle/role that cannot see `admin` fails closed permanently, and a superuser test stays green. Name the handle (the one the capability record and `admin.workers` use) and require both positive controls under the worker's runtime role.
4. **Sharded startup `exit 1` narrowing on released topology (SHOULD_FIX, reviewer 1).** Finding: the registry adds a startup `exit 1` for a sharded worker started on shards without the new core migration, a narrowing on deployments that never use guarded drain. Either add it to D-I's question (upgrade order: apply core migrations to every shard before any new sharded worker starts) with its recommendation, or say why the worker may log and withhold the header instead of exiting.
5. **NITs to take or decline in writing:** say the S5r mutation (c2) leg sets the stale row's age past the window; reword the coverage sentence to "and the EXISTS returned false"; repeat the provenance note at the top of §4.4 so parentheticals like "(contract round 7, item 2)" are stripped on copy; leave the uncut-size/cut-first note.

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
