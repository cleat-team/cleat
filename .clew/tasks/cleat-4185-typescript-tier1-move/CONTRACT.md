The tiers.yaml move for cleat#4185, owner-decided 2026-12-19 for 0.8.0. Dispatch conditions are met as of 2026-12-23: `cleat-4193-s5-typescript-guest` merged (#5220, 12-22), the #5156 in-tree PR merged (#5173, 12-20), and the TypeScript hostcalls leg is now required (#5244 / cleat#5207, merged 12-23).

## Scope

Move TypeScript from tier 2 to tier 1: the `tiers.yaml` entries and required-context classifications, the Tier 1 Gate toolchain precondition and provisioning for the TypeScript suite, the `check-typescript-tier.py` rule rewrite, `LANGUAGE_SUPPORT.md`/`README.md`, and every other guard/test that pins tier membership. No rename of the three live required contexts; no branch-protection or admin API calls.

## Files

`tiers.yaml`, `scripts/tier-gate.sh`, `.github/workflows/tier1-gate.yml`, `scripts/check-typescript-tier.py`, `docs/LANGUAGE_SUPPORT.md`, `README.md`, plus any other file the plan proves pins tier membership or `tier1.languages`/`tier2.packages`/`sdk-typescript` (name each in the PR body); `changelog.d/` only if the changelog guard asks.

## Tests and safety

Run the checkers listed in TASK.md and every affected Go test package; report any unrun check UNMEASURED with its reason. Never weaken a guard to make it pass. No dialect-gated test is expected; if one is added follow the per-dialect DSN and skip-ledger rules. CI must show Tier 1 Gate green on the PR together with the three TypeScript Tier 2 jobs.

## PR

READY; `Closes #4185`; `Refs #4193`; body carries Summary, Verification, Deviations (or none), Not done; trailers contiguous and last. Merge by the agent; never merge on red.
