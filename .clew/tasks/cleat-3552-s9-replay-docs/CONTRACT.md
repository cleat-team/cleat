# Contract: cleat#3552 S9 — state the creator's-replay recovery condition in the admin API docs (owner D-B)

The base is current `develop`. The PR targets `develop`. Read cleat#3552 (owner-decision comment D-B: ACCEPT replay as a recovery path; no S8), `docs/design/tenant-provisioning-api.md` (Q2 replay condition/access-property paragraph, D-B decision row, §10 S9/S8 rows), and `docs/operations/admin-api.md` before planning.

## Scope

- `docs/operations/admin-api.md` create/replay paragraphs and result table: state the accepted condition — a creator replay by the same principal issues a fresh provisional key whenever the tenant holds no live confirmed key (not disabled, not expired), audited on the tenant's chain as `key_issued`; a live confirmed key means `200` with no key; another principal / offline-created tenant cannot replay (`409 tenant_exists`).
- `docs/operations/admin-api.md` "Recovering a tenant that has locked itself out": replace the open-question sentence (currently :314-315) with the D-B decision — the creator's replay is a supported recovery path under that condition; the admin-scoped `recovery-key` route remains the admin path, and a provision-scoped key is still refused `403` there.
- `docs/design/tenant-provisioning-api.md`: update the D-B cross-references that read as undecided (Q2 paragraph at :227-228, :237, :239-240, and the S8/S9 rows in §10) to record the 2026-12-17 ACCEPT decision and that S8 is not built; preserve the decision table's history (add the dated decision, don't rewrite the question).
- **Not:** S8 or any code change; other S9 stale-prose items (D-I #5116, the D-J issue, `auth/operator_scope.go:136-139`, `cmd/cleatctl/droptenant.go:20-37`); the policy-bounds section.

## Files

`docs/operations/admin-api.md`, `docs/design/tenant-provisioning-api.md`, `changelog.d/3552-s9-*.md`. Nothing else without a recorded deviation.

## Tests and safety

- Docs only: run the repo's doc-consistency and doc-guard scripts (e.g. `scripts/check-doc-consistency.sh`, any docs link/markup checks) before the first push; report grep evidence that the open-question/undecided D-B wording is gone and the condition is stated. Report unrun checks UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; never print/copy credentials.
- Reviewers read: the rewritten text against the D-B decision and the replay condition in the code (`auth/tenant_provision.go`, `api_admin_provision.go` READ only); no code or policy-bounds text touched.

## Other

- `Refs #3552` on its own line; `Closes nothing.`; READY PR; body with summary, verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.
