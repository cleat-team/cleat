cleat#4931: open-issue audit, pass 1 — the 25 lowest-numbered unassigned issues, fixed vs still-true vs UNMEASURED, report only

**Scope, first line: a report on the backlog. Read and measure; close, label and edit nothing.**

## Deliverable

No branch expected.

Write the report to `artifacts/verdict.md` — that file is the whole deliverable. Do not open a PR; do not commit to the repository. The agent's token cannot comment on issues, so do not attempt an issue comment; the coordinator posts the verdict text to #4931 verbatim.

## Why this task exists

The unassigned backlog is 61 issues (2026-12-11). Whether a fix already shipped is a claim about the tree that nobody has measured issue by issue. This task is the tracker's measurement pass: for 25 issues it establishes fixed / still-true / UNMEASURED with evidence.

## For this task

1. Take the **25 lowest-numbered** open issues with no assignee (oldest numbers first).
2. For each: read the issue's own ask, then grep the tree **and** the merged history for a fix.
   - **Fixed** requires a commit whose subject names the issue **and** whose diff answers the ask — or, for docs, the page saying the new thing. A commit that only says "Refs"/"mentions" is **not** evidence.
   - **Still true**: one line on what is missing.
   - **UNMEASURED**: say what would settle it.
3. **Known-live, must not be reported fixed**: #4766, #3647. (#4602 was closed by the coordinator on template + green-workflow evidence; treat its 1.27.5 interaction and #4954 as findings only, not a re-litigation.)
4. `artifacts/verdict.md` carries: the 25 issue numbers; the three lists; for every "fixed", the commit and the quoted line of its diff (or doc page and line); what each UNMEASURED needs; the next pass's starting number.

## Acceptance

- `artifacts/verdict.md` alone is the deliverable; no branch, no PR, no issue edits.
- Every "fixed" carries a commit hash and a quoted line; every UNMEASURED names what would settle it.
- Reported, not stretched: whatever 25 issues allow, nothing beyond.

CONTRACT.md is binding and wins where this file and it disagree.
