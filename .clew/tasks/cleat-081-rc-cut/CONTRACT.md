# Contract: cleat-081-rc-cut: land the 0.8.1 cut on release/v0.8.1 (changelog fold, version stamps, merge commit)

The base is the head of `release/v0.8.1` at your start (develop's landed head on 2026-12-29, after #5381 merged). The PR targets `release/v0.8.1` and is merged as a **merge commit**.

## Files

- `CHANGELOG.md`; every `changelog.d/` fragment (deleted by the fold); the release version-stamp files (the 0.8.0 stamp `5c18f5692` and `check-sdk-version-agreement.py` name them: charts/cleat/Chart.yaml; crates/cleat-macro/Cargo.toml; crates/cleat-sdk/Cargo.toml; crates/cleat-test/Cargo.toml; crates/cleat-js-plugin/Cargo.lock; crates/cleat-java/build.gradle.kts; crates/cleat-java/scripts/inject-metadata.sh; crates/cleat-sdk/src/bin/inject_metadata.rs; python-sdk/pyproject.toml; python-sdk/cleat_sdk/version.py; python-sdk/scripts/stamp_metadata.py; cmd/cleatctl/deploy_restamps_workflow_version_test.go; wasm/set_metadata_field_test.go; docs/how-to/design-an-application-on-cleat.md; skills/cleat-app-design/SKILL.md; python-sdk/tests/test_stamp_metadata.py; and the two testdata Cargo.lock files named in TASK.md if the build requires them — re-read `git show 5c18f5692 --stat` at your head).
- **Not** any `.go`/`.rs`/`.py` source or test (a version constant that IS a release stamp is in scope, nothing else); `deploy/`; `.github/workflows/`; `go.mod`/`go.sum` except a release-stamp require if the 0.8.0 cut updated one (say which).
- **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. Never print, log or commit a credential value.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Use your own `git worktree`. **Never force-push, never delete or move `release/**`, never create a release branch** (the `release branches` ruleset cannot delete one).
- Before the FIRST push: the changelog guard on the cut PR as the runbook says, `python3.12 scripts/check-sdk-version-agreement.py --expected 0.8.1`, the release-stamp grep, `bash -n` on any script you touch (none expected). A guard you did not run is UNMEASURED.
- **This task needs no container**; reading a registry digest with `docker buildx imagetools inspect` starts none — say which command you used.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the design of the cut against the runbook and labels what it could not settle as UNMEASURED.

## Other

- **The PR body says "Closes nothing."** and carries the guard lines the runbook lists if needed. READY, not a draft.
- The body carries: the fold's dry-run and real output (with the UPGRADE NOTES fragments listed); the stamp list with old→new; the SDK agreement output; the changelog guard's output; the merge method used and the merge commit; the landing verification; the rc tag, the full rc sha and the index digest, with the `Develop Image` run id; Deviations (or "none"); Not done (release PR, tags, back-merge, clew pin, dogfood, release-cut pin bumps).
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **Merge is by the agent, as a merge commit.**
