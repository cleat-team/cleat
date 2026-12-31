cleat#5005/#5004/#4986/#4980/#4996/#4993/#5081/#4985: wire types, OpenAPI and route-inventory truth

## Scope

- **#5005/#4996:** versions API serves schema-declared response types shared through an importable package (statuses/fields/values preserved; key-set tests against the documented schemas); `AdminHealthSchemaWire` re-adds three dropped keys (or documents the break) and keeps them in the zero-state response.
- **#4980/#4986/#4985/#4993:** route-inventory test derives from parsed router registrations; `/api/versions` registration sites parsed into the derivation; `api_admin.go` auth annotations corrected per route; `routes.go` comment, `sanitiseOperationID` comment/behaviour, and `TestTheDocumentCarriesThePinnedDetails` made honest; SQL-docs guard treats indented blocks as blocks and classifies the sweeper doc; zero-downtime-deploy lead-in reworded; `changelog.d/4946-capability-admission.md` claims corrected; `setup.go` THE DEAD WIRE comment rewritten past tense; #4991's still-open findings addressed.
- **#5004/#5081:** `docs/operations/admin-api.md` mint-key `expires_at` wording, provision-scoped refusal set, `/api/keys ?live=true` row; `docs/reference/openapi.md` `--require-auth=false` qualification.

**Not:** new routes, auth changes, the parent PRs' own code beyond these findings, migrations (none expected).

## Files

`cmd/cleat-worker/wire_core.go`, `cmd/cleat-worker/wire_core_test.go`, `cmd/cleat-worker/openapi.go`, `cmd/cleat-worker/openapi_components.go`, `cmd/cleat-worker/openapi_routes_test.go`, `cmd/cleat-worker/routes.go`, `cmd/cleat-worker/api_admin.go`, `cmd/cleat-worker/routes_core.go`, `cmd/cleat-worker/setup.go`, `cmd/cleat-worker/docs_*_test.go` (the SQL-docs guard), `cmd/cleat-worker/an_internal_definition_is_not_reachable_over_http_test.go`, `cmd/cleat-worker/route_inventory_test.go`, `engine/version_handler.go`, new shared type package files (name them in the PR), `docs/reference/openapi.md`, `docs/operations/admin-api.md`, `docs/benchmarks/change-feed-sweeper-scan.md`, `docs/operations/zero-downtime-deploy.md`, `changelog.d/4946-capability-admission.md`, scripts/skip-ledger.d/ or a guard baseline only if a guard requires it (name it), `changelog.d/5005-wire-types-openapi.md` only if the changelog rules count the change. Anything else it needs, name it in the PR body.

## Tests and safety

Run the targeted `cmd/cleat-worker` tests (OpenAPI generator, route-inventory, wire-core, SQL-docs guard, tree-scanning guards), `gofmt -l`, `go vet ./...`, `go build ./...`, and the docs guards. Mutants where practical, red before and restored. Read the skips; add a skip-ledger fragment before the first push if a new skip is unavoidable. The shared machine rules apply: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print/copy credentials; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Closes #5005`, `Closes #5004`, `Closes #4986`, `Closes #4980`, `Closes #4996`, `Closes #4993`, `Closes #5081`, `Closes #4985` on their own lines; `Refs #4935`, `Refs #4877`, `Refs #4880`, `Refs #4881`; body Summary, Verification (each command with its result line), Deviations (or none), Not done; every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-wire-types-and-openapi`; merge is by the agent; never merge on red.
