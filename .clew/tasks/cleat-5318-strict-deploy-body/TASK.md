cleat#5318: reject unknown fields in the deploy body (POST /api/workflows) instead of silently reading a misspelt override as false

Read cleat#5318, cmd/cleat-worker/server.go:60-110 (createDefRequest, including the EntryPoints accepted-and-ignored comment and the allow_missing_capabilities comment that says decodeBody does not reject unknown fields), :113-129 (decodeBody / decodeJSONBody), :3627-3650 (handleCreateDefinition decodes with decodeJSONBody), the other decodeJSONBody call sites in cmd/cleat-worker, and every sender of a deploy body: cmd/cleat/deploy_target_direct.go and the rest of the deploy client path, cleatctl, the Python client path exercised by cmd/cleat-worker/a_python_client_works_against_a_real_worker_test.go, and the route tests that POST a deploy (`git grep wasm_bytes_base64`). One PR.

**1. Strict decoding for the deploy route only.** Use json.Decoder with DisallowUnknownFields plus the trailing-data check the drained routes use (or add a strict variant of decodeBody — do not change other routes). An unknown field is a 400 naming the field, and nothing is written. Fields that are declared in createDefRequest but ignored (entry_points) stay accepted.

**2. Caller audit.** Run the deploy client and route tests; list in the PR every sender checked and whether it sends only declared fields. If a real client sends an undeclared field, fix the client or say why the field is declared and kept.

**3. Tests.** Unknown field → 400 naming it and nothing stored; misspelt `allow_missing_capabilities` → 400 (today it silently means false); a body with every declared field → accepted; `entry_points` → accepted. Mutant: plain decode → unknown-field test red. Update the allow_missing_capabilities comment in createDefRequest that says decodeBody does not reject unknown fields.

Verify: `go test ./cmd/cleat-worker/... ./cmd/cleat/... -count=1`, `gofmt -l`, `go vet ./...`, `go build ./...`, the repo's tree-scanning guards; changelog fragment only if the repo's changelog rules count it. Not in scope: strict decoding on any other route; any new override field.

PR: READY; `Closes #5318` on its own line; body Summary, Verification (each command with its result line), Deviations (or none), Not done, every `file:line` cite true at the pushed head; branch `feature/cleat-5318-strict-deploy-body`; merge by the agent; never merge on red.