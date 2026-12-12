# Contract: cleat#4931 pass 1 — the open-issue audit (artefact-only)

The base is current `develop`. **No branch, no PR** — the task text declares "No branch expected." and the deliverable is `artifacts/verdict.md`.

## Files

- No source, no tests, no workflows, no commit. The only artefact is `artifacts/verdict.md`.
- **Not** any issue's state, labels or assignee — nothing is closed, labelled or edited.

## Safety

- Read-only against GitHub: `gh issue view`, `gh pr list`, `git log`, `git grep`. No writes at all.
- Never read, print or copy a credential. This machine is shared: no prunes, no containers.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer samples at most five of the "fixed" claims against the commit they cite and labels any it could not settle as UNMEASURED. A reviewer does not re-run the audit.

## Other

- The run ends on `artifacts/verdict.md`; no PR is expected and none is merged.
- It carries: the 25 issue numbers; the three lists; the evidence for each "fixed"; what each UNMEASURED needs; Deviations (or "none"); Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4.
