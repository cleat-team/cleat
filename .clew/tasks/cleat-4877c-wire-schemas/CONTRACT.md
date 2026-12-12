**Parent:** cleat-4877-openapi-whole-api

## Goal

Declared wire components for every response and request body, in depth, with the `x-cleat-non-contract` marking that keeps this from freezing storage fields as contract ahead of #4935. **No response change** — the wire shapes must match what the handlers serialise today, field for field.

## Files

- New: `cmd/cleat-worker/wire_types.go` (the mirror structs), `cmd/cleat-worker/wire_schema.go` (the reflect -> JSON-Schema emitter).
- Edit: `openapi_components.go` (emit the components), `cmd/cleat-worker/openapi.go` (the renderer emits `$ref`s to the components — B rendered the signal body inline, so replacing it with a `$ref` is a renderer change and openapi.go is in scope for C), the inventory entries' request/response slots in `routes*.go`, `openapi_test.go`.

## Deliverables

1. Mirror structs, measured wire-field counts as of 2026-12-12: `WorkflowInstanceWire` (29 wire fields — the storage struct has 33 json tags, 4 of them `json:"-"`; do not publish the tag count as the wire count), `EventRecordWire` (87), plus `WorkflowDef`, `Schedule`, `PromiseInfo`, `WorkflowSummary`, `LibraryInstall`, `LibraryBundleSummary`, `PluginInfo`, `ChangeFeedRow`, `DrainStatus`, and the request bodies that have no declared type today: signal, cancel, retry, update, promise resolve/reject, routing rule, tags, allowed-signals, create definition, install library, mint key, tenant policy, schedule create, retention sweep, provision tenant, recovery key.
2. The emitter: struct tags -> JSON Schema (type/format; `time.Time` -> `date-time`; `json.RawMessage` -> `{}`; deterministic — every slice sorted, no map iteration order in the output). **TWO requiredness rules, stated in the emitter's doc comment because they differ:** (a) RESPONSE mirrors derive `required` from the absence of `omitempty` — a response field the server always serialises is required; (b) REQUEST mirrors take requiredness from **what the endpoint enforces, declared explicitly on the mirror** (not derived from `omitempty`, which describes Go marshalling, not endpoint validation — deriving it would mis-derive this exact body: `server.go:1735`'s `payload` tag carries no `omitempty`, yet `server.go:1740` enforces only `signal_name`). The signal operation's request schema is **pinned: required exactly `["signal_name"]`, `payload` optional, `requestBody.required: true`** — this is the shape child B rendered inline and child D's fixtures type-check against; C's component replacement must not change it.
3. A **two-way json-tag comparison test** against the engine types (`engine/store_types.go`, `engine/types.go`): add a field to the storage struct -> red until the mirror gains it; add a field to the mirror the wire does not carry -> red. Vacuity check included. This is the guard that stops the mirror drifting.
4. **`x-cleat-non-contract: true`** on storage/topology fields (`assigned_to`, `generation`, `next_wake_at`, `reclaim_count`, `completed_by`, `pending_terminal_status`, ...), and a document-level note that #4935 will replace them with declared wire types. The PR body states this #4935 ordering decision out loud (the alternative — blocking on #4935 — was considered and declined).
5. A test that walks every `$ref` in the served document and resolves it (no dangling references).
6. Components plugged into the inventory entries' request/response slots; the renderer emits `$ref`s. `GET /api/workflows/{id}` with `?key=` returns query state instead of the instance — one operation, two response shapes; document the variant on the operation.

## Acceptance

- `go build`/`go vet` green; targeted suites green (tier 1, no skips); the emit test and openapi_test green; `make wasmtime-archive` first in a fresh worktree (CLAUDE.md rule 8).
- **The signal operation's request schema after C's change is exactly what B pinned:** `required: ["signal_name"]`, `payload` optional, `requestBody.required: true` — assert this in a test, not just in the diff (child D's fixtures depend on it; see Coupling).
- Mutations recorded: (i) add a field to an engine storage struct -> the tag test names it; (ii) add a field to a mirror the wire does not carry -> red; (iii) break one `$ref` -> the ref-walk test names it. Red for the stated reasons, then restored and verified.
- `Closes nothing.` on its own line; `Refs #4877`, `Refs #4935`. `no-changelog:` in the PR body.
- Public wording; the 29/87 field counts labelled measured 2026-12-12 with the re-derivation command (`grep -c 'json:"'` per struct, minus `json:"-"`).