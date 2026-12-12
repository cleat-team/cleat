# Contract: cleat#4931 pass 1 — the open-issue audit

The base is current `develop`. The PR targets `develop` if one is opened at all.

## Files

- No source, no tests, no workflows. The deliverable is **a comment on issue #4931**. A short report file may be added only if the repo already has an audits directory; otherwise the comment is the whole artefact and there is no PR.
- **Not** any issue's state, labels or assignee — nothing is closed, labelled or edited.

## Safety

- Read-only against GitHub: `gh issue view`, `gh pr list`, `git log`, `git grep`. No writes except the one comment on #4931.
- Never read, print or copy a credential. This machine is shared: no prunes, no containers.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer samples at most five of the "fixed" claims against the commit they cite and labels any it could not settle as UNMEASURED. A reviewer does not re-run the audit.

## Other

- The body (or the task's own closing report) carries: the 25 issue numbers; the three lists; the evidence for each "fixed"; what each UNMEASURED needs; Deviations (or "none"); Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent** where a PR exists; otherwise the run ends on the comment.
