# Contract: cleat#3552 — the tenant provisioning API design

The base is current `develop`. The PR targets `develop`. Fourth run after the redrafted `cleat-3552-tenant-api-design`, `-2` and `-3`.

## Files

- `docs/design/tenant-provisioning-api.md` (new), and only that doc.
- **Not** code, tests, `docs/reference/cli.md`, migrations, `.github/workflows/`, `deploy/`, the pin, or `CHANGELOG.md`.

## Scope

- Design only: the provisioning API and its consequences for `cleatctl`, backendkit, credentials, per-tenant setup, deletion and claim fairness. No implementation.
- The 2026-09-15 decision (a grouping grants visibility, never access) is not reopened by this doc; options that would conflict are named as such and left as an owner decision.
- This machine is shared: read the tree, run nothing, start no container. Never read, print or copy a credential.
- The design must close the round-3 findings in TASK.md: the back-out's backward-clock window gets an independent bound and wait (or an authoritative server-side fence) and S5(o6)/(o7) cover the rollback and delayed DELETE; the guarded cancel serializes with suspension on the tenant row (or the guarantee is reworded with the interleaving tested); `suspend-drained` is added to the provision allow-list with a positive gate test and mutation; Phase A's reply list includes `409 tenant_suspended` (stop cancelling, suspended polling, no new `SuspendAuthorized`, `ErrDrainBlocked{Phase: "suspended"}` after `StallAfter`).

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks each cited `file:line` against the tree, that every one of the six questions has a recommendation, that the round-3 findings are closed (clock bound, cancel/suspend lock serialization, provision allow-list, 409 reply), and labels what cannot be settled UNMEASURED.

## Other

- **`Refs #3552`** on its own line (stays open). READY, not a draft.
- The body carries: the six recommendations, the owner-decision table, the slice table, `no-changelog: docs only`, Deviations (or "none"), Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
