cleat 0.8.0 RC cut: fold the changelog and stamp 0.8.0 on fix/release-v0.8.0-cut, land it on release/v0.8.0 by merge commit, and record the rc tag

**Only the part under "For this task" is yours.**

**Serial hold: this task edits `CHANGELOG.md`, the release version-stamp files, and deletes every `changelog.d/` fragment; it opens one pull request into `release/v0.8.0` and merges it. It must not run beside another task or pull request that edits `CHANGELOG.md`, a version stamp, or `release/**`: if you find one open when you start, stop and say so. No source change. `release/v0.8.0` already exists at `d5cd75fdcf1805709b890c41c8af98e79e4635ee` (created 2026-12-24 16:14Z); do not create, delete or move a release branch.**

## Why this task exists

The owner has opened the 0.8.0 release candidate after the hostile-review fixes landed. `release/v0.8.0` was created at develop's landed head so `Develop Image` publishes `rc-<sha>` from it; the release branch must receive the cut (changelog fold + version stamps) through a pull request, because a commit pushed directly to a release branch has not landed and the image workflow refuses it. This is steps 2–3 and the cut half of step 5 of `docs/project/release-process.md`. The 0.7.1 cut is #4918 (same shape).

**READ at your head, and quote what you find:** `docs/project/release-process.md` — step 1's "The changelog guard reads a pull request against its base", steps 2 and 3, and the `release branches` ruleset's merge-method rule (`gh api repos/cleat-team/cleat/rulesets/25901002 --jq '.rules[]|select(.type=="pull_request")|.parameters.allowed_merge_methods'`); `scripts/fold-changelog.py --help`; `scripts/check-sdk-version-agreement.py` for the full stamper list; `CHANGELOG.md`'s current `[Unreleased]` and the latest release heading and its comparison link; `changelog.d/` at head (105 fragments at the base); `git show 06c7bb7dc8d983ca412470f9f638138207116fc2 --stat` (the 0.7.1 stamp, for the file set).

## For this task

**Deliverable: ONE pull request from `fix/release-v0.8.0-cut` into `release/v0.8.0`, merged as a MERGE COMMIT.**

Work in your own `git worktree`; never check out in a shared tree.

1. **The cut branch**: `fix/release-v0.8.0-cut` at `d5cd75fdcf1805709b890c41c8af98e79e4635ee`.
2. **Fold the changelog**: run `python3 scripts/fold-changelog.py --release 0.8.0 --date 2026-12-24` (the cut date, UTC; the date may be corrected on the branch before the release PR). Stage the fragment deletions — the fold deletes the files and stages nothing (the 0.7.1 cut committed the 42 deletions beside 17 edits). Then in `CHANGELOG.md`: the new `## [0.8.0] - 2026-12-24` section, the categories the fragments carry (including `UPGRADE NOTES` if any fragment carries one), `[Unreleased]` left in place, and the comparison links at the bottom (`[Unreleased]: .../compare/v0.8.0...HEAD` and `[0.8.0]: .../compare/v0.7.1...v0.8.0`).
3. **Stamp 0.8.0** wherever 0.7.1 is stamped: the runbook's grep (`git grep -n '0\.7\.1'` over the tree), the files the previous release's stamp (`06c7bb7d`) touched, and `python3.12 scripts/check-sdk-version-agreement.py --expected 0.8.0` (the system python3 may lack `tomllib`) must report 0 problems. The 0.7.1 stamp touched: charts/cleat/Chart.yaml; crates/cleat-macro/Cargo.toml; crates/cleat-sdk/Cargo.toml; crates/cleat-test/Cargo.toml; crates/cleat-js-plugin/Cargo.lock; crates/cleat-java/build.gradle.kts; crates/cleat-java/scripts/inject-metadata.sh; crates/cleat-sdk/src/bin/inject_metadata.rs; python-sdk/pyproject.toml; python-sdk/cleat_sdk/version.py; python-sdk/scripts/stamp_metadata.py; cmd/cleatctl/deploy_restamps_workflow_version_test.go; wasm/set_metadata_field_test.go; docs/how-to/design-an-application-on-cleat.md; skills/cleat-app-design/SKILL.md; python-sdk/tests/test_stamp_metadata.py. At this head `0.7.1` also appears in `testdata/chaosscript_rust_fetch/Cargo.lock` and `tests/hostcalls/testdata/guests/rust/Cargo.lock` (cleat-sdk/cleat-macro entries) — decide from the repo's build whether those lockfiles need the bump (`cargo --locked` consumers would) and say what you did. Do not touch historical references in `docs/audits/` or `docs/design/` that cite a shipped release, and do not touch the inert 0.1.0s.
4. **The pull request**: from `fix/release-v0.8.0-cut` into `release/v0.8.0`, READY, body saying "Closes nothing." and carrying the guard's required lines if the guard asks (the fragment deletions are in the diff, so a plain cut normally needs none — run the guard locally as the runbook says and paste its output). One real file is in the diff (the fold), so the empty-diff refusal cannot trip.
5. **Merge it as a merge commit** — the ruleset allows only `merge` on `release/**`, and a squash leaves the trailer outside the last paragraph and fails `Stream Trailer Check` later (runbook, cleat#3496). If the tooling cannot merge with that method, stop and say so rather than trying another.
6. **Verify and record**: `git diff --name-only d5cd75fdcf1805709b890c41c8af98e79e4635ee..origin/release/v0.8.0` prints nothing (or says exactly what differs and why); the `Develop Image` run for the merged head publishes `rc-<9 hex>` and `rc-<40 hex>`; re-derive the full rc tag and its index digest (`docker buildx imagetools inspect ghcr.io/cleat-team/cleat-worker:rc-<40hex> | grep -m1 '^Digest:'`) and put both, with the run id, in the PR body. That is the value the clew pin task will take.

**Not for this task:** the release pull request into `main`; any tag; the back-merge; the clew pin; the dogfood; any code or test change beyond the version constants; Homebrew or Helm (automatic).

## Acceptance

- `release/v0.8.0` holds the cut as a merge commit whose first parent is `d5cd75fdc…`; the fold, the stamps and the guard outputs are in the PR body with `file:line` / command output.
- `check-sdk-version-agreement.py --expected 0.8.0` 0 problems; the changelog guard's output for the cut PR; the comparison links and heading present.
- The rc tag and its index digest shown from your own command, plus the `Develop Image` run id.
- Every claim READ / MEASURED / UNMEASURED; no credential value appears anywhere.
- Nothing is tagged, promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
