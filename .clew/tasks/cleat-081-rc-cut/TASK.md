cleat 0.8.1 RC cut: fold the changelog and stamp 0.8.1 on fix/release-v0.8.1-cut, land it on release/v0.8.1 by merge commit, and record the rc tag

**Only the part under "For this task" is yours.**

**Serial hold: this task edits `CHANGELOG.md`, the release version-stamp files, and deletes every `changelog.d/` fragment; it opens one pull request into `release/v0.8.1` and merges it. It must not run beside another task or pull request that edits `CHANGELOG.md`, a version stamp, or `release/**`: if you find one open when you start, stop and say so. No source change. `release/v0.8.1` already exists at the develop head of 2026-12-29 (its SHA is recorded in the handoff and in the PR body — read `git rev-parse origin/release/v0.8.1`); do not create, delete or move a release branch.**

## Why this task exists

The owner has opened the 0.8.1 release candidate after the 0.8.1 work landed: the cleat S5 drain slices, the 5341/5186 Python fixes, the 0.8.1 RC docs-vs-code review wave (PRs #5373–#5381, including the 5379 deflake). `release/v0.8.1` was created at develop's landed head so `Develop Image` publishes `rc-<sha>` from it; the release branch must receive the cut (changelog fold + version stamps) through a pull request, because a commit pushed directly to a release branch has not landed and the image workflow refuses it. This is steps 2–3 and the cut half of step 5 of `docs/project/release-process.md`. The 0.8.0 cut is PR #5266 (merge commit `e07cdb8a841960a337134df24e8e286bc54053c9`, stamp commit `5c18f5692`, 2026-12-24) — the same shape; the 0.7.1 cut is #4918.

**READ at your head, and quote what you find:** `docs/project/release-process.md` — step 1's "The changelog guard reads a pull request against its base", steps 2 and 3, and the `release branches` ruleset's merge-method rule (`gh api repos/cleat-team/cleat/rulesets/25901002 --jq '.rules[]|select(.type=="pull_request")|.parameters.allowed_merge_methods'`); `scripts/fold-changelog.py --help`; `scripts/check-sdk-version-agreement.py` for the full stamper list; `CHANGELOG.md`'s current `[Unreleased]` and the latest release heading and its comparison link; `changelog.d/` at head (48 fragments at 2026-12-29 17:35Z, 10 of them `section: upgrade`: 3762, 5197, 5202, 5219, 5260, 5270, 5297, 5310, 5315, 5318 — recount); `git show 5c18f5692 --stat` (the 0.8.0 stamp, for the file set).

## For this task

**Deliverable: ONE pull request from `fix/release-v0.8.1-cut` into `release/v0.8.1`, merged as a MERGE COMMIT.**

Work in your own `git worktree`; never check out in a shared tree.

1. **The cut branch**: `fix/release-v0.8.1-cut` at `release/v0.8.1`'s head (the SHA you read with `git rev-parse origin/release/v0.8.1`; it is develop's landed head on 2026-12-29 after #5381 merged).
2. **Fold the changelog**: run `python3 scripts/fold-changelog.py --release 0.8.1 --date 2026-12-29 --dry-run` first and confirm the `section: upgrade` fragments land in the new `[0.8.1]` **UPGRADE NOTES** section (the 0.8.1 RC review's item A5: the release notes must carry them); then run it without `--dry-run` (UTC cut date 2026-12-29; the date may be corrected on the branch before the release PR). Stage the fragment deletions — the fold deletes the files and stages nothing. Then in `CHANGELOG.md`: the new `## [0.8.1] - 2026-12-29` section, the categories the fragments carry, `[Unreleased]` left in place, and the comparison links at the bottom (`[Unreleased]: .../compare/v0.8.1...HEAD` and `[0.8.1]: .../compare/v0.8.0...v0.8.1`).
3. **Stamp 0.8.1** wherever 0.8.0 is stamped: `git show 5c18f5692 --stat` gives the file set the 0.8.0 cut touched, and `git grep -n '0\.8\.0'` over the tree finds the rest. `python3.12 scripts/check-sdk-version-agreement.py --expected 0.8.1` (the system python3 may lack `tomllib`) must report 0 problems. The 0.8.0 cut also bumped `testdata/chaosscript_rust_fetch/Cargo.lock` and `tests/hostcalls/testdata/guests/rust/Cargo.lock` — check whether the build needs those bumped again (`cargo metadata --locked`), do it if so, and say what you did. Do not touch historical references in `docs/audits/` or `docs/design/` that cite a shipped release, and do not touch the inert 0.1.0s.
4. **The pull request**: from `fix/release-v0.8.1-cut` into `release/v0.8.1`, READY, body saying "Closes nothing." and carrying the guard's required lines if the guard asks (run the changelog guard locally as the runbook says and paste its output). One real file is in the diff (the fold), so the empty-diff refusal cannot trip.
5. **Merge it as a merge commit** — the ruleset allows only `merge` on `release/**`, and a squash leaves the trailer outside the last paragraph and fails `Stream Trailer Check` later (runbook, cleat#3496). If the tooling cannot merge with that method, stop and say so rather than trying another.
6. **Verify and record**: `git diff --name-only <base>..origin/release/v0.8.1` prints nothing (or says exactly what differs and why); the `Develop Image` run for the merged head publishes `rc-<9 hex>` and `rc-<40 hex>`; re-derive the full rc tag and its index digest (`docker buildx imagetools inspect ghcr.io/cleat-team/cleat-worker:rc-<40hex> | grep -m1 '^Digest:'`) and put both, with the run id, in the PR body. That is the value the clew pin task will take.

**Not for this task:** the release pull request into `main`; any tag; the back-merge; the clew pin; the dogfood; the release-cut pin bumps (nested go.mod self-require pins, root backendkit pin, the `cleat/backendkit/v0.8.1` tag — tag-phase steps, after the owner's go); any code or test change beyond the version constants; Homebrew or Helm (automatic).

## Acceptance

- `release/v0.8.1` holds the cut as a merge commit whose first parent is the release branch's head at your start; the fold, the stamps and the guard outputs are in the PR body with `file:line` / command output.
- `check-sdk-version-agreement.py --expected 0.8.1` 0 problems; the changelog guard's output for the cut PR; the comparison links and heading present; the UPGRADE NOTES section carries the upgrade fragments (list them).
- The rc tag and its index digest shown from your own command, plus the `Develop Image` run id.
- Every claim READ / MEASURED / UNMEASURED; no credential value appears anywhere.
- Nothing is tagged, promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
