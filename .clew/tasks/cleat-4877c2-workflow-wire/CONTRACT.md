**Parent:** cleat-4877c-wire-schemas

Binding parent contract: task_state `cleat-4877c-wire-schemas` CONTRACT.md. Standing rules: **no route, response, status or body change** — the wire shapes must match what the handlers serialise today, field for field; public wording; `Closes nothing.`; `Refs #4877`, `Refs #4935`; `no-changelog: <reason>` (the single fragment is carried by the parent's closing child); `make wasmtime-archive` first in a fresh worktree; every number labelled with its date and re-derivation command.

## Goal

Every operation served by `workflowsSubtreeRoute`, `workflowsListRoute`, `deadLettersSubtreeRoute` and `deadLettersListRoute` that the foundation child did not cover carries a request and response schema, from declared components, plugged into the inventory entries' slots.

## Files

- New: `cmd/cleat-worker/wire_workflows.go` (components + their `init()` registrations + their tag-test rows), `cmd/cleat-worker/wire_workflows_test.go`.
- Edit: `routes_workflows.go` (the slots), `openapi_routes_test.go` (`TestTheDocumentCarriesThePinnedDetails` resolves the signal `$ref` — below), `server.go` (type extraction ONLY in the workflow-family handler regions: signal reply `:442`/`:1987`, signal request parse `:1640`, cancel `:2092`, routing `:2261`/`:2326`, tags `:2485`, allowed-signals `:2802`/`:2845`, update reply `:3151`, the query-state and DAG handlers), `app.go` (the retry reply `:412`).
- Do NOT touch: `routes_core.go`, `wire_core.go`, `wire_schema.go`, `wire_types.go` (register from your own file; the registry is the shared point), the dynamic start renderer, `openapi_test.go`, any handler behaviour beyond moving an anonymous struct to a named wire type with identical field order, tags and bytes.

## Response dispositions (every shape in the family, named)

- **Reuse the foundation's `WorkflowInstanceWire`**: `GET /api/workflows/{id}` with a **non-empty** `?key=` returns query state instead of the instance — document the variant on the operation as `anyOf: [WorkflowInstanceWire, QueryStateKeyWire]` plus a description. anyOf, NOT oneOf — the repo's own argument at `openapi.go:188` is that open branches overlap. Measured: the branch is `key := q.Get("key"); key != ""` (`server.go:968`); `?key=` (empty value) returns the full instance.
- **New engine mirror (tag-test row via `registerMirror`)**: `PromiseInfoWire` mirroring `engine.PromiseInfo` -> `GET …/promises` (array), `GET …/promises/{promise_id}`.
- **Reuse the declared wire type** `changeFeedWireRow` (already carries json tags; no mirror, no tag row) -> `GET /api/workflows/changes`; the page shape `{changes, next}` is a handler-built map today — name it `ChangeFeedPageWire` and have the handler use it.
- **Extract named wire types from handlers** (the handler uses the type; identical JSON, so the component cannot drift): `QueryStateKeyWire` `{key,value,state_version?}` (the non-empty `?key=` reply and the no-key `/query` reply — verify both handlers against one shape before sharing); `QueryStateMapWire` `{state,state_version?}` (`GET …/query` WITHOUT `?key`, if the shapes differ); `DAGWire` `{workflow_id,dag}`; `AllowedSignalsWire` `{allowed_signals}` (GET and PUT — verify the PUT reply); `WorkflowTagsWire` (`map[string]int` -> object, `additionalProperties` integer); `TagWriteReplyWire` `{workflow_name,tag,version}`; `RoutingRuleWire` + `RoutingWriteReplyWire`; `SignalReplyWire` `{status,run_status?,detail?,workflow_id?,forwarded_from?,idempotent_replay}`; `SettleReplyWire` `{status,workflow_id?,forwarded_from?}` (cancel AND terminate — verify both); `ReprocessReplyWire` `{id,idempotent_replay}`; `RetryReplyWire` `{id,status}`; `UpdateReplyWire` `{promise_id}`.
- **Reuse the foundation's `StatusReplyWire`** wherever the reply is exactly `{status}`; verify each handler's reply before `$ref`ing the shared one.
- **Hand-declared, with the comment saying it has no mechanical guard**: `SSEStream` — `GET …/stream`, `text/event-stream`, `type:string`; the event payload shapes go in the description: `attached` `{workflow_id,generation,status,live,transport,resumed,durable_only}`; `chunk` `{step,index,content,finish,replay,stream_start,durable,plugin?,func?}`; `gap` `{from,to,message}`; `end` `{reason}`; `lagged`/`error` `{message}`.

## Request mirrors (explicit requiredness)

`cleat:"required"` per what the handler ENFORCES, measured from the handler's validation — never from `omitempty`: signal (`SignalRequest`, below), cancel (`reason`/`preemptive` optional — verify), promise resolve/reject (bodies optional — verify), routing rule, tag (`tag`+`version` enforced — verify), allowed-signals (optional). **`update` is opaque bytes, not JSON** (`server.go:580` comment): document it with a description, not a JSON schema.

## The pinned signal shape

Required exactly `["signal_name"]`, `payload` optional, `requestBody.required: true` (measured `server.go:1640-1650`: the handler enforces `signal_name` only). Replace the inline request body with `{"$ref": "#/components/schemas/SignalRequest"}`; update `TestTheDocumentCarriesThePinnedDetails` to **resolve the `$ref`** and assert the resolved shape explicitly. Do not dig `.required` off the inline body and do not weaken the test: child D's fixtures type-check against this shape.

## Acceptance

- The pinned signal shape is asserted **in a test**, not only in the diff.
- Mutations recorded, each red FOR THE STATED REASON, restored, verified by content, unmutated green run after:
  (i) rename one component field the handler emits -> the pinned-signal test or the named operation's test fails for that reason;
  (ii) break one `$ref` -> the foundation's ref walk names it.
- `scripts/run-openapi-client-check.sh` exits 0; the `cmd/cleat-mcp` projection tests pass (the MCP tools build from literal start paths only — adding operations and `$ref`s is expected to be compatible; verify, do not assume).
- PR body: `Closes nothing.`; `Refs #4877`, `Refs #4935`; `no-changelog:` with the reason; **Deviations**: the start family has no documented response schema and its request body names only `input`/`entry_point` while the handler also accepts `concurrency_key`, `tenant_id`, `namespace`, `priority` and four timeout fields (permitted by `additionalProperties:true`, unnamed) — `TestTheStartOperationIsUnchanged` pins this; you may NOT fix it or weaken the test; record it. Also record the #4935 ordering deviation (implementation-boundary.md gap row 1 :687 prescribes the wire types 'land before #4877 documents them'; this task documents first and marks storage/topology fields non-contract as the interim — a deviation, not a permission).
- In the PR body, enumerate your family's inventory operations (`go test ./cmd/cleat-worker/ -run TestTheRouteInventoryIsWellFormed -count=1 -v` logs the counts; your slots must account for every non-dynamic operation in your entries — list them) as a one-time verification, not a published census.

## Coupling

- `cleat-4877c1-schema-foundation`: **TIGHT** — you consume its emitter, registries, ref walk, and the `WorkflowInstanceWire`, `EventRecordWire` and `StatusReplyWire` types. Edge required (parents).
- `cleat-4877c3-core-admin-wire`: **TIGHT, runs side by side** — both children edit `server.go`, in DISJOINT handler regions: yours are the workflow-family handlers listed under Files; C3's are the drain (`:749`), `defResponse` (`:3447`) and schedule-create (`:3335`) regions. No shared type, no shared list; a textual merge conflict, if one appears, is mechanical. Side-by-side is safe on that basis.