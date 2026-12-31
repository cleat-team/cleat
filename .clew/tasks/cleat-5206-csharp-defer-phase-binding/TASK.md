cleat#5206: a public C# binding for durable-defer-phase so a conformance case can call it (C# instance of #5192)

Read cleat#5206, cleat#5192 (closed — read how Go, Python and TypeScript resolved the same gap and the resulting inventory/guard entries), cleat#4193, `packages/cleat-csharp/src/Bindings/HostCalls.cs` (the `internal static SetDeferPhase`), `packages/cleat-csharp/src/Runtime/DeferTable.cs` (its only callers: `Drain` and `EntryHost.RunDeferred`), `tests/hostcalls/inventory.json` (the C# object, `ambient.outside` for `wit:durable-defer-phase`, `listed pending`), `tests/hostcalls/guard/check.go` and `tests/csharp/unbound.d/e.txt`.

**Today (READ the issue):** `durable-defer-phase` has no public C# binding a conformance arm can call — only the `internal static HostCalls.SetDeferPhase`, reached ambiently from the entry wrapper. The op-table check has no method to name.

**For this task.** ONE PR to `develop`, READY, `Closes #5206`, branch `feature/cleat-5206-csharp-defer-phase-binding`:

1. **Make the op callable by a conformance case, following #5192's resolution** (the inspector's own pattern for the other SDKs): add a public `HostCalls` method an arm can call that dispatches `durable-defer-phase` (same wire op, same args/result as `SetDeferPhase`), or — if #5192's accepted rule for an identity reached only ambiently is a guard rule — add that rule for C# instead; read the closed issue and pick the route it took, not a new one.
2. **Move the inventory rows:** `wit:durable-defer-phase` leaves `ambient.outside` / `listed pending` in the C# object and matches the state the other SDKs' entries have (a conformant case or the guard rule #5192 established); the guard test must pass.
3. **Keep the ambient path:** `DeferTable.Drain` and `EntryHost.RunDeferred` keep working; no behaviour change to when defer phases run.
4. **Tests:** C# generator/binding test for the new public method; a conformance case row if the inventory requires one (hostcalls arm, Go/Python/C# legs as the suite runs them); `tests/csharp/unbound_drift_test.go` stays green; the hostcalls runner inventory test.
5. **Verify** (each command with its result line): the C# build/test commands the repo uses for `packages/cleat-csharp` (report if a toolchain cannot run on this machine and label UNMEASURED), the hostcalls inventory/guard tests, `bash scripts/lint.sh`, `scripts/check-changelog.sh origin/develop HEAD` (a fragment only if the changelog rules count it — say which).
6. **Not in scope:** removing `durable-register-query-handler` from the WIT (#4108); other C# unbound entries; the TS/Go/Python bindings (already done in #5192).

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #5206` on its own line; body: the route taken and why, the inventory diff, each command with its result line, Deviations (or none), Not done, containers created (or none); every claim carries READ, MEASURED or UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
