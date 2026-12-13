cleat#4931: open-issue audit, pass 1 — 25 lowest-numbered unassigned issues, fixed vs still-true vs UNMEASURED, as a docs PR

**Scope, first line: one report file and its PR. Close, label and edit no issue; the report is the deliverable.**

## Why this task exists

The unassigned backlog is 61 issues (2026-12-11). Whether a fix already shipped is a claim about the tree that nobody has measured issue by issue. This pass establishes, for 25 issues, fixed / still-true / UNMEASURED with evidence, in a file the coordinator then posts to #4931.

(Two earlier runs of this task were aborted: a report-only run with no branch kept blocking at setup. This version produces a normal branch and PR, which this agent has done successfully all evening.)

## For this task

1. Take the **25 lowest-numbered** open issues with no assignee (oldest numbers first).
2. For each: read the issue's own ask, then grep the tree **and** the merged history for a fix.
   - **Fixed** requires a commit whose subject names the issue **and** whose diff answers the ask — or, for docs, the page saying the new thing. A commit that only says "Refs"/"mentions" is **not** evidence.
   - **Still true**: one line on what is missing.
   - **UNMEASURED**: say what would settle it.
3. **Known-live, must not be reported fixed**: #4766, #3647. (#4602 was closed by the coordinator on template + green-workflow evidence; its 1.27.5 interaction and #4954 are findings only.)
4. Write `docs/audits/open-issue-audit-pass-1.md`: the 25 issue numbers; the three lists; for every "fixed", the commit and the quoted line of its diff (or doc page and line); what each UNMEASURED needs; the next pass's starting number.
5. Open a READY PR, base `develop`, title as this headline. The PR body summarises the three lists; the file carries the evidence.

## Acceptance

- The report file is the deliverable and the PR carries it; no issue is closed, labelled or edited.
- Every "fixed" carries a commit hash and a quoted line; every UNMEASURED names what would settle it.
- Whatever 25 issues allow, nothing beyond.

CONTRACT.md is binding and wins where this file and it disagree.
