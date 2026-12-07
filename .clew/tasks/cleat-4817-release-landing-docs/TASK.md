cleat#4817 (docs): release-process.md states the release-branch landing rules, the rc-tag form and the changelog-guard trap that cost three landing attempts on 2026-12-07

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `docs/project/release-process.md` and one `changelog.d/` fragment. It must not run beside another task or pull request that changes `docs/project/release-process.md`: if you find one open when you start, stop and say so.**

## Why this task exists

The 0.7.0 RC cut spent three failed landing attempts on 2026-12-07. `Develop Image` refuses a release head that has not landed (`REFUSED: … has not landed through develop or a pull request`), and then refuses a merge commit that sits on an unlanded parent (`… is on top of a commit that never landed … A PR merged onto a branch created at an unlanded commit carries that commit with it`). Creating a `release/**` branch is refused for a session token (`push declined due to repository rule violations`). And clew's `Build` check accepts only the **full 40-char** `rc-<sha>@sha256:<digest>` tag, not the 9-char short one. None of this is written down.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4817` on a line of its own, whose body says "Closes nothing."**

**READ before you write:** `docs/project/release-process.md` ("Cut the release branch", the release checklist); `.github/workflows/develop-image.yml`'s landed-sha gate and its comment block; `docs/operations/container-images.md`'s "When a develop or rc tag is missing"; the `Changelog fragment guard` in `.github/workflows/ci.yml` (its rule 2 and the body escapes).

**What to add (the measured 2026-12-07 incident is the evidence; cite #4811/#4814/#4815):**
1. **The release branch must be created at a commit that has landed** — an ancestor of `develop`, or a merged PR's commit on that same release branch. A PR merged onto a branch created at an unlanded commit carries the unlanded commit and is refused again.
2. **Creating a `release/**` branch is restricted** (session tokens are refused); if the cut commits already exist on a feature branch, create the release branch at the landed base and merge the cut into it **as a merge commit**.
3. **The rc tag a consumer pins is the full 40-char form** `rc-<full sha>@sha256:<index digest>` — the short `rc-<9 hex>` tag exists but a pin must use the full one where a check demands it (name clew's `Build` check as the reason it matters, and that both tags carry the same index digest).
4. **The changelog guard reads a PR against its base**: a fold is visible against `develop` but invisible against `main` (the fragments are created and deleted inside the same range), so a release PR whose base is `main` carries `changelog-edit:` / `no-changelog:` lines in its body, and an **empty** changed-file list is refused as UNMEASURED (a landing PR needs one real file).
5. One line on **verifying the landing**: `git diff --name-only <cut sha> <release head>` is empty (or names exactly the landing file).

**Not for this task:** changing any workflow, the rulesets, or the gate's behaviour (cleat#4816's diagnosis and #4766 cover those); rewriting other sections.

## Acceptance

- Every rule above is stated in the page with the incident as its evidence and a command where one applies.
- The page's own checks (any doc-consistency guard that reads it) pass.
- Nothing is promoted.

CONTRACT.md is binding and wins where this file and it disagree.
