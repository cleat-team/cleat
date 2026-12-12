**Parent:** cleat-4877-openapi-whole-api

## Goal

Prose matches the shipped document: what it covers, its auth schemes, the admin marking, and the #4935 interim marking. Retires the claims that this task makes false. Carries `Closes #4877`, and therefore runs last: every other child's parent-acceptance item (the inventory derivation, the document, the wire components, the generated-client run against a non-start route) is landed before the issue closes. The D dependency is an **acceptance gate, not a consumed artifact** — D and E share no file.

## Files

- New: `docs/reference/http-api.md` (or a section in an existing reference page if one fits better — state which and why).
- Edit: `docs/operations/admin-api.md`, `docs/design/implementation-boundary.md` (**every `#4877` reference in the file, not just two anchors** — re-derive with `grep -n '#4877' docs/design/implementation-boundary.md`: four today, measured 2026-12-12 — `:267` (the document covers only the typed start routes), `:410` ("OpenAPI coverage of these routes is #4877's subject"), `:688` (gap row 2), and `:715` ("#4877 to #4883 are all open"); each is corrected in the same PR that makes it false, per the repo's fix-the-prose rule), `changelog.d/4877-<slug>.md` (new fragment).
- Read-only against the tree otherwise; do not touch `CHANGELOG.md`.

## Deliverables

1. The reference page states: every externally-visible route the document covers (derived by listing the document, not by re-counting the router), that it is per-tenant, the three security schemes, that admin operations are marked `x-cleat-admin-api` and answer 404 unless `--enable-admin-api`, that `--require-auth=false` disables authentication, that plugin-contributed routes are excluded and why, and that storage/topology fields carry `x-cleat-non-contract: true` pending #4935.
2. `docs/operations/admin-api.md`: `/api/openapi.json` is the machine-readable form; the one-document decision and its reason; the maintenance rule — new routes register through the route inventory, not the mux directly.
3. `docs/design/implementation-boundary.md`: all four `#4877` references (deliverable heading above) corrected in the same PR that makes them false.
4. One changelog fragment `changelog.d/4877-<slug>.md`, `section: added`, operator-visible.

## Acceptance

- The doc guards are green: `scripts/check-doc-consistency.sh` and the plan/doc guards. **Do not introduce status markers on ordinary doc headings** — that vocabulary belongs to IMPROVEMENT-PLAN `§` headings, which this child does not edit; no heading the plan-marker guard's vocabulary would claim is introduced. **E runs no Go build** (the docs guards are scripts), so no `make wasmtime-archive` step is needed here — the other children carry it where they build.
- The PR body carries the parent ledger's closing items: `Closes #4877` on its own line, `Refs #4930`, `Refs #4883`, plus a summary pointing at the route inventory derivation (child A), the admin decision (child B), and the generated-client run against a non-start route (child D).
- Public wording throughout; any count in the prose carries its date and re-derivation command, or is stated as the predicate it stands for.