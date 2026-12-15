cleat#3552: design the tenant provisioning API — create tenants on demand and act for many tenants (round 14)

**Scope, first line: one design note, `docs/design/tenant-provisioning-api.md`. No code.**

## Why this task exists

Owner decision D44 (2026-10-28): each clew org becomes its own cleat tenant. clew-service must create tenants on demand and act on behalf of many tenants. cleat supports neither well today: a tenant is created only by `cleat-worker --create-tenant --org` on PostgreSQL; there is no API route or `cleatctl` command; tenant API keys (`cleat_sk_`) each resolve to one tenant; operator keys are the only cross-tenant credential; `backendkit.Client` holds one API key and one tenant. The 2026-09-15 decision stands: a grouping grants visibility, never access.

The previous run (`cleat-3552-tenant-api-design-13`; artifacts under `task_state/cleat-3552-tenant-api-design-13/artifacts/` and at `refs/clew/tasks/cleat-3552-tenant-api-design-13`: `plan.md` 307 KB, `review-plan-round1..3-*.md`, replies; tree at `6e34bcc9`) reached a plan_review impasse at round 3: reviewer 1 PASS with 2 SHOULD_FIX + 3 NITs; reviewer 2 BLOCKER + SHOULD_FIX. Read the CONTRACT's new **Contract revision (round 13)** first. The plan starts from revision 17 and must fix these findings, not repeat them:

1. **PostgreSQL audit count can read a staging table while deletion uses the original (BLOCKER).** Reviewer finding, verbatim: "[BLOCKER] artifacts/plan.md:1851–1878, 1885–1905, 1998–2009. S5k now checks which PostgreSQL relations the routine deleted from, but it never checks which event relation supplied the count in step (3). Use the plan's own (k6) fixture: original s1 has the expected head and one extra, unexported event at seq 43. Keep a staging copy with the expected event count. After (2) locks the original heads, rebind s1 to the staging schema for (3), then restore the names before the routine runs. The count reads the staging table with AccessShareLock and the head is still the original one. The routine deletes the original table's rows, including seq 43 (READ migrations/postgres/024_a_retention_sweep_leaves_a_cutoff_record.sql:172–195). The staging read is invisible to (7a)'s RowExclusiveLock filter, and the restored names pass (7b). The transaction can return matched after deleting an unexported event. This interleaving is UNMEASURED. Bind the comparison statements, including empty reads, to the relation identities used for deletion, or exclude namespace changes across both operations. Extend (k10) to substitute the count source and restore the names before deletion, then assert refusal and survival of seq 43." Per the Contract revision.
2. **Cancellation call is not proof the blocked transaction ended (SHOULD_FIX, reviewer 2).** Finding: `plan.md:1479–1486` lets a recorded `pg_cancel_backend` substitute for observed end; a session can recover at a savepoint and commit later after re-inventory missed its changes. Require observed transaction end after cancellation, or terminate the session and observe exit, before re-inventory.
3. **S5k subset rule leaves the "compared relation routine did not reach" rename/reversal open (SHOULD_FIX, reviewer 1).** Finding: `plan.md:1887-1900` — rename `s2` away before the routine (registry loop skips missing name), restore before (7b); (7a) passes subset of locked oids, (7b) re-reads same names, drop commits 200 matched while `s2.audit_events` rows survive. Require (7a) every compared `audit_events` oid among locked relations (DELETE takes RowExclusiveLock even with no rows), and for heads either read reach from `pg_stat_xact_user_tables.n_tup_del` or state heads-only rename/reversal undetected; add leg beside (k10)(v) (rename `s2` away beforeDropDelete, back afterDropRoutine; expect 409 audit_moved, phase post_delete_identity, `s2` rows present, no tombstone) and mutation reverting include rule red.
4. **Schedule/cut (SHOULD_FIX, reviewer 1).** Plan leaves four minutes, expects a draft while CONTRACT asks READY; revision 17 adds ~104 lines §2.10 and 49 S5k; case section ~981 lines vs 600–650 target. State which revision additions are cut first if step 6 not done by minute 98, or cut the case section to target before splicing, per contract rounds 6/9.
5. **NITs to take or decline in writing:** 5a(viii) waiter list read then COMMIT — re-read immediately before COMMIT and say the window is not zero, or add a final re-inventory after a fixed interval; (k10)(iv)/(v) cleanup restores fixture names by content; 5a(vii) state why the `relname IN ('audit_events','audit_chain_heads')` filter is safe (locked table cannot be renamed before commit).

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
