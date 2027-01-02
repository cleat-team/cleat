# Contract: cleat-5026-conformance-report-drift (conformance-report: §10.1 and --help match the shipped behaviour; a test failure outranks an override error)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleat/conformance_report.go` (`--help` text; the override error path at `:352`–`366`)
- `cmd/cleat/conformance_report_test.go` (the regression that sets both a failing test and a bad override)
- `cmd/cleat/conformance_results.go` only if the precedence needs a helper there (name it)
- `docs/design/tier-capabilities.md` (§10.1 — the exit table and the "One invocation" / "States" bullets)
- `cmd/cleat/documented_cli_surface_test.go` only if the help text change needs its snapshot updated (name it)
- `scripts/skip-ledger.d/5026-*.md` only if a conditional skip or fixture triggers one
- `changelog.d/5026-*.md` only if the repo's changelog-fragments guard requires a fragment
- **Not**: the conformance runner or registry generation, the link's semantics, other commands' help, other docs sections.

- Run `python3 scripts/check-changelog-fragments.py` (do not edit it); it names the fragment or exemption.

## Reviewer hot spots

- §10.1 and `--help` state the exit 0 + coverage diagnostic / exit 2 unjudgeable split and the leaf-name evidence rule, each backed by the code and a test; no claim the tests do not back.
- A failing test result exits 1 even with an unreadable registry/tag override or a tag that fails to parse; the regression sets both and the mutant (revert the fix) is red, restored.
- Evidence: the targeted `go test ./cmd/cleat/` lines, the documented-surface test, `make lint` parts, `scripts/pre-push-guards.sh`, the changelog guard. Every claim READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #5026` on its own line; body: the doc/help changes with backing code/tests, the precedence fix and regression, each command with its result line, per-claim status, the mutant, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5026-conformance-report-drift` and nothing else. Merge is by the agent; never merge on red.
