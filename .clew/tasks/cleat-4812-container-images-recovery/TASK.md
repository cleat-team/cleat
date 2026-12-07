cleat#4812 docs: `container-images.md` separates a landed-sha gate refusal from a failed build in the missing-tag recovery, citing #4812 and #4817

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `docs/operations/container-images.md` only (the "When a develop or rc tag is missing" section and the notifier paragraph). It does NOT edit `docs/project/release-process.md` — cleat#4817 owns that page and may be running; this task links to it. It must not run beside another task or pull request that changes `container-images.md`: if you find one open when you start, stop and say so in your result. No code, no workflow file, no migration.**

## Why this task exists

The cleat#4812 diagnosis (verdict harvested 2026-12-07) found that the recovery advice this page gives is
unconditional and **wrong for one class of failure**. `docs/operations/container-images.md` says "A maintainer can
publish the current head by dispatching the workflow" — true for a failed build (e.g. the `mirror.gcr.io` 429 in
cleat#4689), and false when the failing job is the **landed-sha gate**: that job refused the commit *before
anything was built*, and the same dispatch is refused identically, so the reader who follows the advice fails a
second time. Measured: run `47823560932` on `release/v0.7.0` at commit `723e2640` — job "Verify the commit being
published landed through develop or a pull request" failed, "Publish cleat-worker image …" was skipped, and the
notifier posted the dispatch advice, which a local run of `scripts/check-rc-sha-landed.py` refuses on the same
sha and on the branch head (`723e2640 … has not landed through develop or a pull request`). The same page's
notifier paragraph repeats the unconditional line.

**Read at your head, and quote what you find:** `docs/operations/container-images.md` (the section from "When a
develop or rc tag is missing" and the notifier paragraph above it); `.github/workflows/develop-image.yml`'s two
jobs (the landed job's name at line ~112, the publish job at ~154) and `scripts/check-rc-sha-landed.py` (its two
arms and exit statuses — the source of truth for what "landed" means); the cleat#4812 verdict's table (run
`47823560932`: Verify failure, Publish skipped; run `46674348013` for #4689: Verify success, Publish failure in
the build step with a `429`); cleat#4817 (the release-branch landing rules, being written into
`release-process.md`).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4812` and `Refs #4689` on lines of their own, whose body says "Closes nothing." and carries `no-changelog:` on its own line.**

**What to build — in `docs/operations/container-images.md`:**
1. **Split the missing-tag recovery into the two real cases, and say how a reader tells them apart** (the failing
   job's name in the run and in the notifier's "Failed jobs" line; on a gate refusal, Verify failed and Publish
   was skipped; on a build failure, Verify passed):
   - **Case A — the build or push failed** (a registry throttle such as #4689's `429`, a build error, a timeout):
     the existing advice stands — a re-run of the failed run rebuilds that same sha; a fresh dispatch publishes
     the **current head** only. State the caveat that was already implied: the failed commit stays without an
     image unless it is the head or is re-run.
   - **Case B — the landed-sha gate refused the commit**: nothing was built or pushed; **the dispatch will be
     refused again** and does not repair anything. The only ways the commit gets an image are (i) it lands on the
     branch by a merged pull request whose merge commit it is, or (ii) a later landed head is published instead.
     A refused sha normally stays without an image; a release back-merge that makes it an ancestor of develop is a
     maintainer decision, not a recovery step. Point to `docs/project/release-process.md` (#4817) for the landing
     rules and name `scripts/check-rc-sha-landed.py` as the judge; keep the existing `dry_run` recipe as the way
     to test a judgment without publishing.
2. **The notifier paragraph**: say its recovery line is only right for Case A, and that a gate refusal is
   reported with the jobs that failed — the notifier's wording for Case B is a separate workflow change (do not
   describe it as already done). Do not edit any workflow.
3. **Cite the evidence inline** as the page's style does: run `47823560932` (Case B, #4812) and run `46674348013`
   (Case A, #4689), each with what failed; label every claim READ or MEASURED. Do not restate the two root causes
   as speculation — quote the logs' lines the verdict carries.

**Not for this task:** `docs/project/release-process.md` (#4817), any `.github/workflows/` file (the notifier patch
is the owner's, drafted separately), `scripts/check-rc-sha-landed.py`, any code or flag, any changelog fragment
(the body carries `no-changelog:`).

## Acceptance

- A reader who arrives from a failed run can tell Case A from Case B using only the run's job names, and is not
  told to dispatch into a refusal.
- Every claim is sourced (run id, job name, script) and labelled; `scripts/check-doc-consistency.sh` and
  `python3 scripts/check-plan-references.py` pass; no non-documentation file changes.

CONTRACT.md is binding and wins where this file and it disagree.
