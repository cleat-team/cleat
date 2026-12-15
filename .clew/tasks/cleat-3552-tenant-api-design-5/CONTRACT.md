# Contract: cleat#3552 — the tenant provisioning API design

The base is current `develop`. The PR targets `develop`. Fifth run after the redrafted `cleat-3552-tenant-api-design`, `-2`, `-3` and `-4`.

## Contract revision (coordinator, 2026-12-15, round 4)

Made after the plan_review impasse on run 3d03fb6d (reviewer 1 PASS with SHOULD_FIX x2; reviewer 2 BLOCKER + SHOULD_FIX x2):

- **Stable tenant incarnation.** The drain and its retries are bound to a stable tenant incarnation (tombstone/incarnation id plus fence), not only the tenant ID: after a lost drop reply and admin-authorized ID reuse, a restarted `DropTenantDrained` must not see the replacement as a live row on `drop-plan` and delete it under the old DrainID; and if clock-only deployment stays supported, ID reuse is prevented while an unfenced authorization can still execute so a held request cannot delete the replacement before expiry. Extend S5(o9) and S5d(i) to verify the replacement survives both a restarted helper and a held request in the applicable modes.
- **One dropped-result path.** A 404 during the unfenced wait and a 404 on resume both take the common dropped-result / LastDrop replay path; update (o7) to allow discovery during step 3 without a resume request, and add the clock-only variant of (o9).
- **Explicit route check order.** State the order: lock → clock/deadline (expired) → fence present → fence equal → unsettled. Add the expired-and-fenceless case to S5d(h) expecting `request_expired`. Align S5(o6g) with it: either assert safety, the required wait and the fence bump independently of the reply precedence, or use a clock sequence keeping the fenced request inside its deadline and name the deciding check.
- **Step 4 bounded.** `BackOutDrain`'s "repeat until a 200 carries fence" gets a bound (`StallAfter` or an attempt count) followed by a named error (e.g. `ErrBackOutUnsupported{Phase: "resume"}`) leaving the state `restoring` and raising the operator request; add the (o6d) fake case where every resume reply lacks `fence` for the whole bound and `restored` is never written.

## Files

- `docs/design/tenant-provisioning-api.md` (new), and only that doc.
- **Not** code, tests, `docs/reference/cli.md`, migrations, `.github/workflows/`, `deploy/`, the pin, or `CHANGELOG.md`.

## Scope

- Design only: the provisioning API and its consequences for `cleatctl`, backendkit, credentials, per-tenant setup, deletion and claim fairness. No implementation.
- The 2026-09-15 decision (a grouping grants visibility, never access) is not reopened by this doc; options that would conflict are named as such and left as an owner decision.
- This machine is shared: read the tree, run nothing, start no container. Never read, print or copy a credential.
- The design must close the round-3 findings in TASK.md: the back-out's backward-clock window gets an independent bound and wait (or an authoritative server-side fence) and S5(o6)/(o7) cover the rollback and delayed DELETE; the guarded cancel serializes with suspension on the tenant row (or the guarantee is reworded with the interleaving tested); `suspend-drained` is added to the provision allow-list with a positive gate test and mutation; Phase A's reply list includes `409 tenant_suspended` (stop cancelling, suspended polling, no new `SuspendAuthorized`, `ErrDrainBlocked{Phase: "suspended"}` after `StallAfter`).

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks each cited `file:line` against the tree, that every one of the six questions has a recommendation, that the round-4 and earlier findings are closed (incarnation binding, common dropped-result path, explicit check order and (o6g), bounded step 4, clock bound, cancel/suspend lock serialization, provision allow-list, 409 reply), and labels what cannot be settled UNMEASURED.

## Other

- **`Refs #3552`** on its own line (stays open). READY, not a draft.
- The body carries: the six recommendations, the owner-decision table, the slice table, `no-changelog: docs only`, Deviations (or "none"), Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
