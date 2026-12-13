# Contract: cleat#4878 — the deploy-target design

The base is current `develop`. The PR targets `develop`.

## Files

- `docs/design/deploy-targets.md` (new), and only that doc.
- **Not** code, tests, `docs/reference/cli.md` (the implementation changes it), `.github/workflows/`, `deploy/`, the pin, or `CHANGELOG.md`.

## Safety

- Read the tree; run nothing. Never read, print or copy a credential.
- Never touch the dogfood box or any container. This machine is shared: no prunes.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the gap table against the cited `file:line` for `cleat deploy`'s writes and `POST /api/definitions`' declared request type; labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4878`, `Refs #4930`, `Refs #4935`, `Refs #4877`** (all stay open). READY, not a draft.
- The body carries: the gap table; the interface's shape; each target's named failure modes; the stays-direct list with reasons; the slice table; `no-changelog: docs only`; Deviations (or "none"); Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
