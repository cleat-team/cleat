# Contract: cleat#3552 — the tenant provisioning API design

The base is current `develop`. The PR targets `develop`.

## Files

- `docs/design/tenant-provisioning-api.md` (new), and only that doc.
- **Not** code, tests, `docs/reference/cli.md`, migrations, `.github/workflows/`, `deploy/`, the pin, or `CHANGELOG.md`.

## Scope

- Design only: the provisioning API and its consequences for `cleatctl`, backendkit, credentials, per-tenant setup, deletion and claim fairness. No implementation.
- The 2026-09-15 decision (a grouping grants visibility, never access) is not reopened by this doc; options that would conflict are named as such and left as an owner decision.
- This machine is shared: read the tree, run nothing, start no container. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks each cited `file:line` against the tree, that every one of the six questions has a recommendation, and labels what cannot be settled UNMEASURED.

## Other

- **`Refs #3552`** on its own line (stays open). READY, not a draft.
- The body carries: the six recommendations, the owner-decision table, the slice table, `no-changelog: docs only`, Deviations (or "none"), Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
