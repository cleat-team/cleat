**Parent:** cleat-4877-openapi-whole-api

## Goal

One production route inventory in `cmd/cleat-worker/` that `registerRoutes` (`app.go:29`) and every family dispatcher iterate. The enumeration is no longer a second hand-kept list beside the router — the router IS the list. **No route, response, status or document change.**

## Files

- New: `cmd/cleat-worker/routes.go` (the `apiOperation` type + the inventory; split per family into `routes_*.go` if it gets long).
- Edit: `cmd/cleat-worker/app.go` (registerRoutes iterates the inventory), `server.go` (`handleWorkflows`, `handleSchedules`, `handleSchedulesList`, `handleDrain` walk family entries), `api_instances.go`, `api_keys.go`, `api_tenant_policy.go`, `api_admin.go` (same).
- Edit tests: `route_table_test.go`, `an_internal_definition_is_not_reachable_over_http_test.go` (the `everyWorkflowRoute`/`everyInstanceRoute` hand tables become inventory-derived; preserve their internal-exposure coverage — do not delete the test), `a_worker_level_admin_route_is_off_by_default_test.go` (vacuity list if a registration shape changes).
- **Do not touch** `openapi.go`, `openapi_test.go`, `openapi_client_check_document_test.go`, or any handler's behaviour.

## Deliverables

1. `type apiOperation struct` — method, OpenAPI path template (e.g. `/api/workflows/{id}/signal`), a match function for family members (`func(method string, parts []string) (args []string, ok bool)`), the serve function, and doc-metadata fields (auth kind: public|tenant|operator|tenantOrOperator; admin bool; tags; summary; request/response component slots left empty for child B). Exclusions are entries too, with a non-empty `why`: `/api/plugins`, `/internal/holds/{run_id}` (separate listener), `/` SPA catch-all, pprof, and plugin-contributed routes (runtime-conditional; the static document excludes them with that stated reason).
2. `registerRoutes` iterates the top-level entries. Each family dispatcher walks its family entries. **Behaviour preserved exactly**: same statuses, same 404-vs-405 handling, same order-sensitive matching (`changes` before `{id}`; `promises/{p}` before `promises/{p}/resolve`; `/api/admin/tenants/{t}` DELETE only with no tail), same trailing-slash rules.
3. The 7 version operations (`engine.RegisterVersionHandler`) become inventory entries flagged external; the `engine.RegisterVersionHandler` call stays (no engine change). A guard check parses `engine/version_handler.go`'s dispatch source (the cross-package source-scan idiom the repo already uses) so the entries cannot silently drift from it.
4. The drift guard: a Go test (tier 1, no DB, no env, never skips) that (a) fails if any `mux.Handle*` registration in the package is outside the inventory loop and `main.go` still registers nothing itself (keep `TestOnlyRegisterRoutesRegistersRoutes`), and (b) fails if any dispatch arm is not an inventory entry — via go/ast source scan, the idiom of `a_worker_level_admin_route_is_off_by_default_test.go:44-101`, plus the two-way `s.handle...(` diff if any switch survives. Vacuity: fail if either side is empty. Known-positive: point it at a case already known broken or seeded.
5. A table-driven matcher test: every entry matches a worked example path and rejects its nearest neighbour (`/api/workflows/changes` vs a run id; `promises/{p}` vs `promises/{p}/resolve`).

## Acceptance

- `openapi_test.go` and the emit test pass **without edits** (the document is byte-identical); `go build ./...`, `go vet ./...` and the targeted `./cmd/cleat-worker/` suites are green. Run `make wasmtime-archive` first in a fresh worktree.
- Mutations recorded in the PR body, per guard: (i) delete one inventory entry -> the source guard names the now-unregistered handler; (ii) add a dispatch arm without an entry -> the guard names it; each shown red FOR THE STATED REASON, then restored and verified by content.
- PR body carries the route inventory count and how it was derived (this is the parent ledger item for the route inventory).
- `Closes nothing.` on its own line; `Refs #4877`. No changelog fragment (no shipped-code behaviour change) — say so with `no-changelog:` in the PR body.
- Public wording throughout; every claim labelled measured/derived/read-from-code.