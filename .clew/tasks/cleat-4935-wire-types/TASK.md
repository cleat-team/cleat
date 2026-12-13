cleat#4935: the developer-plane routes send declared wire types, not engine storage structs

**Scope, first line: the HTTP responses of `cmd/cleat-worker`'s developer routes. Declared types with today's fields; no field removed.**

## Why this task exists

`GET /api/workflows`, `/api/workflows/{id}`, `/terminal`, `/api/instances/{id}`, `/api/dead-letters` send `engine.WorkflowInstance` whole — 29 JSON fields, including `assigned_to`, `next_wake_at`, `generation`, `reclaim_count`, `pending_terminal_status`, `completed_by`, which exist because of how the database tier claims and fences a run. The history route sends `[]engine.EventRecord` with row-offset pagination and an exact `X-Total-Count`. `/api/versions` sends `[]engine.WorkflowDef` (including `gc_eligible`, which `/api/definitions` deliberately hides); `/api/promises`, `/api/schedules`, `/api/libraries`, `/api/plugins` send engine/plugin types; `engine.MissingPlugin` has no JSON tags, so the 422 keys are Go field names. #4877's document now describes the responses as they are, so this change keeps every field and marks the storage/topology ones non-contract.

## For this task

1. A **declared wire type per route** with the same JSON fields (breaking no client), produced at the existing copy point `engine.RedactWorkflowInstanceForEgress` rather than a new one. The worker's types match — or are shared with — `cleat/backendkit`'s models, so there is one definition; say which and why.
2. **Mark the storage/topology fields non-contract** in the declared types' doc comments (`assigned_to`, `next_wake_at`, `generation`, `reclaim_count`, `pending_terminal_status`, `completed_by`, `gc_eligible` and whatever the reading shows), one clause each: they describe the database tier's mechanics and a second implementation need not send them. Do not remove them; the in-tree dashboard reads `assigned_to` and `next_wake_at`.
3. `MissingPlugin` gets explicit JSON tags; state what the 422 body keys become (a compatibility break — say so and check the in-tree consumer).
4. **The OpenAPI components** for these routes: point them at the declared types (the #4877 generator renders declared components), keeping the document's field set identical apart from the contract marking.
5. The history route's offset and exact `X-Total-Count`: keep the behaviour, and let the declared type's doc state that it is listing semantics, not a storage contract.
6. Tests: a test per route that the response's field set equals the declared type's (red-before: add a field to the engine struct and watch the wire test fail before the declared type does).

## Acceptance

- `go build`, `go vet`, targeted suites and the tree-scanning guards green; each new test's red-before.
- The document's field sets unchanged apart from the non-contract marking; `go test ./cmd/cleat-worker/` green.
- `Closes #4935`, `Refs #4930`, `Refs #4877`. One changelog fragment (declared response types; the MissingPlugin key change is the only client-visible one).

CONTRACT.md is binding and wins where this file and it disagree.
