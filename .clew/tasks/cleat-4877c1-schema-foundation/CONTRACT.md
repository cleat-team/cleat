**Parent:** cleat-4877c-wire-schemas

Binding parent contract: task_state `cleat-4877c-wire-schemas` CONTRACT.md. Standing rules for this child: **no route, response, status or body change** — the wire shapes must match what the handlers serialise today, field for field; public wording; `Closes nothing.` on its own line; `Refs #4877`, `Refs #4935`; `make wasmtime-archive` first in a fresh worktree (CLAUDE.md rule 8); every number labelled measured/derived with its date and the command that re-derives it.

**Changelog — a recorded deviation from the parent contract.** The parent contract's `no-changelog:` line was written for a single C PR. This decomposition splits C into three PRs, each growing the operator-visible `GET /api/openapi.json`; three PRs each saying no entry was needed would leave the release record empty. This PR therefore carries its own `changelog.d/<issue>-<slug>.md` fragment describing what it documented, and states this deviation in the PR body. The `implementation-boundary.md:687` ('land before #4877 documents them') reconciliation is NOT this child's — it is owned by the parent task's child `cleat-4877e-docs` (present in the parent task's dag.json); record the #4935 ordering deviation in the PR body and do not edit the design doc.

## Goal

A reflect -> JSON-Schema emitter with two stated requiredness rules, doc-owned mirrors for the two storage types the run/history surface returns, the registries and guards that stop them drifting, and the seven response slots those two types serve. This child builds the machinery the two surface children consume.

## Files

- New: `cmd/cleat-worker/wire_schema.go` (emitter + registries + the doc comment), `cmd/cleat-worker/wire_types.go` (the two mirrors + `StatusReplyWire`), `cmd/cleat-worker/wire_schema_test.go`, `cmd/cleat-worker/wire_refs_test.go`.
- Edit: `cmd/cleat-worker/openapi_components.go` (emit the registered components into `components.schemas`, names sorted; respect the initialization-cycle constraint the `init()` idiom at :224 exists for), `openapi.go` (`operationObject` reads and passes through `op.responses`; add the document-level `x-cleat-non-contract-note`), `routes_workflows.go` + `routes_core.go` (the response slots listed below, and nothing else), `openapi_test.go` (narrow one test — below), `scripts/deadcode-baseline.txt` (delete the `field responses` grant — line 14 — once `operationObject` reads `op.responses`; KEEP the `parameters` and `security` grants, still unused).
- Do NOT touch: the dynamic start renderer, the signal `requestBody` (child C2 owns it), `GET /api/workflows/{id}` (child C2 owns the whole operation — see Response slots), any handler's behaviour, `idempotent_replay.go` AND `every_key_bearing_endpoint_replays_test.go` (the ruling below), `wire_workflows.go`/`wire_core.go` (the siblings own those names), `openapi_routes_test.go`.

**Mirror struct fields must be EXPORTED.** `scripts/check-test-only-code.sh` runs staticcheck U1000 with `-tests=false`; U1000's rule 6.2 exempts *exported* fields but reports unexported ones, and a mirror read only by reflection is invisible to the compiler — so a mirror with lower-case fields would be legal Go, correct at runtime, and add ~116 `field …` entries to the deadcode baseline. Exported fields keep the baseline flat. State this precondition in the PR body.

**`idempotent_replay.go` ruling, round 3 (binding on all three children; state it, do not re-derive it):** neither child edits `cmd/cleat-worker/idempotent_replay.go` OR `cmd/cleat-worker/every_key_bearing_endpoint_replays_test.go`, and `withReplayFlag` keeps its `map[string]any` signature serving ALL its callers — the dynamic start family (`server.go:1423`/`:1601`) AND the three key-bearing replies, which KEEP their `withReplayFlag(map[string]any{…}, req)` wraps at `server.go:1717`/`:1740` (handleSignal), `app.go:304`/`:308` (handleDeadLetterReprocess) and `server.go:3335`/`:3341` (handleCreateSchedule). NO call site is rewritten to a struct field. The reason is an existing guard: `TestEveryKeyBearingEndpointCarriesTheReplayFlag` (`every_key_bearing_endpoint_replays_test.go:36`) derives its population from source — any `func (s *apiServer)` body containing `Header.Get("Idempotency-Key")` (`:65`) must also contain the literal `withReplayFlag(` (`:68`), comments stripped — and all three handlers read the key (`server.go:1685`, `app.go:293`, `server.go:3330`), so removing a wrap reds the guard and would hand both surface children an edit to ONE shared test file, which the C2<->C3 disjointness note denies. Instead the three reply components (`SignalReplyWire`, `ReprocessReplyWire`, `ScheduleCreateReplyWire`) are HAND-DECLARED (see the surface contracts), their `idempotent_replay` fields carrying the no-mechanical-guard comment, and each is covered by a response-shape probe (one representative handler call, decoded, asserting every served key is a component property — C2's `wire_workflows_test.go`, C3's `wire_core_test.go`). Do NOT give the helper a struct form (it would break the sibling's call sites at merge, which is not the mechanical text conflict the C2<->C3 coupling note promises) and do NOT widen the guard's predicate (a green, source-derived guard is not weakened to admit a refactor).

## Emitter (`wire_schema.go`)

- `schemaFor(t reflect.Type) map[string]any` and `componentSchema(v any) map[string]any`. Mapping exactly as `internal/jsonschema` documents it — **including its nullable wrapping, which covers SLICES and MAPS as well as pointers** (measured `internal/jsonschema/jsonschema.go`: pointer `:96`, slice `:110`, map `:130`; `encoding/json` resets all three to nil on a JSON null with no error): a pointer, a slice and a map each emit `{"type":[T,"null"], …}` rather than bare T — `WorkflowInstance.State` (`map[string]string,omitempty`) is the field where a reader notices, and it emits `{"type":["object","null"],"additionalProperties":{"type":"string"}}`. Then: string/integer/number/boolean; `time.Time` -> `{"type":"string","format":"date-time"}`; `json.RawMessage`, `any`, `error` -> `{}`; `[]byte` -> `{"type":"string","contentEncoding":"base64"}`; struct -> object + `properties`, recursively.
- **A field whose Go type is a registered mirror emits `{"$ref": "#/components/schemas/<name>"}`** rather than re-inlining the nested struct — this is what keeps arrays of `WorkflowInstanceWire` and nested `memory` references from duplicating a mirror's fields inline. **This composes with the nullable wrapping, and the composition is exercised on this tree:** a POINTER (or slice, or map) whose element type is a registered mirror emits the `$ref` made nullable — never an inlined copy of the mirror. `defResponse.Memory` (`server.go:3447`, `*engine.WorkflowMemoryStats`, child C3's) is the case: the emitted `memory` property is a nullable reference to `WorkflowMemoryStatsWire`, not that mirror's fields inlined. Spell the nullable `$ref` once in the emitter and assert it in a test.
- Deterministic: no map iteration reaches an ordered position; the emitted `required` list is sorted (or in declaration order — pick one and assert byte-equal emission twice in the test).
- `json:"-"` fields are skipped. A `cleat:"non-contract"` struct tag emits `x-cleat-non-contract: true` on that property only.
- **What `op.responses` holds (`routes.go:146` types it `map[string]any`), stated so C2 and C3 fill one structure:** the map is keyed by response code or range — `"2XX"` and `"default"` — and each entry is the WHOLE OpenAPI response object, e.g. `"2XX": {"description": …, "content": {"application/json": {"schema": <schema-or-$ref>}}}`. `operationObject` emits a filled slot's entries verbatim, no wrapping or restructuring — the same pass-through rule `op.requestBody` already follows (`openapi.go:340-350`). When the slot is nil, the existing hard-coded `"2XX"` + shared `default` entries stand unchanged. When the slot is filled, the renderer still emits the shared `default` ($ref Error) unless the slot itself carries a `default` — error documentation is shared, not per-slot copied. **The renderer COPIES a filled slot's entries into the per-request output map; it never writes into the package-level slot** — `op.responses` is package-level and `buildOpenAPIDocument` runs once per request with no lock (`openapi.go:63`, `:120`), so a renderer that added the shared `default` into the slot would make two concurrent `/api/openapi.json` requests a concurrent map write. Assert this behaviour (filled slot keeps `default` in the served output, nil slot unchanged, and the slot's own map is not mutated by a request) in a test.
- The doc comment states BOTH requiredness rules, because they differ:
  - (a) RESPONSE mirrors: a field is required iff its json tag has no `omitempty` **or** its Go type is a struct. Measured 2026-12-12: `encoding/json`'s `isEmptyValue` returns false for structs, so `omitempty` never omits a `time.Time` (`WorkflowInstance.CreatedAt`, `EventRecord.CreatedAt` always serialise and must be required); `*time.Time` IS omitted and follows the plain rule.
  - (b) REQUEST mirrors: requiredness is declared explicitly with a `cleat:"required"` struct tag, read by the emitter, and NEVER derived from `omitempty` — `omitempty` describes Go marshalling, not endpoint validation. Proof case: `server.go:1640-1650` — the signal request's `payload` tag carries no `omitempty`, yet the handler enforces only `signal_name`. This child declares the hook; the surface children fill it.

## Registries

- `registerComponent(name string, v any)` — fails (panic at init, so any document test catches it) on a duplicate name.
- `registerMirror(name string, mirror, storage any)` — registers the component AND records the (mirror, storage) pair for the two-way test; `mirrorPairs()` accessor for the test.
- Emission sorts component names (determinism, and it keeps `TestTheDocumentIsDeterministic` green).
- This is the mechanism that lets the surface children register from their own files without editing a shared append-only list at end-of-file.

## Components (this child)

- `WorkflowInstanceWire` mirroring `engine.WorkflowInstance`: **29 wire fields, measured 2026-12-12**. The storage struct carries 31 backtick json tags, 2 of them `json:"-"`. A naive `grep -c 'json:"'` over the struct reads 33/4 because COMMENT text in the struct body carries the literal `json:"-"` — publish the wire predicate and the command, never the tag census. Re-derivation (counts backtick tags only):
  ```
  python3 -c "
  import re
  for p,n in [('engine/store_types.go','WorkflowInstance'),('engine/types.go','EventRecord')]:
      s=open(p).read(); i=s.index('type '+n+' struct {'); d=0; j=i
      while True:
          if s[j]=='{': d+=1
          elif s[j]=='}':
              d-=1
              if d==0: break
          j+=1
      t=re.findall(r'json:\"([^\"]*)\"`', s[i:j]); dash=[x for x in t if x=='-']
      print(n, len(t)-len(dash))"
  ```
- `EventRecordWire` mirroring `engine.EventRecord`: **87 wire fields, measured 2026-12-12** (88 tags, 1 `json:"-"`).
- `StatusReplyWire` `{"status":"string"}` — the shared trivial reply both surface children `$ref` (promise resolve/reject, schedule enable/disable/delete, routing remove, tag remove, versions deprecate/restore/purge, admin force-complete/force-fail/re-replay — each verified against its handler before `$ref`ing). If a reply carries more fields, the more specific component belongs to the family child; only the plain `{status}` shape lives here. **The tenant lifecycle replies are not users** — confirm/suspend/recovery-key/drop/tombstone-delete each return a richer body and own their components in C3.

## x-cleat-non-contract marking

- `cleat:"non-contract"` on the storage/topology fields of the mirrors: at minimum `assigned_to`, `generation`, `next_wake_at`, `reclaim_count`, `completed_by`, `pending_terminal_status`. Criterion, stated beside the struct: *a field that exists because of how the engine stores or leases a row, not because a client contracts on it*. `trace_id` is the arguable one — decide and record the decision; `min_version`, `priority`, `def_version`, `tenant_id` are user- or client-meaningful and stay contract.
- A document-level `x-cleat-non-contract-note` (an `x-` extension, alongside the existing `x-cleat-excluded`) stating that #4935 replaces these with declared wire types.

## Two-way json-tag comparison (`wire_schema_test.go`)

- Table-driven, one row per REGISTERED mirror (the registry supplies the rows, so the surface children add rows by registering, not by editing this file). Compare each field by **(json name, effective JSON type, `omitempty` presence, `,string` presence)** — NOT `reflect.Type` equality, which false-positives on named strings (`engine.EventType`) and int/int64 and misses `,string`, which changes the emitted JSON type. Both directions: a field added to the storage struct -> red naming it; a field on the mirror the wire does not carry -> red. Vacuity guard: fail if there are no rows, or if either side of a row is empty.
- `GCResult` is not a row in this child (child C3 owns it); its row compares Go FIELD NAMES because `engine.GCResult` has no tags.

## $ref walk (`wire_refs_test.go`)

- Walk the served document's `paths` and `components` for every `$ref`, resolve each against the document, fail naming the dangling pointer. Vacuity: fail if the walk found no `$ref` at all — a refactor that inlined everything would otherwise pass.

## Response slots (SEVEN; the eighth is C2's)

The renderer keeps the `2XX` range key and the shared `default`, with the slot structure stated under Emitter. Do NOT hand-copy per-status codes (a status copied from a handler is a second place to drift; statuses that differ are described in the operation's `description`):

1. `GET /api/workflows` — array of `WorkflowInstanceWire`.
2. `GET /api/workflows/{id}/terminal` — `WorkflowInstanceWire`.
3. `GET /api/instances/{id}` — `WorkflowInstanceWire`.
4. `GET /api/instances/{id}/state` — `WorkflowInstanceWire`.
5. `GET /api/instances/{id}/events` — array of `EventRecordWire`.
6. `GET /api/workflows/{id}/history` — array of `EventRecordWire`.
7. `GET /api/dead-letters` — array of `WorkflowInstanceWire`.

**Deferred, and why:** `GET /api/workflows/{id}` is NOT in this child. The operation has ONE response schema, and a non-empty `?key=` returns query state, not the instance (branch measured `server.go:968`: `key := q.Get("key"); key != ""`); filling it with `WorkflowInstanceWire` now would publish a wrong shape on an operator-visible document from this child's merge until C2 replaces it with the anyOf — and if C2 stalls, the wrong shape persists. C2 owns the whole operation, both variants. Split check, one-time: seven slots here, twenty-three operations in C2, forty-eight in C3, of the 78 static operations (`go test ./cmd/cleat-worker/ -run TestTheRouteInventoryIsWellFormed -count=1 -v` logs the counts; every operation lands in exactly one child's list — a partition check, not a published census).

**Response headers — the predicate, not one name:** document every header the handler sets on a response this child documents. Named sites on these slots: `GET /api/workflows` sets `X-Total-Count` (`server.go:907`) and `X-Next-Cursor` (`:912`); `GET /api/workflows/{id}/history` sets `X-Total-Count` (`:2542`); `GET /api/instances/{id}/events` — check the handler and document where present; `GET /api/dead-letters` sets `X-Total-Count` (`app.go:228`). Re-derive each from its handler before documenting it; the slot's test asserts what the handler actually sets, so a header the handler stops setting cannot survive in the document.

## openapi_test.go fix

Narrow `TestTwoWorkflowsWhoseNamesSanitiseAlikeDoNotCollide` (`openapi_test.go:283`) to count only the schemas it is about — names ending `.result`. Do NOT replace the `Error` exclusion with a hand-list of new names; a hand-list would hide exactly the overwrite this test exists to catch. Prove the narrowed test still catches a genuine collision: rename two result schemas so their sanitised names collide, watch the test fail for that reason, restore.

## Acceptance

- `go build`/`go vet` green; targeted `./cmd/cleat-worker/` suites green, tier 1, no skips.
- `TestTheStartOperationIsUnchanged` and `TestTheDocumentIsServedFromTheCallersTenantStore` pass WITHOUT edits; the signal `requestBody` untouched.
- Mutations recorded, each red FOR THE STATED REASON (read the failure output and confirm the reason, not just the red), then restored and verified by content (`git diff` against the commit, not the index), then an unmutated green run shown after:
  (i) add a field to `engine.WorkflowInstance` -> the comparison test names it;
  (ii) add a field to `WorkflowInstanceWire` the storage type does not carry -> red;
  (iii) break one `$ref` string -> the ref walk names it.
- Run `scripts/run-openapi-client-check.sh`; record its output and exit status. **Exit 2 is UNMEASURED, not a finding about the document** — the script classifies every generator failure as a failure of the CHECK (`scripts/run-openapi-client-check.sh:65-69`, reached at `:113-116`). Treat exit 2 as "the check could not look": fix the document, re-run, and record the unmeasured -> measured sequence in the PR body. Only exit 0 is a result about the document.
- PR body: the wire-count derivation command above; the non-contract criterion and the chosen field list; the **#4935 ordering deviation**: `docs/design/implementation-boundary.md` gap row 1 (:687) prescribes the declared wire types 'land before #4877 documents them' — this task documents first and marks storage/topology fields non-contract as the interim. That is a **deviation from a recorded dependency, not a permission the row grants** (the parent contract's 'explicitly permitted by gap row 1' wording is wrong; do not repeat it). The row's reconciliation is carried by the parent task's child `cleat-4877e-docs`. Also record the changelog deviation (above) and the exported-fields precondition. `Closes nothing.`; `Refs #4877`, `Refs #4935`; the changelog fragment per the deviation.

## Coupling

- `cleat-4877c2-workflow-wire`: **TIGHT** — it consumes your emitter, registries, ref walk, and the `WorkflowInstanceWire`, `EventRecordWire` and `StatusReplyWire` types. Edge required (parents).
- `cleat-4877c3-core-admin-wire`: **TIGHT** — it consumes your emitter, registries, ref walk, and the `StatusReplyWire` type. Edge required (parents).