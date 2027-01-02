# Contract: cleat-5437-wait-event-timeout-conformance (converge the core-ABI SDKs on Go's pre-host wait-for-event timeout refusal; pin the cases)

serial-after: cleat-5424-wfe-close (and its children cleat-5424-wfe-foundation-python-rust, cleat-5424-wfe-csharp-arms, cleat-5424-wfe-java-resumable, cleat-5424-wfe-ts-resumable: they edit the same SDK wrappers and case files, so their PRs merge first)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `crates/cleat-sdk/src/host_calls.rs` (`wait_for_event_ms` — refuse zero/negative pre-host; max-i64 saturation as Go)
- `crates/cleat-java/src/main/java/cleat/HostCalls.java` (`waitForEventMs`)
- `packages/cleat-ts/groups/plugins.ts` (`waitForEvent`)
- `packages/cleat-csharp/src/Bindings/HostCalls.Wait.cs` (`WaitForEventMs`)
- `python-sdk/cleat_sdk/host_calls.py` (`wait_for_event_ms` — refuse instead of clamping a negative)
- `tests/hostcalls/cases/durable-wait-for-event-resumable.json` and `tests/hostcalls/cases/durable-wait-for-event.json` only if the plain wait's case needs the same halves
- `tests/hostcalls/known-failures.json`, `tests/hostcalls/inventory.json`, `tests/hostcalls/calls.json` as the suite requires for the #5437 entries
- the SDK unit tests beside each wrapper (Rust `crates/cleat-sdk/tests/*` or in-module, Java `crates/cleat-java/src/test/...`, TS `packages/cleat-ts/**/*.test.ts`, C# `packages/cleat-csharp/...Tests`, Python `python-sdk/tests/test_wait_for_event.py`) — name each changed
- `ABI.md` if the rule is stated there (it is the conformance reference)
- `scripts/skip-ledger.d/5437-*.md` only if a conditional skip or fixture triggers one
- `changelog.d/5437-*.md` only if the repo's changelog-fragments guard requires a fragment
- **Not**: `engine/wait_for_event.go` or the host's timeout answer (the host side is unchanged), `cleat/runtime_signals.go` unless Go's own text must change to match the rule (it is the reference — say if so), other hostcalls, #5181's plain-wait public-binding row, `crates/cleat-*/`/`packages/cleat-ts/` code outside the wait wrapper and its tests.

- Run `python3 scripts/check-changelog-fragments.py` (do not edit it); it names the fragment or exemption.

## Reviewer hot spots

- Every core-ABI SDK refuses zero and negative before any update poll or host call, with the same rule as Go (`rounds to 0ms`); the largest i64 timeout saturates as Go does; no SDK dispatches a zero/negative timeout.
- The case file states one rule for all core-ABI SDKs; the known-failures/inventory/calls changes cite #5437 with measured wording (or say which legs the job measures and which are UNMEASURED here).
- The SDK legs: per-SDK hostcalls commands with their result lines; the mutant (one SDK's guard removed → its leg red, restored).
- Evidence: per-SDK legs, `go test ./tests/hostcalls/...`, the SDK unit tests, `make lint` parts, `scripts/pre-push-guards.sh`, the changelog guard. Every claim READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #5437` on its own line; body: Go's rule quoted, each SDK old→new, the case/known-failures changes, each command with its result line, per-claim status, the mutant, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5437-wait-event-timeout-conformance` and nothing else. Merge is by the agent; never merge on red.
