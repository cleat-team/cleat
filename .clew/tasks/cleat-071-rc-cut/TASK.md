cleat 0.7.1 RC cut: fold the changelog and stamp 0.7.1 on fix/release-v0.7.1-cut, land it on release/v0.7.1 by merge commit, and report the rc tag

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `CHANGELOG.md`, the release version-stamp files, and deletes every `changelog.d/` fragment; it opens one pull request into `release/v0.7.1` and merges it. It must not run beside another task or pull request that edits `CHANGELOG.md`, a version stamp, or `release/**`: if you find one open when you start, stop and say so. No source change. `release/v0.7.1` already exists at `04737cc9e3f4e86e8312aab4640bbfbc8b16706c` (created 2026-12-10 02:2xZ); do not create, delete or move a release branch.**

## Why this task exists

The owner has opened the 0.7.1 release candidate. `release/v0.7.1` was created at develop's landed head so `Develop Image` publishes `rc-<sha>` from it; the release branch must receive the cut (changelog fold + version stamps) through a pull request, because a commit pushed directly to a release branch has not landed and the image workflow refuses it. This is steps 2–3 and the cut half of step 5 of `docs/project/release-process.md`.

**READ at your head, and quote what you find:** `docs/project/release-process.md` — step 1's "The changelog guard reads a pull request against its base", steps 2 and 3, and the `release branches` ruleset's merge-method rule (`gh api repos/cleat-team/cleat/rulesets/25901002 --jq '.rules[]|select(.type=="pull_request")|.parameters.allowed_merge_methods'`); `scripts/fold-changelog.py --help`; `scripts/check-sdk-version-agreement.py --docstring` (or its source) for the full stamper list; `CHANGELOG.md`'s current `[Unreleased]` and the latest release heading and its comparison link; `changelog.d/` at head.

## For this task

**Deliverable: ONE pull request from `fix/release-v0.7.1-cut` into `release/v0.7.1`, merged as a MERGE COMMIT, and a report of the rc tag and digest.**

Work in your own `git worktree`; never check out in a shared tree.

1. **The cut branch**: `fix/release-v0.7.1-cut` at `04737cc9e3f4e86e8312aab4640bbfbc8b16706c`.
2. **Fold the changelog**: run `python3 scripts/fold-changelog.py --release 0.7.1 --date 2026-12-10` (the cut date, UTC; the date may be corrected on the branch before the release PR). Stage the fragment deletions — the fold deletes the files and stages nothing (the runbook says the 0.7.0 cut committed 90 deletions beside 17 edits). Then in `CHANGELOG.md`: the new `## [0.7.1] - 2026-12-10` section, the categories the fragments carry, `[Unreleased]` left in place, and the comparison link at the bottom.
3. **Stamp 0.7.1** wherever 0.7.0 is stamped: the runbook's grep (`grep -r 'v0.7.0' --include="*.go" --include="*.rs" --include="*.mod"` plus the files the previous release's stamp PR touched, e.g. the 14 release version files), and `python3 scripts/check-sdk-version-agreement.py --expected 0.7.1` must report 0 problems. `python-sdk/pyproject.toml` is hand-bumped (no `v`). Do not touch the inert 0.1.0s. `main`'s current version, not a guess, sets the old value: READ it.
4. **The pull request**: from `fix/release-v0.7.1-cut` into `release/v0.7.1`, READY, body saying "Closes nothing." and carrying the guard's required lines if the guard asks (the fragment deletions are in the diff, so a plain cut normally needs none — run the guard locally as the runbook says and paste its output). One real file is in the diff (the fold), so the empty-diff refusal cannot trip.
5. **Merge it as a merge commit** — the ruleset allows only `merge` on `release/**`, and a squash leaves the trailer outside the last paragraph and fails `Stream Trailer Check` later (runbook, cleat#3496). If the tooling cannot merge with that method, stop and report rather than trying another.
6. **Verify and report**: `git diff --name-only 04737cc9e3f4e86e8312aab4640bbfbc8b16706c..origin/release/v0.7.1` prints nothing (or says exactly what differs and why); the `Develop Image` run for the merged head publishes `rc-<9 hex>` and `rc-<40 hex>`; re-derive the full rc tag and its index digest (`docker buildx imagetools inspect ghcr.io/cleat-team/cleat-worker:rc-<40hex> | grep -m1 '^Digest:'`) and report both, with the run id. That is the value the clew pin task will take.

**Not for this task:** the release pull request into `main`; any tag; the back-merge; the clew pin; the dogfood; any code or test change; Homebrew or Helm (automatic).

## Acceptance

- `release/v0.7.1` holds the cut as a merge commit whose first parent is `04737cc9…`; the fold, the stamps and the guard outputs are in the PR body with `file:line` / command output.
- `check-sdk-version-agreement.py --expected 0.7.1` 0 problems; the changelog guard's output for the cut PR; the comparison link and heading present.
- The rc tag and its index digest reported from your own command, plus the `Develop Image` run id.
- Every claim READ / MEASURED / UNMEASURED; no credential value appears anywhere.
- Nothing is tagged, promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
