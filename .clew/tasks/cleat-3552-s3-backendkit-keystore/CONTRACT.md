# Contract: cleat#3552 S3 — backendkit KeyRecord, KeyStore, EnsureAndConfirm and the 401 reload rule

The base is current `develop`. The PR targets `develop`. `docs/design/tenant-provisioning-api.md` §Q3 (types and `EnsureAndConfirm` steps) and §10 S3 are the specification; re-read the current tree rather than trusting line numbers.

## Scope

- Define `KeyRecord` and `StoredKey` (including `Recovery`), the `KeyStore` interface (`Load`, `CompareAndSwap` on Version, atomic per tenant) and an in-memory implementation for tests.
- Implement `EnsureAndConfirm` exactly per §Q3 steps: device/liveness, reload rule on `401`, permanence (`Confirmed` else idempotent `ConfirmKey`), whole-record CAS replacement on the version, and cleanup handled by S4 later where not in S3. Implement the errors the design names: `ErrConcurrentProvision`, `ErrTenantKeyLost`, `ErrKeyManagementUnavailable`, `ErrRecoveryInProgress`.
- The `401` reload rule: a 401 on a call made with key K is definitive only after a fresh `Load` still shows the same version; otherwise reload and retry/abort as §Q3 states.
- No `force` header is ever sent by this package.

## Files

- `cleat/backendkit/` key-record/store/handshake files and tests, `changelog.d/3552-s3-*.md`.
- **Not:** `cmd/cleat-worker/**`, S4a's `?live=true` route, S4 rotate/list/revoke, S4b recovery adoption, `docs/design/**`.

## Tests (design §10 S3 done-when)

- Cases: (1) R1/R2 race; (2) three-way replay; (3) crash between swap and confirm; (4) crash after confirm; (5) a `Retiring` key finished at step 0; (8) a confirmed `Current` older than 200 history rows; (10) `403`/`501` -> `ErrKeyManagementUnavailable` with nothing sent; (11) version above every earlier one after a row is recreated; (12) a `Recovery` `Current` -> `ErrRecoveryInProgress`, zero requests.
- Mutations: liveness read from the listing -> (8); step 0 falls through on a `Recovery` `Current` -> (12). Each new assertion has its red-before.
- Run affected suites, tree-scanning guards, `git diff --check`. No new skips unless with skip-ledger fragment.

## Safety and review

- Shared machine: never prune/build-cache clean; never delete files not created by this task; never print or copy credentials.
- Reviewers check the §Q3 step ordering, the 401 reload rule, Version CAS atomicity, `ErrTenantKeyLost`/`ErrKeyManagementUnavailable` distinctions, and that worker routes and other slices are untouched.

## Other

- `Refs #3552` on its own line; READY PR; body with type/method list, case/mutation matrix, Deviations (or none), Not done; changelog fragment. Commits end with trailers contiguous and last; merge is by the agent.
