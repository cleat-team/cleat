cleat#3552 S3: backendkit KeyRecord, KeyStore and EnsureAndConfirm with the 401 reload rule

## Why this task exists

Slice S3 of `docs/design/tenant-provisioning-api.md` §Q3 and §10. It adds the app-side key record and the crash-safe tenant provisioning handshake to backendkit, with no worker change. S4 (ListKeys/MintKey/RevokeKey/RotateKey) depends on it and S4a.

## For this task (design §Q3, §10 S3 and its done-when cases)

Implement `KeyRecord` (with `StoredKey.Recovery`), `KeyStore` (CompareAndSwap on Version, plus an in-memory implementation for tests), `EnsureAndConfirm`, the liveness check (authenticated 200) and permanence check (`Confirmed`, else idempotent `ConfirmKey`), the `401` reload rule, `ErrConcurrentProvision`, `ErrTenantKeyLost`, `ErrKeyManagementUnavailable`, and `ErrRecoveryInProgress`, as the design's §Q3 types and step list specify.

Done when the design's S3 cases are green: (1) R1/R2 race; (2) three-way replay; (3) crash between swap and confirm; (4) crash after confirm; (5) a `Retiring` key finished at step 0; (8) a confirmed `Current` older than 200 history rows; (10) `403`/`501` -> `ErrKeyManagementUnavailable` with nothing sent; (11) version above every earlier one after a row is recreated; (12) a `Recovery` `Current` -> `ErrRecoveryInProgress`, zero requests. Mutations: liveness read from the listing -> (8); step 0 falls through on a `Recovery` `Current` -> (12).

Files: `cleat/backendkit/` key-record/store/handshake files and tests, `changelog.d/3552-s3-*.md`. Not: worker routes (`cmd/cleat-worker/**`), `GET /api/keys?live=true` (S4a), S4's rotate/list/revoke methods, S4b's adoption, `docs/design/**`.

## Acceptance

- `Refs #3552` on its own line; READY PR; affected suites and tree-scanning guards green; each new assertion has its red-before; unrun mutations listed UNMEASURED with reason.
- PR body: type/method list, case/mutation matrix, Deviations (or none), Not done; changelog fragment.
- CONTRACT.md is binding and wins where this file and it disagree.
