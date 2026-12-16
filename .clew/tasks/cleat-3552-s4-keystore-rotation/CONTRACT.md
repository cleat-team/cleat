# Contract: cleat#3552 S4 — backendkit ListKeys, MintKey, RevokeKey, RotateKey

The base is current `develop` (includes S3 and S4a). The PR targets `develop`. Slice S4 of `docs/design/tenant-provisioning-api.md` §Q3 and §10; §Q3's intent protocol and the S4 row are the specification.

## Scope

- Implement `ListKeys`, `MintKey`, `RevokeKey`, `RotateKey` with the generation-fenced intent protocol, `RotateOptions` (lease default 3 × `VerifyTimeout`) and the errors the design names (including `ErrRotationKeyLimit`).
- Done when the S4 cases are green: (1) each crash point in the Q3 table; (2) X's publish refused interleaving; (2b) stale cleaner (no revoke of B, `ErrRotationSuperseded`, already-retired variant); (3) `Pending` published before takeover resumed; (4) concurrent `RotateKey` -> `ErrRotationInProgress`; (5) cleanup exclusions; (6) `401` on retire -> `ErrTenantKeyLost`; (8) 200+ history rows without/with S4a; (9) 25 live keys with/without orphans. Every case asserts `Current` is live and permanent at the fake, old key eventually revoked, `force` never sent. Mutations: publish CAS version check removed -> (2); cleanup filter `intent id != R` -> (2b).

## Files

- `cleat/backendkit/` S4 code and tests, `changelog.d/3552-s4-*.md`.
- **Not:** worker routes, S4b `AdoptRecoveryKey`, S3/S4a rework, `docs/design/**`.

## Tests and review

- Fake-worker tests with the design's cases and mutations; each new assertion has its red-before; run affected suites, tree-scanning guards, `git diff --check`. No credential printing; shared machine rules (no cache clean/prune, never delete files not created, ephemeral loopback services removed on exit).
- Reviewers read: the intent-fenced protocol (generation, lease, takeover, superseded), cleanup exclusions, never sending `force`, `ErrTenantKeyLost` on 401 retire, and that S4b/other slices are absent.

## Other

- `Refs #3552` on its own line; READY PR; body with method/protocol list, case/mutation matrix, Deviations (or none), Not done; changelog fragment. Commits end with trailers contiguous and last; merge is by the agent.
