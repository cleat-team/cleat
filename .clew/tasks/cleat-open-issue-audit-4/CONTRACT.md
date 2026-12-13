# Contract: cleat#4931 pass 1 — the open-issue audit, as a docs PR

The base is current `develop`. The PR targets `develop`.

## Files

- `docs/audits/open-issue-audit-pass-1.md` (new) and nothing else.
- **Not** any issue's state, labels or assignee; no source, tests, workflows or `CHANGELOG.md`.

## Safety

- Read the backlog with `gh issue view`/`gh pr list`, the tree with `git grep`/`git log`. No writes to GitHub except the one PR.
- Never read, print or copy a credential. This machine is shared: no prunes, no containers.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer samples at most five "fixed" claims against the commits they cite and labels any it could not settle as UNMEASURED. A reviewer does not re-run the audit.

## Other

- **`Refs #4931`** on its own line (the tracker stays open across passes). READY, not a draft.
- The body carries: the 25 issue numbers; the three lists in short form; `no-changelog: docs only`; Deviations (or "none"); Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
