**Parent:** cleat-4877-openapi-whole-api

## Goal

`buildOpenAPIDocument` renders the child-A inventory: total operation coverage with auth/error/admin scaffolding, the two-way document guard, determinism — and a measured end-to-end run of the generated-client script. **The start operations are byte-identical to today.**

## Files

- Edit: `cmd/cleat-worker/openapi.go` (render static section from the inventory; keep the per-definition start paths exactly as they are).
- New: `cmd/cleat-worker/openapi_components.go` (security schemes, Error component, tags).
- Edit: `openapi_test.go`, `openapi_client_check_document_test.go` (`if len(paths) != 1` at `:116` — the `Errorf` is `:117` — becomes: the start path is present AND the non-start operations are present), and the inventory's doc-metadata fields in `routes*.go` as needed (child A owns those files' structure, and has declared the `parameters` and `security` metadata fields; only fill metadata).

## Deliverables

1. Every inventory entry with doc metadata appears as `paths[template][method]` with: `operationId`, `summary`, `tags`, `parameters` (path + query, typed), `requestBody` where the entry declares one, success response codes with descriptions, and error responses referencing `#/components/responses/Error`.
2. **Pinned operationId scheme for non-start operations** (child D's fixture depends on this exact name): lowercase method + template with `/` -> `_` and `{x}` -> `by_<x>`. The signal operation is therefore `post_api_workflows_by_id_signal`. State the full mapping in a comment beside the scheme. **Be precise about what already exists:** `sanitiseOperationID` (`openapi.go:285`) maps characters and does **not** uniquify; `stemsFor` (`openapi.go:254`) is the collision handler, and today's static ids are unique only because the templates are distinct. Say exactly that in the comment, and route any collision through `stemsFor`'s handling rather than hand-uniquifying.
3. The signal operation carries a request body schema with the required field the endpoint enforces: `{"signal_name": {"type": "string"}, "payload": {"type": "string"}}`, `required: ["signal_name"]` (measured: `server.go:1734-1735` decodes `signal_name`/`payload`, and `server.go:1740` 400s only on an empty `signal_name` — `payload` is optional despite its tag carrying no `omitempty`). This is what child D's negative fixture misspells. **B renders this body inline on the operation** so child D runs off B's document alone; child C later replaces it with a component and is contractually pinned to preserve this exact shape. Other request bodies may be minimal placeholders; child C replaces them with declared components.
4. `components.securitySchemes`: `tenantBearer` (http/bearer), `tenantHeader` (apiKey, header `X-Cleat-API-Key`), `operatorBearer` (http/bearer, described as valid only on `/api/admin/*`). Top-level `security` lists the tenant schemes; `security: []` on `/livez`, `/readyz`, `/healthz`, `/metrics`; admin operations list tenant + operator schemes. `--require-auth=false` is stated once in `info.description`, not per operation.
5. Admin operations: `tags: ["admin"]`, `x-cleat-admin-api: true`, and a description stating they answer the same 404 as an unregistered path unless the worker runs `--enable-admin-api`. The PR body records the one-document decision and its reasons (a second document would be a new route, forbidden by the parent contract; `docs/operations/admin-api.md` is already public; one document = one guard and one generated client).
6. `components.responses.Error` -> `components.schemas.Error`: `{error: string, required}`, with optional `detail`, `reason`, `status`; the 410 change-feed body's `code` documented as a variant on that operation.
7. The two-way drift guard (tier 1, no skips): every documented entry is in the document; every entry without doc metadata carries a non-empty `why`; every path+method in the document comes from an entry (no orphans); the dynamic start family is declared via a marker so the check is total. Vacuity: fail if either side is empty. **Red-before recorded**: delete one non-start operation from the document -> the guard names that route; restore and verify by content.
8. Determinism test: two invocations of `buildOpenAPIDocument` over the same definitions produce byte-equal JSON (the source comment already claims this; no test asserts it).

## Acceptance

- `go build`/`go vet` green; the targeted `./cmd/cleat-worker/` suites green (tier 1, no skips); `make wasmtime-archive` first in a fresh worktree.
- **Run `scripts/run-openapi-client-check.sh` end to end and record its output and exit status in the PR body.** The existing `start_optionalparam` positive fixture must still compile and the misspelled negative fixture must still be refused. Whether top-level `security` changes the generated TypeScript's auth wiring is UNMEASURED from reading — this run is what measures it. The workflow `.github/workflows/openapi-client.yml` is path-filtered on `cmd/cleat-worker/**`, so B's PR triggers it; never merge with it red.
- Mutations recorded per guard: (i) delete one operation -> guard names it; (ii) remove a `why` from an excluded entry -> guard names it; each red for the stated reason, then restored and verified.
- `cmd/cleat-mcp` projection tests re-run (it filters to literal start paths; adding operations must not break it).
- `Closes nothing.` on its own line; `Refs #4877`. `no-changelog:` in the PR body (the document's extension lands its user-facing entry with child E's fragment).
- Public wording; claims labelled.