# Contract: cleat#4181 — TypeScript tier 1: whole suite on every dialect and the CI gate

serial-after: cleat-4193-s1b-2b-go-guest-k3-2

The base is current `develop` after cleat#4184's date-locale PR #5141 has merged. The PR targets `develop`.
Read cleat#4181, `tiers.yaml`, `.github/workflows/typescript-tier2.yml`, `.github/workflows/ci.yml`,
`scripts/tier-gate.sh`, `tests/typescript/typescript_dialect_jobs_test.go`,
`scripts/check-ci-package-coverage.sh`, `scripts/check-skips.sh`, `scripts/skip-ledger.d/` and the tree
before planning.

## Scope

- Every TypeScript test package on PostgreSQL, MySQL and SQL Server with `CLEAT_REQUIRE_TOOLCHAINS=typescript`
  declared; extend the dialect-jobs guard from database-backed tests to the whole package.
- Wire the TypeScript jobs into the tier-1 gate (or required checks) for `pull_request` and `merge_group`;
  update `tiers.yaml`'s sdk-typescript entries and CI coverage guards to match the tree.
- Permanent branch-protection/ruleset changes are the owner's: name the exact action in the PR body; no
  permanent protection change on the agent's own authority.
- Tests/guards and mutations for the changed workflow/guard predicates; per-dialect DSN runs with only that
  DSN, skips read, skip-ledger fragments where applicable.
- **Not:** #4184 sweep/finish, closing #4185, runtime/SDK/DIVERGENCES changes, other languages.

## Files

`.github/workflows/`, `tests/typescript/`, `scripts/`, `tiers.yaml`, `docs/`.

## Tests and safety

- Run the dialect-jobs guard, package-coverage/skip guards, the changed workflow validation and the
  repo-wide tree-scanning guards before the first push; per-dialect DSN runs per the repo's skip-ledger
  rule (only that DSN, skips read, fragment written). Report unrun checks UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not
  create; ephemeral loopback containers on unused ports removed on exit; never print/copy credentials;
  check the low-disk marker before heavy work.
- Reviewers read: all three dialects run the whole package and fail-not-skip; the gate/required-check plan
  is exact and the owner action is named; guards agree with the tree.

## Other

- `Refs #4181`, `Refs #4185` on own lines; `Closes nothing.`; READY PR; body with summary, verification,
  Deviations (or none), Not done (owner ruleset action); changelog per repo policy; commits end with
  trailers contiguous and last; merge is by the agent.
