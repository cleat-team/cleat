cleat#4878 S2: extend the create-definition wire request with task_queue, max_history_length and entry_point_schemas

## Why this task exists

Slice S2 of `docs/design/deploy-targets.md` §10 (the deploy-target chain: S1 `task_queue` on `engine.WorkflowDef` and the three store upserts merged in #5052; S3 the target interface merged in #5051). S4 (the worker target) depends on S2; S6 verification depends on S4 and S5. The design's §3 field gap is the request's job: `createDefRequest` (`cmd/cleat-worker/server.go:65`) carries `name`, `version`, `wasm_bytes_base64`, `entry_points`, `plugin_deps` and the two override bits, but not the queue, the history length or the entry-point schemas that `cleat deploy` writes.

## For this task (design §10 S2)

1. Extend `createDefRequest` with optional `task_queue`, `max_history_length` and `entry_point_schemas` (names and JSON shapes as the design's §3/§6 state; read the design, do not guess).
2. Map an omitted or empty `task_queue` to the S1 unspecified input (`workflowDefTaskQueueParams` from #5052): an empty queue on insert writes `default`, on redeploy it keeps the stored queue; a non-empty value writes or updates it. Do not re-implement the rule in the handler.
3. Map `max_history_length` and `entry_point_schemas` onto the existing engine fields; omitted keeps today's value. Read ABI and minimum compatible version from the binary metadata, both defaulting to 1 when metadata is unreadable, as the design says.
4. Coordinate `entry_points` with #4935's merged wire types: read the merged tree (`cmd/cleat-worker/wire_core.go`, `protocol/` if #4935 moved anything there) and keep `entry_points` accepted for older clients as the design says; record in the PR if #4935's outcome changes any of this.
5. Update the wire shape tests (`cmd/cleat-worker/wire_core_test.go:287-438`) and the generated/served OpenAPI component (`cmd/cleat-worker/openapi*.go`, routes) so the new optional properties are declared; run the OpenAPI and route guards.
6. Tests: each new field accepted and persisted; omitted keeps today's stored value / queue behaviour; an invalid value refused as the handler refuses invalid input today; the empty vs non-empty queue cases on a redeploy; metadata-unreadable defaults.
7. If the design and the merged tree disagree on a point, record it as a Deviation or a finding in the PR body; do not edit the design doc.

## Not for this task

- S4 worker target (`--worker-url`/`CLEAT_API`), S5 MySQL/SQL Server direct dialects, S6 verification, S7 docs.
- Engine changes (`engine.WorkflowDef` and the stores already carry `TaskQueue` from S1), the CLI (`cmd/cleat`), migrations.

## Acceptance

- `Refs #4878`, `Refs #4930`. Targeted suites, the OpenAPI/route guards and tree-scanning guards green; each new assertion has its red-before.
- The body carries: the wire fields and their mapping; the queue mapping; the entry_points/#4935 note; Deviations (or "none"); Not done.
- Changelog fragment if the request surface is operator-visible, else `no-changelog: <reason>`.

CONTRACT.md is binding and wins where this file and it disagree.
