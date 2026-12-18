cleat#4181 TypeScript tier 1: whole suite on every dialect and the CI gate for merges

## Why this task exists

cleat#4181: tier 1 requires a language to pass on every dialect and backend in `tiers.yaml`, with a skip
counted as a failure. TypeScript does not meet that yet — `.github/workflows/typescript-tier2.yml` is not
required and runs no gate; PostgreSQL, MySQL and SQL Server each run one job, but on MySQL and SQL Server
ONLY the database-backed tests run, not the whole package; and the existing guard
(`tests/typescript/typescript_dialect_jobs_test.go`) covers only the database-backed tests named in the
dialect jobs. #4181a moved the suite onto all dialects; this is the CI-gate half. PR #5141 (4184
date-locale) has merged or is landing before this starts; read the tree first.

## For this task

Read cleat#4181, `tiers.yaml` (`sdk-typescript` open_items and the tier1/tier2 sections),
`.github/workflows/typescript-tier2.yml`, `.github/workflows/ci.yml` and `scripts/tier-gate.sh`,
`tests/typescript/typescript_dialect_jobs_test.go`, `scripts/check-ci-package-coverage.sh`,
`scripts/check-skips.sh` and `scripts/skip-ledger.d/`, and `packages/cleat-ts/DIVERGENCES.md` before
planning.

- Make every TypeScript test package run on all three dialects (PostgreSQL, MySQL, SQL Server), with
  `CLEAT_REQUIRE_TOOLCHAINS=typescript` declared on each job so an unset DSN or absent toolchain fails
  rather than skips. Extend the dialect-jobs guard from the database-backed tests to the whole package
  (every `TestTypeScript*` test selected on every dialect job, with its pass-assertion loop), keeping the
  existing guard's intent: a guard proves selection, not pass.
- Wire the TypeScript jobs into the tier-1 gate (or as required checks) for both `pull_request` and
  `merge_group`, with the names `tiers.yaml`'s required contexts expect; update `tiers.yaml`'s
  `sdk-typescript` open_items / evidence to what the tree shows (re-derive, do not trust old sentences).
  Update `scripts/check-ci-package-coverage.sh` / package-coverage guards as needed.
- Permanent branch-protection/ruleset changes need the owner: if a required-check/ruleset change cannot be
  made by the agent, put the exact owner action (ruleset name, required contexts, which workflow/jobs) in
  the PR body and state it in Not done. Temporary branch-protection changes are pre-authorized only if
  needed for a verify step and must be restored; never leave a permanent protection change made on the
  agent's own authority.
- Verification: run each dialect job's test selection with only that dialect's DSN (skips read; record
  skip-ledger fragments where applicable), the dialect-jobs guard, the workflow/CI guards, and the
  repo-wide tree-scanning guards. Where a job is made required, state the stability record; if one cannot be
  required yet, say why and what remains rather than claiming tier 1 closed.
- **Not:** #4184's differential sweep or its finish child; closing the #4185 tracking issue; changing the
  TypeScript runtime, SDK or DIVERGENCES; other languages; the design document (unless a named line is
  required by this change and recorded).

## Acceptance

- `Refs #4181` and `Refs #4185` on own lines; `Closes nothing.`; READY PR; body with summary, workflow and
  guard changes, verification (per-dialect runs with only that DSN, skips read, skip-ledger fragments,
  guards), Deviations (or none), Not done (including any owner ruleset action); changelog fragment per repo
  policy; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
