cleat#3552 S9: state the creator's-replay recovery condition in the admin API docs (owner D-B)

## Why this task exists

Owner decision **D-B** (recorded on cleat#3552, 2026-12-17): **ACCEPT the creator's replay as a recovery path.** Operators may rely on it — a replay by the creator issues a key whenever the tenant holds no live confirmed key, audited on the tenant's chain as `key_issued`. No rule change, so slice S8 is **not** built. The design's S9 (`docs/design/tenant-provisioning-api.md` §10) names the stale prose to rewrite after D-B: the "open question" line in `docs/operations/admin-api.md` and the replay sentence. The design's line refs (`admin-api.md:291-292` and `:101-102`) are stale against current develop: the open-question sentence is at `docs/operations/admin-api.md:314-315` ("Whether a service that created a tenant may recover it is an open question for the owner, not a gap.") and the replay paragraphs are at `:117-125` and the result table at `:127-138`.

This task is the docs-only S9 follow-up for D-B ("accept").

## For this task

Read cleat#3552 (the owner-decision comment), `docs/design/tenant-provisioning-api.md` (Q2's replay condition and access-property paragraph, the D-B row in the decisions table, and §10's S9 row), and `docs/operations/admin-api.md` before planning.

Then rewrite the published doc (and the design's provisional wording) to state the accepted condition:
- `docs/operations/admin-api.md`, the create/replay paragraphs (:117-125) and its result table: state the replay rule as the accepted recovery condition — a replay by the same principal (the creator) issues a fresh provisional key whenever the tenant holds no **live** confirmed key (live = not disabled, not expired), and audits it on the tenant's chain as `key_issued`; with a live confirmed key a replay returns `200` with the tenant and no key; another principal's tenant or an offline-created tenant is `409 tenant_exists` / cannot be replayed.
- `docs/operations/admin-api.md`, "Recovering a tenant that has locked itself out" (:304-315): replace the open-question sentence at :314-315 with the decision — the creator's replay is a supported recovery path under that condition (D-B, accepted 2026-12-17); the admin-scoped `recovery-key` route remains the admin path and a provision-scoped key is still refused `403` there.
- `docs/design/tenant-provisioning-api.md`: update the D-B cross-references that still read as undecided (Q2 "Whether operators may rely on a replay as a recovery path is D-B; until it is decided no operator procedure is built on it"; "D-B is where the condition is narrowed"; "D-B decides how far the condition is relied on"; §10 S9 and the S8 row) to record the 2026-12-17 ACCEPT decision and that S8 is not built. Keep the decision table's history intact — add the dated decision, do not rewrite what the question was.
- **Not:** S8 (not built, no code), the other S9 stale-prose items (D-I already filed as #5116, the D-J issue, the `auth/operator_scope.go:136-139` comment, the `cmd/cleatctl/droptenant.go:20-37` header), the policy-bounds section, any Go code or tests.

Files: `docs/operations/admin-api.md`, `docs/design/tenant-provisioning-api.md`, `changelog.d/3552-s9-*.md`. Nothing else without a recorded deviation.

## Acceptance

- `Refs #3552` on its own line; `Closes nothing.`; READY PR; body with summary, verification (grep evidence that the open-question/undecided D-B wording is gone and the replay condition is stated in `admin-api.md`, plus the repo's doc-consistency checks), Deviations (or none), Not done.
- Docs-only change: LIGHT gate (one read, one CLEAN). CONTRACT.md is binding.
