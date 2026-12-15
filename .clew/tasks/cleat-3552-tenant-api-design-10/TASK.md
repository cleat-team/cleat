cleat#3552: design the tenant provisioning API — create tenants on demand and act for many tenants (round 10)

**Scope, first line: one design note, `docs/design/tenant-provisioning-api.md`. No code.**

## Why this task exists

Owner decision D44 (2026-10-28): each clew org becomes its own cleat tenant. clew-service must create tenants on demand and act on behalf of many tenants. cleat supports neither well today: a tenant is created only by `cleat-worker --create-tenant --org` on PostgreSQL; there is no API route or `cleatctl` command; tenant API keys (`cleat_sk_`) each resolve to one tenant; operator keys are the only cross-tenant credential; `backendkit.Client` holds one API key and one tenant. The 2026-09-15 decision stands: a grouping grants visibility, never access.

The previous run (`cleat-3552-tenant-api-design-9`; artifacts under `task_state/cleat-3552-tenant-api-design-9/artifacts/` and at `refs/clew/tasks/cleat-3552-tenant-api-design-9`, commit `b2f22f208c559590a48b480b458795267c4c8337`: `plan.md`, implementation `docs/design/tenant-provisioning-api.md`, `review-plan-*` and `review-impl-round1..3-*.md` and replies; tree at `6e34bcc9`) passed plan review and reached an implementation-review impasse at round 3: reviewer 1 PASS with 2 NITs; reviewer 2 BLOCKER + SHOULD_FIX x2. Read the CONTRACT's new **Contract revision (round 9)** first. The note starts from the -9 implementation and must fix these findings, not repeat them:

1. **Plain-DELETE instructions still lack the co-location precondition (BLOCKER).** Reviewer finding, verbatim: "[BLOCKER] docs/design/tenant-provisioning-api.md:1270–1274 and :2050 still prescribe the destructive fallback without requiring co-location in every operator instruction. The numbered procedure is introduced as what the unsharded deployments use and gives the DELETE steps without the condition. D-H independently sends “every plugin-less build on an unsharded store” to the same procedure. A worker missing the scheduler plugin can still point at a separate PostgreSQL plugin database with tenant rows. READ: cmd/cleat-worker/plugin_db.go:15–38 validates the database flags without a scheduler-plugin condition, cmd/cleat-worker/server.go:3796–3801 selects the separate handle, and auth/tenant_drop.go:243 executes the drop in the engine transaction. The warning at :1312–1325 correctly explains that a successful delete can record a tombstone while leaving plugin data. Put the co-location requirement before the numbered steps and apply it to both classes of worker in D-H. End-to-end behavior is UNMEASURED." Per the Contract revision.
2. **Citation audit gate is not applied (SHOULD_FIX).** Finding: `docs/design/tenant-provisioning-api.md:3099–3102` records the audit incomplete then asks readers to re-derive; CONTRACT round 7 requires unchecked present-day claims verified, narrowed or removed before READY, or report the deliverable incomplete if a required claim cannot be verified. Apply the gate and reflect the result in the PR body.
3. **Case-section cut still deferred (SHOULD_FIX).** Finding: `docs/design/tenant-provisioning-api.md:2061–3061` still retains the uncut case section (~1,000 lines against 600–650). Apply plan §6.2 while retaining every normative guard, named case, leg and mutation; record resulting size and residual deviation in the PR body (and the citation-audit UNMEASURED sentence in the PR body).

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
