cleat#4259: a missing callback registry entry traps with an error naming the id; a nil handler stays a silent success, deliberately

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/component_cgo.go` (the guard at the top of `goComponentCallback`, ~1469-1472) and its tests under `engine/`, one `changelog.d/` fragment. It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists — and why now

cleat#4259 (found by cleat-review3 reviewing #4258): `goComponentCallback`'s guard reads `if entry.backend == nil || entry.backend.handler == nil { return nil }` — both halves return a silent success that writes no results, so a guest receives zero values and carries on. After #4258 a missing entry can only mean a bug (ids are minted from a counter, never reused; an execution removes its entries only after its store, linker and component are released). cleat-review3 measured the consequence: with **every** callback entry removed before the guest ran, **only the new leak test noticed — 61 of the other 62 component tests stayed green**, because nothing can tell a callback that ran from one silently skipped. **Land it before residency (#4162):** a parked instance will outlive `ExecuteComponentCGo` and must hold its scope across the park, and a trap here is what makes a mistake in that design visible instead of silent.

**The two halves of the condition are NOT the same, and a fix must not conflate them.** `entry.backend == nil` (entry missing) is the bug above and should **trap**, with an error naming the id. `entry.backend.handler == nil` (a backend with no session attached) is **deliberate and common** — the same nil check is repeated across the dispatchers (`engine/component_callbacks.go:63, 92, 130, 165, 179, 192, 205, 226, 239, 266, …`) and tools and tests run components with no handler. Making that half trap would break them; it is out of scope unless someone decides otherwise, and this task does not.

**Read at your head, and quote what you find:** the guard and the switch it fronts; `lookupCB` and how ids are minted/removed (#4258); the dispatchers' handler-nil checks; the leak test #4258 added; how a wasmtime error/trap surfaces to a Python and a C# guest (the SDK's error type on each side).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4259` on a line of its own, whose body says "Closes nothing."**

1. **Trap only the missing entry:** when `lookupCB` returns no entry (`entry.backend == nil`), return a wasmtime error (a trap) whose text names the **id**; `entry.backend.handler == nil` keeps returning `nil` exactly as today. State both in the code comment.
2. **Choose the message after measuring, not before:** show what a Python guest and a C# guest actually see on a trap of this kind (the SDK's error surface for each), then state the message you chose and why it is the one they will read.
3. **The known positive, measured:** the "release-before-the-guest-runs" mutant — every callback entry removed before the guest runs — must make the affected tests **fail with the trap**, where today they pass. Show the same setup red before the change (quote what you measured: how many of the component tests noticed before — cleat-review3 says 1 of 62 — and how many after), and **name the tests that still pass silently**, so the improvement is measured rather than assumed.
4. **A test that pins both halves:** missing entry → trap naming the id; backend with a nil handler → success and no results written (quote an existing test that relies on that, so the deliberate half is held by a second, independent assertion).
5. **One `changelog.d/` fragment** (`fixed:` — a missing callback entry traps by name instead of succeeding silently).

**Not for this task:** making the handler-nil half trap; the dispatchers; residency (#4162); the id minting; any migration.

## Acceptance

- A missing entry traps with the id named; a nil handler still succeeds silently; the release-before-the-guest mutant is shown red after the change and its before/after counts are in the body; the Python and C# trap surfaces are quoted.
- `gofmt`, `go vet`, the component tests (state the set, and the build tag if the cgo path needs one).
- What the task asks for is built, or the PR says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
