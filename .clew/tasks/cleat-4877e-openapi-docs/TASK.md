cleat#4877e: a reference page for the OpenAPI document, and the stale admin-API prose retired

**Scope, first line: documentation for the document #4877 built. Docs only; the document itself is on develop.**

## Why this task exists

`GET /api/openapi.json` now covers the whole externally documented API (the #4877 children: route inventory, generator, wire components, the non-start generated-client check). What is missing is the page that tells a reader what the document covers, how its versioning works, and that it is the contract — and the admin API page still carries prose describing routes by hand, which now duplicates the document.

## For this task

1. **A reference page** (e.g. `docs/reference/openapi.md`): what `/api/openapi.json` covers (and what it deliberately does not — name it), how the document's version relates to releases, how the drift guard fixes additions (a route without an entry fails the build), and one worked example (a `curl` to the document and one path to a generated client from it).
2. **Retire the stale prose** on `docs/operations/admin-api.md`: the one-document decision recorded there (admin routes' inclusion or their second document — state which the implementation chose), and every hand-maintained route list that now duplicates the document: replace with a link, keeping only what the document cannot say (auth requirements' rationale, operational guidance).
3. Check `docs/design/implementation-boundary.md` and `docs/reference/cli.md` for claims this change made stale (the document's existence, the generated-client check), and correct them or say why not.
4. No code, no document changes.

## Acceptance

- The reference page's claims match the document as served on `develop` (fetch `GET /api/openapi.json`'s generator source; do not invent fields).
- The admin page has no hand-maintained route list left that the document duplicates; what remains is rationale and operations.
- `scripts/check-doc-consistency.sh` and the doc guards green.
- `Refs #4877`, `Refs #4930` (the parent tree's remaining pieces are tracked there). `no-changelog: docs only` with the policy line.

CONTRACT.md is binding and wins where this file and it disagree.
