cleat#3552: design the tenant provisioning API — create tenants on demand and act for many tenants (round 7)

**Scope, first line: one design note, `docs/design/tenant-provisioning-api.md`. No code.**

## Why this task exists

Owner decision D44 (2026-10-28): each clew org becomes its own cleat tenant. clew-service must create tenants on demand and act on behalf of many tenants. cleat supports neither well today: a tenant is created only by `cleat-worker --create-tenant --org` on PostgreSQL; there is no API route or `cleatctl` command; tenant API keys (`cleat_sk_`) each resolve to one tenant; operator keys are the only cross-tenant credential; `backendkit.Client` holds one API key and one tenant. The 2026-09-15 decision stands: a grouping grants visibility, never access.

The previous run (`cleat-3552-tenant-api-design-6`; artifacts under `task_state/cleat-3552-tenant-api-design-6/artifacts/` and at `refs/clew/tasks/cleat-3552-tenant-api-design-6`, commit `1f6a3871babf`: `plan.md`, implementation `docs/design/tenant-provisioning-api.md` 2,609 lines, `review-plan-*` and `review-impl-round1..3-*.md` and replies; tree at `1f85b189`) passed plan_review but reached an implementation-review impasse at round 3: reviewer 1 PASS with 1 SHOULD_FIX + 3 NITs; reviewer 2 BLOCKER x2 + SHOULD_FIX x2. Read the CONTRACT's new **Contract revision (round 6)** first. The note starts from the -6 implementation and must fix these findings, not repeat them:

1. **Guarded restore `501` with `SettledGen == 0` can mark `restored` over a still-disabled schedule (BLOCKER).** Reviewer finding, verbatim: "[BLOCKER] `docs/design/tenant-provisioning-api.md:1038–1047,1561–1563,2073–2080` treats a guarded restore `501` with `SettledGen == 0` as proof that no disable took effect. The existing lost-reply case at lines 2446–2451 explicitly produces that same record after a committed disable. If both restore passes then hit a worker that returns guarded `501`, back-out can write `restored` while a customer schedule remains disabled and retire the record needed to recover it. A `501` describes the request that returned it. Require durable proof that every prior disable attempt for the reference was refused before a write, or keep the reference unsettled. Extend (o9) with a committed disable, a lost reply or crash before acknowledgment, and guarded `501` on restore. Assert that the record remains `restoring` and retains the reference." Per the Contract revision: do not infer "never disabled" from `SettledGen == 0`; either require uniform wiring across the deployment and say what a differently wired worker does, or restrict `NotDisabled` to references with durable proof every prior disable attempt was refused, or keep unsettled; extend (o9) accordingly.
2. **Delayed acknowledgment can settle a generation after rediscovery of an enabled replacement (BLOCKER).** Reviewer finding, verbatim: "[BLOCKER] `docs/design/tenant-provisioning-api.md:939–950,963–972,2452–2459` advances the generation only after acknowledgment. If a disable returns guarded `404` and its acknowledgment is delayed, a newly created enabled core schedule with the same name can appear in another attempt's listing while the reference is still pending. Its add preserves the generation. If its new disable fails to reach the server, the delayed `404` can settle the same generation and let Phase A start with the known replacement schedule still enabled. Bind acknowledgment to the latest enabled observation or serialize observation and acknowledgment with equivalent guarantees. Extend (o10) to cover rediscovery before the earlier acknowledgment is recorded." Per the Contract revision: bind acknowledgment to the latest enabled observation or serialize observation and acknowledgment equivalently; extend (o10).
3. **Owner decisions must be a table (SHOULD_FIX, reviewer 2).** Finding: `docs/design/tenant-provisioning-api.md:1736–1777` presents owner decisions as prose; put them and the recommendations in the single table TASK.md requests; the PR body carries the owner-decision table and slice table.
4. **Apply the agreed cut order (SHOULD_FIX, reviewer 2; NIT reviewer 1).** Finding: the note is 2,609 lines and still carries full case narratives though the accepted plan (`artifacts/plan.md:2047–2065`) calls for short case clauses with mutations, aiming roughly 600–650 lines for the case section. Apply the agreed cut order while retaining every normative guard, case name and mutation; record any remaining deviation in the PR body.
5. **NITs to take or decline in writing:** reflow over-long lines that mix new text into wrapped prose (`:912-913`, `:964-965`, `:1038-1041`); say whether `Saved []ScheduleRef` and `Gens` are the same set (one list or a sentence).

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
