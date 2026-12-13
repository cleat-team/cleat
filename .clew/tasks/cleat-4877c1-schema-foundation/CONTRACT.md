**Parent:** cleat-4877c-wire-schemas

Binding parent contract: task_state `cleat-4877c-wire-schemas` CONTRACT.md. Standing rules for this child: **no route, response, status or body change** — the wire shapes must match what the handlers serialise today, field for field; public wording; `Closes nothing.` on its own line; `Refs #4877`, `Refs #4935`; `no-changelog: <reason>` (the single changelog fragment for the document growth is carried by the parent's closing child); `make wasmtime-archive` first in a fresh worktree (CLAUDE.md rule 8); every number labelled measured/derived with its date and the command that re-derives it.

## Goal

A reflect -> JSON-Schema emitter with two stated requiredness rules, doc-owned mirrors for the two storage types the run/history surface returns, the registries and guards that stop them drifting, and the eight response slots those two types serve. This child builds the machinery the two surface children consume.

## Files

- New: `cmd/cleat-worker/wire_schema.go` (emitter + registries + the doc comment), `cmd/cleat-worker/wire_types.go` (the two mirrors + `StatusReplyWire`), `cmd/cleat-worker/wire_schema_test.go`, `cmd/cleat-worker/wire_refs_test.go`.
- Edit: `cmd/cleat-worker/openapi_components.go` (emit the registered components into `components.schemas`, names sorted; respect the initialization-cycle constraint the `init()` idiom at :224 exists for), `openapi.go` (`operationObject` reads and passes through `op.responses`; add the document-level `x-cleat-non-contract-note`), `routes_workflows.go` + `routes_core.go` (the response slots listed below, and nothing else), `openapi_test.go` (narrow one test — below), `scripts/deadcode-baseline.txt` (delete the `field responses` grant — line 14 — once `operationObject` reads `op.responses`; KEEP the `parameters` and `security` grants, still unused).
- Do NOT touch: the dynamic start renderer, the signal `requestBody` (child C2 owns it), any handler's behaviour, `wire_workflows.go`/`wire_core.go` (the siblings own those names), `openapi_routes_test.go`.

## Emitter (`wire_schema.go`)

- `schemaFor(t reflect.Type) map[string]any` and `componentSchema(v any) map[string]any`. Mapping exactly as `internal/jsonschema` documents it: string/integer/number/boolean; `time.Time` -> `{"type":"string","format":"date-time"}`; `json.RawMessage`, `any`, `error` -> `{}`; `[]byte` -> `{"type":"string","contentEncoding":"base64"}`; pointer -> `{"type":[T,"null"]}`; slice -> array; map -> object + `additionalProperties`; struct -> object + `properties`, recursively.
- **A field whose Go type is a registered mirror emits `{"$ref": "#/components/schemas/<name>"}`** rather than re-inlining the nested struct — this is what keeps arrays of `WorkflowInstanceWire` and nested `memory` references from duplicating 29 fields inline.
- Deterministic: no map iteration reaches an ordered position; the emitted `required` list is sorted (or in declaration order — pick one and assert byte-equal emission twice in the test).
- `json:"-"` fields are skipped. A `cleat:"non-contract"` struct tag emits `x-cleat-non-contract: true` on that property only.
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
- `StatusReplyWire` `{"status":"string"}` — the shared trivial reply both surface children `$ref` (promise resolve/reject, schedule enable/disable/delete, routing remove, tag remove, versions deprecate/restore/purge, admin force-complete/force-fail/re-replay, bare-tenant DELETE). If a reply carries more fields, the more specific component belongs to the family child; only the plain `{status}` shape lives here.

## x-cleat-non-contract marking

- `cleat:"non-contract"` on the storage/topology fields of the mirrors: at minimum `assigned_to`, `generation`, `next_wake_at`, `reclaim_count`, `completed_by`, `pending_terminal_status`. Criterion, stated beside the struct: *a field that exists because of how the engine stores or leases a row, not because a client contracts on it*. `trace_id` is the arguable one — decide and record the decision; `min_version`, `priority`, `def_version`, `tenant_id` are user- or client-meaningful and stay contract.
- A document-level `x-cleat-non-contract-note` (an `x-` extension, alongside the existing `x-cleat-excluded`) stating that #4935 replaces these with declared wire types.

## Two-way json-tag comparison (`wire_schema_test.go`)

- Table-driven, one row per REGISTERED mirror (the registry supplies the rows, so the surface children add rows by registering, not by editing this file). Compare each field by **(json name, effective JSON type, `omitempty` presence, `,string` presence)** — NOT `reflect.Type` equality, which false-positives on named strings (`engine.EventType`) and int/int64 and misses `,string`, which changes the emitted JSON type. Both directions: a field added to the storage struct -> red naming it; a field on the mirror the wire does not carry -> red. Vacuity guard: fail if there are no rows, or if either side of a row is empty.
- `GCResult` is not a row in this child (child C3 owns it); its row compares Go FIELD NAMES because `engine.GCResult` has no tags.

## $ref walk (`wire_refs_test.go`)

- Walk the served document's `paths` and `components` for every `$ref`, resolve each against the document, fail naming the dangling pointer. Vacuity: fail if the walk found no `$ref` at all — a refactor that inlined everything would otherwise pass.

## Response slots (eight; `op.responses` holding the success schema)

The renderer keeps the `2XX` range key and the shared `default` — do NOT hand-copy per-status codes (a status copied from a handler is a second place to drift; statuses that differ are described in the operation's `description`):

1. `GET /api/workflows` — array of `WorkflowInstanceWire`.
2. `GET /api/workflows/{id}` — the instance branch only; the non-empty `?key=` variant is child C2's.
3. `GET /api/workflows/{id}/terminal` — `WorkflowInstanceWire`.
4. `GET /api/instances/{id}` — `WorkflowInstanceWire`.
5. `GET /api/instances/{id}/state` — `WorkflowInstanceWire`.
6. `GET /api/instances/{id}/events` — array of `EventRecordWire`.
7. `GET /api/workflows/{id}/history` — array of `EventRecordWire`; the handler returns the exact total in the `X-Total-Count` header (`server.go:2542`) — document that response header on the operation; check whether `/events` sets it too and document where present.
8. `GET /api/dead-letters` — array of `WorkflowInstanceWire`.

## openapi_test.go fix

Narrow `TestTwoWorkflowsWhoseNamesSanitiseAlikeDoNotCollide` (`openapi_test.go:283`) to count only the schemas it is about — names ending `.result`. Do NOT replace the `Error` exclusion with a hand-list of new names; a hand-list would hide exactly the overwrite this test exists to catch. Prove the narrowed test still catches a genuine collision: rename two result schemas so their sanitised names collide, watch the test fail for that reason, restore.

## Acceptance

- `go build`/`go vet` green; targeted `./cmd/cleat-worker/` suites green, tier 1, no skips.
- `TestTheStartOperationIsUnchanged` and `TestTheDocumentIsServedFromTheCallersTenantStore` pass WITHOUT edits; the signal `requestBody` untouched.
- Mutations recorded, each red FOR THE STATED REASON (read the failure output and confirm the reason, not just the red), then restored and verified by content (`git diff` against the commit, not the index), then an unmutated green run shown after:
  (i) add a field to `engine.WorkflowInstance` -> the comparison test names it;
  (ii) add a field to `WorkflowInstanceWire` the storage type does not carry -> red;
  (iii) break one `$ref` string -> the ref walk names it.
- Run `scripts/run-openapi-client-check.sh`; record its output and exit status (a dangling `$ref` or malformed component makes it exit 2).
- PR body: the wire-count derivation command above; the non-contract criterion and the chosen field list; the **#4935 ordering deviation**: `docs/design/implementation-boundary.md` gap row 1 (:687) prescribes the declared wire types 'land before #4877 documents them' — this task documents first and marks storage/topology fields non-contract as the interim. That is a **deviation from a recorded dependency, not a permission the row grants** (the parent contract's 'explicitly permitted by gap row 1' wording is wrong; do not repeat it). The parent's closing child reconciles the row's 'land before' sentence. `Closes nothing.`; `Refs #4877`, `Refs #4935`; `no-changelog:` with the reason.