# Contract: cleat#4879 — the plugin database-handle design

The base is current `develop`. The PR targets `develop`.

## Files

- `docs/design/plugin-database-handle.md` (new), and only that doc.
- **Not** code, tests, `deploy/`, `.github/workflows/`, the pin, or `CHANGELOG.md`.

## Safety

- Read the tree; run nothing. Never read, print or copy a credential.
- Never touch the dogfood box or any container. This machine is shared: no prunes, no containers.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads each cited `file:line` against the tree (at most ten citations) and labels what it could not settle as UNMEASURED — never "it is fine because the note says so".

## Other

- **`Refs #4879`, `Refs #4878`, `Refs #4930`** (all stay open). READY, not a draft.
- The body carries: the decision on the type question with its evidence; the option shape; the migration story; the isolation test plan; the slice table; `no-changelog: docs only`; Deviations (or "none"); Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
