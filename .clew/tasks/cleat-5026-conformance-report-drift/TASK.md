cleat#5026: conformance-report — align docs/design/tier-capabilities.md §10.1 and --help with the shipped behaviour, and let a test failure outrank an override error

Read cleat#5026 (two follow-ups from PR #5023's final implementation review), `docs/design/tier-capabilities.md` §10.1 (the exit table and the "One invocation" / "States" bullets), `cmd/cleat/conformance_report.go` (`--help` text; `:352`–`366`, the exit-2 path when a registry or tag override is unreadable or a tag fails to parse), `cmd/cleat/conformance_report_test.go`, and `cmd/cleat/documented_cli_surface_test.go` (the help/documented-surface test).

**For this task.** ONE PR to `develop`, READY, `Closes #5026`, branch `feature/cleat-5026-conformance-report-drift`:

1. **Docs and `--help` match the tool's behaviour.** Update §10.1 and `cleat conformance-report --help` to the three behaviour changes the issue names: the split between a complete passing run with no tagged evidence (exit 0 + coverage diagnostic) and an unjudgeable capture (exit 2), and the leaf-name evidence rule. Quote the code/behaviour each sentence now rests on; no claim the tests do not back.
2. **Exit precedence: a test failure outranks an override error.** In `conformance_report.go` (`:352`–`366`) keep exit 1 when the results parser has already observed a failing test, even when a registry/tag override is unreadable or a tag fails to parse; add a regression test that sets both conditions.
3. **Verify** (each command with its result line): `go test ./cmd/cleat/ -run '<the conformance/documented-surface tests>' -count=1`; the documented-CLI-surface test; `make lint` (go vet, parts triggered); `scripts/pre-push-guards.sh` for the changed paths; `python3 scripts/check-changelog-fragments.py` (a user-visible help/exit change likely needs `changelog.d/5026-*.md` — say).
4. **Not in scope:** the conformance runner or registry generation, the link's semantics, other commands' help, other docs sections.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push; never seek or print a credential. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #5026` on its own line; body: the doc/help changes with their backing code/tests, the precedence fix and regression, each command with its result line, per-claim status (READ / MEASURED / UNMEASURED), the mutant (revert the precedence fix → the regression red, restored), Deviations (or none), Not done, containers created (or none).

CONTRACT.md is binding and wins where this file and it disagree.
