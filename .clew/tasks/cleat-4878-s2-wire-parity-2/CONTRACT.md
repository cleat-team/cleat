# Contract: cleat#4878 S2 — wire parity for the create-definition request

The base is current `develop` (includes #5051 S3 and #5052 S1). The PR targets `develop`. Second run after the redrafted `cleat-4878-s2-wire-parity`.

## Contract revision (coordinator, 2026-12-15, round 3)

Made after the plan_review impasse on run 4e4fadb8 (reviewer 1 PASS with 2 SHOULD_FIX; reviewer 2 BLOCKER):

- **Storage input limits return 400.** Before any write, the handler validates the raw JSON that will be stored for `entry_point_schemas` (and any new JSON-valued field it adds) against the target column input limits: PostgreSQL `jsonb` numeric range and MySQL's JSON nesting-depth limit. A document whose JSON number is outside PostgreSQL's numeric range (for example `{"Run":{"result":{"maximum":1e200000}}}`) or whose nesting depth exceeds MySQL's limit is refused with the existing 400 validation response, with no definition written, on every dialect. Add raw-request regression cases with valid controls (out-of-range number; over-depth document with a control at/below the limit), a PostgreSQL case asserting 400 and no stored definition, and a mutation that bypasses the check to show the store rejection (red-before).
- **D7 (exposure from `entry_point_schemas`) is dropped from this PR.** The existing exposure computation and deployment exposure are unchanged; no new 400 arm for exposure and no exposure test/mutation (M12). Record in the PR body as a finding for S4/S7: a Python sidecar declaring `internal` is stored with `exposure = auth` over HTTP.
- **Mutation order and time budget.** The plan's verification section states the order: round-1/round-2 blocker mutations M5, M6, M10, M11/M15/M16 first; pure-function ones M3, M4, M8, M9, M13 next; shape ones M14, M17, M18 last. Independent mutations that touch different tests may share one build. Any mutation not run is listed in the PR body as UNMEASURED with its reason.

## Files

- `cmd/cleat-worker/` (server.go `createDefRequest` and the create-definition handler, `wire_core.go`, `routes_core.go`, `openapi*.go`, their tests), a skip-ledger fragment if a new test can skip in CI, a changelog fragment, and operator docs only if they document the request shape.
- **Not**: `engine/**` (S1 landed `TaskQueue` and the store upserts), `migrations/**`, `cmd/cleat/**` (the CLI is S4), `.github/workflows/**`, `deploy/**`, the pin, `docs/design/deploy-targets.md`; `protocol/**` only if #4935's merged wire types live there and must gain the fields (name it in the PR).

## Behaviour

- `POST /api/definitions` accepts optional `task_queue`, `max_history_length` and `entry_point_schemas`.
- Omitted or empty `task_queue` is the S1 unspecified input: insert writes `default`, redeploy keeps the stored queue; non-empty writes/updates it through the same helper.
- `max_history_length` and `entry_point_schemas` map onto the existing engine fields; omitted keeps today's behaviour.
- ABI and minimum compatible version come from the binary metadata, defaulting to 1 when unreadable.
- Older clients that send none of the new fields are unchanged; `entry_points` stays accepted.
- Invalid input is refused as today, including valid-JSON documents the target column's input limits would reject (PostgreSQL numeric range, MySQL nesting depth), with the existing 400 and no definition written.
- Exposure resolution is unchanged: `entry_point_schemas` does not feed exposure in this PR.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task did not create. Ephemeral database containers on loopback ephemeral ports only, `docker rm -f -v` on every exit path; never touch another session's container; never read, print or copy a credential.
- Dialect-gated tests: run per dialect with only that DSN, read the skips, add the skip-ledger fragment.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks the JSON names against design §3/§6, the queue mapping uses S1's helper, the storage-limit 400 check runs before any write and covers the raw stored bytes, D7 is absent, the OpenAPI component and shape tests match the struct, older-client behaviour is unchanged, and no S4/S5 work slipped in.

## Other

- **`Refs #4878`, `Refs #4930`** on their own lines. READY, not a draft.
- The body carries: the wire fields and mapping; the queue mapping; the entry_points/#4935 note; the storage-limit admission check; Deviations (or "none"); Not done (including the dropped D7 sidecar exposure finding for S4/S7 and the negative max_history_length note).
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
- Changelog: a fragment if the request surface is operator-visible, else `no-changelog: <reason>`.
