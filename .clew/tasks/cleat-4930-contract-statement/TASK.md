cleat#4930: state the contract — a developer contract (tier-invisible) and an operator contract (tier-aware) — in the docs

**Scope, first line: docs only, under `docs/design/`. No code, no workflow, no service change.**

## Why this task exists

Owner direction 2026-12-11: 0.8.0's organizing principle is that cleat exposes less of its implementation, so a second (enterprise) implementation is possible behind the same contract (#4930). The first step, the implementation-leak inventory, landed in #4943 as `docs/design/implementation-boundary.md`, and the concrete gaps are #4935–#4941. What is missing now is the piece everything else cites: **a statement in the docs of what the contract is.**

The split (owner, #4930):
- **Developer contract — tier-invisible.** ABI, SDK calls, replay/durability/idempotency/ordering semantics, the HTTP API. Identical on every tier. **A tier dependency in the developer surface is a defect.**
- **Operator contract — tier-aware.** Deployment shape, scaling, configuration, limits, failure modes. Tier-specific material lives here.

## For this task

1. **Read** `docs/design/implementation-boundary.md` at your head, the issues it names (#4935–#4941, #4877–#4883), and the surfaces it classifies. Do not re-decide an inventory entry: the doc and its issues are the source; this task writes the contract statement they lack.
2. **Write the contract statement** as a section of `docs/design/implementation-boundary.md` (preferred, one document) or a short `docs/design/contract.md` linked from it. It must say, in a reader's terms:
   - what a user, embedder, plugin author and operator may depend on today (the developer contract), and that it is identical on every deployment tier;
   - what is operator-contract data (deployment shape, scaling, configuration, limits, failure modes), and that tier-specific material belongs there and never in the developer surface;
   - the rule that a tier dependency in the developer surface is a defect;
   - that the black-box suite over the HTTP API (#4883) is the executable form of the contract, and a second implementation runs it as its conformance kit.
3. **Name the leaks without re-litigating them**: a short "not yet contract" list pointing at #4935–#4941 and #4877–#4883 by number, phrased as what is still implementation-only.
4. **No new facts.** Every surface named in the statement must be one you can point at in the doc or the tree; label anything uncertain as UNMEASURED and say what would settle it. Do not promise a stability guarantee the project has not decided (#4882 is exactly that decision).
5. **Docs only.** `no-changelog: docs only` per CLAUDE.md's rule that docs need no fragment.

## Acceptance

- The docs contain a clear contract statement: a reader can say which surfaces are stable, which are implementation, and where a tier-specific claim belongs.
- It is consistent with `docs/design/implementation-boundary.md` (no contradiction; diffs state any correction), and every leak it mentions is an existing issue number.
- No code, no workflow, no schema; nothing promoted.

CONTRACT.md is binding and wins where this file and it disagree.
