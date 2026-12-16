cleat#3552 S4b: backendkit AdoptRecoveryKey and ErrRecoveryKeyLapsed (recovery-key adoption with the retry fence)

## Why this task exists

Slice S4b of `docs/design/tenant-provisioning-api.md` §3 (Q3), §9 D-B and §10. S3 and S4 provide KeyRecord/KeyStore/EnsureAndConfirm and ListKeys/MintKey/RevokeKey/RotateKey. S4b adds recovery-key adoption: the recovery key the admin `recovery-key` route minted is stored first as a `Recovery` `Current` behind the step-1 retry fence, then `RotateKey` runs from it; all cases (9a)-(9o) and (9l) per the design.

## For this task (design §3, §10 S4b)

Implement the design's S4b row and §3 exactly: `AdoptRecoveryKey` and `ErrRecoveryKeyLapsed`; own the two new record fields (`RetiringRecovery`, `Consumed`); set the flag at `RotateKey` step 5; every CAS in the package builds its next record through one helper applying the record's rule (a next record that clears a `Retiring` with `RetiringRecovery` set appends that id to `Consumed`; every other CAS copies `Consumed`; the helper covers RotateKey step 6, S3's whole-record replacement and the adoption's install). Done when tests against a fake worker (modelling the recovery route's guard — refused while any key is live — and the 15-minute lapse on a fake clock) and the in-memory store cover cases (9a)-(9o) and (9l) with the design's mutations and named red assertions (including the fence mutations: delete guard (a)/Consumed row; append only at step 6; narrow (b) to Current only; etc. per §10).

Files: `cleat/backendkit/` key record/store/provisioner files (e.g. `key_store.go`, `provisioner_handshake.go`, new adoption file), tests, `changelog.d/3552-s4b-*.md`, docs if the design names. Not: S5k drop-checked/ExpectAudit, S2b role creation, tenant API routes.

## Acceptance

- `Refs #3552` on its own line; READY PR; PR body with case/mutation matrix, Deviations (or none), Not done; changelog fragment; each new assertion's red-before and mutation recorded; commits' trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
