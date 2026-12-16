cleat#3552 S4: backendkit ListKeys, MintKey, RevokeKey, RotateKey with the generation-fenced intent protocol

## Why this task exists

Slice S4 of `docs/design/tenant-provisioning-api.md` §Q3 and §10. S3 (KeyRecord/KeyStore/EnsureAndConfirm) and S4a (`GET /api/keys?live=true`) are prerequisites; S4 adds the app-side key lifecycle methods and the crash-safe rotation protocol with generation-fenced intents.

## For this task (design §Q3 and §10 S4)

Implement `ListKeys`, `MintKey`, `RevokeKey`, `RotateKey` with the generation-fenced intent protocol, `RotateOptions` (lease default 3 × `VerifyTimeout`), `ErrRotationKeyLimit` and the other errors §Q3 names. Done when the design's S4 cases are green: (1) each crash point in the Q3 table; (2) an interleaving in which X's publish is refused; (2b) the stale cleaner (no revoke of B, `ErrRotationSuperseded`, plus the already-retired variant); (3) `Pending` published before takeover is resumed; (4) concurrent `RotateKey` -> `ErrRotationInProgress`; (5) cleanup's exclusions; (6) `401` on retire -> `ErrTenantKeyLost`; (8) 200+ history rows without and with S4a; (9) 25 live keys, with and without orphans. Each case asserts `Current` is always live and permanent at the fake, the old key is eventually revoked, and `force` is never sent. Mutations: drop the version check from the publish CAS -> (2); cleanup filter `intent id != R` -> (2b).

Files: `cleat/backendkit/` S4 files and tests, `changelog.d/3552-s4-*.md`. Not: worker routes, S4b recovery adoption, S3/S4a rework, other slices, `docs/design/**`.

## Acceptance

- `Refs #3552` on its own line; READY PR; affected suites and guards green; each new assertion has its red-before; unrun mutations listed UNMEASURED with reason; PR body with method/protocol list, case/mutation matrix, Deviations (or none), Not done; changelog fragment.
- CONTRACT.md is binding.
