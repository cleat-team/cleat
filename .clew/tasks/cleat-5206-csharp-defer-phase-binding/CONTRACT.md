# Contract: cleat-5206-csharp-defer-phase-binding (public C# binding for durable-defer-phase)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `packages/cleat-csharp/src/Bindings/HostCalls.cs`
- `packages/cleat-csharp/src/Runtime/DeferTable.cs`
- `packages/cleat-csharp/generator/EntryGenerator.cs`
- `tests/csharp/unbound.d/e.txt`
- `tests/hostcalls/inventory.json`
- `tests/hostcalls/guard/check.go`
- `docs/design/cross-sdk-conformance.md`
- **Not**: `packages/cleat-csharp/src/Bindings/HostCalls.Signals.cs`, `packages/cleat-csharp/src/Bindings/HostCalls.Promises.cs` (owned by an open PR); `python-sdk/wit/cleat.wit` or the WIT removal (#4108); other C# unbound entries. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- The route is #5192's own, not a new scheme; `wit:durable-defer-phase` is no longer `ambient.outside`/`listed pending` for C# in the state the other SDKs reached.
- The ambient defer-phase path (`DeferTable.Drain`, `EntryHost.RunDeferred`) is unchanged in behaviour.
- Inventory/guard/drift tests pass; the C# build/test result is given with its command or labelled UNMEASURED; `bash scripts/lint.sh`; `scripts/check-changelog.sh origin/develop HEAD`.
- Only the listed files changed.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #5206` on its own line; body: what changed, the inventory diff, each command with its result line, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5206-csharp-defer-phase-binding` and nothing else. Merge is by the agent; never merge on red.
