cleat#3552: design the tenant provisioning API — create tenants on demand and act for many tenants (round 2)

**Scope, first line: one design note, `docs/design/tenant-provisioning-api.md`. No code.**

## Why this task exists

Owner decision D44 (2026-10-28): each clew org becomes its own cleat tenant. clew-service must create tenants on demand and act on behalf of many tenants. cleat supports neither well today: a tenant is created only by `cleat-worker --create-tenant --org` on PostgreSQL; there is no API route or `cleatctl` command; tenant API keys (`cleat_sk_`) each resolve to one tenant; operator keys are the only cross-tenant credential; `backendkit.Client` holds one API key and one tenant. The 2026-09-15 decision stands: a grouping grants visibility, never access.

## What changed from the previous run (plan-review round 3 findings)

The previous run (`cleat-3552-tenant-api-design`; artifacts under `task_state/cleat-3552-tenant-api-design/artifacts/` and at `refs/clew/tasks/cleat-3552-tenant-api-design`: `plan.md` 54 KB, `review-plan-round1..3-*.md`, replies; tree at `199f0636`) reached a plan_review impasse at round 3: one reviewer SHOULD_FIX + 4 NITs, one reviewer BLOCKER x2 + SHOULD_FIX. Its plan is the starting point; the plan this run writes must fix these findings, not repeat them, and keep what round 3 resolved (version CAS fencing, keyless-replay authenticated read, creator replay and the D-A/D-B policy choice, deletion preview/suspend/resume, claims-per-visit fairness, Q6 arithmetic and citations):

1. **Stale rotation holder revoking a successor's key (BLOCKER).** The intent protocol's cleanup lets an expired holder revoke a key a successor just published: X acquires an intent and pauses before listing keys; Y takes over, mints B, verifies it and promotes B while A is still live awaiting retirement; X resumes with its old snapshot, lists with A, and treats B's different intent ID as an orphan. The server permits the revoke while A is live (`auth/tenant_keys.go:339-362`), leaving the app's Current set to revoked B. Restrict cleanup to candidates provably abandoned across takeover — for example monotonically ordered intent generations, with cleanup limited to earlier generations whose keys were never published or were explicitly abandoned. A lease recheck immediately before DELETE alone leaves the race. Add this stale-cleaner case to S4.
2. **Lost-key recovery blocked by `Retiring` (BLOCKER).** After a rotation crashes between promotion and retirement, an operator follows the documented lost-key recovery and revokes the live keys; then `EnsureAndConfirm` first tries to finish retirement using the revoked `Current`, and the 401 exits before creator replay, although the server is ready to issue a replacement (`auth/tenant_provision.go:421-437`). Let the recovery path reach replay after a definitive credential failure, and conditionally replace the stale record when replay actually returns a key; when replay is keyless, keep the existing stored-key verification. Add an S3 case for recovery after a crash between promotion and retirement.
3. **Listing cap and live-key cap (SHOULD_FIX).** `GET /api/keys` returns at most `maxListedTenantKeys = 200` rows newest first and revoked/expired keys stay as history (`auth/tenant_keys.go:32-36`, the list statements at `:159`, `:169`, `:179`), so a tenant with more than 200 newer rows lists without its live `Current`: the plan's "absent is a definite failure" turns a healthy key into `ErrTenantKeyLost` and the same truncation hides an old orphan from step-3 cleanup. A tenant holds at most `MaxLiveTenantKeys = 25` and a mint at the cap is `ErrKeyLimit` (`auth/tenant_keys.go:28-30`, `:223-225`; route 409, `api_keys.go:219-221`): `RotateKey` needs a free slot for B while A is live, and an unrevoked orphan occupies one. Require in the doc and in S3/S4's done-when: (1) treat a listing that returns the cap (200 rows) as ambiguous, not absent, or confirm `Current` with a call independent of the listing (any authenticated 200 shows the key is live; the listing is then needed only for the `provisional` bit); (2) name `ErrKeyLimit` handling in `RotateKey`, with a failure that names the cause; (3) add an S4 case with 200+ history rows and one with 25 live keys.
4. **Blocked-drain outcome for internal runs (SHOULD_FIX).** The deletion flow tells the app to cancel each unsettled run, but drop-plan counts internal nonterminal runs too (`internal/tenantdrop/plan.go:48-58`) and the tenant cancel handler refuses internal runs (`cmd/cleat-worker/server.go:2021-2026`). Describe the blocked-drain outcome and the operator escalation when the count stays positive after tenant-visible work is exhausted; specify which cancellation mode the app uses and keep polling for settlement (even preemptive cancellation can leave defers running, `cleat/backendkit/client.go:684-699`).
5. **NITs to take or decline in writing:** step-3 cleanup considers only keys whose status is active (or provisional-live) — the listing includes every revoked key carrying an old intent id, or each rotation sends up to 200 needless revokes; give a default rotation lease length (a small multiple of the verify timeout), configurable, and say replicas compare `Expires` with their own clocks; say step 6 clears `Rotation` without the intent safely because the clearing CAS expects the loaded version; the doc recommends the CAS record and any app-side lock alternative must still use the version CAS for `EnsureAndConfirm` (the handshake race is between replicas).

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
