cleat#3552: design the tenant provisioning API — create tenants on demand and act for many tenants (round 15)

**Scope, first line: one design note, `docs/design/tenant-provisioning-api.md`. No code.**

## Why this task exists

Owner decision D44 (2026-10-28): each clew org becomes its own cleat tenant. clew-service must create tenants on demand and act on behalf of many tenants. cleat supports neither well today: a tenant is created only by `cleat-worker --create-tenant --org` on PostgreSQL; there is no API route or `cleatctl` command; tenant API keys (`cleat_sk_`) each resolve to one tenant; operator keys are the only cross-tenant credential; `backendkit.Client` holds one API key and one tenant. The 2026-09-15 decision stands: a grouping grants visibility, never access.

The previous run (`cleat-3552-tenant-api-design-14`; artifacts under `task_state/cleat-3552-tenant-api-design-14/artifacts/` and at `refs/clew/tasks/cleat-3552-tenant-api-design-14`: `plan.md` 380 KB, `review-plan-round1..3-*.md`, replies; tree at `6e34bcc9`) reached a plan_review impasse at round 3: reviewer 1 PASS with 1 SHOULD_FIX + 3 NITs; reviewer 2 BLOCKER x2. Read the CONTRACT's new **Contract revision (round 14)** first. The plan starts from revision 20 and must fix these findings, not repeat them; revise only the named places and do not expand unrelated sections:

1. **SQL Server S5t release can delete the tombstone over surviving audit rows (BLOCKER).** Reviewer finding, verbatim: "[BLOCKER] `artifacts/plan.md:2491–2515, 2535–2546` — The SQL Server S5t release can delete the tombstone over existing audit rows. After inventory, use the SQL Server table swap already specified in (k10)(vi) at lines 2271–2284, with an empty staging `audit_events` and a committed event in the original. The pin holds whichever object the name points to when the pin runs. S5k catches that substitution by comparing the pinned name's object ID against the original inventory in (7b), but S5t deletes the tombstone after the zero counts without that check. Once the release commits, the original name can be restored and a replacement tenant can read the old event. Require the release to re-inventory the pinned SQL Server relations before deleting the tombstone and refuse on any identity or set mismatch. Extend (t2) to SQL Server and make removing that check yield the erroneous release. UNMEASURED." Per the Contract revision.
2. **Manual disposal authorizes deletion by count alone, skips relation binding (BLOCKER).** Reviewer finding, verbatim: "[BLOCKER] `artifacts/plan.md:1329–1342, 1380–1384, 2518–2521, 2551–2553` — The manual disposal authorizes deletion from the export by count alone and explicitly skips relation binding, while the slice row says the opposite. A PostgreSQL schema swap after export can make the disposal's unqualified statements reach a staging pair with the same counts and different events. The recount succeeds and the transaction deletes events absent from the kept export. A later release refusal cannot recover them. The full-stop procedure can also release the reservation directly in the disposal transaction, bypassing the route's guard. Require the procedure to record the exported relation identities, bind its locked reads and deletes to them, and verify the final inventory before any direct tombstone removal. Add a same-count substitution case asserting rollback, survival of both sets of events, and retention of the tombstone. UNMEASURED." Per the Contract revision.
3. **S5t SQL Server binding half has no leg/mutation (SHOULD_FIX, reviewer 1).** Finding: S5t on SQL Server relies on the ensure-side `SELECT 1 … WITH (UPDLOCK, HOLDLOCK)` read with no `INSERT` and S5k (3)'s pin before each `audit_events` count; (t2)/(t-m3) PG-only, (t1) renames nothing, (k14) drives drop not release; removing either hint turns nothing red. Add one SQL Server leg beside (t1) (release on id with no head and rows; second connection's append waits then commits after release; or rename attempt held by lock) and a mutation removing the hints; or state plainly in S5t and §7's UNMEASURED list that the SQL Server half is argued only with no test.
4. **NITs to take or decline in writing:** note that the plugin's RLS policies reference no other relation (or leave the `comparison_identity` clause); add `afterReleaseInventory` beside S5t's seam list; keep UNMEASURED labels on cut/schedule estimates in the PR body.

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
