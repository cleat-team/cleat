**Parent:** cleat-4877-openapi-whole-api

## Goal

Prose matches the shipped document: what it covers, its auth schemes, the admin marking, and the #4935 interim marking. Retires the claims that this task makes false. Carries `Closes #4877`, and therefore runs last: every other child's parent-acceptance item (the inventory derivation, the document, the wire components, the generated-client run against a non-start route) is landed before the issue closes.

## Files

- New: `docs/reference/http-api.md` (or a section in an existing reference page if one fits better — state which and why).
- Edit: `docs/operations/admin-api.md`, `docs/design/implementation-boundary.md` (gap row 2 at :688 and the #4877 bullet at :267), `changelog.d/4877-<slug>.md` (new fragment).
- Read-only against the tree otherwise; do not touch `CHANGELOG.md`.

## Deliverables

1. The reference page states: every externally-visible route the document covers (derived by listing the document, not by re-counting the router), that it is per-tenant, the three security schemes, that admin operations are marked `x-cleat-admin-api` and answer 404 unless `--enable-admin-api`, that `--require-auth=false` disables authentication, that plugin-contributed routes are excluded and why, and that storage/topology fields carry `x-cleat-non-contract: true` pending #4935.
2. `docs/operations/admin-api.md`: `/api/openapi.json` is the machine-readable form; the one-document decision and its reason; the maintenance rule — new routes register through the route inventory, not the mux directly.
3. `docs/design/implementation-boundary.md`: gap row 2 and line 267 corrected in the same PR that makes them false (the repo's fix-the-prose rule).
4. One changelog fragment `changelog.d/4877-<slug>.md`, `section: added`, operator-visible.

## Acceptance

- The docs guards are green: `scripts/check-doc-consistency.sh` and the plan/doc guards; any new heading carries its status marker. **E runs no Go build** (the docs guards are scripts), so no `make wasmtime-archive` step is needed here — the other children carry it where they build.
- The PR body carries the parent ledger's closing items: `Closes #4877` on its own line, `Refs #4930`, `Refs #4883`, plus a summary pointing at the route inventory derivation (child A), the admin decision (child B), and the generated-client run against a non-start route (child D).
- Public wording throughout; any count in the prose carries its date and re-derivation command, or is stated as the predicate it stands for.