cleat#3552: design the tenant provisioning API — create tenants on demand and act for many tenants (round 11)

**Scope, first line: one design note, `docs/design/tenant-provisioning-api.md`. No code.**

## Why this task exists

Owner decision D44 (2026-10-28): each clew org becomes its own cleat tenant. clew-service must create tenants on demand and act on behalf of many tenants. cleat supports neither well today: a tenant is created only by `cleat-worker --create-tenant --org` on PostgreSQL; there is no API route or `cleatctl` command; tenant API keys (`cleat_sk_`) each resolve to one tenant; operator keys are the only cross-tenant credential; `backendkit.Client` holds one API key and one tenant. The 2026-09-15 decision stands: a grouping grants visibility, never access.

The previous run (`cleat-3552-tenant-api-design-10`; artifacts under `task_state/cleat-3552-tenant-api-design-10/artifacts/` and at `refs/clew/tasks/cleat-3552-tenant-api-design-10`: `plan.md` 77 KB, `review-plan-round1..3-*.md`, replies; tree at `6e34bcc9`) reached a plan_review impasse at round 3: reviewer 1 PASS with 2 SHOULD_FIX + 4 NITs; reviewer 2 BLOCKER + SHOULD_FIX. Read the CONTRACT's new **Contract revision (round 10)** first. The plan starts from revision 10 and must fix these findings, not repeat them:

1. **Local validator cannot establish fleet-wide co-location (BLOCKER).** Reviewer finding, verbatim: "[BLOCKER] artifacts/plan.md:373–397, :451–460 and :288–293 still let a listing worker infer deployment-wide co-location from its own validator. READ `cmd/cleat-worker/plugin_db.go:15–31` validates one process's flags. The repository history establishes how the inspected binaries behave, but the proposed predicate never establishes that those are the binaries serving the deployment. In a mixed fleet, the inspected worker still marks an empty listing while an unverified peer can hold an enabled schedule in a backend the listing missed. The new test sends the list request to the peer that fails the self-check, so it misses the case where the inspected worker serves both listing legs and admits cancels and suspension. D-H then incorrectly treats that admission as proof of co-location for deletion. Require enforced fleet-wide coverage before emitting the marker, or withhold it wherever coverage cannot be established. Exercise the inspected listing worker alongside the unverified peer and require zero authoritative headers and zero cancels. End-to-end behavior is UNMEASURED." Per the Contract revision.
2. **Scope resolution on the registry clauses (SHOULD_FIX, reviewer 2).** Finding: `artifacts/plan.md:468–498, :834–850` treats CONTRACT.md:17–19 registry clauses as superseded and permits READY while coordinator clarification is pending. Per Contract revision round 10, the registry requirements remain binding: carry them into the design (ScheduleCoverage handle/role, S5r rollout cost, sharded startup migration behavior), or state precisely why withholding replaces each with equal-strength guarantee; no READY with pending clarification.
3. **Mutation (c8) cannot go red with the hard-coded validator (SHOULD_FIX, reviewer 1).** Finding: `refusesSeparatePluginDBOnMSSQL` hard-codes `validatePluginDatabase("mssql", "", "postgres://...", ...)`; the real validator refuses by driver at `plugin_db.go:20-22` before the URL, so `errors.Is` and mutated `err != nil` both return true and the postgres known-positive cannot run. Give the design an injectable validator or driver so the stand-in validator and postgres known-positive exist; name the stand-in (c8) uses.
4. **Use auditing agents or enough blind plants (SHOULD_FIX, reviewer 1).** Finding: §2.2/§3.3 3b run verification on `Explore` agents, which locate from excerpts and do not audit. Use `general-purpose` agents for 3b and cite regions (or explain why Explore is adequate and place at least three row plants across each region: start, middle, end).
5. **NITs to take or decline in writing:** widen the fleet-boundary history check (`git log --all -S'plugin-db' -- cmd/cleat-worker` and `git grep` over every tag under `cmd/`; say which refs searched); say in the doc the runtime conjunct is true by construction and the guard test (S5e fleet-boundary) is the real control; add §1.6e legs and moved sentences to the implementer-read list; feasibility UNMEASURED.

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
