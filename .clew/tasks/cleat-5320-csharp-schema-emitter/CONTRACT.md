# Contract: cleat-5320-csharp-schema-emitter (C# build emits <wasm>.schema.json; typed-but-permissive)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `packages/cleat-csharp/generator/EntryGenerator.cs`
- `packages/cleat-csharp/build/Cleat.Sdk.targets`
- `packages/cleat-csharp/build.sh`
- `cmd/cleat/build_csharp.go`
- `cmd/cleat-worker/server.go`
- `docs/how-to/deploy-workflows.md`
- **Not**: Java or Rust emitters; the validator (`internal/jsonschema/validate.go`); Go/Python/TypeScript emitters; the C# conformance bindings (`packages/cleat-csharp/src/Bindings/`). New tests under tests/csharp/ (name them in the PR). Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- **Typed-but-permissive (owner decision):** every entry gets a schema; the strongest provable type/fields are emitted, unprovable parts widen to `{}`; no entry is omitted; no schema refuses an input the STJ decoder accepts (the decoder-agreement test proves it on paths (a) and (b)).
- `string` input → `{}`, never `{"type":"string"}`; `JsonElement`/`JsonNode` → `{}`; DTO members respect `[JsonPropertyName]`, `[JsonIgnore]`, `[JsonRequired]`/`required`, the source-generation naming policy, converters and polymorphism (unsupported → widen).
- Only keywords the validator enforces are emitted (`type`, `properties`, `required`, `items`); the schema is bounded below the deploy depth limit.
- The sidecar is written next to the module as `<wasm>.schema.json` in the TS slice's shape; a missing/unreadable schema builds untyped; the stale SDK list at `cmd/cleat-worker/server.go:1374` and `docs/how-to/deploy-workflows.md` is fixed.
- Tests live under tests/csharp/ only; the tier-2 toolchain gate and skip ledger apply; each guard is mutated red and restored; `make guards`.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #5320` or `Refs #5320` on its own line; body: per-shape emitted/widened table, the sidecar wiring, each command with its result line, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5320-csharp-schema-emitter` and nothing else. Merge is by the agent; never merge on red.
