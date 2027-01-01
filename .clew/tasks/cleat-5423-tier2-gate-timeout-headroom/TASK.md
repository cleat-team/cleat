cleat#5423: give the Tier 2 Gate's go test a timeout with headroom (tests/csharp ran ~483 s against Go's 10m default)

Read cleat#5423, `scripts/tier2-gate.sh` (the `go test -json -count=1 -p 1 $ROOT_PKGS` invocation ~:390: no `-timeout`, so Go's default 10m applies), `tiers.yaml:913-918` (the Tier 2 Gate entries that name the required place `tests/csharp` runs), `.github/workflows/csharp-tier2.yml` (not required, path-filtered), and how the other tier scripts set timeouts (grep `-timeout` in `scripts/tier*.sh`).

**The finding.** On cleat#5320's PR (#5421), `tests/csharp` measured **483 s in CI** against the 600 s default, with two earlier runs timing out at 600.03 s and a local gate invocation timing out at 600.6 s with three tests cut; #5421 added ~46 s of tests that run last. A timeout in `go test` cuts the package's later tests silently and the gate can still look green — a green result that measured nothing.

**For this task.** ONE PR to `develop`, READY, `Closes #5423`, branch `feature/cleat-5423-tier2-gate-timeout-headroom`:

1. **The fix.** Pick one and say why: give the Tier 2 Gate's `go test` a `-timeout` with headroom (e.g. `-timeout 20m`; justify from the measurement and headroom for growth), or split `tests/csharp` / order it earlier so a timeout fails loudly. Whatever the choice, record it in `tiers.yaml` (the Tier 2 Gate entries ~:913-918) and in the script's own comment beside the invocation. If you split, show that the Tier 2 Gate still runs every `tests/csharp` test (it is the required place they run).
2. **Guard it.** Add the check the repo's tier-script conventions use (a self-test in `scripts/` or a guard test in the tier-script test suite) so a later edit that drops the `-timeout` or lowers it below the recorded bound goes red; show the mutant (drop the flag) red, then restore.
3. **Verify** (each command with its result line): `bash -n scripts/tier2-gate.sh`; the script's self-test / the tier-script tests; the Tier 2 Gate's test invocation on `tests/csharp` (quote the wall time — locally or on a runner; UNMEASURED if no runner is reachable, say so); the PR's own Tier 2 Gate CI check runs it.
4. **Changelog.** `changelog.d/5423-*.md` if `scripts/check-changelog.sh origin/develop HEAD` requires a fragment; CI-only changes may carry the exemption line the script accepts — say which.
5. **Not in scope:** making `tests/csharp` faster, splitting the tests themselves, changing required checks or branch protection, `csharp-tier2.yml`'s triggers.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Never seek or print a credential. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #5423` on its own line; body: the change, each command with its result line, per-claim status (READ / MEASURED / UNMEASURED), the mutant, Deviations (or none), Not done, containers created (or none).

CONTRACT.md is binding and wins where this file and it disagree.
