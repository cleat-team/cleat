# Contract: cleat#4939 — tier labels in the reference docs

The base is current `develop`. The PR targets `develop`.

## Files

- `docs/reference/entity-lifecycle.md`, `docs/reference/workflow-lifecycle.md`, `docs/reference/multi-tenancy.md`, `docs/reference/audit-log.md`, `docs/reference/change-feed.md`, `docs/explanation/postgresql-schema.md`, `docs/explanation/execution-engine.md`, `docs/worker-architecture.md`; a new page only if the change-feed split needs one; the doc guard scripts' baselines if a guard counts pages.
- **Not** code, tests, `docs/design/`, `.github/workflows/`, `deploy/`, the pin, or `CHANGELOG.md`.

## Safety

- Docs only; nothing is run. Never read, print or copy a credential.
- Never touch the dogfood box or any container. This machine is shared: no prunes.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer samples five labelled sites and checks the label says what the surrounding text actually is; labels what it could not settle as UNMEASURED. The reviewer does not re-run the docs guards.

## Other

- **`Closes #4939`**, **`Refs #4930`** on their own lines. READY, not a draft.
- The body carries: the per-file table (label vs reword, why); the change-feed split's outline; the guard results; Deviations (or "none"); Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
