cleat#5437: converge the core-ABI SDKs' wait-for-event timeout rule on Go's pre-host refusal; pin the zero, negative and max-i64 cases

Read cleat#5437 (the cross-SDK conformance suite states the wait-for-event timeout cases once for every core-ABI SDK and the SDKs disagree), `tests/hostcalls/cases/durable-wait-for-event-resumable.json` (its core halves for a zero timeout, a negative timeout and the largest `i64` timeout), `cleat/runtime_signals.go` (`WaitForEvent`: the refusal before `DispatchUpdates` and before any host call, its text `rounds to 0ms`, and the saturation #5425 added), and each SDK's wrapper: `crates/cleat-sdk/src/host_calls.rs` (`wait_for_event_ms` — dispatches zero/negative unchecked), `crates/cleat-java/src/main/java/cleat/HostCalls.java` (`waitForEventMs` — same), `packages/cleat-ts/groups/plugins.ts` (`waitForEvent` — refuses negative with its own text), `packages/cleat-csharp/src/Bindings/HostCalls.Wait.cs` (`WaitForEventMs` — turns a non-positive timeout into 0 and dispatches), `python-sdk/cleat_sdk/host_calls.py` (`wait_for_event_ms` — clamps negative to 0).

**The decision (owner, 2027-01-02): converge on Go's pre-host refusal.** Every core-ABI SDK refuses a zero or negative timeout before it polls updates or calls the host — the same behaviour and the same rule as Go's `WaitForEvent` (`rounds to 0ms`; name the per-SDK message in the PR and keep the rule one), and saturates the largest `i64` timeout as Go does. No SDK dispatches a zero or negative timeout to the host.

**For this task.** ONE PR to `develop`, READY, `Closes #5437`, branch `feature/cleat-5437-wait-event-timeout-conformance`:

1. **Read and quote Go's rule at your head** (`WaitForEvent`, its refusal text and placement before the dispatch point, the max-i64 path) — it is the reference.
2. **Apply the refusal in each departing SDK**: Rust and Java (refuse before dispatch), TypeScript (align its refusal with Go's rule/text), C# (refuse instead of 0), Python (refuse instead of clamping a negative; keep its `_seconds_to_timeout_ms` path consistent). Where a plain and a resumable wrapper share the guard, both get it.
3. **Pin it in the conformance suite**: make the case file state the one rule for every core-ABI SDK (the `L.timeout.neg` / `L.timeout.zero` / `L.timeout.max` core halves and any case the plain wait needs), measure each SDK's leg, and update `tests/hostcalls/known-failures.json`, `tests/hostcalls/inventory.json` and `tests/hostcalls/calls.json` so the #5437 departures clear (or, where a core half stays component-only, say why with the measured result). Note which SDK legs you could run here and which the PR's CI job measures.
4. **Verify** (each command with its result line): per-SDK hostcalls legs (go, python, csharp, java, rust, typescript — name the command and what ran), `go test ./tests/hostcalls/...`, the affected SDK unit tests, `make lint` (parts triggered), `scripts/pre-push-guards.sh` for the changed paths, `python3 scripts/check-changelog-fragments.py` (a user-visible behaviour change likely needs `changelog.d/5437-*.md` — say).
5. **Not in scope:** the host side (`engine/wait_for_event.go`) and the host's timeout answer, other hostcalls, #5181's plain-wait public-binding question (its row stays as it is), the #5424 arm work (already on develop when this starts).

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push; never seek or print a credential. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #5437` on its own line; body: Go's rule quoted, each SDK's old→new behaviour and message, the case files and known-failures/inventory changes, each command with its result line, per-claim status (READ / MEASURED / UNMEASURED), the mutant (one SDK's guard removed → that SDK's leg red, restored), Deviations (or none), Not done, containers created (or none).

CONTRACT.md is binding and wins where this file and it disagree.
