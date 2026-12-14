cleat#4184: a systematic TypeScript-vs-Node differential sweep for silent divergences

## Why this task exists

Part of the TypeScript tier-1 chain (#4181-#4185). TypeScript guests run on QuickJS (Javy), not Node; the silent divergences found so far are fixed and pinned (Date setters, URL #3898), and `tiers.yaml` says the list is not closed. A silent divergence returns a plausible wrong answer with no error. Started early because it is long and the chain's other parts depend on it.

## For this task (issue #4184's "What closes this")

1. Build a systematic differential sweep against Node over the built-ins workflow code commonly uses: Date, Intl where available, URL, JSON, string and regex, number formatting, typed arrays, and the most-used npm packages for workflow code (choose, list, and say why).
2. Every difference found is either fixed (a small local fix with its test, red-before) or recorded as a **LOUD** divergence in `packages/cleat-ts/DIVERGENCES.md` with the exact case and why it stays; nothing silent. A divergence that would need a vendored-QuickJS patch outside this task's files is reported as a finding in the PR body, not patched here.
3. The sweep stays in CI: a test that runs the differential cases against the runtime, gated/recorded per the repo's skip-budget and toolchain conventions if Node is not available in a job.
4. State exactly what the sweep covers and what it does not; do not claim the surface is closed unless it is.

## Acceptance

- `Refs #4184`, `Refs #4185`. Each difference fixed with red-before or a LOUD table row; CI runs the sweep.
- The body carries: the case list by built-in/package and why; the differences found (fixed/recorded); how CI runs it; Deviations (or "none"); Not done.

CONTRACT.md is binding and wins where this file and it disagree.
