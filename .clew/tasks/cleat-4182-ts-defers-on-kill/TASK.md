cleat#4182: a killed TypeScript workflow must not lose its defers

**Scope, first line: the QuickJS interrupt surface — make every measured endless shape reach the poll, or bound the residue with a documented limit.**

## Why this task exists

TS defers run at the QuickJS interrupt poll (about once per 10,000 bytecode ops). A guest whose work never returns to the bytecode loop ends on the hard trap with its defers lost. Measured 2026-11-17: worst poll gap 26.2M fuel / 8.2 ms (`JSON.parse` of 200k elements); `"x".repeat(1_000_000)` reached no poll in 400M fuel or 2 s. This is the one remaining way a TS workflow loses cleanup on kill, and that guarantee is what tier 1 rests on.

## For this task

1. Evaluate the issue's options against measurements: an interrupt check inside the long-running native built-ins (repeat, JSON parse/stringify, regex, sort), a reserve covering the largest measured native gap, or a bound on a single native operation's cost. Pick one, state why, and measure the gap after the change.
2. Implement it in the bindings (`crates/cleat-js-plugin`), keeping the JS-facing semantics unchanged.
3. Acceptance: the existing D1 probes with the defer body running in every endless shape that has been measured — including a shape that previously never polled. Name any shape that still cannot reach the poll, and why it is or is not acceptable.
4. If a residue remains that no fix removes, state it as a documented limit that applies equally to every SDK, in `packages/cleat-ts/DIVERGENCES.md` and the contract-facing docs.

## Not for this task

- D2 (#4183), the suite coverage (#4181), or the `tiers.yaml` move (owner decision).

## Acceptance

- `Refs #4182`. A changelog fragment if the fix is user-visible; otherwise `no-changelog: bindings fix behind an unchanged API` with the reason.
- The body carries: the option chosen and why, before/after poll-gap measurements, the endless shapes covered, any residue, Deviations (or "none"), Not done.

CONTRACT.md is binding and wins where this file and it disagree.
