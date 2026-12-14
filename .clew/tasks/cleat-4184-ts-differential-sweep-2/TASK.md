cleat#4184: a systematic TypeScript-vs-Node differential sweep for silent divergences (round 2)

## Why this task exists

Part of the TypeScript tier-1 chain (#4181-#4185). TypeScript guests run on QuickJS (Javy), not Node; the silent divergences found so far are fixed and pinned (Date setters, URL #3898), and `tiers.yaml` says the list is not closed. A silent divergence returns a plausible wrong answer with no error. Started early because it is long and the chain's other parts depend on it.

## What changed from the previous run (plan-review round 3 findings)

The previous run (`cleat-4184-ts-differential-sweep`; artifacts under `task_state/cleat-4184-ts-differential-sweep/artifacts/` and at `refs/clew/tasks/cleat-4184-ts-differential-sweep`: `plan.md` 62 KB, `review-plan-round1..3-*.md`, replies) reached a plan_review impasse at round 3: one reviewer SHOULD_FIX (exhaustion rule contradiction) plus six NITs; one reviewer BLOCKER x2 + SHOULD_FIX. Its plan is the starting point; the plan this run writes must fix these, not repeat them:

1. **Wrapper guard must preserve agreeing calls (BLOCKER).** The round-3 plan's W2 allows a wrapper to throw for an agreeing call if another member of the same class diverges (e.g. a `Number#toLocaleString` wrapper throwing for `(0).toLocaleString("en-US", {minimumFractionDigits: 0})`, which formats identically on both paths); W4 tested only classes labelled exact. Require a guard whose matching inputs all have a demonstrated or reasoned mismatch, keep the original call for every input the guard cannot classify safely, and exercise agreeing inputs inside the proposed broad class as controls. If no such guard can be established, ship no wrapper (W6).
2. **Vendored-QuickJS exception is narrow (BLOCKER).** The round-3 plan extended the reporting-only category to plugin-native differences. CONTRACT.md now states the exception and the rule: a difference needing a fix in the vendored QuickJS source (`crates/cleat-js-plugin/vendor/**`, not edited here) is reported in the PR body; a plugin-native difference outside the vendored source is outside the exception — it is fixed (small local fix with test, red-before) or a loud `DIVERGENCES.md` row; if neither can be done within the budget it is escalated (category E) and the PR is not opened. Do not extend the reporting-only path in the plan.
3. **One terminal state at the budget limit (SHOULD_FIX, both reviewers).** Rule D and the "Never cut" paragraph contradict each other. An observed difference with no disposition at the time limit is class E (budget): escalate, step 6 applies, the PR is not opened. "Not done" lists only coverage that was never exercised (the cut order), which does not turn the sweep red.
4. **NITs to take or decline in writing:** the global `Function.prototype.toString` patch (`fix-native-tostring`) is a core-method patch added to hide the other patches — prefer the documented cost and drop it if the 80-line cap or `error_stacks.golden` is pressed; W3's option read must touch only `Object.keys` and the descriptor's `value` (an accessor-bearing options object goes to the original unchanged, or the double read is documented); say M11 is not applicable when no wrapper ships, like M12/M4; write M10a's expected outcome as "the guest outcome changes" (Node 24 already has `Set.prototype.union`); call `needNodeAtLeast(t, 24)` in the sweep tests so a local Node 20 fails for the oracle's age; note in Deviations that the six runtime npm packages added to `devDependencies` are on `NODE_PATH` for every build.

## For this task (issue #4184's "What closes this")

1. Build a systematic differential sweep against Node over the built-ins workflow code commonly uses: Date, Intl where available, URL, JSON, string and regex, number formatting, typed arrays, and the most-used npm packages for workflow code (choose, list, and say why).
2. Every difference found is either fixed (a small local fix with its test, red-before) or recorded as a **LOUD** divergence in `packages/cleat-ts/DIVERGENCES.md` with the exact case and why it stays; nothing silent. The vendored-QuickJS exception is the narrow one CONTRACT.md states.
3. The sweep stays in CI: a test that runs the differential cases against the runtime, gated/recorded per the repo's skip-budget and toolchain conventions if Node is not available in a job.
4. State exactly what the sweep covers and what it does not; do not claim the surface is closed unless it is.

## Acceptance

- `Refs #4184`, `Refs #4185`. Each difference fixed with red-before or a LOUD table row; CI runs the sweep.
- The body carries: the case list by built-in/package and why; the differences found (fixed/recorded); how CI runs it; Deviations (or "none"); Not done.

CONTRACT.md is binding and wins where this file and it disagree.
