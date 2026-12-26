cleat#5219/#5250 + TypeScript side of #5243/#5200/#5201/#5239: TypeScript SDK parity fixes and decisions

Read cleat#5219, #5250, #5243, #5200, #5201, #5239 and the code at your base: `packages/cleat-ts/index.ts` and its `groups/` (`children.ts`, `updates.ts`, …), the TypeScript SDK tests, `crates/cleat-js-plugin/src/lib.rs`, `tests/hostcalls/inventory.json`, `tests/hostcalls/known-failures.json`, the TypeScript guest arm under `tests/hostcalls/`, `docs/design/cross-sdk-conformance.md`. TypeScript is tier 1 (cleat#4185), so every behaviour change here reaches users; one PR, in this order:

**1. #5219.** `ctx.random()` returns a decimal string where Go returns a number and Python an int; the shared case `durable-random` / `random/value` asks `shape: "u64"` and the shape check accepts the string. Make `ctx.random()` return the shared shape — decide number vs bigint against the ABI and how this SDK already returns i64 values; state the choice — and make the shape check refuse a string for that case. Remove the known-failure row when green; note any breaking TypeScript API change in the changelog fragment.

**2. #5250.** `ctx.setScope("order", "a:b")` throws a NUL-filled error message. `__cleat_set_scope` in `crates/cleat-js-plugin/src/lib.rs` strips `vo:` and the trailing `:` then `split_once(':')`. Decide the behaviour — round-trip an instance key containing `:` the way `a-b` does, or refuse it with a readable error — and pin it with a test; update the `a:b` note (#5211's) that the fixture worked around.

**3. #5243, TypeScript part.** `ctx.sideEffect` asks `__cleat_side_effect_recorded` first and no public member dispatches only the side-effect write. Add a public member that dispatches the direct write alone (as Go's `HostCalls.SideEffectWrite` and Python's `host_side_effect` do) and a TypeScript arm for the `side-effect` case, or record in the inventory why not; keep `ctx.sideEffect`'s existing behaviour. Do not touch the C#/Java/Rust halves of #5243.

**4. Decide and record: #5200, #5201, #5239.** For each — start a child alone / await one by run id (#5200), poll or complete an update by request id (#5201), dispatch `core:cleat_defer_phase` (#5239) — either add the small public member and run the conformance case, or mark the identity permanent in the conformance inventory/guard with the reason that `ctx.child` / `dispatchUpdates` / the entry wrapper's `drainDefers` is the intended path. Either way the pending count for typescript does not grow and the identity is no longer `listed pending`.

**5. Ledger.** Update `tests/hostcalls/inventory.json` and `known-failures.json` for every TypeScript row above that changes; keep the guard scripts green.

Verify: the TypeScript SDK tests (`npm test` in `packages/cleat-ts` as the repo runs them), the hostcalls TypeScript leg command `docs/design/cross-sdk-conformance.md` documents, and the inventory/known-failure guard scripts. Mutants for the changed decisions where practical.

Not in scope: Rust/Java/C# items (#5197, #5198, #5232, #5208, #5242's Rust/Java halves, #5202–#5206), Intl (#5131, deferred), engine behaviour.

PR: READY; `Closes #5219`, `Closes #5250`, `Closes #5200`, `Closes #5201`, `Closes #5239` on their own lines, `Refs #5243`, `Refs #4193`; body Summary, Verification (commands and result lines), Deviations (or none), Not done; commits end with trailers contiguous and last; merge by the agent; never merge on red.
