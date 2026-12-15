# Contract: cleat#4878 S2 — wire parity for the create-definition request

The base is current `develop` (includes #5051 S3 and #5052 S1). The PR targets `develop`.

## Files

- `cmd/cleat-worker/` (server.go `createDefRequest` and the create-definition handler, `wire_core.go`, `routes_core.go`, `openapi*.go`, their tests), a skip-ledger fragment if a new test can skip in CI, a changelog fragment, and operator docs only if they document the request shape.
- **Not**: `engine/**` (S1 landed `TaskQueue` and the store upserts), `migrations/**`, `cmd/cleat/**` (the CLI is S4), `.github/workflows/**`, `deploy/**`, the pin, `docs/design/deploy-targets.md`; `protocol/**` only if #4935's merged wire types live there and must gain the fields (name it in the PR).

## Behaviour

- `POST /api/definitions` accepts optional `task_queue`, `max_history_length` and `entry_point_schemas`.
- Omitted or empty `task_queue` is the S1 unspecified input: insert writes `default`, redeploy keeps the stored queue; non-empty writes/updates it through the same helper.
- `max_history_length` and `entry_point_schemas` map onto the existing engine fields; omitted keeps today's behaviour.
- ABI and minimum compatible version come from the binary metadata, defaulting to 1 when unreadable.
- Older clients that send none of the new fields are unchanged; `entry_points` stays accepted.
- Invalid input is refused as today; no existing field or response changes.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task did not create. Ephemeral database containers on loopback ephemeral ports only, `docker rm -f -v` on every exit path; never touch another session's container; never read, print or copy a credential.
- Dialect-gated tests: run per dialect with only that DSN, read the skips, add the skip-ledger fragment.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks the JSON names against design §3/§6, the queue mapping uses S1's helper, the OpenAPI component and shape tests match the struct, older-client behaviour is unchanged, and no S4/S5 work slipped in.

## Other

- **`Refs #4878`, `Refs #4930`** on their own lines. READY, not a draft.
- The body carries: the wire fields and mapping; the queue mapping; the entry_points/#4935 note; Deviations (or "none"); Not done.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
- Changelog: a fragment if the request surface is operator-visible, else `no-changelog: <reason>`.
