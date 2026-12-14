cleat#4181 (coverage half): every TypeScript package runs on all three dialects, and a missing toolchain fails

**Scope, first line: the coverage and precondition half of #4181 — the required-check change stays the owner's.**

## Why this task exists

Tier 1 needs a language to pass on every dialect and backend with a skip counted as a failure. Today `typescript-tier2.yml` is not required, and on MySQL and SQL Server only the database-backed tests run, not the whole package.

## For this task

1. Make **every** TypeScript test package run on all three dialect jobs (PostgreSQL, MySQL, SQL Server), not only the database-backed ones.
2. Declare `CLEAT_REQUIRE_TOOLCHAINS` in those jobs so an absent toolchain fails rather than skips; make an unset DSN fail similarly where the job expects one.
3. Extend the existing guard that a database-backed test runs on every dialect job to the whole package, so a new package cannot escape it.
4. Do **not** move the jobs into the branch-protection required set or edit branch protection; that part needs the owner, and it comes after a stability period. State in the PR what the owner would flip and where.

## Not for this task

- D1 (#4182) and D2 (#4183).
- The `tiers.yaml` tier move (owner decision).

## Acceptance

- `Refs #4181`. `no-changelog: CI coverage` with the reason.
- The body carries: the package list now covered per dialect, the precondition declarations, the guard's extension with its red-before, the exact owner action this leaves (the required-check set + a stability window), Deviations (or "none"), Not done.

CONTRACT.md is binding and wins where this file and it disagree.
