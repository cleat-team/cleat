cleat#4931: open-issue audit, pass 1 — the 25 lowest-numbered unassigned issues, fixed vs still-true vs UNMEASURED, report only

**Scope, first line: a report. Read the backlog and the merged history; close, label and edit nothing.**

## Why this task exists

The unassigned backlog is 61 issues (2026-12-11). Whether a fix already shipped is a claim about the tree that nobody has measured issue by issue. This task is the tracker's measurement pass: for 25 issues it establishes fixed / still-true / UNMEASURED with evidence, and posts the three lists as one comment on #4931. It is report-only by design — closures are the coordinator's, after a spot-check.

## For this task

1. Take the **25 lowest-numbered** open issues with no assignee. Skip the ones this task cannot read (none expected).
2. For each: read the issue's own ask, then grep the tree **and** the merged history for a fix.
   - **Fixed** requires a commit whose subject names the issue **and** whose diff answers the ask — or, for docs, the page saying the new thing. A commit that only says "Refs"/"mentions" is **not** evidence.
   - **Still true**: one line on what is missing.
   - **UNMEASURED**: say what would settle it.
3. **Known-live, must not be reported fixed**: #4766, #4602, #3647 — even if a merged commit mentions them. (Note for the pass: #4602 has since been closed by the coordinator on template + green-workflow evidence; re-examine the 1.27.5 interaction only as a finding, and #4954 is the related open issue.)
4. Post **one comment on #4931**: the three lists, and for every "fixed" the commit and the line of its diff (or the doc page and line) that proves it.
5. Do not close, label, assign or edit any issue. Do not open issues.

## Acceptance

- One comment on #4931 with the three lists; every "fixed" carries a commit hash and a quoted line; every UNMEASURED names what would settle it; the 25 issues are named so the next pass can start after the highest.
- `Refs #4931` in the PR if the pass files any artefact; otherwise the deliverable is the comment itself with a short report file under `docs/audits/` **only if** the repo already has such a directory.
- Time-boxed: report what 25 issues allowed; do not stretch to 26.

CONTRACT.md is binding and wins where this file and it disagree.
