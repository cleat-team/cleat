# Contract: cleat-3897-3911-ts-build-guards (cleat-ts build.sh: refuse a snake_case ABI export at build time; a red-control plugin build must not poison the normal cache)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `packages/cleat-ts/build.sh` (the ABI entry checks and the generated entry; the plugin cache path and rebuild condition)
- the tests that cover build.sh — `cmd/cleat/build_ts_test.go`, `packages/cleat-ts/testing.test.ts`, or a new test beside them (name each changed)
- `scripts/skip-ledger.d/3897-*.md` only if a conditional skip or fixture triggers one
- `changelog.d/3897-*.md` and/or `changelog.d/3911-*.md` only if the repo's changelog-fragments guard requires a fragment
- **Not**: `crates/cleat-js-plugin/**`, `crates/cleat-js-link/**`, the camelCase naming rule, other build scripts, runtime behaviour.

- Run `python3 scripts/check-changelog-fragments.py` (do not edit it); it names the fragment or exemption.

## Reviewer hot spots

- #3911: a snake_case export (or a missing / non-function camelCase export) fails at build time with exit 1 and a message naming the ABI entry, the expected camelCase export and what was found; a valid source builds as before; the mutant (guard removed) builds and fails at run time.
- #3897: a `CLEAT_SHIMS_OFF`/`CLEAT_FAULT` control build cannot be reused by the next ordinary build; the chosen mechanism is stated and works for a control build too; the mutant (cache fix reverted) reuses the control artifact.
- Evidence: the tests covering build.sh, `bash -n`, `make lint` parts, `scripts/pre-push-guards.sh`, the changelog guard. Every claim READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #3911` and `Closes #3897` on their own lines; body: each guard, the measured before/after, the mutants, each command with its result line, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-3897-3911-ts-build-guards` and nothing else. Merge is by the agent; never merge on red.
