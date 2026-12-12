cleat#4877: extend the generated OpenAPI document from the typed workflow-start routes to the whole HTTP API, with a guard that cannot drift

**Scope, first line: `GET /api/openapi.json` and the route inventory behind it. The document grows; no route or response changes.**

## Why this task exists

`GET /api/openapi.json` (`cmd/cleat-worker/openapi.go`) documents only the typed workflow-start routes. Everything else — definitions, instances, signals, schedules, the admin routes — exists in handler code and prose (`docs/operations/admin-api.md`), so no client or test can be generated from it or checked against it. This is the spine's "publish the one contract" (#4930), and #4883's black-box suite depends on it.

## For this task

1. **Enumerate the API.** The router (`cmd/cleat-worker/app.go`) registers many routes; workflow sub-routes are dispatched by hand inside `handleWorkflows`/`server.go`, so make the enumeration a first-class list the document is generated from — not a second hand-kept list beside the router.
2. **Extend the document** to every externally documented route: path, method, request and response schemas (declared wire types — do not name storage structs), the error shape, and the auth each route takes. Admin routes: decide per the issue whether they join this document or get a second one, state the decision and why, and keep `/api/openapi.json`'s existing consumers working.
3. **The drift guard:** a test that fails when a registered route is missing from the document (the repo's other documentation-guard idiom). The existing generated-client CI check (`.github/workflows/openapi-client.yml`) must also exercise a route outside the typed-start family.

## Acceptance

- The document covers every registered externally-visible route; the guard fails if one is added without a document entry (red-before shown by deleting one entry).
- `/api/openapi.json` still serves the typed workflow-start routes exactly as before; the generated-client check runs against a non-start route.
- `go build`, `go vet`, targeted suites and the tree-scanning guards green.
- One changelog fragment (operator-visible document), or the policy line that decides it.
- `Closes #4877`, `Refs #4930`, `Refs #4883`.

CONTRACT.md is binding and wins where this file and it disagree.
