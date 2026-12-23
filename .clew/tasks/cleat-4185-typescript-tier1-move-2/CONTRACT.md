serial-after: cleat-5240-5223-5233-fetch-fake-shape

## Contract revision (coordinator, 2026-12-23)

The previous run (`cleat-4185-typescript-tier1-move`, run f6ab2067) reached plan_review round 3, where both reviewers failed on the same four surviving findings from reviewer a152ad85's round-2 review — `plan-reply.md` answered only the other reviewer's findings. Its artifacts (`exploration.md`, `plan.md`, `review-plan-round1..3-*.md`, `plan-reply.md`, `review-plan-reply.md`) are at `task_state/cleat-4185-typescript-tier1-move/artifacts/`. The escalation was redrafted (2026-12-23).

**§0's owner-decision precondition is resolved.** The owner decided 2026-12-23 (on #4185) to resolve the 10 TypeScript known-failure issues first and then move TypeScript to tier 1. All ten are fixed and closed — #5196/#5215/#5216 (PR #5246), #5241/#5218 (PR #5247), #5211/#5212/#5213/#5214 (PR #5249), and #5240/#5223/#5233 (this task's precondition, PR for `cleat-5240-5223-5233-fetch-fake-shape`) — so `tests/hostcalls/known-failures.json` has no TypeScript entry. Re-derive the count on the tree at your head (it must be 0; report it) and do not plan an option-1/2/3 decision or a `STATUS.md` `decision_needed:` line. If any TypeScript entry remains, stop and say so.

**The four round-3 findings the plan must answer (verify each anchor at your head's `develop`, which since the previous run includes #5190, #5192, #5207/#5244, #5169, #5196-#5218 and #5211-#5214):**
1. [BLOCKER, round 2/3] the three new `tier1-typescript-*` jobs never install PyYAML, so `scripts/tier-gate.sh` exits 2 at §0 before any test. Both existing gate jobs install it (`tier1-gate.yml:751-764`, `:1100-1113`). Add `pip install pyyaml` after `setup-python` in each job and name it in the step list.
2. [SHOULD_FIX] the mssql TS leg copies `typescript-tier2.yml:633`'s DSN (`?database=master`) without the "Create the cleat database on SQL Server" step (`tier1-gate.yml:839`, `:1149`); the gate's first database check would then apply `migrations/mssql/` into `master`. Prefer the rest legs' `database=cleat` DSN plus the create-database step.
3. [SHOULD_FIX] §3's test row `go test ./tests/hostcalls/... ./tests/typescript/ -run '…' ./engine/ -run 'Toolchain\|Tier'` cannot apply two `-run` patterns to two package sets; write two separate invocations and settle each with `-list`.
4. [SHOULD_FIX] §2.5's stale-wording sweep omits `docs/how-to/` and `skills/`, where three live claims become false: `docs/how-to/design-an-application-on-cleat.md:376`, `skills/cleat-app-design/SKILL.md:65`, `skills/cleat-app-design/templates/README.md:8`. Add both paths, name the three sites, and decide what each says (e.g. TypeScript is now tier 1 but has no template).
Also from round 3 (NITs): drop the `STATUS.md` `decision_needed:` claim; §2.2's table says the tier-2 jobs install wasm-tools (they do not — the plan's §2.3 takes it from the rest legs); update the three other descriptions of the rest pool that still exclude TypeScript (`scripts/tier-gate.sh:136-145`, `:1619-1620`, and the header/`--verify-shard-coverage` text).

Everything below is the task's contract as before; where this revision and the text below disagree, this revision wins.

## Contract (as first dispatched)

The tiers.yaml move for cleat#4185, owner-decided 2026-12-19 for 0.8.0. Dispatch conditions are met as of 2026-12-23: `cleat-4193-s5-typescript-guest` merged (#5220, 12-22), the #5156 in-tree PR merged (#5173, 12-20), and the TypeScript hostcalls leg is now required (#5244 / cleat#5207, merged 12-23).

## Scope

Move TypeScript from tier 2 to tier 1: the `tiers.yaml` entries and required-context classifications, the Tier 1 Gate toolchain precondition and provisioning for the TypeScript suite, the `check-typescript-tier.py` rule rewrite, `LANGUAGE_SUPPORT.md`/`README.md`, and every other guard/test that pins tier membership. No rename of the three live required contexts; no branch-protection or admin API calls.

## Files

`tiers.yaml`, `scripts/tier-gate.sh`, `.github/workflows/tier1-gate.yml`, `scripts/check-typescript-tier.py`, `docs/LANGUAGE_SUPPORT.md`, `README.md`, plus any other file the plan proves pins tier membership or `tier1.languages`/`tier2.packages`/`sdk-typescript` (name each in the PR body); `changelog.d/` only if the changelog guard asks.

## Tests and safety

Run the checkers listed in TASK.md and every affected Go test package; report any unrun check UNMEASURED with its reason. Never weaken a guard to make it pass. No dialect-gated test is expected; if one is added follow the per-dialect DSN and skip-ledger rules. CI must show Tier 1 Gate green on the PR together with the three TypeScript Tier 2 jobs.

## PR

READY; `Closes #4185`; `Refs #4193`; body carries Summary, Verification, Deviations (or none), Not done; trailers contiguous and last. Merge by the agent; never merge on red.
