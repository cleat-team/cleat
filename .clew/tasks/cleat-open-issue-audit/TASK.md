cleat#4931: audit the unassigned issue backlog — 25 issues, fixed vs still-true vs UNMEASURED, evidence for every close

**Only the part under "For this task" is yours.**

**Scope, first line: measurement only — no code, no doc, no labels, no closes. The deliverable is ONE comment on cleat#4931 with three lists. This is not a serial-hold task; stop only if an open PR is editing a file this task must edit. "Pushing a branch" does not apply: your phase is done when the comment is posted (or the exact texts are in your reply if posting is refused).**

## Why this task exists

61 issues sit unassigned. A first pass by commit grep produced 17 candidates for "already fixed", and two of them (#4602, #3647) were only *mentioned* in merged commits, not fixed — the grep is not evidence. So each candidate needs the issue's ask read, and the tree and merged history checked for a commit whose subject names the issue **and whose diff answers the ask** (for docs: the page says the new thing). Every proposed close needs its evidence line; nothing is closed here.

**READ at your head, and quote what you find:** cleat#4931's rules; #4602, #3647 and #4766 (known-live; quote what makes them still true); two of the audit's own candidate fixes end to end.

## For this task

**Deliverable: ONE comment on cleat#4931 with the three lists, and `Refs #4931` in your reply. Closes nothing.**

1. **Take the 25 unassigned issues with the LOWEST issue numbers** (pass 1). List the 25 numbers in the comment so the next pass's window is unambiguous.
2. **Per issue**, read its ask, then search: `git log --all --grep '#<n>'` for commits that name it, read those diffs; grep the tree for the code/doc the ask is about; read the merged history where the issue's own text points. Verdict:
   - **fixed** — the commit (full sha) whose diff answers the ask, plus one line quoting the diff or doc page that proves it;
   - **open, still true** — one line on what is missing;
   - **UNMEASURED** — what would settle it.
3. **Never report fixed on a mention/Refs alone.** Known-live and must not be listed fixed: #4766, #4602, #3647.
4. **No closes, no labels, no edits to any issue.** If you cannot post the comment, put the three lists verbatim in your reply and say the post was refused.

**Not for this task:** fixing anything; closing anything; the 36 issues above the window; re-triaging priorities.

## Acceptance

- The 25 numbers; the three lists; for every "fixed" a full sha and the proving line; the known-live three each explained; every claim READ / MEASURED / UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
