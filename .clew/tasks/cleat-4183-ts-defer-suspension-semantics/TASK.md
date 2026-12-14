cleat#4183: one defer-suspension rule for every SDK, then make TypeScript match it

**Scope, first line: a design decision plus the TypeScript change and a cross-SDK fixture — not a unilateral fix.**

## Why this task exists

In a TypeScript defer drain, once one body suspends, the bindings refuse every later call, so the remaining bodies run but record nothing (`guarded()`, `crates/cleat-js-plugin`). Rust's `run_deferred` keeps accepting host calls from later bodies. Same cleanup code, two behaviours, and no fixture holds either.

## For this task

1. **Decide the rule once, for every SDK** (Go, Python, Rust, Java, TypeScript, C#): after one defer body suspends, may the later bodies still call the host? Weigh what each answer does to: a defer that sleeps then writes a plugin row (the common shape); the drain's bounded fuel; replay determinism; and what the other SDKs actually do today (measure by fixture, do not assume).
2. Record the decision in the contract-facing docs (`packages/cleat-ts/DIVERGENCES.md` plus wherever the SDK contract states defer semantics) as a normative rule, with the SDKs that already match and those that do not.
3. Make TypeScript match the decision (a change in `guarded()` or its call sites), and pin it with a fixture that suspends inside a defer body, run in **every** SDK — the fixture is the deliverable that stops the two behaviours diverging again.
4. If the decision is that the current TypeScript behaviour is correct, then Rust changes instead; either way the fixture and the doc rule land here.

## Not for this task

- D1 (#4182: defers lost when the guest never polls).
- Any other divergence row.

## Acceptance

- `Refs #4183`. A changelog fragment if an SDK's behaviour changes; otherwise `no-changelog: semantics pinned, no behaviour change` with the reason.
- The body carries: the rule, the evidence for what each SDK does today, the change (or the no-change decision and the Doc), the cross-SDK fixture's results, Deviations (or "none"), Not done.

CONTRACT.md is binding and wins where this file and it disagree.
