# Contract: cleat-5185-child-await-stop-source (the three child awaits carry a stop in their WIT result; component drains unwind)

serial-after: cleat-5424-hostcalls-wait-for-event-arms (same tests/hostcalls inventory.json, known-failures.json and guard files; the wait-for-event arms merge first)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `python-sdk/wit/cleat.wit` (the three `durable-await-*` signatures)
- `engine/component_callbacks.go` (`stopAtPendingChildAwait` and the three callbacks, the callback type map ~:1809)
- `engine/component_cgo.go` only if the C backend needs the same change (name it)
- `engine/component_wit_type_map_covers_every_import_test.go`
- `wasm/component_rewrite.go`, `contract/capabilities.yaml` (the child-await mappings)
- `python-sdk/cleat_sdk/_wit/wit_world/imports/durable_children.py` (regenerated per python-sdk/wit/README.md, or hand-edited with the regeneration marked UNMEASURED), `python-sdk/cleat_sdk/host_calls.py`, python-sdk tests
- every other SDK's binding of these WIT imports that the change requires (`packages/cleat-csharp/src/Bindings/HostCalls.Wait.cs` or Children.cs, `crates/cleat-java/.../HostCalls.java`, `crates/cleat-sdk/src/host_calls.rs`, `packages/cleat-ts/host-calls.d/children.json` — name which bind the WIT imports and were changed)
- `engine/testdata/csharp_defer_order/wit/cleat.wit` if it is a copy of the WIT and must move with it
- `tests/hostcalls/cases/durable-await-child.json`, `tests/hostcalls/cases/durable-await-all-children.json`, `tests/hostcalls/cases/durable-await-any-child.json`, `tests/hostcalls/known-failures.json`, `tests/hostcalls/inventory.json`, `tests/hostcalls/guard/*` (as the guard rules require)
- `ABI.md`, `docs/design/cross-sdk-conformance.md`
- engine unit tests for the callbacks (existing file or new — name it)
- `scripts/skip-ledger.d/5185-*.md` only if a conditional skip or a testdata fixture is added
- `changelog.d/5185-*.md` if `scripts/check-changelog.sh origin/develop HEAD` requires a fragment
- **Not**: the host-readable suspended flag, #5424's wait-for-event rows, #5181's Go departure, the store/event-write code (#4537), `durable-poll-child` and other host calls, `go.mod`.

## Reviewer hot spots

- The new WIT result cannot be mistaken for a child result or a failure; the engine answers a pending child await with it in the ordinary segment, a defer segment and the guest's own drain; the trap and the `""` answer are gone for all three awaits.
- Every component guest binding unwraps the new result and stops its drain (R1); the `""` readings are removed; the SDKs changed are listed and the unmeasured regenerations named.
- The known-failures entries citing #5185 are gone; the Python `wit:durable-await-*` pending rows move to covered as the guard requires; #5181/#5424 rows untouched; the guard's exception narrowed to what is true.
- `ABI.md` O1/R1/R2 updated; the type-map test; a mutant (answer `""`/trap again) red then restored; `bash scripts/lint.sh`; every claim READ / MEASURED / UNMEASURED.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. **Data boundary (SECURITY.md):** no credential, token or key value in a test, a log or the PR body.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #5185` on its own line; body: the WIT shape, the engine change, the SDKs changed, each command with its result line, per-claim status, the mutant, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5185-child-await-stop-source` and nothing else. Merge is by the agent; never merge on red.
