# Tenant provisioning API: creating tenants on demand and acting for many

**Status:** design, not implemented. **Refs:** cleat#3552. **Date:** 2026-12-15. **Tree:** `f91e3384` (`develop`), cites re-read at `d8fcd91f` where noted.

**Legend.** READ: read from the tree at that commit, cited `file:line`. MEASURED (cleat#4712): a figure from the idle-pass measurement note, with its run named. DERIVED: arithmetic on
those figures, shown. UNMEASURED: argued, not run. Nothing here was run, and no container was started.

The 2026-10-28 map in the issue is stale. Most of what it asks to design is built: the create and confirm routes,
suspend,
drop-plan, drop with its tombstone, the creator rule for provision-scoped operator keys, and a backendkit provisioner
exist
(READ, below). What is missing is listed per question. The 2026-09-15 decision (a grouping grants visibility, never
access) is not
reopened; options that would conflict with it are named and left to the owner (section 9).

## 1. What exists today
| question | built (READ) | missing |
|---|---|---|
| Q1 provisioning | `POST /api/admin/tenants` and `…/confirm` (`cmd/cleat-worker/routes_core.go:156-173`, `api_admin_provision.go:54-221`); idempotency by `tenant_id` (`auth/tenant_provision.go:394-445`); backendkit `EnsureTenant`/`ConfirmKey` (`cleat/backendkit/provisioner.go:167-182`) | `cleatctl` verbs; the tenant role under `--tenant-isolation=role` |
| Q2 credentials | per-tenant keys minted at create, returned once (`tenant_provision.go:421-437`); tenant key routes (`cmd/cleat-worker/api_keys.go`); admin `recovery-key` (`api_admin_recovery_key.go`); provision scope with the creator rule (`auth/operator_scope.go:170-181`) | rotation, a stored key record, lost-key adoption in backendkit |
| Q3 backendkit | `ForTenant`, `TenantClients` with an app resolver (`cleat/backendkit/tenants.go:25`, `:58`) | key store, `EnsureAndConfirm`, `RotateKey`, `AdoptRecoveryKey` |
| Q4 setup | webhooks (`cleat/backendkit/webhooks.go:14-15`), library install (`cleat/backendkit/library.go:134-146`), quotas by CLI (`cmd/cleatctl/quota.go:260-295`) | a quota HTTP route |
| Q5 deletion | suspend, drop-plan, drop with `X-Confirm`, tombstone (`api_admin_suspend.go:30-60`, `api_admin_drop_plan.go:31-96`, `api_admin_drop.go:54-122`) | guarded cancel, drained suspend/drop/resume, key-bound incarnation, the drain helper |
| Q6 fairness | the rotating claim (`cmd/cleat-worker/rotating_claim.go`) | a work-conserving share |

## 2. Q1 Provisioning API
**Today (READ).** Idempotency by `tenant_id`; a replay compares name and org only
(`tenant_provision.go:394-412`); confirm by key id; 501 on MySQL/sharded; D82 guard at the route.

**The wire contract (READ), as two short tables:**
- `POST /api/admin/tenants` — operator key, admin or provision scope (`routes_core.go:156-173`,
  `provisionActor` `api_admin_provision.go:94-109`). Body (`provisionTenantRequest`, `:54-63`), decoded
  strictly — an unknown field or trailing data is `400` (`:127-138`), size bound `:51-52`:
  - `tenant_id` — UUID; optional on the wire (omitted ⇒ generated, so a retry creates a second tenant), the
    nil UUID refused (`:144-153`). **Required** by backendkit (`provisioner.go:179-182`) and by the CLI.
  - `name` — optional, unique across the deployment; omitted ⇒ the id. `display_name` — no identity.
  - **the org selector: exactly one of** `org_id` (a non-nil UUID; `400` otherwise) **and** `org_name`
    (finds the org of that name or creates it); both or neither ⇒ `400 give exactly one of org_id and
    org_name` (`:155-166`; `auth/tenant_provision.go:35-50`).
  - `key.description` — optional, stored on the issued key (`KeyDescription`, `:142`).
- Reply (`provisionTenantResponse`, `:65-85`, built `:195-221`), always `Cache-Control: no-store` (`:214`):
  `outcome` (`"created"` ⇒ `201`, `"replayed"` ⇒ `200`; `auth/tenant_provision.go:55-59`), `tenant`
  `{tenant_id, name, display_name, org_id}`, and `key` **only when a key was issued**:
  `{key_id, secret, provisional: true, valid_for_seconds: 900, confirm}` (`confirm` is a human-readable
  instruction string, not a field to parse). A `created` reply always carries `key`; a `replayed` reply carries
  one only when the tenant holds no live confirmed key (`tenant_provision.go:428-437`), and otherwise has no
  `key` field at all.
- `POST /api/admin/tenants/{tenant}/confirm` — body exactly `{"key_id": "<uuid>"}` (`ConfirmTenantRequest`,
  `wire_core.go:511-513`; strict, `api_admin_provision.go:242-251`); reply `200`
  `{tenant_id, key_id, confirmed, already_confirmed}` (`ConfirmTenantReplyWire`, `wire_core.go:372-377`;
  `confirmed` is the number of keys changed, so a repeat answers `0` with `already_confirmed: true`).
  Errors per *Routes, auth and named errors*.

**Context and roles per mode (READ, then argued).**
- PostgreSQL, `--tenant-isolation=rls` (default): the tenant is supplied per transaction as
  `cleat.tenant_id` (`engine/store.go:40-41`); a create needs only the rows it writes
  (`tenant_provision.go:330-357`). No per-tenant role or grant. The runtime role's RLS subjection is a
  deployment property that the D82 guard checks (`api_admin_provision.go:170-182`).
- SQL Server: context is per connection (`SESSION_CONTEXT`) and the factory opens a pool per tenant on first
  use (`engine/store.go:42-44`). Nothing is provisioned per tenant; the first claim or request opens it.
- PostgreSQL, `--tenant-isolation=role`: **the gap.** `--create-tenant` creates the tenant's login role
  (`main.go:870-912`, needs CREATEROLE). The create route does not: `grep -rn create_tenant_role --include='*.go' cmd auth` finds it only in `main.go` and a comment in `tenant_isolation.go:14`. The role pool **[Superseded, READ 2026-12-27: `cmd/cleat-worker/tenant_role_provision.go:206` calls `admin.create_tenant_role`, and the create route calls it under `--tenant-isolation=role` (`api_admin_provision.go:215-218`), so this gap is closed in the tree; the sentence above describes the tree this note was written against.]**
  refuses a tenant with no role (`plugin/tenant_db.go:239-243`). So an API-created tenant under role mode cannot use plugin
  host functions. READ for both halves; the end-to-end failure is UNMEASURED. The tension: D82
  requires the serving connection to be subject to RLS, and role creation needs CREATEROLE, so the route
  cannot simply call `admin.create_tenant_role` on its runtime connection. **`tiers.yaml` grants nothing for
  `--tenant-isolation=role`** (READ): `grep -n -i 'tenant-isolation\|isolation=role\|tenant_isolation' tiers.yaml`
  returns one line, `:1006`, a pointer to `tenant_isolation_db_test.go` about refusing unauthenticated HTTP,
  not about the mode. That hit is the positive control: the pattern matches when the text is there. The command and its
  one-line output are above.
- **Recommendation:** under role mode the route refuses with `501` and a named reason until slice S2b
  provisions the role through a privileged connection (slice S2). Fail closed, as the pool does. Because the
  mode is not a `tiers.yaml` claim, the refusal withdraws nothing the project says it supports; if the owner
  later grants role mode in `tiers.yaml`, S2b becomes a requirement of that grant rather than an option.

**Stable tenant id.** Omitting `tenant_id` generates one (`tenant_provision.go:196-199`;
`admin-api.md:89`), so a retried body without it creates a second tenant. backendkit already requires one
(`provisioner.go:179-182`). **Recommendation:** the app generates a random UUID per clew org and persists it
on the org record **before** the first request, and reuses it on every retry. Not derived from the org id:
a dropped id is tombstoned (`409 tenant_id_dropped`), so a deterministic id would block re-creating an org.
The CLI verb refuses without `--tenant-id`.

**The `cleatctl` verbs (the one real Q1 gap).** `cleatctl provision-tenant` and `cleatctl confirm-tenant`,
HTTP clients of the existing routes. Reason: creator, scope, audit and D82 all live at the route; a DSN path
would skip all four. Cost, stated fully:
- cleatctl requires `--db`/`CLEAT_DB_URL`, opens and pings it before the subcommand switch
  (`main.go:65-80`, `:111`, `:117`, `:161`); only `library` is special-cased and it still takes a DSN
  (`:128-133`). The HTTP verbs are dispatched **after `flag.Parse` and before the DSN check** (between
  `:71` and `:73`), so they need no DSN.
- No HTTP client exists in cleatctl (`grep -rln '"net/http"' cmd/cleatctl/` → `audit_test.go` only). **[Superseded, READ 2026-12-27: `cleatctl` has an HTTP client now (`provision-tenant` and `confirm-tenant`, `cmd/cleatctl/main.go:88-97`), and the `grep` finds five files; the precedent below stays the model for it.]**
  Precedent to copy: `cmd/cleat/worker_target.go:243-275` (absolute http/https URL, no userinfo/query,
  no redirects, key from a file variable or an env variable).
- Worker URL: `--worker-url`, default `$CLEAT_URL` (the name backendkit reads,
  `cleat/backendkit/config.go:17`).
- Flags: `--tenant-id` (required), `--name`, `--display-name`, exactly one of `--org-id`/`--org-name`
  (checked before any request, mirroring the route's `400`), `--key-description`, `--key-out` (required).
- **The one-time secret and the key file — reserve before sending, never overwrite, never print.**
  1. **Reserve first.** Before the create is sent, `open(--key-out, O_WRONLY|O_CREAT|O_EXCL, 0600)`. If the
     path exists, exit 2 and send **no request**. The message tells two cases apart without touching the
     file's contents beyond parsing it: a **complete** key file (one JSON object `{tenant_id, key_id,
     secret}` as this verb writes it) — "it may hold the only copy of an unconfirmed key; confirm it with
     `confirm-tenant --key-file`, or move it; a new provision for that tenant would revoke it"
     (`tenant_provision.go:428-429`); an **incomplete** one — "an earlier run did not finish writing; it holds
     no usable key; remove it and run again". cleatctl never deletes or overwrites a path it did not create in
     this run.
     Every flag check (required flags, exactly one of `--org-id`/`--org-name`, UUID syntax, worker URL)
     runs **before** the reservation, so a usage error (exit 2) creates no file.
  2. **Send. Every outcome that carries no key removes the reservation**, and only if the file is still the
     empty one this run created: same device and inode (`fstat` on the open descriptor against `lstat` on the
     path) and size 0. If that check fails, leave the path alone and name it in the message. The outcomes:
     - a reply with no `key` (a replay while a confirmed key is live): print "tenant exists with a confirmed key;
       nothing written", exit 0;
     - a definitive refusal, any `4xx` (`name_taken`, `tenant_differs`, `tenant_exists`, `tenant_id_dropped`,
       `403`, `409` RLS bypass, `404` org, `400`, `413`) or a `501`: print the status and reason, exit 1. A rerun
       needs no manual removal;
     - **no reply** (transport error, timeout, connection closed) or a `5xx` other than `501`: a key may have
       been issued and not received. Remove the reservation, then print "no usable reply; a key may have been
       issued but none was saved; run the same command again: for a tenant with no confirmed key the repeat
       revokes any key issued and issues a new one" (the pre-confirmation replay, published at
       `admin-api.md:94-102`; `tenant_provision.go:428-437`), and exit **4**. The reservation is removed rather
       than kept, because a kept empty file only makes the rerun stop on its own leftover, and the rerun is the
       repair.
  3. **Write, then announce.** A reply with `key`: write the object, `fsync` the file, `fsync` the directory,
     close. **Only after all four succeed** print tenant id, key id, outcome and the confirm command to stdout.
     The secret is never printed, to stdout or stderr.
  4. **A failed write** (any of write, fsync, close): exit **3**, print to stderr "a key was issued but NOT
     saved; do not confirm it; it lapses in 15 minutes; run the same command again: the repeat revokes the
     unsaved key and issues a new one" — no secret, no key id to confirm, no confirm command. Remove the
     partial file only under the same-inode check of step 2; if that fails, say which path to remove.
  5. **A crash** (the process killed, not a reply it could act on) between the reservation and step 3 leaves an empty or
     partial file; the next run stops at step 1
     with the "incomplete" message; after removal it runs, the replay (no confirmed key) revokes the lost key
     and issues a fresh one (`tenant_provision.go:428-437`). Nothing is lost that a rerun cannot restore,
     because a tenant with no confirmed key always gets a key on a replay.
- **Confirm reads the key id from the saved file**: `confirm-tenant --key-file <path>` (and
  `--tenant-id`, checked against the file's). It refuses an incomplete file. So a key that was not saved
  cannot be confirmed, and store-before-confirm holds by construction: the fsynced file is the durable copy
  the confirm relies on. The operator moves the secret into the place it is kept afterwards and deletes the
  file. A `409 no_provisional_key` names the case "this key was replaced or lapsed; provision again with a
  free --key-out".

**What moves out of `--create-tenant`: nothing.** It stays the offline bootstrap (`queue.go:36-40`).
Consequences, both directions, one table:

| | `--create-tenant` | `POST /api/admin/tenants` |
|---|---|---|
| records a creator (so replay/confirm/drop by a provision key work) | no | yes |
| issues a provisional key | no (prints the `--generate-api-key` hint, `main.go:921-922`) | yes |
| D82 guard | not enforced, on purpose (`main.go:849-854`) | refused with 409 |
| audit row | none (not an HTTP request) | on the new tenant's chain |
| creates the tenant role under `--tenant-isolation=role` | yes | **no** (the gap above) |


## 3. Q2 Credentials
**Options table** (built?, what it grants, conflict with 2026-09-15, rotation story):
- (a) key minted at create, returned once — built.
- (b) operator act-as — exists in a narrow form already: an admin-scoped operator key may run four
  destructive instance operations in any tenant named in the path (`routes_core.go:609-638`, `:698`;
  `admin-api.md:516-540`). A general act-as does not exist. It conflicts with the decision: access from a
  credential that is not the tenant's.
- (c) scoped app credential — built in lifecycle-only form (provision scope, D54). A data-plane (c)
  conflicts the same way as (b). **One data-plane path already exists from it, stated here as well as under "blast
  radius":** a creator's replay mints a provisional tenant key whenever the tenant has no
  live permanent key (`tenant_provision.go:421-437`). That is a lifecycle credential obtaining a data-plane
  credential, under a condition (below). It is no wider than D54 already is in kind, and this document names it
  rather than claiming (c) is lifecycle-only without exception.

**Recommendation: (a), plus the lifecycle-only (c) that exists. No new act-as.** The one owner decision
(D-A): may any non-tenant credential act inside a tenant's data plane **beyond the two paths the tree already
has** (the admin instance operations, and the creator's replay-mint while no permanent key is live).

**What the app must do with a key (rules, not options):** encrypt at rest (envelope encryption, per-record
nonce); one versioned record per tenant (`KeyRecord`, Q3) whose current key carries `key_id`, secret
ciphertext and `Confirmed` (the server's `provisional` flag, inverted); never log or print it (`FirstKey`
redacts only itself, `provisioner.go:90-128`; a copied string does not); store before confirm; change the
record only by compare-and-swap on its version (Q3); **keep a permanent key live at all times** — rotation is
mint-then-revoke and never passes `force` — because the creator's replay issues a key for a tenant that holds
no live confirmed key (blast radius, below).

**Expiry and grants.** A provisioned key carries no grant (`tenant_provision.go:145`) and no expiry once
confirmed (`:152`). A rotated key: no expiry by default; a grant only if the app needs attested actors, and a
grant changes only by rotation (`api_keys.go:141-147`). Recommend both stay off for clew's provisioned keys.

**Rotation (default option): `RotateKey`, protocol in Q3.** In one sentence for this section: a replacement
is minted with the current key, published to the record as **pending**, made current only after it verifies,
and the old key is revoked with the new one; only the holder of the record's rotation intent may publish a
key, and an orphan is revoked only by a later generation's holder, only if active, and only if the record at
that generation does not name it — so cleanup, even by a stale holder, can never revoke a key that is or can
become current. Slices S4a, S4.

**Revocation.** Tenant: `DELETE /api/keys/{id}` (an already-revoked key is not an error,
`tenant_keys.go:346-348`). Operator emergency: `cleatctl revoke-api-key` (DSN, `revokeapikey.go`), which also
lists a tenant's keys (`--list`, `:102`).

**Lost key recovery.** If the app's record is gone or holds a key the server no longer accepts, and the tenant
still has a live confirmed key, `EnsureAndConfirm` returns `ErrTenantKeyLost` carrying the key ids the record
names (Q3). A replay in that state returns the tenant alone. Creator replay can recover a tenant with no
live confirmed key (D-B).
- **The admin [`recovery-key` route](../operations/admin-api.md#recovering-a-tenant-that-has-locked-itself-out)**
  requires admin scope and mints a 15-minute provisional key. The published procedure uses the recovery
  key to `POST /api/keys` for a permanent key, then deletes the recovery key. backendkit implements that procedure as
  `AdoptRecoveryKey` (Q3): it stores the recovery key in the record first and then runs `RotateKey` from
  it, so a permanent key minted with a lost reply, or before a crash, is revoked by the next attempt's cleanup.
  The route refuses while the tenant holds **any** live key, confirmed or provisional
  (`auth/tenant_recovery_key.go:106-113`),
  so before asking for one the operator revokes **every** live key the tenant holds (`cleatctl revoke-api-key
  --list`, then `--key-id` each, `revokeapikey.go:102`). The ids `ErrTenantKeyLost` carries are a cross-check,
  not the list: the route's guard is about all live keys, and an app that lost its record has no ids at all.
  That is the published guard, not a new procedure. It is also the only path for a tenant made by
  `--create-tenant` (no creator) and for a non-creator (`tenant_exists`, `tenant_provision.go:397-399`).
- **If the recovery key lapses before the adoption finishes** (15 minutes, `ProvisionalKeyTTL`), the
  tenant may hold a permanent key that no one has, minted with the recovery key and never stored. While that
  key is live the route refuses a new recovery key (`tenant_has_live_keys`).
  `AdoptRecoveryKey` returns `ErrRecoveryKeyLapsed`. It returns that only when no replacement was
  published: a published `Pending` is resumed without the recovery key (Q3 adoption item 4), and a stale input
  meeting a record that names a live key gets `ErrRotationSuperseded`, which means **do not** reconcile. The
  operator reconciles **the same way**: list and revoke
  every live key, issue a new recovery key, and the app calls `AdoptRecoveryKey` with it. Revoking every live key
  is right with no record and no key ids. The lapsed recovery key was issued only when the tenant held **no**
  live key (`tenant_recovery_key.go:110-113`), so every key live now was minted after that by a holder of the
  recovery key, which means by the adoption that lost it. No one else holds any of them. The operator can
  also tell them apart: each carries the helper's description marker `backendkit-rotation:g<generation>:<intent
  id>` (Q3), which the listing shows.
- **The creator's replay.** The owner accepted this recovery path on 2026-12-17 (D-B). A matching replay by
  the creator issues a fresh provisional key whenever the tenant holds no live confirmed key
  (`auth/tenant_provision.go:434-490`; a live key is neither disabled nor expired, `:147`/`:166`).
  A successful replay is audited on the tenant's chain, and the worker's `admin: provision tenant` log records
  `outcome=replayed` and `key_issued=true` when it issues a key (`cmd/cleat-worker/api_admin_provision.go:230-234`).
  `EnsureAndConfirm` handles a replay that returns a key by replacing the record (Q3 step 1).

**Blast radius of a provision key, stated as an access model.** It can create tenants, and suspend and
drop the tenants its principal created (D54, `api_admin_drop.go:35-39`). It cannot reach a tenant's data
routes (`auth/operator_middleware.go:21-28`, `provisionMayReach` body). Because the creator's replay issues a
key for a tenant that holds no live confirmed key (READ, above), the provision key is to be held to the same
standard as the tenant keys of every tenant its principal created. This document's rules for the app: keep the
provision key in a secret store, not app config; keep a permanent tenant key live at all times (rotation is
mint-then-revoke, never `force`); alert on any worker `admin: provision tenant` log entry with
`outcome=replayed` and `key_issued=true` that the app did not cause.

The [Admin API create reference](../operations/admin-api.md#creating-a-tenant) documents the matching
request and replay outcomes.

## 4. Q3 backendkit
**Today.** `ForTenant`, `TenantClients` with an app `KeyResolver`, no caching (`tenants.go:25`, `:58`);
`EnsureTenant`/`ConfirmKey` with the handshake order left to the app (`provisioner.go:167-177`).

**Recommendation: keep both primitives unchanged; add two helpers over one versioned record whose contract
makes the races safe.** The shortcut "a keyless replay means already stored" is wrong: a keyless
replay proves only that the server has a confirmed key (`tenant_provision.go:416-445`), not that the app
holds it.

```go
// KeyRecord is the app's per-tenant credential record. The store assigns Version. No record is Current == nil.
// Version strictly increases: every successful CompareAndSwap stores expect+1. A version is NEVER reused
// for a tenant: Load of a tenant with no record returns the highest version ever issued for it (0 only if
// none ever was), so a record that is lost and recreated continues above every earlier version. A store
// meets this by keeping a per-tenant high-water mark that outlives the record row (a separate row, never
// deleted while the tenant exists). The generation fence (RotateKey) compares versions across such a loss;
// a store that restarted at 1 would let a pre-loss intent's publish CAS succeed again.
type KeyRecord struct {
    Version  uint64
    Current  *StoredKey      // the key every caller uses
    Pending  *StoredKey      // a minted replacement, published but not yet verified (rotation only)
    Retiring string          // key id of the previous key, still to be revoked
    RetiringRecovery bool    // set by step 5 when the key it promoted over was a Recovery Current
    Rotation *RotationIntent // the one rotation allowed to publish or clean up
    // Consumed: ids of recovery keys whose adoption is OVER. THE RULE, stated once and applied by the one
    // helper that builds every next record: any CompareAndSwap whose next record clears a Retiring that has
    // RetiringRecovery set appends that id to Consumed (and clears the flag); every other CompareAndSwap copies
    // Consumed unchanged. Three writes clear such a Retiring: RotateKey step 6's clearing CAS (the adoption
    // finished), EnsureAndConfirm step 1's whole-record replacement, and AdoptRecoveryKey's install (in both of
    // the last two the recovery key is dead and the record stops naming it). Newest 8 kept; a ninth adoption
    // racing a duplicate of the first meets guards (b) and (c), which refuse without writing.
    Consumed []string
}
type StoredKey struct {
    KeyID, Secret string
    Confirmed     bool // the server holds it as permanent (provisional == false)
    Recovery      bool // an admin recovery key being adopted: held only to mint its replacement;
                       // never confirmed, never kept as the steady-state key
}
type RecoveryKey struct{ KeyID, Secret string } // the recovery-key route's key_id and secret
type RotationIntent struct {
    ID         string    // random per attempt
    Generation uint64    // the Version the acquiring CAS produced; written into every key this intent mints
    Expires    time.Time // lease; decides only WHEN the intent may be overtaken, never what may be revoked
}
// KeyStore: CompareAndSwap writes next only if the stored Version is still expect, atomically per tenant
// (for a SQL table: UPDATE … SET …, version = version + 1 WHERE tenant_id = ? AND version = ?).
// A CompareAndSwap whose reply is lost is resolved by Load, never assumed to have failed or succeeded.
type KeyStore interface {
    Load(ctx context.Context, tenantID string) (KeyRecord, error)
    CompareAndSwap(ctx context.Context, tenantID string, expect uint64, next KeyRecord) (bool, error)
}
type RotateOptions struct {
    VerifyTimeout time.Duration // per verify call; default 10 s (UNMEASURED choice)
    Lease         time.Duration // default 3 × VerifyTimeout
}
func (p *Provisioner) EnsureAndConfirm(ctx context.Context, req TenantRequest, ks KeyStore, base *Client) (Tenant, error)
func (p *Provisioner) RotateKey(ctx context.Context, tenantID string, ks KeyStore, base *Client, opt RotateOptions) error
// AdoptRecoveryKey installs a key minted by the admin recovery-key route (Q2): store it in the record as
// a Recovery Current by CAS, then RotateKey from it (protocol below). Idempotent: a call with a key whose adoption
// is over returns nil and sends and writes nothing. It writes rk into a record only when every key the record
// names answers a definitive 401 (else ErrRotationSuperseded, nothing changed) AND rk itself answers 200 (else
// ErrRecoveryKeyLapsed, nothing changed): only the newest recovery key can be live, so a superseded input never
// reaches the record.
func (p *Provisioner) AdoptRecoveryKey(ctx context.Context, tenantID string, ks KeyStore, base *Client, rk RecoveryKey, opt RotateOptions) error
// Sentinels: ErrConcurrentProvision, ErrTenantKeyLost, ErrRotationInProgress, ErrRotationSuperseded,
// ErrRotationFailed, ErrRotationKeyLimit (wraps a *RotationKeyLimitError{Live, Revoked int; Truncated bool}),
// ErrKeyManagementUnavailable (wraps the status, 403 or 501, and the server's message),
// ErrRecoveryInProgress (EnsureAndConfirm found a Recovery Current: finish it with AdoptRecoveryKey),
// ErrRecoveryKeyLapsed (the Recovery Current got a definitive 401: the operator reconciles, Q2).
```

`TenantClients`' `KeyResolver` reads `Current` from the same record. App rule: a request that gets `401`
reloads the record once and retries if `Current` changed (another replica rotated).

**The `401` reload rule, used by every step below.** A `401` on a call made with key K is a **definitive
credential failure** only if a fresh `Load` still shows K where the caller found it. If the record moved (K is
no longer `Current`, or the version passed the caller's), the caller was stale: a rotation step returns
`ErrRotationSuperseded`, `EnsureAndConfirm` restarts from step 0. This is what keeps a stale replica from
reading a successor's retirement of its old key as a lost key.

**Is the key usable? No step reads liveness from the listing.** `GET /api/keys` returns at most 200
rows, newest first, and keeps revoked and expired keys as history (`tenant_keys.go:32-33`, `:159`, `:169`), so
a long-confirmed `Current` can be past the page on a tenant with churn. This document therefore splits the question:
- **Live:** any request authenticated with K that returns `200` — the helper uses `GET /api/keys`, and the
  `200` is the answer; the rows are not read. `401` → definitive (after the reload rule). Timeout or `5xx` →
  ambiguous, retried, never read as either answer. `403` (the worker runs without `--require-auth`)
  or `501` (key management is off) (`api_keys.go:95-103`) → `ErrKeyManagementUnavailable`: a property of the
  worker, not of the key, so it is neither ambiguous (no retry loop) nor lost (no recovery); every helper
  returns it at once and changes nothing.
- **Permanent:** a key with `Confirmed == true` in the record needs no re-check: confirm sets
  `provisional = false, expires_at = NULL` and nothing sets it back (`tenant_provision.go:152`, `:168`). A
  handshake key with `Confirmed == false` is settled by calling `ConfirmKey(K)` again: it is idempotent — a key
  already permanent answers `AlreadyConfirmed`, a key that is neither a live provisional nor a live permanent
  key answers `ErrNoProvisionalKey` (`tenant_provision.go:463-509`, `keyConfirmed` `:153`/`:169`). A key the
  tenant minted (rotation) is permanent from birth: the mint inserts no `provisional` value and the column
  defaults to false (`tenant_keys.go:158`, `:168`; `migrations/postgres/006_a_tenant_records_who_created_it.sql:21`;
  `migrations/mssql/006_a_tenant_records_who_created_it.sql:11-14`).
- **The listing is used only by rotation cleanup (step 3), and a page of exactly 200 rows is TRUNCATED, never
  evidence that a key is absent.** Cleanup revokes only what it sees and reports `Truncated`. Slice S4a adds
  `GET /api/keys?live=true`, which returns live keys only — at most 25 (`tenant_keys.go:28-30`), so never
  truncated — and says so with `"live_only": true` in the reply; a worker that predates S4a ignores the
  parameter, omits the field, and the helper applies the 200-row rule.

**`EnsureAndConfirm`, one attempt:**
0. `rec := ks.Load`. If `Current.Recovery` is set → return `ErrRecoveryInProgress` and touch nothing:
   no replay, no `ConfirmKey`. A recovery key is provisional, so the confirm route would make it permanent
   (`admin-api.md:322-329`). And a replay while the tenant has no confirmed key revokes every provisional key,
   the recovery key included (`tenant_provision.go:428-429`). This document gives only the rule and the first reason.
   If `rec.Retiring` is set, try to finish it (rotation step 6). `200`/`404` → cleared, go on.
   **A definitive credential failure (`401` on `Current`, after the reload rule) does not end the call: go to
   step 1.** Step 1 then decides from the server's answer. Any other failure → return
   it, retryable.
1. `EnsureTenant`. If it returns key K, the server has no live permanent key (`tenant_provision.go:428`), so
   everything in `rec` is dead: `CompareAndSwap(rec.Version → {Current: K, Confirmed: false}; Pending, Retiring,
   Rotation cleared; `Consumed` by the record's rule: copied, plus `Retiring` when `RetiringRecovery` is set)`,
   expecting the version step 0 ended with (the loaded one, or the one step 0's clearing CAS
   produced). The swap replaces the record **only if nothing has changed it since**. Swap lost →
   another attempt or a rotation changed the record: return `ErrConcurrentProvision` (retryable) **without
   confirming K**.
2. Swap won: `ConfirmKey(K)`. Success (including already confirmed) → CAS `Current.Confirmed = true` (a lost
   swap here is harmless: the next attempt settles it with `ConfirmKey` again) → done. `ErrNoProvisionalKey` →
   K was replaced or lapsed: restart from 0. Ambiguous reply: repeat `ConfirmKey(K)` (idempotent,
   `tenant_provision.go:494-504`).
3. `EnsureTenant` returned no key (keyless replay: the server holds a live permanent key). No `Current` →
   `ErrTenantKeyLost` (Q2 lost-key path). Else **the stored-key verification, unchanged in substance**:
   `Current` must be live (authenticated `200`), and permanent — `Confirmed` already, or settled by
   `ConfirmKey(Current)` as above. Live and permanent → CAS `Confirmed = true` if not already → done. `401`
   (definitive) or `ErrNoProvisionalKey` → `ErrTenantKeyLost`, carrying the key ids the record names, so the
   operator's recovery (Q2) knows which keys the app held. **The step ends there.**

The handshake races (argued, UNMEASURED): R1/R2 (R1 gets A; R2's replay revokes A and gets B;
R2 swaps v0→B and confirms; R1's swap from v0 fails, so R1 never overwrites B); three-way replays (only the
swap winner confirms; a winner whose key was replaced gets `ErrNoProvisionalKey` and restarts); a crash between
swap and confirm (next attempt replays, swaps the dead key for a fresh one); a crash after confirm (keyless
replay, settled by step 3's `ConfirmKey`, which answers `AlreadyConfirmed`).

**`RotateKey`, the protocol.** The invariants this document states first:
**(I1)** a key is written to `Current` only after it has verified live with the key itself;
**(I2)** the only keys anything revokes are (i) the `Retiring` key, after its successor is `Current`, (ii) a
key the revoking process minted and whose publication CAS it saw fail, and (iii) **active keys whose marker
generation is strictly lower than the cleaner's own generation and which the record at that generation does
not name.**
1. `rec := ks.Load` at version v. Require `Current` confirmed, **or a `Recovery` `Current`** (that is the
   adoption, below). Finish leftovers: `Retiring` set → step 6;
   `Pending` set → acquire the intent (step 2, keeping `Pending`), then step 4 with that key (it is already
   published, so it is not a cleanup candidate, and two resumers cannot both promote it: each step is a CAS on
   the version).
2. **Acquire the intent.** A live intent that is not ours (`Expires` after **this replica's** clock) →
   `ErrRotationInProgress` (retryable). Else `CompareAndSwap(v → rec + Rotation{ID: R, Generation: v+1,
   Expires: now + Lease})` → version G = v+1. Lost → reload, back to 1. The generation is the version the
   acquire produced, so every acquire gets a strictly larger generation than every earlier one.
3. **Clean up, then mint.** List keys with `Current` (`?live=true` when S4a is present). Candidates: rows with
   `status == "active"` (revoked and expired history is skipped — otherwise every rotation re-sends a revoke
   for every old marked row) whose description parses as the helper's marker
   `backendkit-rotation:g<generation>:<intent id>` with **generation < G**, and whose key id is none of
   `Current`/`Pending`/`Retiring` in the record at G. Revoke each with `Current`, never `force`. Then mint B
   with `Current`, description `backendkit-rotation:g<G>:<R>`. Mint answers `409 key_limit`
   (`api_keys.go:218-224`) → CAS `Rotation = nil`, return `ErrRotationKeyLimit`: "the tenant holds 25 live keys
   (`MaxLiveTenantKeys`); cleanup ran first and revoked N abandoned rotation keys; the listing was / was not
   truncated; revoke keys this app does not use". Nothing outside rule (iii) is revoked to make room. Mint reply
   ambiguous (timeout, `5xx`, connection lost) → return a retryable error with the record as it is
   (`Rotation` at G, no `Pending`). Any key it minted is an orphan of generation G, which the next attempt's
   cleanup revokes (its generation is larger). The mint is never retried inside the same attempt. Mint
   succeeded → `CompareAndSwap(G → Pending = B)` → v2. Lost (and `Load` confirms B is not in the record) →
   someone took over or provisioned: revoke B with `Current` (rule ii: only this process ever held B), return
   `ErrRotationSuperseded`. If that revoke does not happen (crash), B is an orphan of generation G, which the
   next holder's cleanup removes.
4. **Verify B** (live: an authenticated `200` with B; permanent by construction). Definite failure →
   `CompareAndSwap(→ Pending = nil, Rotation = nil)`, `ErrRotationFailed`; `Current` untouched. Ambiguous →
   stop and return a retryable error with the record as it is; the next call resumes at 1.
5. **Promote.** `CompareAndSwap(→ Current = B (Confirmed), Pending = nil, Retiring = A.KeyID, RetiringRecovery =
   A.Recovery)`. Lost → the
   intent was overtaken and the new holder resumes B from `Pending` (step 1): return a retryable error and
   revoke **nothing**, since B is published and A is still `Current`.
6. **Retire.** `DELETE /api/keys/{A}` **with `Current`**, never `force`. `200` (including already revoked,
   `tenant_keys.go:346-348`, reply `api_keys.go:284`) or `404` → `CompareAndSwap(→ Retiring = "", Rotation = nil)`;
   when `RetiringRecovery` is set, the same CAS appends `Retiring` to `Consumed` and clears the flag (the
   record's rule; this is one of the three writes it covers). Here it records the adoption's completion durably,
   in the one write that ends it.
   `401` → apply the reload rule; definitive → `ErrTenantKeyLost` from `RotateKey`; `EnsureAndConfirm`'s step 0 does not stop there, it goes on to
   step 1. `409 last_key` cannot happen while `Current` is live, because the
   guard counts every other live key (`liveOthers`, `tenant_keys.go:161`); if it does, stop and report it — it
   means `Current` is not live. **Step 6 may run without holding the intent** (an `EnsureAndConfirm` finishing
   a leftover at its step 0). That is safe: its clearing CAS expects the version it loaded, so if anyone has
   acquired an intent since, the version moved and the clear fails and reloads; and the key it revokes is the
   `Retiring` one, which no step ever writes back to `Current`.

**Why cleanup cannot revoke a key that is, or can become, current (the stale-cleaner
interleaving).** Take a cleaner at generation G and a candidate k of generation g < G that the record at version G
does not name.
- k can enter the record only through step 3's publish CAS, which its minter makes expecting version g (its
  own acquire). Versions only increase and the record is already at G > g, so **that CAS can never succeed
  again**. Step 1 resumes only a key already in the record. So k is in no record at any version ≥ G.
- k could have been in the record between g and G and left it only by step 4's definite failure (verify
  failed: abandoned explicitly), by step 6 (it was `Retiring` and is being or has been revoked), or by
  `EnsureAndConfirm`'s replacement (the server then had no live permanent key, so k was not live). None of
  those is a key that can become `Current`.
- Every key minted by a holder that acquired **after** the cleaner carries that holder's generation, which is
  greater than G, so it is never a candidate for this cleaner, **however stale the cleaner is**. (A stale
  earlier holder can still mint after G's acquire, but its key carries a generation below G and, by the first
  bullet, can never be published, so revoking it is correct.) Keys with no marker
  — the handshake's, an operator's, the tenant's own — are never candidates either; `EnsureAndConfirm` refuses a
  `TenantRequest.KeyDescription` that starts with the marker prefix.
- Nothing in this argument reads a clock. The lease decides only **when** a stalled holder may be overtaken;
  replicas compare `Expires` with their own clocks, and a skew moves only the moment of takeover. A lease
  recheck before each `DELETE` would leave the race open (the pause can fall after the recheck), so this document
  does not offer one as the fence.

**The stale-cleaner interleaving walked (UNMEASURED):** record at v0 `{Current: A}`.
X acquires → G_X = 1, pauses before listing. The lease expires. Y acquires → G_Y = 2, lists (nothing to
clean), mints B marked `g2`, publishes (v3), verifies B, promotes (v4: `Current = B, Retiring = A`), and
pauses before retiring A. X resumes, lists with A (still live, so `200`): B is active, marked `g2`, and
2 < 1 is false, so **B is not a candidate** and no revoke is sent. X mints C marked `g1`; its publish CAS
expects 1 against v4 and fails; `Load` confirms C is absent; X revokes C with A (rule ii) and returns
`ErrRotationSuperseded`. Y retires A. `Current = B`, live. Variant: Y has already retired A when X resumes —
X's listing with A gets `401`, the reload shows `Current = B ≠ A`, X returns `ErrRotationSuperseded` without
listing.


**Crash points, each with its retry (one table in this document):** after acquire, before mint (intent lapses;
nothing to clean); after mint, before publish (B is an orphan of generation G; the next holder's step 3 revokes
it; A stays current); after publish, before or during verify (step 1 resumes B); after verify, before promote
(same); after promote, before the revoke of A (`Retiring = A`; the next `RotateKey` or `EnsureAndConfirm`
finishes it at step 6; after the revoke, before the final CAS (step 6 repeats; already revoked is `200`).

**`AdoptRecoveryKey`, the protocol (a lost mint reply is safe).** Input: the recovery-key route's
`key_id` and secret (`api_admin_recovery_key.go:188`).
1. **Store the recovery key first — behind the retry fence.** `rec := ks.Load` at v. Decide from the
   loaded record, top row first; **no row compares "the record looks different" — each reads a durable fact**:

   | the loaded record | meaning | action |
   |---|---|---|
   | `rk.KeyID ∈ Consumed` | this adoption is over (guard **a**) | return `nil`; no request, no write |
   | `Current` is `Recovery` with `rk.KeyID` | this adoption is in progress | resume at step 2 |
   | `Retiring == rk.KeyID` (with `RetiringRecovery`) | promoted, not yet retired | run `RotateKey` step 6 only (retire
   `rk` with `Current`; its clearing CAS appends `rk.KeyID` to `Consumed`), then return `nil` |
   | anything else, an empty record included | `rk` is new to this record | **the install gate** (below) |

   **The install gate. Two probes, in this order, both on the loaded version v.**
   - **(b) Every key the record names is dead.** For each of `Current`, `Pending` and `Retiring` that is set
     (deduplicated), make an authenticated `GET /api/keys` with that key. Any `200` → `ErrRotationSuperseded`, and
     the record is untouched. Any ambiguous reply (timeout, `5xx`) → retryable error, no write. `403`/`501` →
     `ErrKeyManagementUnavailable`. All `401` → the reload rule: a fresh `Load` must still show version v, or the
     call re-enters at the top row. A record that names nothing passes (b) at once.
   - **(c) The input is the authorized attempt: `rk` itself answers `200`.** The same authenticated read, made with
     `rk`. `401` → `ErrRecoveryKeyLapsed`, **no write**: the record keeps the ids of the keys that were lost.
     Ambiguous → retryable, no write. `200` → install.

   **Install** is `CompareAndSwap(v → {Current: {rk, Recovery: true}}; Pending, Retiring, RetiringRecovery,
   Rotation cleared; Consumed by the record's rule)`, expecting the version both probes were made on. **A lost CAS
   reloads and re-enters the table from the top row and probes again**, never at the install. So a superseding
   attempt found on reload is kept: its live key fails (b), or its newer issuance has made `rk` dead and fails (c).
   The record now holds the recovery key durably before any mint, so any replica or a restarted process can
   finish the adoption without the operator handing over the key again.

   **Why (c) binds the input to the authorized attempt (READ + argued).** The route issues a recovery key only
   while the tenant holds **no** live key, provisional included (`auth/tenant_recovery_key.go:106-113`). It decides
   under the tenant's row lock (`:90-92`), so two concurrent issuances cannot both pass. And nothing
   makes a tenant key live again once it is revoked or expired:
   - no **code path** clears `disabled_at` on `tenant_api_keys`. `grep -rn 'disabled_at *= *NULL'
     --include='*.go' auth engine cmd` prints four places (re-run at `b19cc225`, 2026-12-14). Three are statements
     on other tables: `engine/deployment_secrets.go:326-330`, `engine/tenant_secrets.go:714-718` and
     `engine/queue_store.go:600-604`. **They are the positive control:** the pattern does match a real un-disable
     statement. The fourth is a comment, `cmd/cleatctl/revokeapikey.go:46-47`, saying a revocation "is reversible
     by an operator with the same access (UPDATE ... SET disabled_at = NULL)". That is prose about manual SQL, not
     code, so the claim is "no code path", not "never";
   - the confirm requires an unexpired key (`auth/tenant_provision.go:152`, `:168`).

   **What a manual un-revoke does.** If an operator revives an old `rk0` by hand while the record names a live
   successor, an adoption with `rk0` gets `ErrRotationSuperseded`: guard (b) probes every key the record names, and
   the successor answers `200`. So (b) holds the record in that case, and (c) is not the only fence. A revival when
   every key the record
   names is dead passes both guards and installs `rk0`. The operator's own SQL authorized that key, and this document
   says
   the fences assume no key is revived by hand outside that case.

   So, through every code path, at most one recovery key is live at any moment, and an input that a later issuance
   superseded stays dead unless an operator revives it by hand. A `200` from `rk` is therefore the server's own
   record that no later recovery attempt was authorized. This
   is the binding to an authorized attempt, kept by the one party every replica shares rather than by the app.
   The app needs no attempt table, and an attempt the app never recorded (it crashed before writing anything) is
   still fenced.

   **Why guard (b) never refuses a genuine adoption (READ + argued).** When `rk` was issued, every key any record
   names was dead (same cite). From then on, a live key the record names that is not `rk` itself was either minted
   with `rk`, which means by this adoption, or it came from a writer that does not use `rk` at all.
   - If it was minted with `rk`, the rows above the gate catch it: `Pending` resumes under row 2, and a promoted
     successor is row 3 or row 1.
   - If it came from another writer, `rk` is stale input.

   A live key reaching the gate is therefore always the second case. Installing `rk` over it would take a usable
   key away from the app.

   **Why each guard is there, and what it alone decides:**
   - **(a)** makes a duplicate of a finished adoption *succeed* (`nil`, zero requests) instead of failing. Without
     it, a duplicate after promotion (9g) gets `ErrRotationSuperseded` from (b). A duplicate after the adopted key
     was itself lost (9j) gets `ErrRecoveryKeyLapsed` from (c). In both the record is intact, and the answer is
     wrong.
   - **(b)**, widened to every named key, refuses that state with the **right sentinel**: a late `rk0`
     against `{Current: rk1 dead, Pending: B live}` (9n). (c) would refuse it too, since `rk0` is dead, but with
     `ErrRecoveryKeyLapsed`. That error sends the operator to Q2's reconciliation, "revoke every live key", and
     that would revoke B, the one usable key. `ErrRotationSuperseded` says the record holds a live key and nothing
     is to be revoked. The same probe is the only guard against a live `rk` meeting a record whose live key came
     from another writer (9k).
   - **(c)** alone refuses a superseded `rk0` against a record whose every key is dead (9o). Without it, `rk0` is
     installed and the next step's `401` reports `ErrRecoveryKeyLapsed` anyway. By then the record has lost the
     ids of the keys that were lost, which are what the operator's cross-check reads (Q2).

   **The interleavings, walked (UNMEASURED):**
   - **Duplicate after promotion and retirement.** Replica X adopts: install (v1), rotate to C, promote (v4:
     `Current = C`, `Retiring = rk`, `RetiringRecovery`), retire, clear (v5: `Consumed = [rk]`). A duplicate D
     carrying `rk` loads v5: row 1 → `nil`. The record stays at v5 and `Current` stays C. (9g)
   - **Duplicate between promotion and retirement.** D loads v4: row 3 → D retires `rk` with C (`200`, or `200`
     already revoked if X got there first), then the clearing CAS from v4. If X's clear won, D's CAS fails, and D
     reloads into row 1. Either way `nil`, with `Current = C`. (9h)
   - **A CAS loser that reloads after the winner completed.** X and D both load v0 (`Current` dead), and both pass
     (b) and (c). X installs (v1) and D's install CAS fails. D is delayed, and X runs to v5. D reloads v5 and
     re-enters at row 1 → `nil`. Had D reloaded at v1 to v4 it would land on row 2 (resume, where the rotation's
     own CASes serialise it) or row 3. In no order does D's install run against a version later than the one it
     probed. (9i)
   - **A superseded attempt arrives after a later one published a live `Pending`.** `rk0` is
     issued and its adoption never starts (or never reaches the install). `rk0` lapses, and the operator issues
     `rk1`. The record reaches `{Current: rk1 Recovery, Pending: B (live, permanent), Rotation: G}`, and `rk1` then
     lapses before the promote. A late call carrying `rk0` loads that record: rows 1-3 miss, so the gate runs. In
     (b), `rk1` answers `401` and B answers `200`, so the call returns `ErrRotationSuperseded` and writes nothing.
     The adoption is finished by a call that resumes it: `EnsureAndConfirm` returns `ErrRecoveryInProgress`, the
     app calls `AdoptRecoveryKey` with the record's own `rk1` (row 2), and `RotateKey` step 1 resumes B from
     `Pending`. Verify, promote and retire need no live `rk1` (B verifies itself, and retiring an expired `rk1`
     with B is `200` or `404`). End state: `{Current: B}`, with `rk1` in `Consumed`. (9n)
   - **The same superseded `rk0` against a record whose every key is dead.** (b) passes and (c) gets `401`, so
     the call returns `ErrRecoveryKeyLapsed` and the record is unchanged. (9o)
2. **Run `RotateKey` from that record**, unchanged apart from two points. Step 1 accepts the `Recovery` `Current`,
   and step 6's `Retiring` key is the recovery key. Everything that makes a lost mint safe is already in the
   rotation protocol:
   - Every mint carries `backendkit-rotation:g<G>:<R>`, and every attempt acquires a larger generation than the
     one before.
   - Cleanup runs **before** each mint, with the recovery key, and revokes active marked keys of a lower generation
     that the record does not name.
   - A key of a lower generation can never be published (the lemma), so revoking it is always right.
3. **The two lost-mint failures, walked (UNMEASURED).** Lost mint reply:
   the next call's cleanup revokes B (marked below its generation), ending `{Current: C}` with B and the recovery key
   revoked; a crash before
   the publish CAS walks the same; a crash after it: `RotateKey` step 1 resumes `Pending`.
4. **The recovery key lapses before a resume.** **If `Pending` is set, the lapse costs nothing.** `RotateKey`
   step 1 resumes `Pending`: it verifies with B itself, promotes, and retires the expired recovery key with B, so no
   call needs `rk` (9n's second half). Otherwise every call with `rk` gets `401`. The reload shows the same
   record, so the failure is definitive: return `ErrRecoveryKeyLapsed` and change nothing. An orphan like B (minted,
   never published) may be live, and then the route refuses a new recovery key. The operator reconciles as Q2 says:
   revoke every live
   key, issue a new recovery key, and call `AdoptRecoveryKey` with it. Step 1 replaces the lapsed key in the
   record by CAS, which also bumps the version, so a stale attempt still holding the old record cannot publish.
5. **The record moved under the adoption.** Another writer replaced `Current` (for example `EnsureAndConfirm`
   step 1 after a replay that returned a key). A `401` on the recovery key then reloads a record that no longer
   names it, so the adoption returns `ErrRotationSuperseded` and leaves that writer's record alone. The
   rule is that a moved record ends the adoption.
6. **`EnsureAndConfirm` against a `Recovery` `Current`:** `ErrRecoveryInProgress`, nothing sent (its step 0,
   above).

**Caps, stated as outcomes:** 200+ history rows — liveness never depends on the page, so a healthy
`Current` is never reported lost; cleanup may miss an old orphan past the page until S4a (reported as
`Truncated`). 25 live keys — cleanup runs before the mint; if the mint still hits the cap the caller gets
`ErrRotationKeyLimit` with the counts, the intent is released, and `Current` is untouched.

**One recommended mechanism.** This document recommends the CAS-on-version record; it needs no lock service. An app
that additionally serialises a tenant's credential work behind its own lock may do so, but **must still use
the version CAS for `EnsureAndConfirm`**: the handshake race (R1/R2) is between replicas of the app, which a
lock held by one replica's rotation does not cover, and the record replacement at step 1 is only safe as a
compare-and-swap on the loaded version.

Also missing (READ): no sentinel for `tenant_id_dropped` (`provisioner.go:239-258`); no key, suspend,
drop-plan or drop methods. Slices S3, S4, S5.

## 5. Q4 Per-tenant setup
**Recommendation: no template at create; follow-up calls, after confirm.** The provisional key already authenticates
(`admin-api.md:94-95`), but setup belongs after confirm so the handshake stays inside its 15
minutes and setup retries do not mix with handshake retries. Each step is idempotent:
- **Webhook (#3538):** the app generates the signing secret and stores it (encrypted, keyed by tenant and webhook name)
  **before** creating, because the worker never returns it (`cleat/backendkit/webhooks.go:14-15`) and requires
  one (`plugins/notifications/routes.go:236-243`). Then `WebhookByName`: found → compare URL/events and `PUT /webhooks/{id}` if they differ;
  `ErrWebhookNotFound` → `POST /webhooks` with the name and the stored secret; a `409` (a racing
  create, `plugins/notifications/routes.go:289`) → `WebhookByName` again. If the app lost the secret record, `PUT` a new secret.
- **Library (#3540):** `InstallLibrary` with the same bundle is idempotent (`library.go:134-146`).
- **Quotas: the gap.** Recommend `GET` and `PUT /api/admin/tenants/{tenant}/quotas/{resource}`. `GET` returns
  `limit_count`, `window_seconds`, `enforce` and an `ETag` from `updated_at`, or `404`. `PUT`
  carries the full row and **must** carry `If-None-Match: *` (first create; `412` if a row exists) or `If-Match: <etag>`
  (update; `412` if it moved), else `428`. This is the CLI's precondition
  (`quota.go:260-295`) made visible to an HTTP client. After an ambiguous write, `GET` and compare the body to what was
  sent; equal is done, else re-read and re-apply. Not a `limits` field at create (same
  no-template reason, and the version token is per call). **Provision scope reaches it only if D-C is yes, and then only
  by a gate change in the same slice:** `provisionMayReach` is a closed allow-list — a route
  with no `case` in its switch is refused (`auth/operator_scope.go:170-181`), and the comment at `:159-163` pins a
  deliberate refusal with a matrix row so that a later edit cannot remove it unnoticed. So S6 adds
  `GET`/`PUT …/quotas/{resource}` to the switch **and** a matrix row for each method in the same commit as the handler,
  or the route is admin-only by omission; the handler applies the creator rule as suspend does
  (`api_admin_suspend.go:44-52`).

## 6. Q5 Deletion
**Today.** Built: suspend, drop-plan, drop with `X-Confirm`, tombstone, `already_dropped`.
**The server does not require a preview:** the `DELETE` checks `X-Confirm` and then re-checks suspended and
unsettled under the row lock (`api_admin_drop.go:72-95`; `tenant_drop.go:20-25`). The "two steps" are the
typed-back id plus the in-transaction re-check, not a plan-then-drop protocol.

> **Recommendation.** Delete a tenant with the **plain two-step drop**. The steps are: settle the tenant's runs
> (`drop-plan` shows `unsettled_runs`), suspend it, **inventory and export its audit trail** (every audit schema the
> drop deletes, inventoried first; `cleatctl audit export --tenant <id> --out <file>`, a DSN verb, once per schema
> holding the tenant's rows, each bound to that schema and to the drop's own database and repeated until its heads
> stop moving), then `DELETE /api/admin/tenants/{id}` with `X-Confirm` carrying the typed-back id, and compare the
> reply's chain ends (`seq` and `hash`) with the export's. The drop deletes the tenant's audit records in every
> registered audit schema and the tombstone keeps only where each chain ended in the first (`auth/tenant_drop.go:23-31`,
> `:366-370`), so **a failed export of any schema holding data stops the procedure** (exit status 2, or a stream **[Narrowed 2026-12-27: `auth/tenant_drop.go:366-370` is a `beginDropTx` comment and nothing read supports "the first registered audit schema" as the tombstone's rule; that half of the sentence is UNMEASURED.]**
> without its `checkpoint` line, `cmd/cleatctl/audit_export.go:44-47`) unless the owner has accepted that schema's
> loss (D-E). Only where the inventory finds no audit rows of the tenant in any schema is there nothing to export,
> and the stop rule does not apply (step 3b below). Each export's per-stream `events` must equal the inventory's
> count for that stream. **Equal chain ends are coverage through the sampled head:** until S5k makes the drop check
> the exports' heads and counts under the writer's locks, an append can commit after the drop's read and be
> deleted. So a drop whose trail must be whole takes the **held full-stop path**: the writers' roles or logins are
> refused new logins from before the final exports until the delete commits, which a refused test connection
> shows. Any other drop needs the owner's explicit acceptance of that possible loss (step 3's *Quiescence*, D-E).
> Once S5k ships, the exports' heads and counts go to a separate route, `POST /api/admin/tenants/{id}/drop-checked`,
> which refuses with nothing deleted unless it reads exactly those under the writer's locks, for the tenant
> incarnation `drop-plan` reported and over the relations it deletes from, and which a worker without S5k answers
> a `404` with no `reason`. The plain `DELETE` then requires `X-Audit-Loss: accepted`, so a drop that may lose
> records says so in the request. A dropped id is not provisioned again: the tombstone is its reservation (step 4).
> The route is operator-only by default (a
> provision-scoped key may drop a tenant its principal created, D54) and confirmation-gated, and it re-checks suspension and unsettled runs under the
> tenant-row lock (`cmd/cleat-worker/api_admin_drop.go:54-122`; `auth/tenant_drop.go:20-38`). This is a completed
> deletion **only under the co-location precondition** (below, before the plain drop's steps): no other database,
> neither a `--plugin-db` nor another shard of a shards file that listed this one, holds the tenant's rows. The
> operator establishes it from evidence covering past workers and past shards files as well as current ones; where
> that history is missing, the `DELETE` is an engine-only delete. In-flight runs are not cut short: the drop is
> refused until they settle, and the operator escalation force-fails one that will not (a run started in the suspend
> window, by a start that read the flag before the suspend, is deleted by the drop: `auth/tenant_drop.go:33-37`).
> backendkit wraps the three HTTP calls (S5a); the export is an operator step, so an app-initiated drop is
> operator-assisted until an HTTP export exists (D-E). The **guarded drain** that follows (steps −1 to 5 and
> back-out) is specified in full. **No slice of it is built until D-I's enforced fleet-wide coverage exists** (D-H,
> D-I), because no worker can establish from its own configuration that an empty schedule listing covers every
> schedule able to start a run (step 1, "Authoritative listings").

**Why the order matters: suspension stops the defer phases of runs already cancelled (READ per link;
end-to-end UNMEASURED).** For cross-tenant claims and sweeps, suspension is enforced in one place:
`ListTenantIDs` omits a suspended tenant (`engine/tenant_list.go:63-75`, predicate `:79` PG, `:113` SQL Server).
Starts are refused separately, at the start paths (`server.go:1167`, `main.go:203`). A worker's own-tenant
reaper runs whatever the flag says (`cmd/cleat-worker/setup.go:7366-7367`; rule 2 below). A cross-tenant worker takes
its claim
list (`cmd/cleat-worker/rotating_claim.go:271-283`, `:282`) and every per-tenant sweep (`forEachOtherTenantStore`,
`:303-308`) from it, the defer-phase deadline sweep included (`cmd/cleat-worker/setup.go:7511-7516`). A cancel
or force-fail of a run that owes defers does not settle it: it marks it `terminating`
(`engine/db.go:2175-2198`; `engine/store_admin.go:462-481`), and it settles only when a worker **claims** it
and runs the defers, or when that sweep **expires** it `deferPhaseTimeout` = 5 minutes later
(`engine/defer_phase.go:52-64`). So on a suspended tenant served by cross-tenant workers a `terminating` run
is neither claimed nor expired, and `drop-plan` counts it indefinitely (`internal/tenantdrop/plan.go:54-58`).
What suspension does not stop is a run already claimed: it runs on and settles (`tenant_list.go:68-75`).

**Why a repeated cancel is not safe, and the server guard it needs (READ).** The store decides from the
status it reads under its row lock (PG `engine/db.go:2104-2150`, `:2172-2224`; SQL Server
`engine/mssql_operations.go:586-624`), and two cases go wrong for a drain that cancels on every poll:
- a cancel of a **`terminating`** run is not refused: `deferPhaseOwed` is false for it, so the direct terminal
  update runs and clears the markers — "a second terminate cuts the cleanup short"
  (`engine/defer_phase.go:182-209`);
- a run whose defer segment a worker has **claimed** reads **`running`**: every claim sets
  `status = 'running'` (`engine/store_lifecycle.go:337-349`) and only `pending_terminal_status` says it is a
  defer segment, "Status cannot carry it" (`engine/store_types.go:546-555`). A cancel sees a claimable status
  and re-marks it: a new deadline, and a bumped generation that fences out the worker running the defers
  (`db.go:2175-2198`). Repeated each poll, the phase can be restarted indefinitely.
A status the app reads before cancelling cannot close either, since the run can move in between, and the
listing's status cannot tell a defer segment from work. **The guard is server-side and fails closed on the
request itself, slice S5c: a new route, `POST /api/workflows/{id}/cancel-guarded`.** (This replaces an
opt-in body field: an advertisement read from one request and an echo read after the mutation cannot protect a
cancel that a load balancer sends to an older worker, which ignores unknown fields, `decodeBody`,
`server.go:625-…`.)
- **Body and behaviour.** The body is the cancel body (`CancelRequest`, `wire_workflows.go:247-250`). The
  route is always guarded. Under the row lock the store already takes, it refuses a run whose
  `pending_terminal_status` is set (a `terminating` run, or a claimed defer segment reading `running`). The
  refusal is `409 {"detail": "defer_phase_in_progress"}` and writes nothing. Every other case is today's cancel:
  a settled run is `409 {"detail": "state_conflict"}` (the mapping the cancel already uses,
  `server.go:2070-2074`, `api_admin.go:479-480`), and a run is forwarded to the end of a continued run as
  `/cancel` forwards it, with the guard applied to the target. Both store forms gain the predicate (PG
  `db.go:2082`, `:2820`; SQL Server `mssql_operations.go:510`, `:674`; MySQL's too, since the route does not
  depend on the dialect).
- **A suspended tenant is refused at mutation time, under the tenant row lock.** In the same transaction,
  **first** take the tenant row lock with the drop's own statement (PostgreSQL `SELECT … FROM admin.tenants WHERE
  tenant_id = $1 FOR UPDATE`, `auth/tenant_drop.go:137`; SQL Server `WITH (UPDLOCK, ROWLOCK)`, `:145`), read
  `suspended` from that locked row and the tombstone's existence (as `IsTenantSuspended` does,
  `engine/tenant_list.go:156-180`), and only then run the store's predicate on the run row. `true` → `409
  {"detail": "tenant_suspended", "guarded": true}`, nothing written. A tenant with no `admin.tenants` row is not
  suspended (`tenant_list.go:150-155`) and has no row to lock. MySQL declares no suspension
  (`NoTenantSuspensionMarker`, `tenant_list.go:181-192`) and skips both the lock and the read.
  **Why the lock is needed, and why this one.** `suspend-drained` counts unsettled runs under the same lock and
  commits a little later. A start takes no tenant-row lock (`cmd/cleat-worker/server.go:1167-1189`), so a run R can
  be inserted after that count and before that commit (the window the drop documents, `tenant_drop.go:33-37`). An
  unlocked flag read in a concurrent cancel sees the last committed value, `false`, and would mark R `terminating`
  just before the suspension commits. With the lock the two serialize: if the suspend holds the row, the cancel
  waits, then reads `true` (PostgreSQL re-reads the latest row version after the wait; SQL Server reads after the
  grant) and refuses; if the cancel holds it, its mark commits first and the suspend's count sees R unsettled and
  refuses. **Lock order is the tenant row, then run rows, on every path that takes both** (this route,
  `suspend-drained`, the drop, which deletes the runs after locking the tenant row); no path takes a run row and then
  the tenant row, so there is no cycle. A shared read is **not** enough: on SQL Server a shared lock is compatible
  with the update lock `suspend-drained` holds until its `UPDATE`, so only the same conflicting statement
  serializes. PostgreSQL's `FOR UPDATE` requires `UPDATE` privilege, which `cleat_app` holds on `admin.tenants`
  (`migrations/postgres/001_schema.sql:3003`); the implementing slice confirms the role the cancel's transaction runs as
  on
  both dialects (READ needed, not assumed). Cost, UNMEASURED: cancels on one tenant serialize on its row and wait
  behind an in-flight suspend or drop; a start's plain read is not blocked by the update lock. On PostgreSQL
  the `FOR UPDATE` also blocks, for its duration, every insert into a table with an FK to `admin.tenants` (its `FOR KEY
  SHARE`: key mints, roles, settings, `migrations/postgres/001_schema.sql:1635-1723`); a statement of effect. Against a
  suspension
  made **outside** the drain (the plain `/suspend`, or `cleatctl suspend-tenant`), which counts nothing, a cancel
  that committed its mark just before that suspend is not prevented by any lock; this document names it under the
  residue,
  with the remedy (an operator suspends a draining tenant with `suspend-drained` too, or not at all).
- **Why an older worker cannot mutate.** On a worker without the operation, the path matches none of the
  workflow family's operations. The family's miss is `404 {"error":"not found"}`, written before any handler or
  store runs (`routes.go:295-304`). No POST operation under `/api/workflows/{id}/` takes a wildcard second
  segment (`grep -n 'match: *matchRoute' cmd/cleat-worker/routes_workflows.go`; S5c re-checks this), so no other
  operation can take the path. The guard therefore does not depend on which worker the request reaches.
- **Telling the two 404s apart.** The cancel handler answers an internal run with the same `404 "not found"`
  body (`server.go:2041`). So **every reply of the new route carries `"guarded": true`** (200, 404, 409),
  the `404`s for an internal run and for a foreign run included, which keeps those two indistinguishable. A reply
  without it came from a worker that does not have the route, and that worker changed nothing.
- **The helper's rule.** The helper **never sends the unguarded `/cancel`**. An unguarded reply is "no change;
  resend next round". With a rolling upgrade a later round reaches a new worker. If the stall rule fires,
  **at least one `cancel-guarded` was sent in the last round, and every reply to it lacked `guarded`**, the
  helper returns `ErrDrainUnsupported` (wrapping the `ErrDrainBlocked` fields) instead of `ErrDrainBlocked`. A
  round that sent no cancel (only internal runs remain, case (e)) is `ErrDrainBlocked`, never vacuously
  `ErrDrainUnsupported`. No advertisement, echo or capability probe is needed.
- **Resending after an ambiguous reply is safe.** If the first send applied, the run is now in its defer phase
  (`409 defer_phase_in_progress`) or settled (`409 state_conflict`). If it did not, the resend applies now.

**The guarded drain, once D-I's coverage exists (gated; not built in this design): check the key, stop the
sources, drain while live, then suspend.**
−1. **Check the tenant key before anything else.** Phase A lists runs, cancels them and disables schedules
   **with the tenant's own key**, so a drain is only possible while the app holds a live one. `DrainTenant` loads the
   record and runs Q3's liveness check on `Current`: an authenticated `200`, the `401` reload rule, ambiguous
   replies retried. Outcomes:
   - live → step 0, keeping the probe reply's **`X-Cleat-Tenant-Incarnation`** as **`Ik`** (below); a live reply without
     it (a worker without S5e, MySQL, or a host wiring an engine store as its resolver, embedded or sharded; step 0) is
     legacy: nothing sent, counted in `LegacyPlans`;
   - no record, no `Current`, or a definitive `401` → one read-only `drop-plan` (provision key) first: `404`, or
     another current `incarnation` on a bound record → `droppedResult` (step 5), no recovery asked for; legacy →
     `ErrDrainUnsupported`; otherwise **`ErrTenantKeyLost`**, as `DrainKeyLostError{Incarnation, KeyIDs}` (the record's
     incarnation, or the read's when unbound);
   - a `Recovery` `Current` → `ErrRecoveryInProgress`;
   - `403`/`501` → `ErrKeyManagementUnavailable`.
   On every outcome but the first the helper **sends nothing else** (but that read): no cancel, no schedule
   write, no suspend, no `DELETE`. (A tenant already suspended could in principle be polled and dropped with the
   provision key alone. The helper still refuses, because it could then neither restore the schedules on back-out
   nor cancel anything after a `resume`.) The app then takes one of two named paths:
   - **Recover, then drain again:** the admin `recovery-key` route **carrying the error's `incarnation`** (S5c-2b:
     compared under `MintRecoveryKey`'s tenant-row lock, `auth/tenant_recovery_key.go:92-97`; another → `409
     incarnation_moved`, nothing minted; an older worker's strict decode, `api_admin_recovery_key.go:141-147`, → `400`,
     nothing minted)
     and `AdoptRecoveryKey` (Q2, Q3), then `DrainTenant` from the top. The route refuses a **suspended** tenant
     (`tenant_suspended`,
     `auth/tenant_recovery_key.go:47-48`, `:100-104`) as well as one holding any live key (`:106-113`), so for a
     tenant already suspended the operator resumes it first with **`cleatctl resume-drained --incarnation`** (S5c-2b),
     never `cleatctl resume-tenant` or the plain `/resume`, which act by id.
     A key belongs to one incarnation (no cascade from `admin.tenants`, `migrations/postgres/001_schema.sql:1632-1635`,
     `migrations/mssql/001_schema.sql:697`, so a committed drop removed its keys): the recovery key, and every key
     adopted from it, reaches only the incarnation the mint compared.
   - **Hand the tenant to the operator:** the operator escalation below over the DSN (it force-fails or resumes
     runs; it drops nothing), and, to delete the tenant, the plain two-step drop or `cleatctl drop-tenant` as
     break-glass, **each only under the co-location precondition (Q5, before the plain two-step drop's steps)**;
     without it this design has no completed deletion.
0. **Preview.** `GET …/drop-plan` (provision scope reaches it, `operator_scope.go:176-177`); show the
   customer `unsettled_runs`. **If the reply says the tenant is already suspended** (`"suspended"`,
   `internal/tenantdrop/plan.go:145` — a helper restarted after step 3, or a suspension an operator made), go
   straight to step 3's polling: **no cancel is ever sent to a suspended tenant**, whoever suspended it.
   **A `501` on this read** is the provisioner gate's answer to an authorized operator request on a sharded worker or on
   MySQL (`api_admin_provision.go:94-104`): the call ends as `ErrDrainUnsupported{GateRefusals: 1}` before any listing,
   cancel or disable.    **Keep the reply's `incarnation` as `I`.** **`I` ≠ step −1's `Ik` → `droppedResult` (step 5; `ErrTenantReplaced`),
   nothing bound and nothing sent:** the key
   the drain was checked with resolved to an incarnation the id no longer names, so the tenant the app knew is gone, and
   the preview is of another. **Only when `I == Ik`, bind
   it, before anything is sent off it, on every path (the already-suspended one too): `Checkpoint(DrainID, I, nil,
   nil, nil)`**, the one call that binds (an attempt whose first current reply comes later binds there, before its first
   send); `ErrTenantReplaced` → `droppedResult`,
   `ErrDrainAbandoned` → stop. So a drain that goes on past a current preview always holds a bound record, and the drop
   entry point (step 5) only compares. Every later `Checkpoint`
   passes `I`, and the record refuses another (`ErrTenantReplaced`); every later `drop-plan` read, in any attempt or in
   back-out, compares with the
   record's (in an attempt before it has one, with `I`; back-out holds no `I`, so an unbound record compares nothing,
   step 7),
   and another ends the call in `droppedResult` (step 5), nothing sent.
   **Only a *current* reply binds or compares**: one carrying `now` and a positive integer `incarnation`. A
   *legacy* reply (a worker without S5c: `Plan` has neither field, `internal/tenantdrop/plan.go:142-149`), or one whose **[Narrowed, READ 2026-12-27: `Plan` has an optional `incarnation` (`internal/tenantdrop/plan.go:154`) but no `now` field, so "neither field" holds only for `now`.]**
   `incarnation` is absent, zero, negative or not an integer, is **neither a match nor a mismatch**. Every cancel,
   schedule disable, suspend and drop, and every `Checkpoint` with `add` or `auth`, is sent only while the **latest**
   `drop-plan` reply is current and names the record's incarnation (or `I`); after a legacy one the helper sends
   nothing until a current one arrives. Legacy replies count as unsupported for the stall rule (`ErrDrainUnsupported`,
   field `LegacyPlans`), so a fleet that never answers current fails closed with nothing mutated.
   **Which key a drain writes with, and what every drain write carries.** Two rules, one on each side of the wire.
   **Client: a key K resolves to `Ik` when a K-authenticated reply carries `X-Cleat-Tenant-Incarnation: Ik`.** S5e makes
   the key-resolution statement (`resolveAPIKeyStmt`,
   `auth/tenant_store.go:322-333`, reached through `resolveKey`, `auth/middleware.go:164-181`, `:269-276`) join
   `admin.tenants` and return its `incarnation` with the key row **in the
   same statement** (PostgreSQL's statement snapshot gives one version of both rows; SQL Server takes `WITH
   (REPEATABLEREAD)` on the key table, so the key row cannot be deleted
   between the two reads, argued). The middleware carries it on the context beside the tenant UUID; `GET /api/keys` and
   every guarded route echo it. A key never changes tenant
   and cannot outlive its incarnation: the FK has no `ON DELETE` (`migrations/postgres/001_schema.sql:1632-1635`, so the
   drop deletes the keys first, `:2192-2195`; SQL Server
   `migrations/mssql/001_schema.sql:697`), and every `UPDATE` of `tenant_api_keys` sets only `disabled_at`,
   `provisional`, `expires_at` or `updated_at` (`auth/tenant_keys.go:162`,
   `:172`, `:182`, `auth/tenant_provision.go:148-168`, `auth/tenant_store.go:344`, `:365`, `:399`, `:460`; READ with
   `grep -rn -i 'update[[:space:]]*\(admin\.\)\?tenant_api_keys' --include='*.go' --include='*.sql' . | grep -v
   _test.go`). So **K reaches the incarnation it resolved to, or
   answers `401`**, never a replacement. (A `200` followed by a later `drop-plan` would not do: a key of an earlier
   incarnation also satisfies it.) The helper compares `Ik`
   with the record's incarnation (before the bind, with step 0's `I`) for step −1's key, every key a `401` reload
   yields, and in `RestoreSchedules` the key loaded at the start of
   each pass, before that key's first write: another value → one `drop-plan` read, then `droppedResult` /
   `ErrTenantReplaced`; no header → legacy. Nothing is sent with that key.
   The id-keyed `KeyStore` never names the incarnation. **Server, the guarded-write route contract: every tenant-keyed
   write a drain sends carries the bound `incarnation`, and three values must agree before anything is written:** the
   **authenticated** `Ia` (what the key's own resolution returned, carried on the context, never re-read), the
   **requested** body `incarnation`, and the **locked** `Il` (the row read under the drop's tenant-row lock,
   `auth/tenant_drop.go:137`, `:145`, in the write's own transaction). Order (MySQL answers `501` before all of it, D41:
   no drain runs there): strict decode (`incarnation` required, else `400`); no `Ia` → `403
   {"detail":"incarnation_unauthenticated"}`; `Ia` ≠ body → `409 {"detail":"incarnation_moved"}` (both before any
   transaction: the body is the caller's choice, so it can narrow what the key authorizes and never widen it); then, in
   the transaction, `Il = admin.lock_tenant_incarnation()` (step 1); `Il` ≠ `Ia`, or no row → `409 incarnation_moved`,
   rolled back; then the route's own checks and the write. Every reply carries `"guarded": true`. So a request
   authenticated as `I1` before a drop, a tombstone clear and a recreate, and released after them, is refused **whatever
   incarnation its body names**: a held request is refused by the route, not trusted to the client's check.
   **No `Ia` fails closed, and it is what a legacy resolver produces.** The worker wires `auth.TenantStore` alone
   (`cmd/cleat-worker/main.go:1822`, `auth_chain.go:51`), sharded or not (READ), so it reports `Ia`. The engine stores
   keep their own copies of the statement and also satisfy `auth.GrantResolver` (`auth/middleware.go:128-132`):
   `PostgresStore` (`engine/store_deployment.go:142-153`), `MSSQLStore` (`engine/mssql_deployment.go:225-240`),
   `MySQLStore` (`engine/mysql_store.go:988`), `ShardedStore` (`engine/sharded_store.go:2369-2393`). S5e leaves them
   unchanged, so a host that wires one (embedding, a sharded embedding included) reports no `Ia`: its probe carries no
   header, the drain ends `ErrDrainUnsupported` at step −1 with nothing sent, and a guarded route there answers `403
   incarnation_unauthenticated`, nothing written. So does an operator credential on a tenant route, since
   `OperatorMiddleware` hands its requests to the inner handler, past the tenant middleware (`auth_chain.go:52`).
   **The statement's cost (UNMEASURED).** Every authenticated request on every tenant runs it: one more primary-key join
   to `admin.tenants` per resolution; on SQL Server `WITH (REPEATABLEREAD)` keeps the shared lock on the key row to the
   statement's end, so a concurrent key `UPDATE` (`auth/tenant_keys.go:162`, `:172`) waits behind each resolution of
   that key for that long. S5e's PR states both; measuring them is not part of it.
   **The guarded-write refusal rule (helper).** The writes are `cancel-guarded` (phase A,
   `CancelGuardedOptions.Incarnation`) and the `set-enabled-guarded` schedule routes (step 1 and both restore passes).
   Guarded `409 incarnation_moved` → **stop**: no further write in this call (the rest of the cancel batch or schedule
   list unsent), no `Checkpoint` with `add` or `auth`, no suspend; then one `drop-plan` read: `404` or another current
   incarnation → `droppedResult`; the record's own incarnation → no drop explains it: nothing more sent,
   **`ErrIncarnationConflict`**, which the app hands to the operator as it does `ErrDrainBlocked`, with the record's
   incarnation. It is a defence for a worker bug or a topology this design did not foresee (the key rule above rules out
   a key naming another incarnation than the record's), so its operator-facing text says that no drop was found and must
   not read as something a normal drain produces; legacy → `ErrDrainUnsupported`. Guarded `501
   incarnation_lock_unavailable` → stop, nothing more sent, no read, `ErrDrainUnsupported{LockUnavailable: 1}`: the
   wiring does not prove the schedule store and `admin.tenants` are one database (below). Guarded `403 incarnation_unauthenticated` → stop,
   nothing more sent, no read, `ErrDrainUnsupported{LegacyPlans: 1}` (read as a probe reply without the header). The
   helper never sends `/cancel`, `/disable`, `/enable` or the plugin `PUT`, so on an older worker every write is a tail
   miss (no `guarded`, nothing written), bounded by the stall rule (`Unguarded`) or, in a restore, an unsettled entry.
1. **Stop the starts the tenant can stop.** Until the suspend, every start path reads only the flag
   (`server.go:1156-1176`), and the plugin path names the three sources a tenant has besides the API:
   "schedules, event subscriptions and job queue" (`main.go:188-195`). Each is handled, or its residue named:
   - **The app's own starts, event publishes and job enqueues for this org** stop first. That is the app's
     own code, not a call.
   - **Schedules: disabled, reversibly, through the tenant's own routes.** Core schedules are listed with `GET
     /api/schedules`, plugin ones with `GET /schedules`; each enabled
     one is disabled with `POST /api/schedules/{name}/set-enabled-guarded` or `POST
     /schedules/{id}/set-enabled-guarded`, body `{"enabled": false, "incarnation": I}`.
     Today's `/disable` (`routes_core.go:300-311`, handler `server.go:3243-3249`) and `PUT /schedules/{id}`
     (`plugins/scheduler/routes.go:23`, body `:70`) compare nothing and
     are never sent by the helper. A schedule is a clock, so it is the one source that never runs dry. That is why it is
     switched off instead of out-waited.
     **The guarded schedule route (S5e).** Strict body, both fields required (`400`, nothing written); then the
     guarded-write route contract (step 0), whose lock is **`admin.lock_tenant_incarnation()`, with no tenant
     argument.** It locks, with the drop's lock statement (`auth/tenant_drop.go:137`, `:145`), the row of the tenant the
     session's RLS context names, and returns that row's `incarnation` (NULL: no row): PostgreSQL
     `cleat.assert_tenant_set()` (`migrations/postgres/001_schema.sql:2333-2345`, which raises when unset), SQL Server
     `CAST(SESSION_CONTEXT(N'tenant_id') AS UNIQUEIDENTIFIER)` (the procedure `THROW`s on NULL); both connections set it
     from the request's tenant (`engine/db.go:360`; SQL Server's pool, `engine/mssql_store.go:79`; plugin
     `setTenantOnTx`, `engine/plugindb_tenant.go:224-235`). So no caller can name another tenant: it can lock only the
     row of the tenant that already scopes every other row its transaction reaches, and it learns only the incarnation
     its own key's header carries. `REVOKE ALL … FROM PUBLIC` (PostgreSQL grants a new function's `EXECUTE` to
     `PUBLIC`), `GRANT EXECUTE` to `cleat_app`.
     **The definer, decided:** PostgreSQL `SECURITY DEFINER` with `SET search_path = pg_catalog, admin`, because the
     plugin pool may be another role. With no `--plugin-db` it is `cleat_app`'s own database
     (`cmd/cleat-worker/main.go:1209`, `:1361`), which already holds `UPDATE` on `admin.tenants`
     (`migrations/postgres/001_schema.sql:3003`) and would need no definer; with `--plugin-db`
     (`cmd/cleat-worker/config.go:679`) it is whatever role that DSN names, which no migration grants on
     `admin.tenants`. The first kind loses nothing by the definer; the second grants that role `EXECUTE` on one
     argument-free function instead of `UPDATE` on the tenants table (the `docs/operations/admin-api.md` change in S5c-2b says so). SQL
     Server: a procedure under ownership chaining, `EXECUTE` granted to the application user. Then the existing
     existence read (`engine/db.go:1076-1084`; plugin `routes.go:244-250`) → `404`; then the existing write
     (`SetScheduleEnabled`'s `UPDATE`, `engine/db.go:1086-1091`, SQL Server `engine/mssql_schedules.go:180-185`; plugin,
     `handleUpdate`'s `enabled` and `next_run_at` arms, `routes.go:262-275`, `:305-317`) → `200`. Every reply carries
     `"guarded": true` and `X-Cleat-Tenant-Incarnation`.
     **What "argument-free" guarantees, and what it trusts.** For a request through the HTTP handler the session's
     tenant is set from the authenticated request, so the caller cannot name another row. The setting itself is a
     writable session setting (`engine/plugindb_tenant.go:224-235`, `set_config('cleat.tenant_id', …)`), so a role with
     direct SQL access to the database can set it to any tenant and call the function: the grant to `cleat_app` (or the
     plugin role) assumes that role is the worker's own and is not handed to a tenant-controlled SQL path. The guarantee
     is stated for requests through the handler, and the test (o8) checks which row the function locks under the
     selected context, not who may select it.
     **Where the authoritative row may be in another database (`501`, no fallback).** A function cannot lock a row in
     another database, and a database that has the function and its own `admin.tenants` table can lock a row that is
     not the authoritative one, so neither the function's presence nor the table's can prove the lock is the right one.
     Two shipped topologies are in this position. (1) `--plugin-db` must name a different database from `--db` on the
     same cluster (`cmd/cleat-worker/config.go:679`; `cmd/cleat-worker/plugin_db.go:15-47` checks only that it is a
     PostgreSQL URL with a database name), and plugin migrations still target the engine database
     (`cmd/cleat-worker/main.go:1601-1610`). (2) With `--shards-file` each shard that is a separate database can carry its **[Superseded, READ 2026-12-27: with `--plugin-db`, plugin migrations target the plugin database (`cmd/cleat-worker/main.go:1682-1699`), not the engine database, as the sentence before this cite says.]**
     own `admin.tenants`, nothing in the sharded store knows which shard holds a given tenant's row
     (`engine/sharded_store.go:136-141`), and a core schedule operation can fan out to every shard
     (`engine/sharded_store.go:1400-1405`). The worker wires `auth.TenantStore` on the one `db` it opens
     (`cmd/cleat-worker/main.go:1822`).
     **The rule is proof of co-location, taken from the wiring and not from the lock call.** At startup the worker
     decides, once, whether the database a guarded schedule write uses is the database `auth.TenantStore` uses. **What is
     compared is database identity, not handle equality:** with no `--plugin-db` the plugin pool is its own `*sql.DB`
     (`--max-plugin-connections`), but it is opened on the engine DSN (`cmd/cleat-worker/main.go:1361`,
     `cmp.Or(configuredPluginDSN, dbDSN)`), so it is the same database as the one `auth.TenantStore` was built on
     (`main.go:1822`) and the plugin route is served; with `--plugin-db` it is not proven, whatever the name. The core
     route is served only when the store is not sharded (its `db` is the store's). Only then are the guarded schedule routes served. Otherwise each answers **`501
     {"detail":"incarnation_lock_unavailable","guarded":true}`** before any lock call, any read and any write, on the
     first request, so no shard of a fan-out is written before the others are checked. It never falls back to an
     unguarded write. A function that is absent (PostgreSQL `42883`, SQL Server error 2812) or an absent
     `admin.tenants` table is the same `501`, as a second guard for a wiring mistake; a missing *row* in a co-located
     database stays `409 incarnation_moved` (a dropped tenant). The helper reads the `501` as an unsupported topology
     (`ErrDrainUnsupported{LockUnavailable}`, step 0's refusal rule), never as a drop: otherwise every guarded write
     there would answer `409 incarnation_moved` and the drain would end in `ErrIncarnationConflict`, an operator request
     for a fault no drop caused.
     **UNMEASURED:** how a real distinct plugin database or a real separate shard behaves against this function (the
     feature is marked unreleasable in its own flag text, `config.go:679`); S5e's case (o9) pins the fail-closed reply
     with fakes, not those deployments.
     Core: an optional `GuardedScheduleStore` interface (PostgreSQL, SQL Server; MySQL `501`, D41) and one more op in
     `schedulesSubtreeRoute` (`routes_core.go:283-311`), whose default arm is today's unguarded `404`
     (`server.go:3216-3221`). Plugin: a `HandleFunc` beside `/trigger` (`plugins/scheduler/routes.go:25`). Replies:
     guarded `200` → done; guarded `404` → gone (restore: `Missing`); guarded `409 incarnation_moved` or `403
     incarnation_unauthenticated` → the guarded-write refusal rule (step 0); unguarded, a timeout or a `5xx` → no change
     assumed, resend next round. **Step 1 settles before phase A.** One round of step 1 has five parts, in this order:
     1. **The authorizing read:** `Checkpoint(DrainID, I, nil, nil, nil)`. On a bound record this is the state- and
        incarnation-checked form: it returns `ErrDrainAbandoned` unless the state is `draining`, and
        `ErrTenantReplaced` on another incarnation, and it changes nothing. The `inc == 0` read form returns the
        record in any state and **authorizes nothing**.
     2. **The listings:** the enabled core schedules (`GET /api/schedules`) and the enabled plugin schedules
        (`GET /schedules`), with the tenant key.
     3. **For each listed reference:** `Checkpoint(DrainID, I, [ref], nil, nil)` (the add), then the disable. The
        acknowledgment carries the `Gen` that the add returned.
     4. **For each pending reference the listing does not show:** `Checkpoint(DrainID, I, nil, nil, nil)` immediately
        before the re-send. Its returned `Gen` for that reference is the `Gen` the acknowledgment carries. No add.
        So every disable, first send or re-send, is sent only after a state-checked `Checkpoint` returned `nil`, which
        is what the back-out argument below relies on.
     5. **Poll `drop-plan`**, which the stall rule reads (phase `live`).

     **A disable whose reply is lost is settled from the record, not from the listing.** The add makes the reference
     **pending: its generation `Gen` is above its `SettledGen`.** A disable can commit and its reply be lost. The next
     round's enabled-only listing then no longer shows that schedule, but the reference stays pending in the record,
     and part 4 re-sends the disable for every pending reference the listing does not show (setting `enabled` to
     `false` again is idempotent). The helper acknowledges **the generation the add returned**: on a guarded `200` or
     `404` it calls `Checkpoint(DrainID, I, nil, [{ref, Gen}], nil)`, which sets `SettledGen = Gen` only if `Gen` is
     still the reference's current one, under the drain's row lock, and is otherwise a no-op.
     **Rule 1: every add increments `Gen`, pending or settled.** An enabled listing that shows a reference again
     (a guarded `404` followed by a new core schedule of the same name, a re-enable by someone else, or a listing that
     lags a committed disable) is added again, so the reference is pending again and needs a guarded `200` or `404`
     for a disable **sent after that add**. A lagging listing therefore costs one more idempotent disable. An
     acknowledgment from an overlapping older attempt carries the older `Gen` and cannot settle the newer one, so a
     reply to a disable sent before the latest recorded observation never settles it. A helper that restarts reads the
     record and follows the same round as any other attempt: it lists first, adds what is listed, and re-sends what is
     pending and unlisted. A drain that reaches phase A with a reference whose disable committed keeps that reference
     in `Saved`, so back-out restores it (S5 *lost disable reply*, *rediscovery*).
     **Rule 2: admission.** The first `cancel-guarded` is sent only after a round in which (a) part 1 returned a
     record with **no pending reference**, and (b) both listings of part 2 were **authoritative** (below) and showed
     **no enabled schedule**. In such a round parts 3 and 4 send nothing, so admission is the round that had nothing
     to do. Overlapping attempts can keep reopening each other's references, and that lasts only while schedules keep
     appearing enabled: the stall rule ends it (`ErrDrainBlocked` or `ErrDrainUnsupported`). Serializing the listing
     and the acknowledgment under the drain row's lock is declined, because it would hold a database lock across HTTP
     calls of unbounded latency.
     **The guarantee.** At admission, every schedule that was enabled in the engine database when the admitting
     listings were served has been shown by them, so none was. A schedule that is enabled at admission was created or
     re-enabled after those listings were served. That is outside the guarantee, **whoever observed it and whether or
     not any attempt has recorded it**: an attempt that saw it and has not yet called `Checkpoint` does not delay
     admission. If its observation came before the admitting listings, those listings showed the schedule too. Clause
     (a) is what makes phase A wait for a guarded answer to every disable recorded before the round, and Rule 1 keeps
     the record honest for a restarted helper and for back-out. This design has no epoch counter and no second read of
     the record after the listing: any interleaving such a clause would refuse has a schedule that postdates the
     admitting listings, which the guarantee already places outside.
   - **The restoration list is durable, scoped to one drain, grows only by atomic union, and is fenced
     by the drain's state.** A drain is retried, and retries can overlap: a transient error after disabling 3 of 5
     schedules ends one call, the retry's listing shows only the 2 still enabled, and two workers can run attempts
     under one `DrainID` at once. A list rebuilt from one listing loses the first 3. A list *replaced* by one
     attempt's snapshot loses whatever a concurrent attempt added. So the list lives in **the app's drain record**,
     and the app writes it only by union:
     ```go
     type DrainOptions struct {
         DrainID string // app-chosen; ONE per drain of ONE tenant; every retry, and the re-run after a resume, reuses it
         // Checkpoint is the app's write to its drain record, ATOMIC per DrainID: under the lock on the drain's row,
         // refusals first (below: ErrInvalidDrainOptions, ErrDrainUnbound, ErrTenantReplaced), then the bind,
         // if the state is "draining": if inc > 0, bind it (below); saved = saved ∪ add, and every add increments that reference's Gen, pending or settled; for each settle ack, SettledGen = ack.Gen if ack.Gen is the reference's current Gen; if auth != nil,
         // record it (below); return the record. Otherwise return ErrDrainAbandoned and change nothing. For example:
         //   SELECT state FROM drains WHERE drain_id = ? FOR UPDATE
         //   INSERT INTO drain_schedules (drain_id, kind, id, gen, settled_gen) VALUES (…, 1, 0) ON CONFLICT DO NOTHING
         //   UPDATE drain_schedules SET gen = gen + 1 WHERE drain_id = ? AND kind = ? AND id = ?   -- every add
         //   UPDATE drain_schedules SET settled_gen = gen WHERE drain_id = ? AND kind = ? AND id = ? AND gen = ?   -- settle
         // settle is the durable acknowledgment: the helper passes {ref, Gen} in it only after a guarded 200 or 404 for a
         // disable sent after the add that returned that Gen. SettledGen only rises and only to the current Gen, so
         // overlapping attempts cannot undo each other and an acknowledgment of an older generation is a no-op; after the
         // flip to "restoring" it is refused like every other write, and back-out restores all of saved either way.
         // The helper calls it immediately BEFORE each schedule disable (add = that one ref; a re-send of a pending
         // reference the listing does not show carries no add, only the state-checked read), before each
         // suspend-drained and each drop-drained (auth = what is about to be sent), so an abandoned drain sends
         // none of the three. A call with inc == 0, add == nil, settle == nil and auth == nil is a read of the record.
         // Binding, first: Incarnation == 0 → set it to inc; equal → nothing; different → ErrTenantReplaced,
         // nothing changed. inc comes from the drop-plan reply the call is based on, so nothing is sent on another's.
         // inc < 0, or inc == 0 with add, settle or auth non-nil → ErrInvalidDrainOptions, nothing changed: 0 is only the read form,
         // and the helper never makes such a call (a legacy drop-plan reply carries no incarnation; below).
         // add, settle or auth non-nil on a record whose Incarnation is still 0 → ErrDrainUnbound, nothing changed: only step 0's
         // bind-only call (inc > 0, add, settle and auth nil) binds, so no disable, suspend or drop is ever authorized by a bind.
         // Recording an authorization, in the same transaction: SuspendAuthorized = true; only when
         // auth.Fence == nil, AuthorizedWait = max(AuthorizedWait, auth.Wait) (a fenced one is settled by step 4's
         // bump); Fenced |= auth.Fence != nil; Unfenced |= auth.Fence == nil; for a drop, LastDrop = auth. Back-out
         // reads these at its flip, so no option of any attempt, or of the back-out, can choose a wait or a mode the
         // record does not support.
         Checkpoint     func(ctx context.Context, drainID string, inc int64, add []ScheduleRef, settle []ScheduleAck, auth *Authorization) (DrainRecord, error)
         StallAfter     time.Duration
         AttemptTimeout time.Duration // bounds one call; default 30 min; back-out waits this long for a running attempt
         SuspendDeadline time.Duration // not_after = N + this on every drained request; default 2 min
         // ClockStepBackBound: the most the database clock may step BACKWARDS after any reading, stated by the
         // operator; default 30 s. Independent of SuspendDeadline and never derived from it.
         ClockStepBackBound time.Duration
         // ClockOnly is SEND-SIDE only: it lets an attempt authorize off a drop-plan reply that carries no
         // fence (a fleet without S5d, D-G's other answer), sending no fence and recording Unfenced. A reply that
         // carries a fence is always sent with it. The zero value (fenced) never authorizes without a fence.
         ClockOnly bool
     }
     type Authorization struct {
         Route    string        // "suspend-drained" | "drop-drained"
         NotAfter time.Time     // N + SuspendDeadline, N from the drop-plan reply the authorization is based on
         Fence    *int64        // nil: sent without a fence
         Incarnation int64      // from the same reply; always sent, fenced or not
         Wait     time.Duration // SuspendDeadline + 2*ClockStepBackBound
     }
     type DrainRecord struct {
         State                                 string // "draining" | "restoring" | "restored" | "dropped"
         Saved                                 []ScheduleRef // the restoration set; never shrinks
         Gens                                  []ScheduleGen // one per Saved entry, the same set in the same order: Saved is the restoration list, Gens its counters
         SuspendAuthorized, Fenced, Unfenced   bool
         Incarnation                           int64         // bound by the first Checkpoint that carried one
         AuthorizedWait                        time.Duration // max Wait over UNFENCED authorizations
         LastDrop                              *Authorization // the last drop-drained authorized; resent, never re-authorized
     }
     type ScheduleRef struct{ Kind string /* "core" | "plugin" */; ID string } // core: name; plugin: id
     type ScheduleAck struct{ Ref ScheduleRef; Gen int64 }                      // an acknowledgment is of one generation
     type ScheduleGen struct{ Ref ScheduleRef; Gen, SettledGen int64 }          // pending: Gen > SettledGen
     type RestoreResult struct{ Enabled, Missing, Unproven []ScheduleRef }       // Missing: 404 (deleted since); Unproven: a guarded 501, which settles nothing
     var ErrDrainAbandoned = errors.New("backendkit: drain abandoned") // Checkpoint's refusal; the helper stops, sends nothing more
     // The tenant id now names another incarnation: the bound one was dropped. Nothing is sent to the new one.
     var ErrTenantReplaced = errors.New("backendkit: tenant id names another incarnation")
     // the record names no incarnation: Checkpoint's refusal of add/auth before step 0's bind; DropTenantDrained's of an unbound record
     var ErrDrainUnbound = errors.New("backendkit: drain record is bound to no incarnation")
     // a guarded write refused for incarnation_moved while drop-plan still names the record's: nothing more sent; an operator request
     var ErrIncarnationConflict = errors.New("backendkit: guarded write refused for the incarnation the tenant still has")
     // a drain helper's lost key, after its drop-plan read: Unwrap → ErrTenantKeyLost; Incarnation is what every
     // recovery request must carry (resume-drained, recovery-key's "incarnation"); KeyIDs as ErrTenantKeyLost's
     type DrainKeyLostError struct{ Incarnation int64; KeyIDs []string }
     // Both build the tenant client from the record's Current (step −1's check first), and the provision-scoped
     // client from base. An empty DrainID or a nil Checkpoint is refused before any request (ErrInvalidDrainOptions).
     func (p *Provisioner) DrainTenant(ctx context.Context, tenantID string, ks KeyStore, base *Client, opt DrainOptions) error
     // Step 5: drop-plan (suspended, 0 unsettled, now N, fence F), Checkpoint(DrainID, I, nil, nil, &auth), then
     // POST drop-drained {not_after, fence, incarnation}. Never the plain DELETE. Provision-scoped (base) only. On a
     // lost reply it resends the same body; on a drop-plan 404 or another incarnation: droppedResult (step 5).
     // An unbound record → ErrDrainUnbound before any request; the incarnation sent is the record's, which the read must equal.
     func (p *Provisioner) DropTenantDrained(ctx context.Context, tenantID string, base *Client, opt DrainOptions) (DropResult, error)
     // RestoreSchedules re-enables each entry. A guarded 501 (nothing written: the route refused before any lock call)
     // is a reply about the request that carried it and settles no reference: the entry goes in Unproven and the error
     // is non-nil, because no reply can show which delivery of an earlier disable committed. Its error is nil only when
     // every entry is enabled or Missing, and non-nil when an entry could not be settled (ambiguous reply, 403, 501), and the
     // app retries the call. A definitive 401 (the reload rule) returns ErrTenantKeyLost instead, which is not retried.
     // Every write is the guarded route carrying inc, compared under the tenant-row lock; the key loaded at the start of
     // each call and every key a 401 reload yields must resolve to inc (X-Cleat-Tenant-Incarnation, step 0) before their
     // first write. 409 incarnation_moved, or a key resolving elsewhere → a drop-plan read → ErrTenantNotFound /
     // ErrTenantReplaced, zero writes; an unguarded or legacy reply → unsettled. inc <= 0 → ErrInvalidDrainOptions,
     // nothing sent, unless saved is empty (an unbound record saved nothing): then nothing is sent and the result is empty.
     func (p *Provisioner) RestoreSchedules(ctx context.Context, tenantID string, inc int64, ks KeyStore, base *Client, saved []ScheduleRef) (RestoreResult, error)
     // BackOutDrain runs back-out steps 1 and 3-8 FROM THE RECORD. The app supplies what only it can do.
     type BackOutOptions struct {
         DrainID      string
         Flip         func(ctx context.Context, drainID string) (DrainRecord, error) // draining→restoring under Checkpoint's lock; idempotent
         AttemptsDone func(ctx context.Context) error                               // step 2: every attempt returned or past AttemptTimeout
         Resume       func(ctx context.Context, tenantID string, incarnation int64) (ResumeReport, error) // step 4: the operator's resume-drained with the record's incarnation, as reported
         Finish       func(ctx context.Context, drainID, state string) error         // "restored" | "dropped", under the same lock
         UnresolvedReports int // per step (3, 4, 7): CONSECUTIVE replies that settle nothing before ErrBackOutUnsupported; a resolving one resets it; default 3
     }
     // the reply the operator saw: 200 (+fence, +incarnation), 404, or 409 with its detail; Guarded: it carried
     // "guarded": true (only resume-drained does); Err: a transport error or 5xx, so the Reports tell the causes apart
     type ResumeReport struct{ Status int; Detail string; Guarded bool; Fence, Incarnation *int64; Err string }
     // a step ended unresolved after UnresolvedReports replies; the state stays "restoring". Phase "wait"
     // (step 3) and "final" (step 7): legacy drop-plan replies or transport errors; "resume" (step 4): unguarded or
     // failed reports; "restore" (steps 5-6): Unproven names the references a guarded 501 left unsettled. Reports says which cause each was, so three transient errors read differently from an old fleet;
     // in "wait" and "final" a report is a drop-plan reply (Status; Detail "legacy") or Err, its other fields zero.
     type ErrBackOutUnsupported struct{ Phase string; Reports []ResumeReport; Unproven []ScheduleRef } // Unproven: phase "restore"
     // a 403 the gate rule (step 3) does not read as an older allow-list; nothing more is sent
     var ErrDrainForbidden = errors.New("backendkit: the provision key may not reach this drain route")
     // BackOutResult.Outcome: "restored" | "dropped"; Drop: droppedResult's, when "dropped"; Gone: an unbound record's step 7 read 404
     type BackOutResult struct{ Outcome string; Drop DropResult; Gone bool }
     type DropResult struct{ AlreadyDropped, Replaced bool; Heads *AuditHeads } // Heads nil: none could be read
     func (p *Provisioner) BackOutDrain(ctx context.Context, tenantID string, ks KeyStore, base *Client, opt BackOutOptions) (BackOutResult, error)
     ```
     The helper reads the saved set from `Checkpoint`'s return and keeps no snapshot. Each attempt lists the enabled
     schedules, then for each one calls `Checkpoint(DrainID, I, [ref], nil, nil)` and disables it only after that returns
     `nil`.
     So every schedule any attempt disables is in the saved set **before** its disable is sent, whatever other
     attempts are doing, and no write ever removes an entry.
     **Why a union, and why under the drain's state.** A replace-with-snapshot write lets a delayed attempt shrink the
     set after a faster one disabled more. A union cannot shrink it, so the order in
     which overlapping attempts' writes land does not matter. The state check, under the same lock, is what
     serializes drain against back-out (below). Once the back-out has flipped the state, no attempt gets another
     `Checkpoint`, so none sends another disable, suspend or `DELETE`.
     `RestoreSchedules` re-enables every entry with the guarded route and `{"enabled": true, "incarnation": inc}`
     (never `POST …/enable`, `routes_core.go:288-299`,
     or `PUT`). It is idempotent on an enabled schedule, and an entry that answers the guarded `404` goes in `Missing`
     with a `nil` error.
     **One clearing rule: a saved list is never deleted while its drain can still restore.** It is retired in
     exactly two places. One is back-out step 8 below: the state becomes `restored`, and the rows may stay as the
     app's audit but are never used to disable. The other is the tenant's removal, once a `DELETE` returns `200`.
     Nothing else clears it: not an error, not a retry, and not the re-run after a `resume`.
   - **Authoritative listings: no listing shows that nothing is enabled, anywhere, in this design: no worker can
     establish it from its own configuration (below), so the listing marker is reserved for D-I.** An empty
     listing can fail to show that nothing is enabled in five ways:
     - **A worker without the scheduler plugin** answers the plugin route with `apiAware404` (next bullet), which says
       nothing about plugin schedules held elsewhere. A sharded core list is a first-copy merge
       (`engine/sharded_store.go:1371-1391`) over a schedule written to every shard (`:1364-1369`), so it can miss a
       copy.
     - **A second schedule backend elsewhere in the fleet.** The plugin's database is `getPluginDB(db, pluginDB, …)`
       (`cmd/cleat-worker/main.go:1918`), the engine database only when `--plugin-db` is unset
       (`cmd/cleat-worker/server.go:3796-3801`). Worker A with no `--plugin-db` can list an empty engine database
       while worker B with `--plugin-db` holds and fires an enabled schedule in its own database, and A's wiring
       cannot see B.
     - **A partial enumeration.** The plugin's `handleList` logs and skips a row it cannot scan
       (`plugins/scheduler/routes.go:171-174`, `continue` at `:173`) and answers `200` without checking `rows.Err()`
       (`:178`), so a `200` can omit an enabled schedule. The core list does not have this gap: PostgreSQL returns on **[Superseded, READ 2026-12-27: the plugin's `handleList` now returns 500 on a scan error and checks `rows.Err()` (`plugins/scheduler/routes.go:171-182`), so this partial-enumeration gap no longer exists in the tree.]**
       a scan error and checks `rows.Err()` (`engine/db.go:1020-1023`, `:1036-1037`), SQL Server does the same
       (`engine/mssql_schedules.go:120-123`, `:131`), and the handler answers the error (`server.go:3190-3193`).
     - **A released sharded worker that lists this database among its shards.** Its enable change goes shard by
       shard and returns at the first error (`engine/sharded_store.go:1400-1405`, through `forEachShard` at
       `:394-404`), and it reads due schedules from every shard (`:1407-1425`). So shard B can hold an enabled `P`
       that shard A lacks while that worker fires it from B, and an unsharded worker on A lists nothing. **Nothing on
       A can establish that no such worker exists:** its `admin.workers` row is on its shard 0 only (`main.go:1205`,
       `:2141`); `admin.workers` has no version or capability column (`migrations/postgres/001_schema.sql:236-246`);
       a released binary refuses only a migration it ships itself and starts on a schema ahead of it
       (`cmd/cleat-worker/config.go:611-615`); and no worker version floor was found (measured 2026-12-15: `grep -rniE 'version.?floor|min.?worker.?version|MinWorkerVersion' --include='*.go' --include='*.sql' .`,
       excluding `_test` files, → no hits; a floor under another name is UNMEASURED).
     - **A peer that is not this build.** Each worker can inspect only its own flags and its own validator
       (`cmd/cleat-worker/plugin_db.go:16-48`). It cannot see which binary its peers run, and nothing in the tree
       records that (`admin.workers` has no version or capability column,
       `migrations/postgres/001_schema.sql:236-246`). A worker that would pass any check of its own can list an empty
       engine database while a peer holds and fires an enabled schedule in a database the listing never reads, on
       either dialect.

     **Where a second backend or a cross-database worker can exist at all.** Only on PostgreSQL, in this repository's
     builds.
     `validatePluginDatabase` refuses `--plugin-db` unless the driver is `postgres` or a shards file is given, and it
     requires a `postgres://` URL (`cmd/cleat-worker/plugin_db.go:16-48`). Shards are always PostgreSQL (`:20`;
     `main.go:1242-1244`: "Sharding is a PostgreSQL configuration"). **The `--driver`
     flag is not the store:** `--driver mssql --shards-file F` passes the same check, because `plugin_db.go:20`
     refuses a non-`postgres` driver only when there is no shards file. The shards branch opens PostgreSQL shards and
     does not consult `*driver` (`main.go:1124`, `:1242-1244`), and the sharded factory reports its first shard's
     dialect (`cmd/cleat-worker/sharded_factory.go:92-97`), which is PostgreSQL. The store's effective dialect is
     `factory.Dialect()`, which `getPluginDB` already receives (`main.go:1918`), and never the flag.

     **What these facts are about.** They describe this repository's builds: every one of them refuses `--plugin-db`
     on an unsharded store whose driver is not `postgres` (`:21-23`). They do not describe a deployment. Whether every
     worker serving an engine database is such a build is a property of the fleet, which no worker can read. So these
     facts make the co-location precondition easy to meet on SQL Server for a fleet built from this repository. They
     are **not** used to decide that any listing is authoritative.

     **History of `--plugin-db`, READ 2026-12-15, refs named.** The flag's name first appeared in `cmd/cleat-worker`
     in three commits, two of them on unmerged branches, and every one of them keeps the refusal above:

         git log --all --format='%h %ad' --date=short -S'plugin-db' -- cmd/cleat-worker
         #  e3f06da4 2026-12-14   (feature/cleat-4879-s3-migrations-2, not on develop)
         #  b8b199cc 2026-12-13   (on develop)
         #  4170e2ca 2026-12-13   (feature/cleat-4879-s2-worker-flags, not on develop)
         for c in e3f06da4 b8b199cc 4170e2ca; do
           git show "${c}:cmd/cleat-worker/plugin_db.go" | grep -c 'driver != "postgres" && shardsFile == ""'
         done                                                     # 1, 1, 1
         for t in $(git tag); do git grep -c '"plugin-db"' "$t" -- cmd/ | wc -l; done | sort | uniq -c   # 23 x 0
         git tag --contains b8b199cc | grep -c .                  # 0

     `--all` covered every local branch and remote-tracking ref in this clone (855 refs,
     `git for-each-ref refs/heads refs/remotes | wc -l`, 2026-12-15). The `${c}` braces are needed under zsh. This
     says how this repository's builds behave and nothing about the binaries serving a deployment. Informational; no
     rule below rests on it. Sharding is released
     (`v0.7.1` has `--shards-file`, and opens its shards with the `postgres` driver: `git show
     v0.7.1:cmd/cleat-worker/main.go | grep -n 'sql.Open("postgres", dsn)'` → line 1105), which is what makes the
     fourth way above a present-day hazard. MySQL serves no guarded route (D41).

     **Rule.** The reply header **`X-Cleat-Schedules-Guarded: true`** is reserved for D-I. **In this design no worker
     sets it, on any store, and neither listing route has a code path that writes it** (S5p's legs assert that). A
     later design sets it on a `200` only when all three hold:
     1. **Wiring:** the worker serves that backend's guarded `set-enabled-guarded` route (co-location as above).
     2. **Complete enumeration of this reply.** The core list is as today. The plugin list answers
        `500 {"error":"failed to list schedules"}` on a scan error and on `rows.Err() != nil`, instead of `continue`
        (S5p, shipped now on every dialect for every caller, because a partial `200` is wrong whether or not anything
        reads a marker).
     3. **Coverage established by D-I's enforced fleet-wide mechanism for this engine database.** This is never
        derived from the worker's own dialect, flags or validator, or from this repository's history. Until D-I ships,
        condition 3 is false everywhere.

     This design adds no `ScheduleCoverage` field, no startup coverage decision and no `plugin.Environment` field.
     D-I's issue defines how condition 3 reaches each handler, and through which handle and role (r2, below).

     **The registry of an earlier draft (S5r), and what D-I must meet.**
     An earlier draft proposed S5r: a core migration and a registry each sharded worker wrote on every shard it touched,
     read before marking. This design does not build it, because it marks nothing. What each of S5r's requirements
     becomes:

     **(r1) Exclusion of workers that do not apply the rule.** *In this design:* no listing is ever marked, so no
     worker, legacy or unverified, can make a listing look authoritative. *Mixed version, legacy sharded worker on B*
     and *inspected worker beside an unverified peer* (S5p; S5's variants) assert zero headers and zero cancels.
     *Binding on D-I:* the exclusion is **enforced**. A released or unverified binary is kept out by something it cannot
     bypass, not by its cooperation and not by a check any one worker makes of itself. D-I's cases include an empty
     registry with `P` enabled on B, zero headers and zero cancels.

     **(r2) The handle and the role.** *In this design:* nothing is read to decide coverage. The never-marks legs
     connect as the runtime role (`cleat_app`; a `cleat_app_role` login), so no superuser run can stand in for them.
     *Binding on D-I:* the coverage read goes through the engine-database handle `db` that the pool capability record
     (`capability_admission_gate.go:53`, through `s.db`, set at `main.go:2926`) and `admin.workers` (`main.go:2265`)
     already use. On a sharded worker that is shard 0 (`main.go:1216`). The read runs as the worker's runtime role. A
     read error withholds the header. Its positive control and its negative legs connect as that role, so a read that
     fails closed for good (a missing grant) turns the positive control red rather than passing as "never marks".

     **(r3) Rollout, and sharded startup.** *In this design:* no core migration is added, so no worker refuses to start
     over one. *Binding on D-I, as its upgrade-order question, with this recommendation:* migrate every shard first
     with `--migrate-only`, which runs core migrations on every shard and fails naming one it cannot migrate
     (`config.go:605-610`), and then start registry-aware workers. A worker started on a shard without the migration
     refuses to start, as for every shipped migration today (`config.go:611-615`), and does not log and continue. An
     exemption for one migration would make the start rule inconsistent. The header is fail-safe while absent, so the
     upgrade order costs a delay, never a wrong admission.

     **(r4) Permanent marking.** *In this design:* no database is marked. *Binding on D-I, stated as its cost:* a
     registry written by every registry-aware sharded worker on every shard it touches marks that database for good. That
     includes a database later used unsharded, which then never gets the header and never starts phase A, even when
     co-located. D-I's issue says whether an operator can clear a mark and under what check. This cost is separate from
     the `--plugin-db` cost (no completed deletion on a separate plugin database).

     **(r5) The mixed-version case.** Kept now as a never-marks leg (S5p) and as S5's helper variant. D-I keeps it with
     its registry empty.

     A listing leg is **authoritative** only if its reply is a `200` JSON body carrying the header. For **choosing what
     to disable**, a `404` adds nothing and a listed schedule is disabled whatever the header says. For **admission**,
     a round with a non-authoritative leg is not quiet. In this design no leg is authoritative, so **no round is ever
     quiet and no drain is ever admitted**. **Residual, once D-I admits (UNMEASURED, argued):** a schedule created or
     re-enabled after the admitting listings were served is outside the guarantee, whoever wrote it, including a
     restore of the engine database and a hand edit.

     **Declined, one sentence each:**
     - A marker from the worker's own wiring alone: a worker cannot see another worker's wiring.
     - An operator's seal of each PostgreSQL database, refused while it shows a pre-header worker row: it checks only
       the database it is written on, so a released sharded worker whose row is on another shard fires from there while
       the seal succeeds, and a rollback onto such a worker after the seal is just as invisible (D-I).
     - A deployment attestation flag on each worker: an operator assertion made before the fact, which nothing
       re-checks and which each worker could carry differently.
     - `admin.workers` within the live window: a worker can age out of the window while its scheduler keeps firing
       (`worker_membership.go:195-225`), and a sharded worker's row is on its shard 0 only (`main.go:1205`).
     - A worker version floor that an older binary obeys: none was found under the names searched (the search at the
       top of this subsection; a floor under another name is UNMEASURED), and a released binary starts on a schema ahead
       of it (`config.go:611-615`), so it cannot be taught one after the fact.
     - A schedule-backend registry (an insert-only record of every non-co-located backend): it covers new binaries
       only, so on its own it cannot exclude a released sharded worker. It is D-I's candidate (2), with the
       requirements (r1)-(r5) above.
     - **Store dialect as coverage** (SQL Server marks): the premise that every worker on a SQL Server store is
       co-located is a property of this repository's builds, not of the binaries serving a deployment (fifth way
       above).
     - **This worker's own validator as a fleet boundary** (a startup self-check that this build refuses a separate
       plugin database): it validates one process's flags (`plugin_db.go:16-48`). A worker that passes it can mark an
       empty listing beside a peer that holds schedules elsewhere, and admitting on that mark would send cancels and a
       suspend.

     **The real cost.** Phase A **never starts, for any tenant, on any deployment, in this design.** The guarded
     drain is specified here and not built (D-H). **Every unsharded deployment, on PostgreSQL or SQL Server, deletes
     with the plain two-step drop**, and only under the co-location precondition. Under `--plugin-db` there is no
     completed deletion in this design: the route stays reachable as an engine-only delete. A sharded worker answers
     `501` to every tenant admin route (D-J). Beyond that:
     - a deployment that links no scheduler plugin (it uses the plain two-step drop only under the same
       precondition);
     - **a deployment behind a proxy or load balancer that strips the `X-Cleat-…` reply header.** Once D-I enables the
       header, a proxy that strips it makes phase A never start (fail-safe), and the same place tells such an app;
     - **a sharded deployment never gets that far:** every tenant admin route answers `501` there (below), so the
       drain's first read, step 0's `drop-plan`, is refused before any listing, disable or cancel. D-J owns it.

     Each drain that reaches phase A's wait without authoritative listings ends after `StallAfter` as
     `ErrDrainUnsupported` with the new count **`UnguardedListings int`**, a sixth cause: "a round whose listing on
     either backend was not authoritative" (in this design, every round). It comes with **zero cancels
     and zero suspends**. **The listing stall, and the schedule disables that may precede it, belong only to a call that
     reaches the listing loop.** Any disable that step 1 had already sent was guarded, and back-out restores it. In this design every round counts here.
     **S5r is not built:** withholding adds no startup check, exit or migration and marks no shard, so neither S5r's
     rollout cost (a sharded worker refusing to start on a shard without its migration, (r3)) nor its permanent
     marking of every shard a registry-aware sharded worker touched, a database later used unsharded included ((r4)),
     arises. If D-I adopts a registry like S5r, its rollout rule (r3) and permanent marking (r4) are D-I's costs,
     separate from the `--plugin-db` cost. **No app calls `DrainTenant` or `DropTenantDrained` in this design**, because
     they are not built (S5 is gated on D-I). A helper built before D-I would disable the tenant's listed schedules and
     then end every drain as above. That is why it is gated rather than shipped. Every unsharded deployment uses the
     plain two-step drop below, under its precondition. A worker built from the current `main.go` links the scheduler plugin (`cmd/cleat-worker/main.go:100`, a blank import; earlier releases are UNMEASURED), and `cleat-worker --list-plugins`
     (`cmd/cleat-worker/config.go:721`) shows a build's plugins.

     **What those deployments use instead (D-H), and where it is reachable.**

     **Precondition: co-location, for every deployment, whatever its workers link, and for every verb that drops.**
     A tenant drop completes a deletion **only** where no database other than the engine database the drop runs in
     holds any of the tenant's rows. Two kinds of worker put them elsewhere: **a worker that serves or has served this
     engine database with `--plugin-db`** (its plugins' rows, scheduler or not), and **a worker whose `--shards-file`
     lists this engine database beside any other database**, now or at any time before (a sharded store writes every
     schedule to every shard and each run to the shard its id hashes to, `engine/sharded_store.go:255-267`,
     `:1364-1369`, `:1400-1405`, and its plugins use its first shard, `cmd/cleat-worker/main.go:1211-1217`). A worker's
     plugin set does not establish it: `validatePluginDatabase` accepts `--plugin-db` with no condition on the plugins
     linked (`cmd/cleat-worker/plugin_db.go:16-48`), and `getPluginDB` routes every plugin's database access to the
     separate handle when it is set (`cmd/cleat-worker/server.go:3796-3801`, wired at `cmd/cleat-worker/main.go:1918`).
     A sharded worker answers `501` to the drop (D-J, below), but that does not govern a `DELETE` served by an
     unsharded worker on this database, which runs in this database's transaction alone
     (`auth/tenant_drop.go:239-243`) and counts unsettled runs here only.

     **How the operator establishes it, on every dialect: with evidence covering every worker that serves or has served
     this engine database, not only today's, and both ways a worker puts the tenant's rows elsewhere.** The precondition
     holds when no such worker ran with `--plugin-db`, **and none ran with a shards file listing this engine database
     beside another database**, or when every such other database holds no row of the tenant. Either (a) the
     deployment's configuration history, every worker's flags **and every shards file it was ever given** over the
     deployment's life (its manifests or their version control, whatever the operator keeps), showing neither; or (b)
     for each other database any such worker ever used, as `--plugin-db` or as another shard, a read of it as its owner,
     after the last worker using it stopped, showing no row of the tenant in any table with a `tenant_id` column.
     **Today's configuration alone does not establish it:** a worker moved off a separate plugin database, or a shards
     file that dropped a shard, leaves nothing in the current configuration, while that database keeps the tenant's rows
     and enabled schedules, and any worker still polling it can fire them (`engine/sharded_store.go:1408-1417`). The
     drop runs in this engine database's transaction alone (`auth/tenant_drop.go:239-243`). **Where that history is
     missing or incomplete, about either half, the precondition is not established:** the `DELETE` is then an
     engine-only delete (it deletes this engine database's rows only), and is never reported as a completed deletion.
     Nothing in the tree checks any of this. Whether (b)'s read is complete for every plugin's tables is UNMEASURED;
     `cleatctl --db <that database> drop-tenant <id> --dry-run` counts its own list of tenant-owned tables and deletes
     nothing (`cmd/cleatctl/droptenant.go:41-44`, `:60-70`, `:249`, `:265`), so it is part of (b), never all of it.

     This repository's builds refuse `--plugin-db` on an unsharded SQL Server store (`plugin_db.go:21-23`; history in
     step 1). That makes the precondition easy to meet there for a fleet built from this repository, but it is a
     property of binaries and not of a deployment, so the operator still establishes it, with the same evidence, on SQL
     Server. The same holds for the shards half: this repository's builds open every shard with the PostgreSQL driver
     (step 1, "Where a second backend … can exist"), so a SQL Server engine database is not a shard of any store they
     build, and the operator still establishes that from the same history.

     **Worked case: the A/B topology** (the fixture of *mixed version, legacy sharded worker on B*, S5p, and of S5s). An
     unsharded worker serves engine database A. A released sharded worker runs, or ran, over shards `[B, A]`; it wrote
     the tenant's schedule `P` to both (`engine/sharded_store.go:1364-1369`, `:1400-1405`), some of its runs to B
     (`:255-267`), and its plugins' rows to B, its first shard (`cmd/cleat-worker/main.go:1211-1216`). No worker anywhere
     has `--plugin-db`, so the `--plugin-db` half holds and **decides nothing here**. A `DELETE` on A answers `200` with a
     tombstone: it runs in A's transaction and counts A's runs only (`auth/tenant_drop.go:20-38`, `:239-243`), so a run
     on B neither blocks it nor is deleted. The verdicts:
     (i) the history shows the shards file and a read of B as its owner shows `P` or any row of the tenant →
     **engine-only delete**;
     (ii) the history cannot say whether A was ever listed in a shards file beside another database → **not
     established, engine-only delete**, and that does not change when the legacy worker stops, because B keeps its
     rows;
     (iii) the history shows the shards file, and a read of B as its owner, after the last worker using B stopped,
     shows no row of the tenant → the shards half holds for B.

     Nothing in the tree checks it, and whether it holds for a given deployment is UNMEASURED. **The three verbs it
     binds:** the plain `DELETE` below and `cleatctl drop-tenant` (the operator break-glass, below) are each a completed
     deletion only under it. **Where it is not established, use neither as a deletion.** **`drop-drained` (step 5) is
     bound to it in exactly the same way, whoever sends it, the helper included.** Admission, once D-I enables it, is an
     observation from the admitting listings: each of them, when it was served, showed none of the tenant's schedules
     enabled. It does not cover a schedule created or re-enabled after those listings were served, which can still
     start a run (the residual, step 1). Admission is **never** proof that every database holding the tenant's plugin
     rows is the engine database. The route is served on PostgreSQL too (§8), and there it is the same engine-only
     delete. Each verb runs `admin.drop_tenant` in the one database its connection names (`auth/tenant_drop.go:239-243`;
     `cmd/cleatctl/droptenant.go:280-305`). Without the precondition, each can succeed (the HTTP routes recording their
     tombstone) and leave the plugin database's rows, enabled schedules among them ("what the plain drop deletes",
     below). This design has no completed tenant deletion for such a deployment. End-to-end behaviour is UNMEASURED.

     **What the export step rests on (READ).** Each item below was read from the tree at `6e34bcc9`, and every file and
     line it cites resolves at `f91e3384`; none was run.

     - *What the drop does with the trail.* The drop reads where each of the tenant's audit chains ends, writes the
       tombstone, then deletes the tenant (`auth/tenant_drop.go:21-25`); the tombstone keeps the chain ends, not the
       records (`:27-31`). The trail is deleted with the tenant (`docs/operations/admin-api.md:429-430`, `audit_events`
       and `audit_chain_heads`). The `DELETE` reply carries `audit_chain` (the access chain) and `audit_domain_chain`, each
       `{seq, hash}` and absent when the chain has no head (`cmd/cleat-worker/wire_core.go:397-413`; filled at
       `api_admin_drop.go:115-120`). Repeating a drop that succeeded answers `already_dropped` with the same tombstone and
       changes nothing (`auth/tenant_drop.go:160`, `:198`), so the chain ends can be read again later. After S5k a repeated plain `DELETE` still carries `X-Audit-Loss: accepted`; on a repeat it accepts nothing,
       because nothing is deleted, and it stays required because the worker checks it before the transaction, where a
       repeat cannot be told apart. A checked drop's ends are re-read by repeating the same `drop-checked` request, which
       answers `already_dropped` only for a tombstone of the incarnation it names (S5k).
     - *Where each side reads the head.* The drop reads it on PostgreSQL from the schema `admin.plugin_tables` names for
       `audit_chain_heads` (`auth/tenant_drop.go:365-379`) and on SQL Server through `OBJECT_ID(N'audit_chain_heads', N'U')`
       (`:387-391`). Where the table is absent, it records no chain end and goes on (`:350-358`). The export reads the
       unqualified `audit_chain_heads` through its own `--db` connection (`plugins/auditlog/export.go:155-157`;
       `cmd/cleatctl/main.go:65-76`, which opens the DSN as given, `:111`).
     - *Which schema the plugin's tables are in.* The plugin's tables are created in the
       worker's `--schema` and recorded there in `admin.plugin_tables` (`plugin/migration.go:774-803`;
       `cmd/cleat-worker/config.go:389` defaults it to `public`). The worker appends `search_path=<schema>` to its own
       PostgreSQL DSN when `--schema` is not `public` and the DSN has none (`cmd/cleat-worker/main.go:1117-1122`).
       `cleatctl` does nothing of the kind, so on a non-`public` schema the export's unqualified read does not reach the
       drop's table unless the operator's DSN carries the same `search_path`. On SQL Server a one-part name resolves
       through the connecting user's default schema, for the drop's `OBJECT_ID` and the export's read alike.
     - *Which audit relations the drop deletes.* On PostgreSQL, every registered tenant-scoped
       table that exists, schema-qualified from `admin.plugin_tables` (the latest definition of `admin.drop_tenant` is
       `migrations/postgres/024_a_retention_sweep_leaves_a_cutoff_record.sql`, loop at `:172-199`; re-derive "latest" with
       CLAUDE.md's routine scan, whose last line printed `024_…` here). The registry's key is `(plugin_name, schema_name,
       table_name)` (`migrations/postgres/001_schema.sql:864-867`), so `audit_events` and `audit_chain_heads` can be
       registered in more than one schema, and the drop deletes the tenant's rows from each. The head read takes the
       **first** such schema only, `ORDER BY schema_name LIMIT 1` (`auth/tenant_drop.go:366-370`). On SQL Server the drop
       deletes from every table in every schema that has a `tenant_id` column (`migrations/mssql/026_the_change_feed_tables_exist_and_are_off.sql:325-349`,
       the latest definition), while the head read resolves the one-part `audit_chain_heads` (`auth/tenant_drop.go:387-391`).
       **So on both dialects the drop deletes every audit schema's rows and records one schema's chain ends.**
     - *The drop's head read takes no lock.* It is a plain `SELECT` inside the drop's transaction
       (`auth/tenant_drop.go:218-227`, `:377-379`, `:391`), after the unsettled-run count and before the tombstone and
       `admin.drop_tenant` (`:229-258`). The writer takes the head row with `FOR UPDATE` / `WITH (UPDLOCK, ROWLOCK)`
       (`plugins/auditlog/chain_store.go:212-217`, used at `:309-315`), inserts, moves the head (`:404-412`) and commits
       (`:414`). Nothing orders a writer after the drop's read: an append that commits after the read and before the
       `DELETE` statement runs is deleted, and the tombstone, the reply and an agreeing export all show the earlier head.
       An append that is still blocked when the drop commits finds no head row, re-creates the chain under the dropped id
       and appends there (`chain_store.go:270-277`, `:284-293`): a post-drop chain, which survives the drop. A first append
       for a tenant with no head row inserts one outside the append's transaction (`ensureHeadSQL`, `:198-208`).
     - *What the export writes.* `cleatctl audit export` (dispatched at `cmd/cleatctl/main.go:212-213`) writes both chains
       by default, each ending in its own `checkpoint` line, and exits 0 when complete and 2 when it could not complete
       (`cmd/cleatctl/audit_export.go:27-34`, `:44-47`). The checkpoint carries `stream`, `tenant_id`, `head_seq`,
       `head_hash`, `floor_seq` and `floor_hash` (`plugins/auditlog/export.go:100-108`). The head is the chain head when the
       export began; with no `--from`, `--to` or `--cursor` the export claims the whole retained chain from the floor to
       that head (`:91-99`). With no head row it reports `head_seq` 0 and an all-zero `head_hash` (`:162-163`).
     - *What an absent table looks like to the export.* The `--tenant` path reads the head first, so an absent table
       fails there: `audit export: read head: …` (`export.go:164-165`), printed as `INCOMPLETE tenant <id> stream access:
       … 0 record(s) were written …`, exit 2 (`audit_export.go:162-164`, `:176-179`). **That line is the same as a head
       read that failed for any other reason** (a dropped connection, a permission error), so the stderr does not tell
       "nothing to lose" from "export failed"; the database's own error text inside it differs by cause and by dialect,
       and the procedure does not rely on reading it.
     - *Who writes a suspended tenant's chains after the suspend.* An operator's row goes on the chain of the tenant the
       handler noted (`plugins/auditlog/middleware.go:63-66`, `:86-89`). The suspend notes the tenant
       (`cmd/cleat-worker/api_admin_suspend.go:69`), as do the recovery-key route (`api_admin_recovery_key.go:201`), an
       operator's workflow routes on the tenant's store (`api_admin.go:243`, `:326`) and provisioning
       (`api_admin_provision.go:191`, `:275`). `drop-plan` notes no target (`grep -c NoteAuditTarget
       cmd/cleat-worker/api_admin_drop_plan.go` → 0) and neither does the `DELETE` (`api_admin_drop.go:41-45`), so their
       rows go on the default tenant's chain. The row is built after the handler returns and handed to a bounded queue
       (`middleware.go:99-101`; `queue.go:216-245`); a pool of writers appends it, retrying until `audit_retry_deadline_ms`
       (default one minute, `queue.go:47-52`, `plugins/auditlog/plugin.go:105`), so **the operator's own suspend row is
       appended at some point after the suspend's reply**. The tenant's own keys still authenticate while it is
       suspended: reads are unaffected and a start is refused `403` (`cmd/cleat-worker/server.go:1150-1185`), and each such
       request is recorded on the tenant's access chain unless it is a skipped successful read (`middleware.go:90-93`).
       The domain chain is written by a workflow's `record_event` (`plugins/auditlog/chain_store.go:39-43`), so a run
       started in the late-start window can extend it.
     - *What a stop does with the queue.* On a graceful stop the plugin drains what is queued within
       `shutdown_drain` (default 10 s, at most 25 s: `plugins/auditlog/queue.go:52`, `:76`, `:111-112`;
       `background.go:12-14`; `queue.go:425`), then counts what is left as lost (`queue.go:39-43`). It logs
       `AUDIT EVENT LOST` with the event's tenant, method and path (`:185`, at most one line per reason a second, the
       rest counted in `also_lost_since_last_log`), and `AUDIT EVENTS POSSIBLY LOST` for calls still in flight (`:362`).
       An event's retry deadline starts when a writer first takes it from the queue (`queue.go:298`), not when it is
       enqueued.
     - *What the export's checkpoint counts.* `events` counts every record the export wrote, unchained
       ones included, and `unchained` counts those (`export.go:111-119`, `:228`). The chained phase selects rows at or
       below the head it read (`seq <= bound`, `export.go:264`), and the continuity check compares only rows it found
       (`:213`). **So a retained chained row above the head row, or a row of a stream the export was not asked for, is
       not exported, and nothing in either file says so**, while the head the checkpoint carries is copied from the
       database. Only a count read from the table, compared with `events`, can see it.
     - *What lets the id be used again.* The tombstone: while it exists, the id cannot be provisioned
       again (`cmd/cleat-worker/api_admin_drop.go:31-33`). An admin removes it with the tombstone route
       (`cmd/cleat-worker/api_admin_tombstone.go:74`; `auth/tenant_tombstone_delete.go:40-50`), which checks nothing **[Superseded, READ 2026-12-27: the tombstone route does check audit rows. It refuses with `409 audit_rows_remain` (`cmd/cleat-worker/api_admin_tombstone.go:80-86`, `auth/tenant_tombstone_delete.go:53-56`, `:84-100`) and still discards the chain ends it returns.]**
       about audit rows. Repeating the drop answers `already_dropped` from the tombstone, before anything is deleted
       (`auth/tenant_drop.go:185-198`), so a repeat cannot remove rows written after the drop.
     - *What a worker without S5k does with a route it does not know.* A tail under
       `/api/admin/tenants/{tenant}/` that matches none of the tenant-level operations and does not start `instances/` is
       answered `404 not found` before the tenant is parsed or any store is opened (`cmd/cleat-worker/api_admin.go:77-97`;
       the operations, `routes_core.go:666-698`). The bare-tenant `DELETE` matches on method and path alone
       (`routes_core.go:596`), so it runs whatever headers it carries; it reads only `X-Confirm` (`api_admin_drop.go:72-83`).
     - *Where a queued event lives.* In the process that queued it: a bounded channel
       (`plugins/auditlog/plugin.go:60`, `:154`). A process that has exited holds none. A running one can hold one for an
       unmeasured time, and retries it for `audit_retry_deadline_ms` from its first attempt (`queue.go:296-298`).
     - *Who can write through another role (the vendors' documentation, UNMEASURED here).* On PostgreSQL,
       `has_table_privilege(role, …)` reports what a role holds directly or inherits. A login whose membership in a
       writer role does not inherit (a `NOINHERIT` login, or from 16 a grant `WITH INHERIT FALSE`) reaches the writer only
       by `SET ROLE`; for it `has_table_privilege` is false and `pg_has_role(login, writer, 'MEMBER')` is true.
       `pg_stat_activity.usename` names the session's login, not the role after `SET ROLE`. A `SECURITY DEFINER` function
       runs as its owner. cleat itself switches role on PostgreSQL (`SET LOCAL ROLE cleat_sweep`,
       `docs/contributor/plugins/plugin-security.md:60-63`). SQL Server has no `SET ROLE` (`:65`), but `EXECUTE AS` (given
       `IMPERSONATE`), an application role (`sp_setapprole`, activated by password from any session) and ownership chaining
       (a caller with `EXECUTE` on a module owned by the table's owner needs no `INSERT`) each reach a table without the
       login's own permission.
     - *Who can end another session (the vendors' documentation, UNMEASURED here).* `pg_terminate_backend`
       needs superuser, or membership in `pg_signal_backend`, which cannot end a superuser's session. `KILL` needs `ALTER
       ANY CONNECTION`.
     - *Who can see whose sessions.* This is from the vendors' documentation, not the tree, so the procedure never
       relies on it and requires a known-positive instead (*Quiescence*). PostgreSQL shows another role's sessions in
       full only to a superuser or a member of `pg_read_all_stats`. SQL Server's `sys.dm_exec_sessions` shows only the
       caller's own session to a login without `VIEW SERVER STATE`.
     - *Not read, so UNMEASURED:* how long the queue holds an event before its first append (the bound is the buffer,
       `audit_buffer_size`, default 1000, and the writers' throughput, not a configured time), and a SQL Server export of
       a suspended tenant end to end (the export takes a dialect, `export.go:130`, and the CLI passes it,
       `audit_export.go:110`, `:154`).

     Where the precondition holds, an **unsharded** PostgreSQL or SQL
     Server worker serves the plain two-step drop (`auth/tenant_drop.go:20-38`):
     1. **With co-location established (above),** stop the app's own starts and cancels, and let the tenant's runs
        settle while it can still claim them
        (`GET …/drop-plan` shows `unsettled_runs`). **The app also stops sending any request with the tenant's keys from
        here on**: each is a row on the tenant's access chain.
     2. Suspend the tenant (`POST /api/admin/tenants/{id}/suspend`, `cmd/cleat-worker/api_admin_suspend.go:30-60`).
     3. **Export the audit trail** (operator, DSN), in four parts, built on an inventory
        of every audit relation the drop deletes, with 3c per schema and 3d before the `DELETE`:
        - **3a. Inventory what the drop will delete, and bind one export DSN to each schema that holds data.** Use the
          engine database the worker that will serve the `DELETE` uses (same server and database, never a replica), with a
          role that bypasses row-level security, as `cleatctl --db` already requires (`cmd/cleatctl/main.go:65-68`): a role
          subject to it reads zero of the tenant's rows whatever is there.
          *PostgreSQL inventory*, the drop's own registry read the way `admin.drop_tenant` reads it (`024_…:172-199`):

              SELECT schema_name, table_name FROM admin.plugin_tables
               WHERE tenant_scoped AND table_name IN ('audit_events', 'audit_chain_heads')
                 AND to_regclass(format('%I.%I', schema_name, table_name)) IS NOT NULL
               ORDER BY schema_name, table_name

          and, for every schema it names, `SELECT stream, count(*) AS events, count(*) - count(seq) AS unchained FROM
          <schema>.audit_events WHERE tenant_id = '<id>' GROUP BY stream` (per stream, for 3c's
          reconciliation, with `unchained`, the rows with no `seq`, for 3c's unchained stop) and `SELECT stream, seq, hash FROM
          <schema>.audit_chain_heads WHERE tenant_id = '<id>'`. *SQL Server inventory*, from
          the universe the procedure deletes from (every table with a `tenant_id` column, `026_…:325-337`), with the
          cursor's own column predicate, so a table of an audit name that has no `tenant_id` column, which
          the drop does not delete from and the per-schema reads below could not query, is not listed: `SELECT s.name,
          t.name FROM sys.tables t JOIN sys.schemas s ON s.schema_id = t.schema_id WHERE t.name IN (N'audit_events',
          N'audit_chain_heads') AND EXISTS (SELECT 1 FROM sys.columns c WHERE c.object_id = t.object_id AND c.name =
          N'tenant_id') ORDER BY s.name, t.name`, and the same two reads per schema, schema-qualified. A schema
          **holds data** when either read returns a row of the tenant. Record every query and its output.
          **Known-positive, once per inventory:** the suspend (step 2) notes the tenant (`api_admin_suspend.go:69`), so once
          3c's wait has passed, the tenant's `count(*)` in the worker's own schema is at least 1. A zero there, with the
          tables present, means the role reads through row-level security, the DSN reaches another database, or the
          suspend's row was never appended: the inventory is not evidence until that is explained, and the operator stops
          (a stop is safe). 3a's counts are therefore taken, or taken again, after 3c's wait; 3d's run is the one this
          known-positive is read on.
          Note which schema the drop's own head question names, `SELECT schema_name FROM admin.plugin_tables WHERE
          table_name = 'audit_chain_heads' AND tenant_scoped AND to_regclass(…) IS NOT NULL ORDER BY schema_name LIMIT 1`
          (`auth/tenant_drop.go:366-370`) on PostgreSQL; on SQL Server, `SCHEMA_NAME()` over the worker's DSN, the default
          schema through which the drop's `OBJECT_ID` resolves (`:387-391`). That schema, called the **first registered**
          schema below on both dialects, is the only one whose chain ends the drop's reply and tombstone carry. It decides
          nothing about the others, which the drop deletes too (facts above).
          **Then bind an export DSN to each schema that holds data.** On PostgreSQL it is the engine DSN with
          `search_path=<that schema>` added, which for the worker's own schema is `search_path=<the worker's --schema>`:
          the worker adds the same to its own DSN (`cmd/cleat-worker/main.go:1117-1122`), and `cleatctl` does not
          (`cmd/cleatctl/main.go:111`), so without it the export's unqualified read misses a non-`public` schema and the
          check below is `NULL`. Over **that same DSN**, run `SHOW search_path` (the presence check: its first entry must
          be the schema) and `SELECT to_regclass('audit_chain_heads') = to_regclass(format('%I.audit_chain_heads',
          '<that schema>')), to_regclass('audit_events') = to_regclass(format('%I.audit_events', '<that schema>'))`,
          both of which must be `true`. The export reads **both** tables unqualified (`export.go:155-157`, `:255-266`),
          so each one it reads must be the one the drop deletes in that schema (the `audit_events` half is
          checked as well as the heads). A
          mismatch caused by a DSN without `search_path` is fixed by adding it; any other mismatch stops here. On SQL
          Server there is no `search_path`: `OBJECT_ID(N'audit_chain_heads', N'U')`, the drop's check, and the export's
          unqualified read both resolve a one-part name through the connecting user's **default schema**. Run `SELECT
          DB_NAME(), SCHEMA_NAME(), OBJECT_ID(N'audit_chain_heads', N'U'), OBJECT_ID(N'audit_events', N'U')` over
          the export DSN, and compare the last two with `OBJECT_ID(QUOTENAME(N'<that schema>') + N'.audit_chain_heads',
          N'U')` and the same for `audit_events`. Both must be equal, and `SCHEMA_NAME()` must be the
          schema being exported, and for the worker's own schema it must equal the worker login's default schema (the
          same query over the worker's DSN). Exporting any other schema needs a login whose user has that default schema
          (`ALTER USER … WITH DEFAULT_SCHEMA = …`, a DBA step). Whether `cleatctl`'s `--db` accepts `search_path=` end to
          end, and the SQL Server default-schema route end to end, are UNMEASURED; `SHOW search_path` and
          `SCHEMA_NAME()` are what catch either failing.
        - **3b. Nothing to lose: decided by the inventory, never by the first schema.** Only if the inventory names no
          relation, or no schema holds data, is there no trail of this tenant for the drop to delete. Record the inventory
          and its output; **the stop rule does not apply**; do 3d and step 4, whose reply must then carry **neither**
          chain. The first schema's head question returning no row is **not** this test: a second registered schema can
          hold the tenant's rows while the first has none, and the drop deletes them. Do not infer it from the export's
          stderr either (facts above).
        - **3c. Export each schema that holds data, and repeat until its heads stop moving.** After the suspend, make
          **no** request that names the tenant (the routes in the facts above), and wait at least `audit_retry_deadline_ms`
          plus `audit_enqueue_wait_ms` (defaults one minute and one second; the worker logs both at start,
          `plugins/auditlog/background.go:30-32`) after the last such request, the suspend included. Then, for **each**
          schema that holds data, over its own bound DSN, run `cleatctl audit export --tenant <id> --out <schema>-1.jsonl`
          with no `--from`, `--to`, `--stream` or `--cursor`. **Stop if any exits non-zero, or if a file lacks a
          `checkpoint` line for either stream** (`audit_export.go:44-47`), unless the owner has accepted **that schema's**
          loss for this drop (D-E): the inventory showed data there, so an `INCOMPLETE` is a failure, never "nothing to
          lose". A schema holding the tenant's `audit_events` rows with no `audit_chain_heads` table cannot be exported by
          this command, which reads the head first (`export.go:155-165`): the same stop. Wait the same interval and export
          each schema again to `<schema>-2.jsonl`. If both checkpoints equal the first file's in `head_seq` **and**
          `head_hash`, and carry this tenant's id, keep the second file. **Then reconcile it with the table**: in each schema, each stream's checkpoint `events` must equal 3a's `count(*)` for that stream, read after the
          second export, and 3a's per-stream counts may name no stream other than `access` and `domain`. A difference means
          the table holds a row this export does not, for example a chained row above the head row (facts above), and the
          drop would delete it while every head agrees. That is a **stop**, unless the owner accepts that schema's loss for
          this drop (D-E). Equal heads are not evidence that the export holds every row; equal heads, equal counts **and**
          a kept file that verifies are evidence that the export holds every row **of the authenticated chain**, and no
          more (the next sentence and D-E give the residual): split each kept file per chain and run the reference verifier on
          each with `--require-full`, as *Dispose of it* below says (without `--expect-unchained 0`: a pre-drop chain
          may hold unchained rows, and the next sentence decides them). Without it, an export taken while a substitute with the
          same heads and counts held the name, and restored before 3d, agrees with the table on every number and holds
          other rows; S5k's locked heads then bind nothing to the file. A file that does not verify is a stop.
          **What this does not establish.** A stored row edited in place keeps its stored hash and the head, so valid
          copies can supply both exports while the original, with the edited contents, returns before the checked
          drop; the drop then commits and erases contents that no retained file holds (D-E; S5k's "What S5k does not
          do"). Where the stored contents themselves must survive, **do not drop**: keep the database, or a verified
          backup that contains them.
          **Unchained rows are a stop unless their loss is accepted.** A row with no `seq` is covered by no
          hash, so neither the verifier nor any head binds it: an export binds it by count alone, and a substitute with
          the same chained rows and the same number of other unchained rows, read by both exports and restored before 3d,
          passes every check above while the drop deletes the original's. So if 3a's `unchained` (re-read after the second
          export) or either kept checkpoint's `unchained` (`export.go:118`) is above 0 for any stream, the drop does not
          go ahead unless the owner has accepted, **for this drop**, the loss of that schema's unchained rows, with their
          count, recorded with the drop (D-E). That acceptance is not implied by an acceptance of later appends' loss: it
          names rows that exist now. Until S5k this is the operator's stop alone (a pre-S5k worker cannot refuse it,
          UNMEASURED); from S5k, `drop-checked` refuses `409 audit_unchained` unless the expectation carries the
          acceptance (S5k (3), (5), (k15)). If any head
          moved between the two exports, something is still writing: the newest events in it name the method, path and
          user; stop that writer and repeat. **Never send the `DELETE` while two consecutive exports of any schema
          disagree.** A stop is safe: the tenant stays suspended, and resuming is the admin's plain `/resume`. The export
          follows the **last** suspend: if the operator resumes to let a run settle (the "resume the tenant … and suspend
          again"), 3a-3d are done again after re-suspending.
        - **3d. Re-inventory immediately before the `DELETE`.** Run 3a's inventory again over the same DSN. It must name
          the same schemas holding data, each schema's heads must equal its kept export's checkpoints, and each
          stream's count must equal its kept export's `events` and its `unchained` the checkpoint's `unchained`. A new schema holding data, a moved head or a changed
          count sends the operator back to 3c. These values are what S5k's `X-Audit-Expect` header carries. Then the *Quiescence* rule below decides which
          path the `DELETE` takes.
     4. `DELETE /api/admin/tenants/{id}` with `X-Confirm` (`cmd/cleat-worker/api_admin_drop.go:54-122`), with no request naming the tenant in between (or, on the full-stop path,
        the break-glass below). **Then compare, per stream** (`audit_chain` with the `access` checkpoint,
        `audit_domain_chain` with `domain`), the reply's `{seq, hash}` with the kept export **of the first registered
        schema** (3a):
        - **covered through the sampled head**: equal `seq` and equal `hash`. The export holds the retained chain from its
          floor (`floor_seq`) to the head the drop sampled. Whether a record was appended after that sample and deleted is
          the *Quiescence* question below, which this comparison cannot answer.
        - **no chain**: the reply's chain absent and the checkpoint's `head_seq` 0 with an all-zero `head_hash`; or, after
          3b, both chains absent.
        - **lost range**: the reply's `seq` above `head_seq`. Records `head_seq+1` to `seq` were written after the kept
          export and are deleted; nothing can recover them. The tombstone's chain end, read again by repeating the
          `DELETE` (`already_dropped`), is the only anchor: it proves where the chain ended and that the range existed,
          not what it held. The operator reports the range to the owner (D-E). With 3c and 3d done, this means a writer the
          operator did not stop, or one whose row was still queued past the wait.
        - **unverified coverage**: anything else. Equal `seq` with a different `hash`, a reply `seq` below `head_seq`, a
          reply chain absent where the export had a head, a reply chain present where the export (or 3b) had none, or a
          checkpoint `tenant_id` other than this tenant. The export cannot be shown to be of the chain the drop deleted (a
          different database, schema or tenant incarnation). It is kept and is **not** reported as covering the drop.
        The reply says nothing about **any other schema**: its coverage rests on its own agreeing exports (3c), 3d, and
        the same quiescence. (Once S5k ships, `drop-checked`'s reply's `audit_chains` lists every schema's chain ends, and each is
        compared with that schema's kept export in the same four outcomes.) **Then re-inventory after the drop, twice**
       : 3a's reads after 3c's wait, and again after the same wait. Both must show no row of the tenant in
        every schema. A row there is a **post-drop chain**: an append that was blocked or still queued when the drop
        committed re-creates the chain under the dropped id and writes there (`chain_store.go:270-277`; read from the
        code, UNMEASURED end to end). The drop did not delete it, and it holds the dropped tenant's request metadata
        (paths, users, addresses), which the drop was meant to erase. **Dispose of it**:
        - **Export first**, as in 3c: two agreeing exports per schema holding it, reconciled with the counts. **Keep
          three things with them.**
          *The reservation record*: the drop's own reply's `dropped_at` (every worker's reply carries it,
          `cmd/cleat-worker/wire_core.go:409`, written to the microsecond at `api_admin_drop.go:110`) and, from an S5k
          worker, its `incarnation` (S5k (6)). It names the tombstone this chain was found under, and it is taken from the
          reply the operator kept in step 4, never from a later read: after a release, a reuse and a second drop, the same
          id's tombstone is another incarnation's. If that reply is lost, an S5k drop's is read again by repeating the
          same `drop-checked` request with the incarnation `drop-plan` reported, which answers `already_dropped` only for
          that incarnation's tombstone (S5k). A pre-S5k drop's cannot be re-established, so the disposal is not run: a
          stop, in which the chain stays, and after S5t its rows keep the id reserved (`409 audit_rows_remain`).
          *The identity record*: each disposed relation's id, over the same bound DSN, immediately before the first export
          and immediately after the second: on PostgreSQL `SELECT to_regclass(format('%I.audit_events',
          '<schema>'))::oid, to_regclass(format('%I.audit_chain_heads', '<schema>'))::oid`; on SQL Server `SELECT
          OBJECT_ID(QUOTENAME(N'<schema>') + N'.audit_events', N'U'), OBJECT_ID(QUOTENAME(N'<schema>') +
          N'.audit_chain_heads', N'U')`. The two reads must be equal and not `NULL`, or the exports are repeated. **They
          bracket the exports and do not bind them**: the exports run in their own sessions, so a swap made
          after the first read and reversed before the second leaves both reads equal while both exports read the
          substitute. The identity record binds the disposal's own statements to one relation per name, nothing more.
          *The verified files*: what binds the exports is their content. Split each kept file at its first `checkpoint`
          line into one file per chain (the verifier reads one chain per file, `cmd/cleatctl/audit_export.go:36-38`) and
          run `python3 -I plugins/auditlog/testdata/audit_chain_reference.py verify-export --require-full
          --expect-unchained 0 < <file>` on each, from a checkout of the release the fleet runs. Each must exit 0: every
          chained event hashes to its own `hash` from its own fields and `prev_hash`, consecutive ones link, and a full
          export starts after `floor_seq` linking to `floor_hash` and ends at `head_seq` with `head_hash`
          (`audit_chain_reference.py:197-216`). A row's hash covers the tenant, its `seq`, its event id, its timestamp
          and every recorded field (`plugins/auditlog/chain.go:103-137`), so a verified file's rows are the only rows that
          chain to its checkpoint's head; a head read under the disposal's lock that equals the checkpoint therefore binds
          the file to the rows that lock reached. A chain whose checkpoint has `head_seq` 0 and `events` 0 has nothing to
          verify. Exit 1 (a break), exit 2 (could not establish it), or any unchained row (covered by no hash, so a count
          binds nothing) is a **stop** with `disposal_content`, `phase: verify`, unless the owner accepts that schema's
          loss (D-E). The verifier is a file in the tree, not a shipped command; the plugin's own tests run it against
          real exports (`plugins/auditlog/chain_export_test.go:343-352`), and its use here end to end is UNMEASURED.
          **What the files do not bind**: the rows the disposal deletes. A verified file and an equal locked
          head show that the file holds the rows that chain to that head; they do not show that the rows in the table
          still hold those contents. An original row edited in place with its `row_hash` and head left alone, hidden from
          both exports by a valid copy swapped in around them and restored before the identity record's second read,
          passes the verifier, the identity record, the reservation and the heads. So the events `DELETE` below is
          itself compared with the files, under the transaction, before `COMMIT`.
        - **Then delete it, bound to all three**, over that schema's bound export DSN, as the role 3a uses, in **one
          transaction**. First lock the reservation and **check it before any audit statement**, with a read that is schema-aware, because `admin.tenant_tombstones.incarnation` is added by S5k's
          migration and a fleet before S5k has no such column. Three statements: (i-1) `SELECT dropped_at FROM
          admin.tenant_tombstones WHERE dropped_tenant_id = '<id>' FOR UPDATE` (on SQL Server `WITH (UPDLOCK,
          HOLDLOCK)`), which is valid on either schema; (i-2) whether the column exists: PostgreSQL `SELECT count(*) FROM
          information_schema.columns WHERE table_schema = 'admin' AND table_name = 'tenant_tombstones' AND column_name =
          'incarnation'`, SQL Server `SELECT COL_LENGTH(N'admin.tenant_tombstones', N'incarnation')` (`NULL` when absent);
          (i-3) only where it exists, `SELECT incarnation FROM admin.tenant_tombstones WHERE dropped_tenant_id = '<id>'`.
          The column cannot appear between (i-1) and `COMMIT`: adding one takes a lock that waits for (i-1)'s
          (PostgreSQL `ACCESS EXCLUSIVE` against the row lock's `ROW SHARE`; SQL Server `Sch-M` against any lock; vendor
          behaviour, UNMEASURED). PostgreSQL requires `UPDATE` privilege for `FOR UPDATE` (vendor documentation,
          UNMEASURED), which `cleat_app` does not hold here
          (`migrations/postgres/011_a_tombstone_cannot_be_rewritten.sql:36`); so the disposal never runs as the runtime
          role, and the role 3a uses must hold it (the tables' owner does; a role that only bypasses row-level security
          may not, and then (i-1) fails with a permission error, a stop that deletes nothing). No row → roll back: the reservation is gone, so the id may already belong to a new tenant whose rows these
          are. Then compare, by **two arms**, each of which can refuse alone: the **`dropped_at` arm**, always; the
          **`incarnation` arm**, where the column exists, `incarnation IS NOT DISTINCT FROM` the record's (a record from a
          pre-S5k reply carries none, so it requires a NULL one and refuses every S5k tombstone; on SQL Server
          `(incarnation = @i OR (incarnation IS NULL AND @i IS NULL))`). Where the column does not exist, a record that
          carries an incarnation names a drop this database cannot have recorded, and refuses; one that carries none is
          compared by `dropped_at` alone. Any refusal → **`ROLLBACK`**, `disposal_reservation`: the tombstone is another
          drop's, written after a release, a reuse and a second drop of the id, and the rows under it may be the new
          incarnation's. **Before S5k, and for every pre-S5k tombstone after it, the `dropped_at` arm is the reservation check's only
          arm that can refuse**, because the `incarnation` arm compares NULL with NULL there. `dropped_at` compares
          equal on PostgreSQL (`timestamptz` holds microseconds) and within the reply's microsecond on SQL Server,
          `dropped_at >= @r AND dropped_at < DATEADD(microsecond, 1, @r)`, because the column holds 100 ns
          (`migrations/mssql/007_a_dropped_tenant_leaves_a_tombstone.sql:19-20`) and the reply truncates. Two drops of one
          id differ in `dropped_at` unless the database clock stepped back between them; then the `incarnation` arm
          refuses on an S5k tombstone, and the content checks below refuse in any case, since another incarnation's chain
          does not hash to this export's head.
          *Break-glass*: it writes no tombstone, so there is no reservation to
          lock or record. Its continuity is **the hold**: the disposal runs only under the hold its exports were taken
          under, with the hold's start recorded beside the files. If the hold was lifted at any point since the first
          export, the records are void, and the procedure starts again from the re-inventory under a new hold. The
          tombstone lock is replaced in the same transaction by `SELECT tenant_id FROM admin.tenants WHERE tenant_id =
          '<id>' FOR UPDATE` and `SELECT dropped_tenant_id FROM admin.tenant_tombstones WHERE dropped_tenant_id = '<id>'`,
          both of which must return no row: a tombstone there means a drop ran since the break-glass, so the hold did not
          stand.
          Then, for each schema in the record, in name order, run three statements, each **schema-qualified** with the
          schema written as the record reads it (`format('%I', …)` on PostgreSQL, `QUOTENAME` on SQL Server; the worker restricts `--plugin-db`'s schema to a lowercase unquoted name,
          `cmd/cleat-worker/plugin_db.go:36-37`, so the two agree there, and quoting keeps them agreeing elsewhere), each
          **checked against the identity record** and then against the files before the next:
          - **Lock the chain's head rows**, reading what the checkpoint carries (`SELECT stream, seq, hash, floor_seq,
            floor_hash FROM <schema>.audit_chain_heads WHERE tenant_id = '<id>' FOR UPDATE`; on SQL Server `WITH
            (UPDLOCK, HOLDLOCK)`), so a waiting append cannot interleave, and roll back with `disposal_content`, `phase:
            heads`, unless each stream's row equals its verified file's `head_seq`, `head_hash`, `floor_seq` and
            `floor_hash` (a stream with no row: a checkpoint with `head_seq` 0 and `events` 0).
          - **The bound events `DELETE`.** The `DELETE` returns what it deleted, in the export's
            own terms: PostgreSQL `DELETE FROM <schema>.audit_events WHERE tenant_id = '<id>' RETURNING
            json_build_object('id', id, 'stream', stream, 'seq', seq, 'micros', (EXTRACT(EPOCH FROM timestamp) *
            1000000)::bigint, 'method', method, 'path', path, 'status_code', status_code, 'user_id', user_id,
            'ip_address', ip_address, 'user_agent', user_agent, 'duration_ms', duration_ms, 'metadata', metadata::text,
            'prev_hash', prev_hash, 'row_hash', row_hash)`, written by psql's `\g <schema>-deleted.jsonl` under `\pset
            format unaligned` and `\pset tuples_only on`; SQL Server the same list through `OUTPUT deleted.…` into
            `#disposal_deleted`, the microseconds by the export's own expression (`DATEDIFF_BIG(MICROSECOND, …)`,
            `plugins/auditlog/chain_store.go:183-191`, which `export.go:255` uses), then one JSON object per row
            (`SELECT (SELECT d.* FOR JSON PATH, WITHOUT_ARRAY_WRAPPER, INCLUDE_NULL_VALUES) FROM #disposal_deleted AS d`)
            written by sqlcmd's `:out` with `-y 0` (sqlcmd's rendering of long values is vendor behaviour, UNMEASURED; a
            file the comparer cannot read is its exit 2). Then, **from the same session, so the transaction stays open**
            (`\!` in psql, `:!!` in sqlcmd), run `python3 -I plugins/auditlog/testdata/audit_chain_reference.py
            compare-deleted --tenant <id> --deleted <schema>-deleted.jsonl --kept access=<access file> --kept
            domain=<domain file>` (the subcommand shipped with S5t, `27b96049a`, in `v0.8.0`). It exits 0 only if **every deleted row** has a `seq`;
            **hashes, from its own fields and `prev_hash`, to its own stored `row_hash`** (the script's `row_hash`,
            `audit_chain_reference.py:129-135`, the one `verify-export` uses, with the timestamp rendered from
            `micros`); and the deleted rows' `(stream, id, row_hash)` set **equals** the kept files' `(stream, id,
            hash)` set, per stream, every hash lower-cased and trimmed as the export renders it (`export.go:342-347`).
            A verified file's every event hashes from its own fields, so two equal hashes for one
            id mean the deleted row's hashed fields are the file's, field for field (a SHA-256 collision aside). Exit 1
            names the first deleted row or file event that fails; exit 2 says it could not read an input. Either →
            **`ROLLBACK`**, `disposal_content`, `phase: rows`. On exit 0, and only then, it prints one line on stdout,
            `compare-deleted: ok <n> rows (access=<a> domain=<d>)` (counts keyed on the `--kept` stream names, `domain=0`
            printed when that stream had no deleted row; `plugins/auditlog/testdata/audit_chain_reference.py`,
            `TestCompareDeletedAgainstRealExport`), which is what the operator reads at the checkpoint below:
            `\!` and `:!!` print no exit status, so a bare exit code is not visible in the session.
            **No script gates the commit.** `\!` and `:!!` run the comparer but neither stops a script when it fails (psql's `\!`
            does not abort the script, and sqlcmd cannot branch on `:!!`), and the comparer is only one of the checks:
            the PostgreSQL lock-diffs, the SQL Server `OBJECT_ID` comparisons and the head-row comparison are queries
            whose results a script does not read. A script gate that tested the comparer alone would commit a disposal
            whose relation identity check had refused, so **no script may issue the `COMMIT`**. The procedure runs in an
            interactive session, and the `COMMIT` is typed once by the operator, at **the commit checkpoint** after the
            last schema (below), not here and not per schema; on SQL Server the session runs with `sqlcmd -b` and
            `SET XACT_ABORT ON`, so an error ends the batch rather than letting the session run on. The statements may be
            loaded into the open session from a file (`\i`, `:r`) so long as the file holds no `COMMIT`; a client run
            with a script as its whole input ends the session, and an open transaction ends with it, rolled back
            (UNMEASURED per client). Closing the deleted-rows file before the comparer reads it, on
            sqlcmd, is `:out STDOUT`.
          - `DELETE FROM <schema>.audit_chain_heads WHERE tenant_id = '<id>'`. Then the identity check below, then the next schema; the `COMMIT` is the checkpoint after the last one.
          - *The identity check on PostgreSQL*: run 5a (vi)'s lock query once after the reservation lock, and again after
            each of these statements. Each statement must add exactly (the recorded oid for the name it uses, its mode):
            `RowShareLock` for the head lock, `RowExclusiveLock` for each `DELETE`, the
            last on the heads oid. No statement repeats a mode on a name, so each adds its own pair, as in S5k (1a). One
            that adds another oid, or nothing, reached a relation other than the recorded one: **`ROLLBACK`**, and record
            `disposal_identity` with the name, the recorded oid and what was added. The head lock is the first bound
            statement, so a substitute is reported naming `audit_chain_heads`.
          - *The identity check on SQL Server*: the head lock and then S5k (3)'s pin on `<schema>.audit_events` come
            first; from then each name stays on the object it reached until `COMMIT` (S5k (1a)). Then the two
            `OBJECT_ID` reads above, `audit_events` first, must equal the record, or **`ROLLBACK`** with
            `disposal_identity`, naming `audit_events` for a substitute of both. Only then are the head rows compared with
            the files, and then the two `DELETE`s run, the first bound as above.
          **The commit checkpoint** (one, after the loop over every schema in the record; the operator types the `COMMIT` here and
          at no other point). The operator types `COMMIT` only if **every** one of these holds, for **every** schema, the last
          included: the reservation record matched; every identity check returned exactly what it must, including the last one
          (the lock-diff after the heads `DELETE` on PostgreSQL; the two `OBJECT_ID` reads on SQL Server, repeated once more
          after the heads `DELETE`); every stream's head row equalled its file; both `DELETE`s completed without error in
          that schema; and the operator **saw the comparer's success line** for that schema,
          `compare-deleted: ok <n> rows (access=<a> domain=<d>)`, with `<a>` and `<d>` each equal to that stream's kept file's
          `events` and `<n>` their sum (the bound `DELETE` is by tenant and reaches every stream, and the comparer is given both
          kept files). A schema with no success line, a different count, an exit-code echo alone, or a check that did not
          complete or that completed and refused, is `ROLLBACK`: one schema's pass is not another's, and nothing earlier in
          the loop may be committed without the later ones. Why a printed line and not an exit status: psql's `\!` and
          sqlcmd's `:!!` print none, so the line is the one thing in the session that says the comparer ran to its end and
          agreed; whether either client shows the child's standard output in the session at all is UNMEASURED here, as `-y 0`'s
          rendering is, so an operator whose client shows no such line has no commit and types `ROLLBACK`. The exit code read
          another way (psql's `\echo :SHELL_EXIT_CODE` after the `\!`; which psql versions have it is UNMEASURED) is a
          diagnostic for why the line is missing, never a substitute for it. This one checkpoint also
          refuses what the re-count was for: a row with no `seq`, a row in any stream other than the two files' (the
          `DELETE` is by tenant, so it reaches every stream), and a count other than the file's `events`.
          **Each record closes one hole.** The identity record keeps the
          statements on one relation per name, so a substitute swapped in before or during the transaction is not what
          the reads check and the `DELETE`s reach. The verified files and the locked heads bind the exported rows to that
          relation's chain, so a substitute that the exports read, swapped in after the identity record's first read and
          back before its second, is refused: a same-count chain of other events fails the head comparison, and a copy
          with a forged row fails the verifier. The bound `DELETE` binds the deleted rows to the files: an original row
          edited in place, which the exports never read, does not hash to its own `row_hash`, and any row the files do
          not hold is outside their set. A check that compared only counts would delete events no export
          holds in the first two cases, and one that compared only heads would in the third. The reservation record keeps the disposal on the drop
          it was exported under: a disposal delayed across a release, a reuse and a second drop of the id refuses before
          it reads an audit row. Without any one of them, events are deleted though no export holds them, and nothing
          afterwards recovers them, a release's refusal included (S5t's (t3) and (t5) are the cases). **The disposal
          needs `compare-deleted`, which S5t added (`27b96049a`, in `v0.8.0`)**: run `verify-export` from a checkout of the release the fleet runs,
          and `compare-deleted` from a checkout that prints its success line (below), which reads only the deleted-rows file and the
          kept files' event lines (`id`, `hash`), whose fields are unchanged since the export was added
          (`git show c4304a51:plugins/auditlog/export.go`, lines 64-79, READ). **The checkpoint needs the success line, and `v0.8.0`'s
          comparer does not print one** (it prints nothing on exit 0; `git show v0.8.0:plugins/auditlog/testdata/audit_chain_reference.py`,
          READ): run it from the first release after `v0.8.0` (none exists as of this edit), or, until then, from a `develop` checkout
          where `grep -n 'compare-deleted: ok' plugins/auditlog/testdata/audit_chain_reference.py` prints a line. Until a comparer that prints it is available, a post-drop
          chain is kept, not disposed, and the id is not reused (*The reservation*). **The disposal never deletes the tombstone**
         : the reservation is released only through the tombstone route (*The reservation*).
        - **Repeating the HTTP `DELETE` does not do this:** it answers `already_dropped` from the tombstone before it
          deletes anything (`auth/tenant_drop.go:185-198`).
        - **Then re-inventory twice more**, the same wait apart.

        On the held full-stop path, nothing of the held set can write, so no post-drop chain can appear while the hold
        stands, and the hold is lifted only after these reads (*Quiescence*). On the HTTP path, a queued append can still
        arrive after both reads, because the queue's lag before an event's first append is not bounded by a configured
        time (facts above). That residual is stated with the drop, and the same disposal applies if a row appears.

        **The reservation.** The tombstone reserves the id: while it exists,
        the id cannot be provisioned again (`api_admin_drop.go:31-33`). Two empty re-inventories do **not** show that no
        append of the dropped tenant is still queued: an event queued before the drop can arrive after both, and once the
        id belongs to a new tenant the writer creates or locks the head by id and stream (`chain_store.go:267-291`,
        `:309-315`) and appends it to the **new** tenant's chain, where a disposal by id would then delete the new
        tenant's rows too. So:
        - **No drop procedure removes the tombstone, and the recommendation is never to reuse a dropped id.** Reuse is
          never needed under Q1's provisioning key: the app generates a random `tenant_id` per org creation, persists it
          on the org record before its first request and never derives it from the org id (the *Stable tenant id* paragraph;
          idempotency is by `tenant_id`, `auth/tenant_provision.go:394-412`, and backendkit requires it,
          `cleat/backendkit/provisioner.go:179-182`), so an org re-created after a drop is a new creation with a new id.
          **What exempts a request is its route, never a header it carries**. A `drop-checked` request
          cannot reach a reused id on any worker: an S5k worker compares its incarnation (`409 incarnation_moved`), and a
          worker without S5k cannot run it at all (S5k, a reason-less `404` or a `403`). A plain `DELETE` can, on every
          worker, whatever it carries: a worker without S5k serves it on method, path and `X-Confirm` alone
          (`cmd/cleat-worker/api_admin_drop.go:54-83`), and the store locks and authorizes by id
          (`auth/tenant_drop.go:185-215`). So a release also needs **every plain `DELETE` ever sent for the id
          accounted for**: each sender (a script, `curl`, an app on S5a's `AcceptAuditLoss()`) has exited, or its call
          has returned with its context ended, and, where a proxy sits between, that proxy's request timeout has passed
          since. One the operator cannot account for keeps the reservation. **This holds whatever route dropped I1**
         : a plain `DELETE` sent for the id (a script, `AcceptAuditLoss()` alone) that stalled in a proxy
          while the operator completed I1's drop through `drop-checked` is still delivered after I2 reuses the id, and
          deletes I2 by id on any worker. Only an id for which **no plain `DELETE` was ever sent** needs none of this
          accounting.
        - **The reservation is released only when every process that ran before the drop committed has exited.** A
          queued event lives in its process's memory (facts above), so that, and nothing weaker, shows none is left. It
          is shown by a held full stop (*Quiescence*) that **began after the drop committed**: every process of the
          held set stopped gracefully, its shutdown log read for `AUDIT EVENT LOST` (an event its drain could not
          write), the hold shown by a refused connection. Under that hold, run the re-inventory once (nothing can
          write), dispose of any row it finds with the bound disposal above, and lift the hold. **The reservation is then
          released through the tombstone route, never by a statement of the disposal** (releasing it in the disposal's own
          transaction was rejected, because that is outside the route's guard). Immediately before the call, run
          3a's inventory once more over the same DSNs; it must read no row of the id in any schema, or the call is not
          made. (A version of this read that carried "each relation's identity" compared it with nothing. This
          read runs in its own session before the route's, so it binds nothing: a swap made and reversed around it is not
          seen. After S5t the route's own transaction is the check; on a pre-S5t fleet, whose route checks no audit row,
          this read and the full stop are all there is, and it is the exit rule, not this read, that makes the release
          safe there.) The route's transaction is the last check (S5t (1)-(5): its bound reads,
          and on SQL Server the re-inventory (4a)), and its reply carries the tombstone's chain ends
          (`auth/tenant_tombstone_delete.go:40-50`), which the operator records. A process started after the hold holds
          no event of the dropped tenant. A tenant that had no audit rows still needs the full stop, because a queued
          event is exactly what a re-inventory cannot see.
        - **A stop that only disconnects is not enough.** A process that is still running when the hold is lifted
          retries a queued event and appends it (facts above), so the platform's record that each process **exited**
          is the evidence, beside each one's shutdown log line. Where it cannot be shown, the reservation stays. Reuse
          has no acceptance path, because it is never needed.
        - **The tombstone route is the only way to release, once such a full stop has ended**: every
          process then
          running started after the drop, so none holds an event of it, and the route is called on that fleet after
          the re-inventory. S5t (`27b96049a`, in `v0.8.0`) made the call safe against rows already written. Before it, the route
          checked no audit row. Now `DeleteTombstone` takes the tombstone row (deleting it first, which a
          refusal rolls back; `auth/tenant_tombstone_delete.go:78`), then locks the id's heads
          in every registered audit schema, and refuses `409 audit_rows_remain` while any row of the id remains; and a
          disposal that holds the row's lock makes it wait. That stops a release from passing a row that is already
          written. It cannot see a queued one, which is why the exit rule above comes first. The break-glass writes no
          tombstone at all (*Quiescence*), so after it nothing reserves the id, and only the exit rule protects a reuse.

     **Quiescence: what equal heads prove, and what they do not.**

     **Equal heads show coverage through the sampled head, not that nothing was lost.** The drop reads each chain head
     without a lock and deletes later in the same transaction (`auth/tenant_drop.go:218-227`, `:377-379`; the writer **[Narrowed, READ 2026-12-27: only the plain `DELETE` (no audit expectation) reads the heads unlocked (`auth/tenant_drop.go:254-264`); the checked branch locks them (`:555`, `internal/tenantdrop/audit_heads.go:20-32`).]**
     locks the head itself, `plugins/auditlog/chain_store.go:212-217`, `:309-315`). An append already queued in a
     worker, or sent by a writer the operator did not stop, can commit after the drop's read and before its `DELETE`:
     the row is deleted, while the tombstone, the reply and the kept export all show the earlier head, and step 4 reads
     *covered through the sampled head*. Steps 3c and 3d narrow that window. They do not close it, because nothing the
     operator can read in the database shows that no append is queued in a running worker (the queue's lag is
     UNMEASURED, facts above). So:
     - **The preservation path needs writer quiescence that is HELD, not sampled, from before the final exports
       until after the post-drop re-inventory**. A session list is a sample: a supervisor, orchestrator
       or script can restart a worker between two samples, and the worker can append and disconnect before the next
       one, while the break-glass reports no chain end that would show it (`cmd/cleatctl/droptenant.go:308-314`). Until
       S5k, this required the **held full-stop path**. Since S5k, only `drop-checked` with
       `X-Audit-Expect` provides a preservation path without a full stop. The full-stop path runs in this order:
       1. *Who can write, and who is held*. Take the schemas from 3a's registry query alone (its counts
          and known-positive come in step 6, which repeats all of 3a). The **candidates** are every login that can
          write either audit table by any route. On PostgreSQL:

              WITH w AS (SELECT oid FROM pg_roles
                          WHERE has_table_privilege(oid, '<schema>.audit_events', 'INSERT')
                             OR has_table_privilege(oid, '<schema>.audit_chain_heads', 'INSERT,UPDATE'))
              SELECT l.rolname FROM pg_roles l
               WHERE l.rolcanlogin
                 AND (l.rolsuper OR EXISTS (SELECT 1 FROM w WHERE pg_has_role(l.oid, w.oid, 'MEMBER')))

          `MEMBER` counts a login that reaches a writer only by `SET ROLE`, which `has_table_privilege` on the login
          misses (facts above), and `w` includes non-login roles, so the membership is asked of them. Then list each
          `SECURITY DEFINER` function owned by a role in `w` or by a superuser (`pg_proc.prosecdef`) **whose source
          names either table**: `pg_proc.prosrc` matched case-insensitively for `audit_events` or `audit_chain_heads`,
          qualified or not. `pg_depend` cannot answer this, because it records no dependency for a
          plpgsql body. Add every login that may execute one of those (`has_function_privilege`). `EXECUTE` on a
          function is granted to `PUBLIC` by default (the vendor's documentation, UNMEASURED here), so a matching
          function not revoked from `PUBLIC` puts every login in the set, and the hold then cannot be established
          without the cluster-wide lock-out of step 4: the acceptance bullet applies. A definer body that builds its
          statements dynamically (`EXECUTE format(…)`) may name neither table; read it, and if its writes cannot be
          accounted for, or its source cannot be read, the hold is not established. On SQL Server: every login mapped to a user that holds
          `INSERT` on either table directly or through a role (`db_owner`, `db_datawriter` included); every `sysadmin`
          member; every login holding `IMPERSONATE` on such a user or login, or `CONTROL SERVER`; and every login
          that may execute a module that references either table (`sys.sql_expression_dependencies`), since ownership
          chaining needs no `INSERT`. **An application role holding either permission, or a write path the listing
          finds and the operator cannot tie to a login, means the hold cannot be established**: disabling logins does
          not stop it, and the acceptance bullet below applies.
          A candidate is **held** if the configuration history that D-H's co-location evidence already requires shows
          any cleat process (a worker, the operator's `cleatctl`) configured with it, **or** if its use cannot be
          accounted for. A candidate that is a **named administrator login** (a DBA's, a replication or backup
          role) which that history shows no cleat process ever used is **not held**: only cleat processes append audit
          rows (`chain_store.go:227` is the only insert, S5k (3)), and holding an administrator locks out the person
          who lifts the hold. List each such login by name in the drop's record as "not held: administrator, no cleat
          process uses it". Leave the operator's own role out too. If a cleat process logs in as the operator's own
          role, or as one the operator cannot alter, the hold cannot be established: the acceptance bullet applies.
       2. *Known-positive for the session query, with the workers up.* Run the session query over the held set and
          across the whole server. On PostgreSQL: `SELECT pid, usename, datname, application_name, backend_start FROM
          pg_stat_activity WHERE usename = ANY(ARRAY['<role>', …])`. On SQL Server: `SELECT session_id, login_name,
          DB_NAME(database_id), program_name FROM sys.dm_exec_sessions WHERE login_name IN (N'<login>', …)`, with
          **no** `database_id` filter, because a session connected to another database can switch into this one.
          `usename` and `login_name` are the session's login, never the role a session switched to, which is why the
          held set is of logins. The result must list every running worker's sessions, by name. An empty result, or a `NULL` name, while workers
          run means the operator cannot see other sessions, so every later empty result would mean nothing. Stop, and
          either get the privilege or use the acceptance bullet. The privilege comes from the vendors' documentation,
          not the tree, and is UNMEASURED here: on PostgreSQL, `pg_read_all_stats` or superuser; on SQL Server,
          `VIEW SERVER STATE`, or `VIEW SERVER PERFORMANCE STATE` from 2022.
       3. *Graceful stop, then the drain.* Stop every worker, and every other process in the held set, gracefully,
          with automatic restart disabled. Each process drains its audit queue within `shutdown_drain` (10 s by
          default, 25 s at most) and counts what it could not write (facts above). Wait out the drain. Then read each
          process's shutdown log for `AUDIT EVENT LOST` and `AUDIT EVENTS POSSIBLY LOST`, and report only those
          events as lost. Such a loss is a loss of the audit queue, not a deletion by the drop. **The drain itself
          appends, which is why the exports (3c) come after it.**
       4. *The hold.* **Both statements below act on the whole cluster or instance**: a role is global
          to a PostgreSQL cluster and a login to a SQL Server instance, so every database and application that logs in
          as a held role (another cleat deployment, a reporting job, a pooler) is refused too. So first read step 2's
          listing, which spans every database (`datname`; `DB_NAME(database_id)`): a held role's session in another
          database, or one here whose `application_name`/`program_name` is not a cleat process, that belongs to
          another application means **the hold is not established**, and the acceptance bullet applies. There is no
          exception for that application's owner agreeing to the outage: its sessions still use a held
          role, and that is the case that goes to acceptance.
          On PostgreSQL, `ALTER ROLE <role> NOLOGIN` for each role of the held set. That needs
          superuser, or `CREATEROLE` with the right to administer that role (on PostgreSQL 16 and later, `ADMIN
          OPTION` on it). On SQL Server, `ALTER LOGIN [<login>] DISABLE`, which needs `ALTER ANY LOGIN`. Neither
          statement ends a session that is already open. So terminate any session the query in 2 still lists
          (`pg_terminate_backend(pid)`, which needs superuser or `pg_signal_backend` and, with the latter, cannot end a
          superuser's session; `KILL <session_id>`, which needs `ALTER ANY CONNECTION`; facts above), and re-run the
          query until it lists none. A held session the operator cannot end means the hold is not established.
       5. *Known-positive for the hold.* Open a connection with a held role's own DSN (one worker's). It must be
          **refused**: on PostgreSQL, `role "<role>" is not permitted to log in`; on SQL Server, login failure 18470,
          "The account is disabled". Both messages come from the vendors' documentation and are UNMEASURED here. A
          connection that opens means the hold is not in place: stop.
       5a. *The relation fence and the identity check.* The hold stops the
          writers. It does not fix **which relations the break-glass deletes from**: the routine reads
          `admin.plugin_tables` when it runs and deletes from whatever relation each registered **name** then resolves to
          (`EXECUTE format('DELETE FROM %I.%I …')`, `024_…:172-199`, `:193-194`; SQL Server's cursor reads the catalogue,
          `026_…:325-337`). An administrator login that step 1 left unheld, or a migration job, can change what those
          names reach after 3d without appending anything: register a populated schema, create or rename a table into a
          registered name, or **rename a schema**, which rebinds every name in it and, per the PostgreSQL source, updates
          `pg_namespace` without locking any table in it (`RenameSchema`; UNMEASURED here). No lock an operator can hold
          refuses that last change. So on PostgreSQL the break-glass does **not** run through `cleatctl drop-tenant`, which
          calls the routine on its own pooled connection and commits at once (`cmd/cleatctl/droptenant.go:299`). It runs
          **inside one fence session F**, where what it deleted from is read from F's own locks before anything commits.
          The safety rests on (vii), which reads relation identities and no names. The fence, (i)-(iv), keeps the set
          from moving under ordinary churn so that (vii) does not roll back for it, and (v) shows it does. F is opened over
          the break-glass's own `--db` DSN and role: a role that may execute `admin.drop_tenant` (granted to `cleat_app`,
          revoked from `PUBLIC`, `024_…:223-224`) and that bypasses row-level security, as 3a requires. In this order:
          (i) `BEGIN; SELECT set_config('search_path', quote_ident('<schema>'), true); LOCK TABLE admin.plugin_tables IN
          SHARE MODE;` This blocks every registration, `tenant_scoped` flip and removal (they write the table:
          `plugin/migration.go:1171-1173`, `:1199-1200`; `plugins/scheduledbackup/migrations.go:413`). It needs `UPDATE`,
          `DELETE` or `TRUNCATE` on the table (`MAINTAIN` from PostgreSQL 17; vendor documentation, UNMEASURED);
          `cleat_app` holds `UPDATE` and `DELETE` (`001_schema.sql:2995`). **A `42501` here is the expected failure of a
          role without them, not a probe result**: the fence is not established. Use a role that has them, or the
          acceptance bullet.
          (ii) 3a's registry query with each relation's identity and **without** its `IS NOT NULL` filter: `SELECT
          schema_name, table_name, to_regclass(format('%I.%I', schema_name, table_name))::oid FROM admin.plugin_tables
          WHERE tenant_scoped AND table_name IN ('audit_events', 'audit_chain_heads') ORDER BY 1, 2`. Record it as **R0**.
          A row with a `NULL` oid is a registered name without its table, which a create or rename can fill later: the
          fence is not established. (vii) would still refuse such a drop; this check avoids the rollback.
          (iii) `LOCK TABLE <schema>.audit_events, <schema>.audit_chain_heads, … IN ACCESS SHARE MODE`, naming exactly R0's
          relations. This refuses a rename, drop or `SET SCHEMA` **of those relations**, each of which needs `ACCESS
          EXCLUSIVE`, and `LOCK TABLE` without `ONLY` locks their children too.
          (iv) (ii) again, recorded as **R1**. R1 must equal R0 by `(schema, table, oid)` with no `NULL` oid, **and**
          every R1 oid must be among F's own granted locks: `SELECT relation FROM pg_locks WHERE pid = pg_backend_pid() AND
          locktype = 'relation' AND granted AND mode = 'AccessShareLock'`. `LOCK TABLE` resolves a name, not an oid, so
          this is what catches a relation renamed or created into place between (ii) and (iii). On any difference,
          `ROLLBACK` and start again at (i). Then record **R**: R1's oids and every relation that inherits from one,
          because a `DELETE` on a parent deletes from its partitions and children too:

              WITH RECURSIVE d(oid) AS (SELECT unnest('{<R1 oids>}'::oid[])
                UNION SELECT i.inhrelid FROM pg_inherits i JOIN d ON i.inhparent = d.oid)
              SELECT oid, oid::regclass FROM d

          (v) *Known-positive*, from a second session **P** over the same DSN and role, each probe in its own transaction,
          rolled back: `SET LOCAL lock_timeout = '2s'; UPDATE admin.plugin_tables SET tenant_scoped = tenant_scoped WHERE
          false;` and `SET LOCAL lock_timeout = '2s'; LOCK TABLE <an R1 relation> IN ACCESS EXCLUSIVE MODE;` must each fail
          with `55P03` (`lock_not_available`). Only `55P03` passes. A `42501` means P lacks the privilege and measured
          nothing, and a probe that succeeds means the fence is not in place. In either case, `ROLLBACK` F and stop.
          (vi) 3a's counts, heads and known-positive, run **in P**, in one transaction per pass, **each read bound to the
          R1 oid recorded for its name**. The reads are `SELECT stream, count(*) FROM <schema>.audit_events
          WHERE tenant_id = '<id>' GROUP BY 1` and `SELECT stream, seq, hash FROM <schema>.audit_chain_heads WHERE
          tenant_id = '<id>'`. A read resolves its name when it runs, and the name may by then reach another relation (a
          rebound schema, (vii)). A read that returns no row reports no `tableoid`, so checking the reported `tableoid`
          cannot bind an empty read. A statement's relation lock can: it is taken whether or not a row matches, and held
          to the end of the transaction. So before the first read, and after each one, P runs

              SELECT l.relation, l.mode FROM pg_locks l JOIN pg_class c ON c.oid = l.relation
               WHERE l.pid = pg_backend_pid() AND l.locktype = 'relation' AND l.granted
                 AND c.relkind IN ('r', 'p', 'v', 'm', 'f') AND c.relnamespace <> 'pg_catalog'::regnamespace

          The counts and heads run first, one read per name, and 3a's known-positive runs last. The first read of each
          name in a pass must add exactly its name's R1 oid, in `AccessShareLock`, plus only R's recorded descendants of
          it. Anything else, including adding nothing, means the read reached a relation other than the one F fenced:
          `ROLLBACK` F and stop. The known-positive re-reads an `audit_events` already read, so it must add nothing. It
          is bound only that far, and it decides nothing about coverage. The reads run in P because F already holds every R1 relation from (iii), so a read in F
          adds no lock, and one that reached another R relation would be invisible there. P's `ACCESS SHARE` conflicts
          with neither the writers nor the routine's `DELETE`. 3c's two exports run over their bound DSNs in other
          sessions, as written. Then 3d runs in a new P transaction with the same binding, and R1 is read again in F and
          must be unchanged. A head equal to its kept export's checkpoint, read through its bound R1 oid, binds that
          export to that relation, because each head's hash chains every chained record before it
          (`chain_store.go:404-412`). The lock behaviour is from the PostgreSQL documentation and source, UNMEASURED.
          Its known-positive is run first, in its own P transaction, rolled back: `SELECT stream, count(*) FROM <an R1
          audit_events> WHERE false GROUP BY stream` returns no row and adds that oid (an ungrouped
          `count(*)` returns a row, a zero, and would not show the lock on a read that returns none).
          (vii) **The drop and its identity check, in F.** Run `SELECT admin.drop_tenant('<id>'::uuid, '<schema>')`, the
          statement `cleatctl drop-tenant` runs (`droptenant.go:299`). Then:

              WITH RECURSIVE a(oid) AS (
                SELECT oid FROM pg_class WHERE relname IN ('audit_events', 'audit_chain_heads')
                UNION SELECT i.inhrelid FROM pg_inherits i JOIN a ON i.inhparent = a.oid)
              SELECT l.relation, l.relation::regclass FROM pg_locks l JOIN a ON a.oid = l.relation
               WHERE l.pid = pg_backend_pid() AND l.locktype = 'relation' AND l.granted
                 AND l.mode = 'RowExclusiveLock'

          A `DELETE` takes `RowExclusiveLock` on the relation its name resolved to, and on each partition or child it
          reaches, and holds it to the end of the transaction, including inside the `SECURITY DEFINER` routine
          (`024_…:77`). `pg_locks` lists F's own locks to any role (vendor documentation, UNMEASURED). F writes nothing
          else to an audit relation. So the oids this returns are **the relations the routine deleted from**, whatever any
          name points at by now. They must lie **within R and include every R1 oid**. An oid outside R means a name led to
          a relation nobody exported (a rebound schema, a new registration, an attached child), and its rows are still
          there, uncommitted. A missing R1 oid means a name no longer reached an exported relation, whose rows were not
          deleted. In either case, `ROLLBACK`: nothing is deleted. Stop, and redo the drop from (i) once the change is
          explained. A rename reversed between the routine and this query changes nothing here, because nothing here
          reads a name except the `relname` filter, and that filter is complete. The routine reaches
          an audit relation through its registered name (`024_…:193-194`), so a relation it deletes from as an audit
          table bears one of the two names when the `DELETE` resolves it. The `RowExclusiveLock` that `DELETE` takes
          then refuses `ALTER TABLE … RENAME` until commit. A child reached through a parent is found by the recursion,
          whatever its name.
          (viii) **Record what the fence held back, then end it.** Still in F, list every session waiting on F, directly
          or behind another waiter in a lock queue:

              WITH RECURSIVE b(pid) AS (
                SELECT pid FROM pg_stat_activity WHERE pg_backend_pid() = ANY(pg_blocking_pids(pid))
                UNION SELECT a.pid FROM pg_stat_activity a JOIN b ON b.pid = ANY(pg_blocking_pids(a.pid)))
              SELECT b.pid, a.usename, a.xact_start, a.query FROM b JOIN pg_stat_activity a USING (pid)

          This read is the last statement before `COMMIT`. Record the result with the drop. Step 2's known-positive,
          which showed every role's sessions, is what makes the list complete **as of the read**. The window between the
          read and the `COMMIT` is not zero, and a session that starts waiting in it is not recorded.
          Step 4's second re-inventory, 3c's wait after the first, reads that session's change if it has landed by then.
          One that lands later lands after both reads, like any change made after the drop. Then `COMMIT`, which ends
          the fence (or the `ROLLBACK` of (vii), which ends it too).
          **The stop rule follows the lock queue, not one pid.** `pg_blocking_pids` names a lock's holders **and** any
          waiter queued ahead with a conflicting request. So a DBA's rename waiting for `ACCESS EXCLUSIVE` on an R
          relation queues ahead of a later export's read of it, and that export's blocker is the rename, not F. Whenever a
          session of this procedure (an export, or a read in P) waits on a lock, follow its blockers from P:

              WITH RECURSIVE c(pid) AS (SELECT unnest(pg_blocking_pids(<the waiting pid>))
                UNION SELECT u.pid FROM c CROSS JOIN LATERAL unnest(pg_blocking_pids(c.pid)) AS u(pid))
              SELECT pid FROM c

          If F's pid is among them, the sessions between are changes the fence is holding back. `ROLLBACK` F (before (vii)
          nothing is deleted), wait for them as step 6 says, and start again at (i). F's own statements can wait too. Its
          `DELETE` on an R relation it already holds is granted ahead of a queued conflicting waiter (lock manager source,
          UNMEASURED). A cycle through F is broken by the server's deadlock check, which rolls F back whole. If F waits and
          the chain does not clear, `ROLLBACK` and stop: the drop then goes only under the acceptance bullet. The
          possible case where `DROP OWNED BY` or `DROP SCHEMA … CASCADE` (`024_…:213-216`) needs a lock F already holds
          is the same: it either proceeds or rolls F back. Either way, nothing is deleted unchecked.
          **On SQL Server the set cannot be fenced this way.** The cursor deletes from whatever has a `tenant_id` column
          when it runs, and creating a table, adding that column or renaming one into place takes no lock an operator can
          hold in advance. So a SQL Server break-glass (`cleatctl drop-tenant`) needs the owner's acceptance, recorded with
          the drop, of loss of rows in any relation that becomes eligible after 3a. Once S5k ships, the SQL Server
          preservation path is `drop-checked`, whose step (7b) re-reads the set inside the drop's own transaction. A DDL
          trigger refusing table and schema events was considered and not adopted, and so was a PostgreSQL event trigger:
          any `sysadmin`, or superuser, can disable one, and their behaviour is UNMEASURED here.
       6. Then do 3a-3d: on PostgreSQL inside the fence, as 5a (vi) says; on SQL Server as written. That is all of 3a,
          its counts and known-positive included.
          3c's two exports still run, as the control, but **without 3c's wait**, because every writer has stopped and
          drained and none can reconnect. 3a's known-positive reads the suspend's row, which the drain appended. A zero
          there is explained only by that process's `AUDIT EVENT LOST` line naming the tenant, which step 3 already
          reports as lost, and is otherwise a stop. Then the drop: on PostgreSQL, 5a (vii) and (viii); on SQL Server,
          `cleatctl drop-tenant` over the same DSN, under 5a's acceptance. **Then wait for what the fence held back**
         . Ending the fence does not make a held-back change land. That change proceeds in its own session,
          which may be mid-migration, and commits when that session does. So every session (viii) recorded must be
          **observed** to have ended its transaction before anything is read. Observed means it is gone from
          `pg_stat_activity`, or its `xact_start` differs from the one recorded (or is `NULL`). **A cancel is not an end**
         . `pg_cancel_backend` cancels the running statement, and the session can roll back to a savepoint
          and go on to commit later, keeping its `xact_start`. A cancelled session is therefore waited for like any other.
          If its owner wants it gone, the operator ends it with `pg_terminate_backend` and observes it leave
          `pg_stat_activity`. One that cannot be terminated (a superuser's session, beyond `pg_signal_backend`; step 4)
          is waited for like any other. **Only then** run step 4's post-drop re-inventory, so that it reads
          whatever that change did, and run the session query once more; it must be empty. While a held-back session has
          not been observed to end, the hold stays up and the re-inventory waits, **within a bound**. The
          operator re-checks every 30 s, for at most 15 minutes from `COMMIT`, and records the bound with the drop. At the
          bound, each session still in its recorded transaction is named to its owner (`usename`, `application_name` and
          `client_addr` from `pg_stat_activity`), who is asked to end it, and a superuser terminates it if one can. If one
          still has not ended, the hold may be lifted only under the owner's **recorded acceptance**: step 4's
          re-inventory runs then, and the drop's record gains each such session's pid, `usename`, `xact_start` and
          `query`, with the sentence "a change held back by the fence had not ended when the hold was lifted; the
          post-drop re-inventory did not read it, and coverage of the dropped id is unverified until it is read". The id
          is then not provisioned again until step 4's re-inventory has run once more after each such session is
          observed to end, and has read empty, with that result added to the record. Nothing else lifts the hold before
          the re-inventory. Outside that acceptance, **only then lift the hold** (`ALTER ROLE <role> LOGIN`; `ALTER LOGIN [<login>] ENABLE`) and
          restart.

       From 4 to 6, no process of the held set can open a session, and none was open after 4. So no append can commit
       between the final export and the `DELETE`, whatever restarts in between. On PostgreSQL, the relations the
       routine deleted from are, by 5a (vii), relations 3a exported. That is read by identity, in the drop's own
       transaction, before it commits. The fence makes a change that would fail that check wait rather than roll the
       drop back. The hold, the fence and the identity check are what is verified, each by a refusal or a lock read: a
       refused connection, a refused lock probe, F's own locks. The session lists show only that the sessions opened
       before the hold have drained, and each empty list counts only because the same query listed the workers in 2.
       Where the platform cannot hold a role or login, there is no verified path until S5k, and the acceptance bullet
       applies. Three such cases: a managed service that withholds the privilege, a contained-database user with no
       login, or a pooler whose server connections use the operator's own role. The cost: the whole deployment is down
       for the drop, and so is anything else on the cluster that logs in as a held role (step 4). And the break-glass
       writes no tombstone, on either dialect's route (`grep -ci tombstone cmd/cleatctl/droptenant.go` → 0, and the
       routine writes none), so the id is not protected from reuse and no chain end is recorded.
     - **Otherwise, the owner's explicit acceptance, for this drop, of possible loss of records appended after the
       sampled head** (D-E), recorded with the drop: the tenant id, the inventory, the kept exports' heads and counts,
       and the sentence "records appended after these heads and before the drop's `DELETE` may have been deleted
       without a trace". Since S5k, the HTTP `DELETE` also carries `X-Audit-Loss: accepted`.
     - **Since S5k**, the checked drop is a **separate route**, `POST /api/admin/tenants/{id}/drop-checked`
      , and it **requires** the **expected coverage** in its `X-Audit-Expect` header (S5k): every schema
       the inventory found holding data, and for each stream its kept export's `{seq, hash}` and its `events`. The value
       is printed by `cleatctl audit expect` from the kept export files. The drop compares it with what it reads **under
       the writer's own head locks**, in every registered schema, before the tombstone and the `DELETE`. Any difference
       refuses the drop with nothing deleted (`409`, `reason: audit_moved`), and the operator goes back to 3c. When
       everything matches, every record the drop deletes is in the kept exports. An append that committed before the
       locks moved a head or a count, so its drop was refused. An append that waits for the locks lands after the
       commit, on a post-drop chain, which step 4's disposal handles.
       **Why a route and not a header on `DELETE`:** a worker without S5k serves the bare `DELETE` on method and path
       alone and ignores any header it does not read (facts above), so in a rolling upgrade a checked request sent as a
       `DELETE` would be run unchecked by any old worker it reached. The same worker answers an unknown tail `404`
       before it reads anything, so `drop-checked` either runs checked or does not run. Only a `404` **with no
       `reason`** means "this worker cannot check": an S5k worker answers a tenant it cannot find, or
       one the caller may not act on, `404` with `reason: tenant_not_found`, and a provision-scoped key meets a pre-S5k
       worker's scope gate as `403`. None of them means "deleted", and nothing retries any of them as a `DELETE`.
       **The request is bound to what was previewed**: it carries `X-Tenant-Incarnation`, the value
       step 1's `drop-plan` reported, and the drop compares it under the tenant-row lock, so a delayed or retried
       request that reaches a reused id is refused `409 incarnation_moved` even when both expectations are empty. A drop
       that accepts loss is bound the same way only on the same route, `drop-checked` with `X-Audit-Loss: accepted` in
       place of the expectation: the `DELETE` refuses `X-Tenant-Incarnation`, because a worker without
       S5k would ignore it and delete by id, so the `DELETE` is id-bound everywhere and the reservation counts it so
       (step 4). And
       **the relations it compares are the relations it deletes from**: the registry is locked for the drop on
       PostgreSQL, and after the delete the drop re-reads the relation set and rolls back whole if it changed.
       **Only `drop-checked` with `X-Audit-Expect` is a preservation path without a full stop.** The plain `DELETE`
       since S5k **requires** `X-Audit-Loss: accepted` (`400 audit_disposition_required` without it; `400`, naming
       `drop-checked`, if it carries `X-Audit-Expect` or `X-Tenant-Incarnation`), so the request itself records that
       its sender accepts D-E's loss; the worker logs it at WARN. An append that commits between 3d and that drop's
       locks is deleted, and is detected only afterwards, as a *lost range*. A worker without S5k ignores
       `X-Audit-Loss` and deletes, which is what the sender accepted. The gated `drop-drained` (the guarded step 4)
       requires exactly one of the two headers in the same way. End-to-end behaviour on both dialects is UNMEASURED
       until S5k's cases run.

     **Worked case: two audit schemas** (the fixture of S5k's *(k1)*). The audit plugin's tables are registered in two
     schemas, `s1` and `s2`, which the registry's key allows (`migrations/postgres/001_schema.sql:864-867`): an older
     install ran it with `--schema s1`, the workers now run with `--schema s2`, or the other way round. Tenant T has a
     chain in each. The drop's head question names `s1` (`ORDER BY schema_name LIMIT 1`), and the drop deletes T's rows
     from both (`024_…:172-199`). An export over `search_path=s1` equals the tombstone. The verdicts:
     (i) only `s1` exported → **stop at 3c**: 3a's inventory shows `s2` holding data with no kept export. Sending the
     `DELETE` here deletes `s2`'s trail while the reply and the `s1` export agree, so step 4's outcome says nothing about
     `s2`; the owner's acceptance of `s2`'s loss (D-E) is the only way past;
     (ii) both exported over their own DSNs, each pair of exports agreeing, 3d unchanged → step 4 compares the reply
     with the `s1` export: **covered through the sampled head** for `s1`; `s2`'s coverage rests on its exports and 3d,
     and on the same quiescence;
     (iii) `s2` holds T's `audit_events` rows but has no `audit_chain_heads` table → `cleatctl audit export` cannot
     export it → **stop** unless the owner accepts `s2`'s loss.

     **Worked case: an append after the sampled head** (the fixture of S5k's *(k2)*). T is suspended; 3c's two exports
     agree at access head `(41, h41)` and 3d agrees. A row about T is still in a worker's queue. The drop reads the head
     `(41, h41)`; the queued append then takes the head's lock, writes `42` and commits; the drop's `DELETE` removes rows
     1-42. The reply and the tombstone say `(41, h41)`, equal to the export: step 4 reads **covered through the sampled
     head**, and row 42 is **lost** without a trace. The verdicts: before S5k, on the HTTP path → this is the loss the
     owner's explicit acceptance covers, and nothing detects it; on the held full-stop path → it cannot happen, because
     no process of the held set can hold a session from the hold until the delete commits; after S5k, through
     `drop-checked` **with** `X-Audit-Expect` carrying `(41, h41)` → either the append commits before the drop's locks, the drop reads `42`
     under the lock and **refuses** (`409 audit_moved`, nothing deleted, back to 3c), or it waits for the drop's
     commit and writes `1` on a **new chain**, which the post-drop re-inventory finds, exports and disposes of (step
     4); after S5k, the plain `DELETE` **without the header** (so with `X-Audit-Loss: accepted`) → the drop reads `42`
     and deletes it, and step 4 reports a **lost range** of one record: detected, not silent, and still gone, which is
     why only the expectation-carrying drop is a preservation path; and the same `drop-checked` request reaching a
     worker without S5k → `404`, nothing deleted (S5k's *(k7)*).

     **Worked case: a row the export does not select.** In schema `s2`, a restore brought back T's `audit_events` but
     an older `audit_chain_heads`. The access head says `(41, h41)`, and a chained row at `seq` 43 is retained above
     it. The export selects chained rows at or below the head only (`plugins/auditlog/export.go:264`) and copies the
     head from the database (`:228`). So both exports of `s2` agree at `(41, h41)` with `events` 41, the second agrees
     with the first, and 3d's heads agree. The verdicts: 3a's count for `s2`'s access stream is 42 against the
     checkpoint's `events` 41 → **stop at 3c**: the row the export does not hold would be deleted while every head
     agrees, so only the owner's acceptance of that row's loss (D-E) gets past; after S5k, the header's `events` 41
     against the count of 42 read under the lock → **refused**, nothing deleted.

     **Worked case: a reconnect between checks.** Workers W1 and W2 are stopped and a supervisor restarts W2. The
     verdicts: **without the hold**, W2 restarts after the last session list, appends a queued row about T, and stops
     before the next list. Every list is empty, the exports agree, and the row is gone after the `DELETE`, which is why
     a sampled list is not verification. **With the hold**: if W2 restarts before step 4, its session is listed after
     the hold, so terminate it and re-run the query until it lists none. Anything W2 appended before the hold precedes
     3c's exports and is in them. If W2 restarts after step 4, its connection is refused, exactly as step 5's
     known-positive was, so it appends nothing until the hold is lifted after step 6. And if the query in step 2 had
     listed neither W1 nor W2 while both ran, the procedure stopped there. **Indirect writer**: W2 logs in
     as `l2`, a `NOINHERIT` member of the non-login role `w` that holds `INSERT`, and runs `SET ROLE w` before it
     writes. `has_table_privilege('l2', …)` is false, so a privilege test of logins alone leaves `l2` out, the hold
     never touches it, and its sessions show as `l2`, not `w`, so a session query on `w` lists nothing: W2 appends
     between the final export and the `DELETE`. Step 1's `pg_has_role(l2, w, 'MEMBER')` is true, so `l2` is a
     candidate, held, and refused like any other. (A two-role fixture on a scratch database, `CREATE ROLE w NOLOGIN`,
     `GRANT INSERT …`, `CREATE ROLE l2 LOGIN NOINHERIT IN ROLE w`, is the known-positive for step 1's query;
     UNMEASURED here.)

     **Worked case: a queued event after the empty reads.** T is dropped over HTTP. Worker W3 still holds one access
     event about T in its queue. Both post-drop re-inventories read empty. The verdicts: **releasing the tombstone now**
     (through the route, the only way) and provisioning T again → W3's append finds no head, creates one for T and writes
     `1`, on the **new** tenant's chain, and a later disposal by id would delete the new tenant's rows with it; after
     S5t, if the append commits before the release, the route refuses `409 audit_rows_remain`, but if it commits after,
     nothing can tell it apart. **With the exit rule** → W3 is stopped gracefully under a hold that began after the drop:
     its drain either writes the event, which the re-inventory under the hold then finds and the bound disposal removes
     while the hold stands, before the route is called, whose own transaction is the last check, or counts it lost
     (`AUDIT EVENT LOST`). Either way, when the hold lifts, no running process holds an event of the dropped tenant. **A
     disposal racing the release** → the disposal holds the tombstone row; the release waits, and its count under the
     lock reads zero; a disposal that starts after a release finds no tombstone and rolls back.

     **Worked case: a relation made eligible during the break-glass.** On PostgreSQL, T has an access chain in `s1`, and
     `s2` holds T's 5 audit rows in tables a down migration unregistered (`plugin/migration.go:1199-1200`), so 3a's
     registry query lists `s1` only. The hold stands (steps 4-5), every held login refused. 3c and 3d agree on `s1`.
     Then a DBA's login, listed as "not held: administrator", re-runs the plugin's registration for `s2`
     (`plugin/migration.go:1171-1173`). The verdicts: **through `cleatctl drop-tenant`, with no fence** → the
     registration commits, the routine reads the registry, now naming `s2`, and deletes T's 5 rows there. No export holds
     them, and the post-drop re-inventory finds `s2` registered and empty of T, which detects the loss and recovers
     nothing. **With step 5a** → the registration waits on F's `SHARE` lock, and (viii) records the DBA's session. The
     routine reads the registry without `s2` and deletes nothing there, (vii) finds only R1's oids, and F commits. The
     operator waits until the DBA's session has been observed to end its transaction (step 6; a cancel alone does
     not count). Only then, with the hold still in place,
     does step 4's post-drop re-inventory run; it finds T's 5 rows in `s2`, which are exported and disposed of as step 4
     says for the break-glass (no tombstone, so the `admin.tenants` check replaces the reservation lock).
     Re-inventorying straight after `COMMIT`, before the DBA's transaction ends, would read the old registry and miss
     those rows. Nothing would be lost, but a dropped tenant's rows would sit unexported and unnoticed, with no
     tombstone to reserve the id. **A schema rebound instead**: T's chain is in `s1`, and
     after 3d the DBA runs `ALTER SCHEMA s1 RENAME TO s1_old; ALTER SCHEMA s1_stage RENAME TO s1`, where `s1_stage`
     holds T's 7 rows in tables of the same two names. Nothing F holds refuses this, because the registry is unchanged
     and F's table locks are on the old relations, now `s1_old`'s (per the PostgreSQL source; UNMEASURED). **With the
     fence alone** → the routine's `s1.audit_events` resolves to `s1_stage`'s table and deletes the 7 unexported rows,
     and the post-drop re-inventory reads `s1` as empty of T: the rows are lost, and nothing detects it. **With (vii)**
     → F holds `RowExclusiveLock` on the two stage oids, which are not in R, and on neither R1 oid. F rolls back,
     nothing is deleted, and the procedure stops. If the DBA renames both schemas back between the routine and (vii),
     every name agrees again and (vii) still refuses, because it reads the oids F locked. **On SQL Server**, the same
     change is the DBA's `sp_rename` of a column to `tenant_id`, which nothing the operator holds can refuse. The drop
     deletes those rows, so the drop's record carries the owner's acceptance of that loss. Alternatively the operator
     uses `drop-checked` after S5k, which rolls the drop back (S5k *(k10)*(i)).

     Its guarantee, as `auth/tenant_drop.go:20-38` states it (READ) and for the one database that worker's store is:
     the drop runs in one transaction under the tenant-row lock, is refused unless the tenant is suspended and has no
     unsettled run, and is atomic with its tombstone. It does not stop an executing run (it refuses until the runs
     settle); a start that read the flag before the suspend can insert a run that the drop deletes; and there is no
     schedule disable pass, no incarnation fence and no guarded back-out (resuming is the admin's plain `/resume`).
     **Suspension is not a free first step, and the order matters.** A suspended tenant cannot have unclaimed work
     claimed, and a plain `/cancel` can leave a run awaiting the execution of its defers; the drop refuses while any
     run is unsettled (`auth/tenant_drop.go:33-36`), so cancelling again after the suspension may never reach the
     precondition. Where the co-location precondition holds (above), the order is therefore settle, suspend, export, delete: **before suspending, stop the app's own starts and cancels, and let the
     runs that can finish, and the defers of the runs that are cancelled, settle while the tenant can still claim them
     (`GET …/drop-plan` shows `unsettled_runs`); then suspend; then inventory and export the audit trail, every schema that
     holds the tenant's rows, bound to the drop's database and repeated until its heads stop moving (step 3); then
     `DELETE`.** If a post-suspend `drop-plan` still
     reports an unsettled run, that run cannot be claimed: **resume the tenant (`POST …/resume`, which the admin key
     may send), let the work settle, and suspend again.** The operator escalation below (reading each remaining run's
     state over the DSN, then force-fail) applies unchanged and needs nothing from the guarded drain. UNMEASURED: how
     often the second case arises; it depends on whether a start can land between the cancel and the suspend, which
     the plain route does not exclude.

     **Not on a sharded worker (D-J).** Every tenant admin route answers `501` on a sharded worker, whatever
     `--driver` says: create, confirm, suspend, resume, drop-plan, `DELETE`, tombstone and recovery-key each call
     `provisionActor` first (`api_admin_provision.go:116`, `:229`; `api_admin_suspend.go:35-38`; **[Corrected, READ 2026-12-27: the create handler calls `requireProvisionOperator` (`api_admin_provision.go:134`) and then `requireTenantProvisioner` (`:148`), and `provisionActor` is the confirm handler's (`:270`). The `501` holds for create too: `requireTenantProvisioner` (`:108-114`) is the same nil check, READ.]**
     `api_admin_drop_plan.go:36`; `api_admin_drop.go:59-62`; `api_admin_tombstone.go:51`;
     `api_admin_recovery_key.go:110`). `provisionActor` answers `501` when the provisioner is nil
     (`api_admin_provision.go:94-104`), and `tenantProvisionerFor` returns nil for an `*engine.ShardedStore`
     (`:307-317`, wired at `main.go:2899`), for the reason `tiers.yaml`'s `cross-tenant-claim` component records: a sharded worker cannot
     rotate and serves its own tenant only. This is the reply an **authorized operator request that reaches the
     provisioner gate** gets; a request without operator scope is refused earlier with `403`. So the plain two-step
     drop is unreachable there, and **a topology-wide tenant drop on a sharded store is unsupported by this
     design.** Two procedures that look like one are declined: a `DELETE` sent to an unsharded worker on one
     shard's database holds its transaction, tenant-row lock and unsettled-run refusal for that database only
     (read from the code: the drop runs in one database's transaction, `auth/tenant_drop.go:239-243`; on two databases it is
     UNMEASURED until S5s's test runs). That is the co-location precondition's shards half (above): a `DELETE` on an
     unsharded worker whose engine database is, or ever was, listed in any worker's shards file beside another database
     is an engine-only delete unless each other shard is shown to hold no row of the tenant. The second is
     `cleatctl drop-tenant` (`cmd/cleatctl/main.go:174`), which runs `admin.drop_tenant` on one connection
     (`cmd/cleatctl/droptenant.go:285-300`), run once per shard, with nothing suspending every shard first, nothing
     making the drops atomic and nothing stating what a failure part-way leaves (UNMEASURED as a procedure, and not
     prescribed). The guarded drain is unavailable there too: the guarded routes answer `501` behind a sharded store
     (above), and *unmarked core listing* (S5) is the leg for a reply without the header. **What the plain drop
     deletes, and the boundary of the recommendation (READ, not run).** `admin.drop_tenant` is called inside the engine
     transaction (`auth/tenant_drop.go:239-243` for PostgreSQL, the SQL Server branch below it). The PostgreSQL routine's highest definition is
     `migrations/postgres/024_a_retention_sweep_leaves_a_cutoff_record.sql:76-219` (re-derive: the last file that defines it,
     `grep -ln 'CREATE OR REPLACE FUNCTION admin.drop_tenant' migrations/postgres/*`), and, as the **PostgreSQL routine's** behaviour, it deletes
     from the core tables and from the tables listed in the **local** `admin.plugin_tables` registry
     (`:167-199`). The SQL Server routine's highest definition,
     `migrations/mssql/026_the_change_feed_tables_exist_and_are_off.sql`, deletes from every local table with a
     `tenant_id` column, found through the catalogs, bar the `admin.tenants` table and the fixed list its predicate
     excludes (`:324-349`). Both reach only the one database their connection
     names. With `--plugin-db` set, plugin access goes to the distinct database
     (`cmd/cleat-worker/main.go:1853-1855`, `server.go:3796-3801`), so a plugin's tenant rows, **including enabled
     schedules**, live there and the engine's `DELETE` neither reaches nor reports them: the drop can succeed, record
     its tombstone, and leave them. **So the plain two-step drop is recommended only under the co-location precondition (Q5, before the plain
     two-step drop's steps), which is deployment-wide.** On a deployment with `--plugin-db` (unreleased today, above) this design
     has no completed tenant deletion: the plugin database's rows need a separate cleanup whose completion criterion
     (per-table zero rows for the tenant, read from that database) is not designed here and is filed with D-I's
     issue. End-to-end behaviour is UNMEASURED.

   - **A worker without the scheduler plugin.** `GET /schedules` is a plugin route mounted at the mux root
     (`cmd/cleat-worker/app.go:102-103`). Without the plugin, no route claims it, and a request carrying a cleat
     key gets `apiAware404`'s JSON `404 {"error":"not found"}` (`app.go:113-123`; `isUILoad` is false for such a
     request, `:148-155`). The helper sends the tenant key with `Accept: application/json`, reads that `404` as
     **"no plugin schedules"** (an empty list, not a drain failure), and logs it once. A `200` whose body is not
     JSON is an error, never "no schedules" (cleat#4517's SPA fallthrough, `app.go:109-112`). Core schedules are
     not plugin routes and are always present.
   - **Event subscriptions: not deleted, because deleting cannot be undone** (the plugin offers list and delete
     only, `plugins/eventtriggers/routes.go:22-24`). A subscription starts a run only when an event is **[Corrected, READ 2026-12-27: the plugin's routes are create, list and delete, plus `publish` (`plugins/eventtriggers/routes.go:21`) and `retry` (`:25`), so "list and delete only" is false.]**
     published (`plugins/eventtriggers/publish.go:70`, `:175-298`). The app's own publishes stopped above.
     A publish from inside the tenant's runs stops as phase A cancels them. That is argued: the implementing slice
     lists `PublishEvent`'s callers with `grep -rn 'PublishEvent(' --include='*.go' .` and states what was read.
   - **Job queue: a finite backlog.** Each pending job starts a run (`plugins/jobqueue/background.go:296`,
     `:361`). With no new enqueues the backlog drains, and phase A cancels each run as it appears.
   - **What is left reaches the operator, and that is accepted.** A start source the helper does not know of
     (a plugin added later, or a runaway chain of publishes) keeps the count from falling. The stall rule then
     ends phase A with `ErrDrainBlocked{Phase: "live", NewRuns: n > 0}`. `NewRuns` counts run ids listed this
     round that were absent from the previous round's listing, so it names "something is still starting runs"
     rather than leaving it to be guessed. It is accepted because nothing is stranded: the tenant is still
     live, so every defer runs. The remedy is to find the source (the new runs' definition names are in `Runs`)
     and remove it, then run phase A again. The alternative is a server-side start fence that leaves claims
     running. That is a schema change, because suspension is one boolean (`auth/tenant_store.go:507-516`,
     `migrations/postgres/001_schema.sql:231`), and neither time-driven source needs it.
2. **Phase A — tenant live: cancel and wait for settlement.** **The first `cancel-guarded` is sent only after the
   admitting round of step 1** (Rule 2: nothing pending, both listings authoritative and empty). Each round: list the tenant's unsettled runs
   with the tenant key, one `GET /api/workflows?status=<s>` per non-settled status (`server.go:798`; the
   implementer names each status from engine's constants against the settled set at
   `internal/tenantdrop/plan.go:54-58`; the list excludes internal definitions by query, `server.go:896-906`).
   **Each listing is paged:** `limit=1000` (the cap; the default is 100, `server.go:844-857`) and `offset`
   stepping until the rows read reach that status's `X-Total-Count`, which is exact (`server.go:922-930`). A run
   that settles mid-listing can shift a page and hide another run for one round. The next round lists it, and
   the count comes from `drop-plan`, not from the listing. `Visible` is the sum of the totals, and `Runs` keeps
   the first 100 ids for the error report.
   For each listed run whose status is not `terminating`, send **`CancelGuarded(id, CancelGuardedOptions{Preemptive:
   true, Incarnation: I})`** (body `{"preemptive": true, "incarnation": I}`, the record's incarnation, required; a new
   type, so `CancelWorkflow`'s `CancelOptions`, `cleat/backendkit/client.go:686`, is untouched), i.e. `POST
   /api/workflows/{id}/cancel-guarded` (backendkit gains the method beside `CancelWorkflow`,
   `client.go:684-701`; `CancelWorkflow` itself is unchanged and the helper never calls it). Replies, all
   carrying `guarded: true`: `200` → cancelled or entering its defer phase; `409 defer_phase_in_progress` or
   `409 state_conflict` → skip; `404` → not the tenant's or gone, skip; `409 incarnation_moved` or `403
   incarnation_unauthenticated` → the guarded-write refusal rule (step 0): the batch stops there, and no authorizing
   `Checkpoint` or `suspend-drained` follows in this call. **A reply without `guarded`, a
   timeout or a `5xx` → no change assumed, resend next round.** Then `GET …/drop-plan`. Because the tenant is
   live, every run in its defer phase is claimed and finishes, or is expired 5 minutes after its mark. Repeat
   until a poll reads `unsettled_runs == 0`. A run a remaining source starts during phase A is cancelled the
   next round.
   **`409 {"detail":"tenant_suspended"}` (with `guarded: true`)** → the tenant was suspended after this round's
   poll (a late `suspend-drained` of an earlier attempt, or a suspension outside the drain). The helper **stops
   sending cancels** for good and goes to step 3's polling of `drop-plan`, with **no** authorizing `Checkpoint` and
   **no** `suspend-drained` on the transition, so it never sets `SuspendAuthorized`. The stall rule applies in phase
   `suspended` with a fresh minimum: a run that never settles ends in `ErrDrainBlocked{Phase: "suspended"}` after
   `StallAfter`; a poll that reads 0 goes on to step 4.
3. **Phase B — the fenced suspend, then re-check; no cancel after the suspend.** On the poll that reads 0, keep
   that reply's `now` as `N` and, when the reply carries one, its `fence` as `F`. By default a
   reply without `fence` (a worker without S5d, or a legacy one) authorizes nothing: no `Checkpoint`, no suspend, poll
   again; the stall rule
   then returns `ErrDrainUnsupported` when the last round's `drop-plan` replies all lacked `fence` or its drained-route
   sends all came back without `guarded` (never `ErrDrainBlocked`), so it fails closed. Only `ClockOnly` authorizes
   off such a reply, without a fence. Then `Checkpoint(DrainID, I, nil, nil, &Authorization{"suspend-drained", N +
   SuspendDeadline, F or nil, I, SuspendDeadline + 2B})` (an abandoned drain stops here with `ErrDrainAbandoned`; the
   record gains `SuspendAuthorized`, `Fenced` or `Unfenced`, and, if unfenced, `AuthorizedWait`).
   Then **`POST …/suspend-drained`** with exactly that `{"not_after", "fence", "incarnation"}` (`fence` absent iff
   recorded `Unfenced`; `incarnation` always present). The helper **never sends the plain `/suspend`.** The route (slice
   S5c; the fence check S5d) decodes its
   body strictly (an unknown field → `400`, nothing written, so a worker that does not check `fence` never
   executes a request carrying one; a missing `incarnation` is `400` too) and is one transaction under the
   tenant row lock the drop takes (`auth/tenant_drop.go:137`/`:145`).
   **The route contract's check order, normative for both drained routes; the first check that fails decides
   the reply, and every refusal writes nothing:**
   1. strict decode, before any store call → `400`;
   2. the tenant row lock; no row, or another principal's tenant → `404` (`suspend-drained`), or the no-row arm
      (`drop-drained`, step 5);
   3. the database clock, read **after** the lock (`clock_timestamp()` on PostgreSQL, not `now()`, which is the
      transaction's start; `SYSUTCDATETIME()` on SQL Server), `≥ not_after` → `409 {"detail":"request_expired"}`;
   4. **(S5d)** `fence` absent → `409 {"detail":"fence_required"}`;
   5. **(S5d)** `fence` ≠ the locked row's `drain_fence` → `409 {"detail":"fence_moved"}`;
   6. **(S5c)** `incarnation` ≠ the locked row's → `409 {"detail":"incarnation_moved"}`;
   7. any unsettled run, by the drop's own predicate (`internal/tenantdrop/plan.go:48-58`) → `409
      {"detail":"unsettled_runs","unsettled":n}` (`drop-drained`: suspended first, `409 not_suspended`, then this);
   8. the write: `suspended = true`, or the drop. So an expired request is `request_expired`, fence or not (S5d (h));
      without S5d steps 4-5 are absent. A test releasing a held request asserts the **state** (flag, tenant, fence)
      and accepts only the refusal the order gives for its clock. Replies:
   - `200` → `GET …/drop-plan` (below);
   - `409 unsettled_runs` → a run arrived after the 0 (a new start, or another attempt's cancel target): **back to
     phase A**. The tenant is live, so whatever is unsettled settles there with its defers;
   - `409 request_expired`, `409 fence_moved` (an admin `resume` ran since `F` was read) or `409
     fence_required` (an unfenced send reached an S5d worker) → back to phase A's poll, then a fresh `N`, `F` and
     `Checkpoint` before trying again; a `400` from a drained route is a fenced send on a worker without S5d: the same;
   - `409 incarnation_moved` → the bound tenant was dropped and the id reused: `droppedResult` (step 5);
   - **none of these `409`s restarts phase A's stall clock.** A source that starts a run between every 0 and every
     suspend ends at `ErrDrainBlocked{Phase: "live", NewRuns > 0}` after `StallAfter`, as case (k) does, rather than
     looping;
   - `404`: every reply of both drained routes carries `"guarded": true`, as `cancel-guarded`'s do. Without
     it, an older worker's tail miss (nothing written): resend next round, bounded by `ErrDrainUnsupported`; with it,
     the handler's miss (not this creator, or gone): stop with that error;
   - `403`: the drained sends use the provision-scoped `base`, and an older worker's allow-list refuses both
     new tails before any router (`auth/operator_scope.go:170-180`; body `{"error":"this operator key's scope does not
     allow this route"}`, `auth/operator_middleware.go:117-119`). It is read so (nothing written; resend next round;
     counted in `ErrDrainUnsupported.GateRefusals`, so it is reported, not hidden) **only when** it lacks `guarded`, its
     body is the gate's exactly, and the same key's `drop-plan` `GET` in this round answered `200` (that read is in both
     allow-lists, `operator_scope.go:176-177`, so a key that lost its scope fails it too). Any other `403` →
     `ErrDrainForbidden`, nothing more sent. An admin-keyed `base` meets the tail-miss `404` above instead;
   - ambiguous (timeout, `5xx`) → `GET …/drop-plan`: `suspended: true` → below; otherwise back to phase A. A copy
     still on the wire can commit only before its `not_after`, only while `drain_fence` is unchanged (S5d), and only
     while
     nothing is unsettled.
   **Why this closes the overlap of two attempts.** B reads 0, a run R starts, A lists R and holds its cancel: B's
   `suspend-drained` counts R as unsettled and refuses. If R is inserted **after** B's count, A's `cancel-guarded`
   waits on the tenant row lock B holds, then refuses `409 tenant_suspended` (the S5c bullet above). Mark and
   suspension serialize on one row, so **no run that a drain cancel marks ever sits on a tenant this drain suspended.**
   Then `GET …/drop-plan`:
   - `0` → step 4.
   - `> 0` → a run from the window (a start that read the flag before the suspend committed and inserted after it;
     the drop has the same race, `tenant_drop.go:33-37`; unless a worker whose own tenant this is claims it, it never
     runs, so it owes no defers), or a run claimed before the suspend and still executing, which settles on its own, or
     its worker died: then the stall
     rule ends the wait, and the operator's rule 2 (stale lease) applies. **The app sends no cancel now**, and one
     sent anyway would be refused (`409 tenant_suspended`). It polls; executing runs settle; a window run that was
     never claimed does not, and the stall rule ends the wait.
   - **`SuspendDeadline` and `ClockStepBackBound`**, defaults 2 min and 30 s, UNMEASURED choices. The first
     covers one request's latency (too short costs a `request_expired` retry, never a wrong state); the second is a
     statement about the database clock that raising the first cannot stand in for. Back-out waits on them only when
     the record is `Unfenced`.
4. **Export the audit trail first** (`cleatctl audit export`, a DSN verb, `cmd/cleatctl/main.go:212`): the drop deletes
   it
   (`admin-api.md:429-431`). The app cannot do this over HTTP today; operator step or accepted loss (D-E).
   **Export as in the plain steps (3a-3d), every schema that holds the tenant's rows; a failed export (exit 2, or a
   missing checkpoint, of a schema 3a showed holding data) stops the drain before step 5** unless the owner has accepted
   that schema's loss (D-E); after `drop-drained`, compare its reply's chain ends with the export as in the plain
   steps' step 4, and the *Quiescence* rule applies to `drop-drained` as to the `DELETE`. `drop-drained` requires
   exactly one of `X-Audit-Expect` (checked under the writer's locks as on `drop-checked`) and `X-Audit-Loss: accepted`,
   and answers `400` otherwise; it is new, so no worker without it can run it unchecked.
5. **`DropTenantDrained`:** read the record (`Checkpoint(DrainID, 0, nil, nil, nil)`; `Incarnation` 0 →
   `ErrDrainUnbound`, nothing sent: this separate entry point requires step 0's binding and never binds what it reads),
   then `GET …/drop-plan`
   (keep `now` as `N`, `fence` as `F`, `incarnation` as `I`; `F` required unless `ClockOnly`; `404`, or a current `I` ≠
   the
   record's `Incarnation` → **`droppedResult`**, below, nothing else sent; a legacy reply →
   `ErrDrainUnsupported`, nothing sent), then `Checkpoint(DrainID, I, nil, nil, &auth)` with
   `Route: "drop-drained"` (a drain flipped to `restoring` stops here; the record also keeps it as `LastDrop`), then
   **`POST /api/admin/tenants/{id}/drop-drained`** with `X-Confirm` and that `{"not_after", "fence", "incarnation"}`.
   **The helper never sends the plain `DELETE`**, which no later event can fence. **Co-location:** admission (step 1,
   once D-I enables it) is an observation from the admitting listings: none of the tenant's schedules was enabled when
   each was served. A schedule created or re-enabled after them can still start a run (step 1's residual).
   Separately, the drop's last unsettled-run check leaves a late-start window: a run started by a request that read
   the flag before the suspend is deleted by the drop (`auth/tenant_drop.go:33-37`). Admission says nothing about where
   the tenant's plugin rows are, so it is not proof of co-location. The helper is called only where the co-location
   precondition holds, established with evidence covering past workers and past shards files as well as current ones
   (Q5, before the plain two-step drop's steps), the same condition as the plain `DELETE`, and a `drop-drained` sent by
   anything is bound by it. **Export the audit trail first** (step 4, and D-E: a failed export stops here unless the
   owner has accepted the loss). *Declined:* a server-side refusal of `drop-drained` where the worker cannot see
   co-location would close one door of two: the plain `DELETE` on the same worker stays served and is bound by the same
   precondition, so the gate would add a reply and a case without removing the hazard. The route (S5c, fence S5d; strict
   decode as `suspend-drained`) is the drop's transaction (`tenant_drop.go:163`) with step 3's check order after the
   lock. **The server's own re-check is its step 7, and is kept:** suspended and unsettled are read again under the
   tenant row lock (`api_admin_drop.go:72-95`; `tenant_drop.go:20-25`, lock `:137`/`:145`). `409 unsettled_runs` → back
   to step 3's polling (never phase A: the tenant is suspended). `409 not_suspended` or `fence_moved` → the tenant was
   resumed (an operator, or this drain's back-out): stop, send nothing more. `409 request_expired` → repeat step 5
   from its read. `409 incarnation_moved` → `droppedResult`. A `404` or `403` as in step 3 (tail miss
   `api_admin.go:88-97`). **A lost reply:** a transport error or `5xx` → **resend the identical body**, never a
   new `Checkpoint`: it is the authorization already recorded. If the first send committed, the row is gone and the
   route takes the drop's **no-row arm** (`auth/tenant_drop.go:185-198`), whose order is its own: the tombstone, the
   creator check (`mayActOn`), the tombstone's `incarnation` against the request's (different, or a NULL
   written before S5c → `409 incarnation_moved`), then, S5d, its `drain_fence` against the request's `fence`
   (different → `409 fence_moved`) → `200 already_dropped` with the tombstone and its audit heads, **nothing written
   and the deadline not consulted** (there is nothing left to authorize). If it did not commit, the resend is judged
   as a first send.
   **`droppedResult(record, seen)` — the one path for "the tenant this drain is bound to is gone".** Every
   observation of it takes this path, wherever it is made: `drop-plan` `404` or another **current** `incarnation` (here,
   in back-out step 3's polls and in step 7's read; a legacy reply is never one), `drop-drained` `409
   incarnation_moved`, and `resume-drained` `404` or `409 incarnation_moved`, **each with `guarded`** (back-out step 4).
   `record` is the one in hand (back-out: the flip's; here: the read above).
   - `LastDrop` nil → this drain authorized no drop. Nothing is sent. Here: `ErrTenantNotFound` (`seen` = gone) or
     `ErrTenantReplaced` (`seen` = replaced); in back-out: outcome `dropped`, `DropResult{}`, and the result says the
     drop was not this drain's.
   - `LastDrop` set, `seen` = gone → **resend `LastDrop` once**, the identical body (a transport error, or a
     reply without `guarded` (an older worker's `404` or gate `403`, nothing written), repeats it, bounded by the
     context; at the context's end the outcome is still `dropped`, heads unavailable). `200 already_dropped` →
     `DropResult{AlreadyDropped: true, Heads}`; `404` (the tombstone
     was deleted too) or `409 incarnation_moved`/`fence_moved` (a tombstone of another incarnation or fence) →
     `DropResult{}`, heads unavailable. A resend can do only what its recorded authorization allowed: before its
     `not_after`, under its fence and its incarnation. It authorizes nothing new.
   - `LastDrop` set, `seen` = replaced → **nothing is sent** (the id names a live tenant that is not this drain's;
     the route would refuse `incarnation_moved`, and the replacement sees no request at all): `DropResult{Replaced:
     true}`, here with `ErrTenantReplaced`.

   The outcome is **`dropped`** in every branch: the bound incarnation no longer exists. **The heads are the
   tombstone's, whoever dropped it** (stated beside the result type): `already_dropped` proves that
   incarnation was dropped under that fence, not that this drain's request committed; a plain `DELETE` leaves the same.
   **The commit point of deletion is the drop transaction's lock on the tenant row**;
   back-out step 4's `resume-drained` takes the same lock, which is how back-out learns, definitively, which of the two
   happened.
6. Keep the reply (it carries the audit chain heads).

**The stall rule — one rule for both phases, whatever the tenant can see.** The helper keeps the lowest `unsettled_runs`
it has read in the current phase. If
that minimum has not fallen for `DrainOptions.StallAfter` (default 15 minutes, configurable — an UNMEASURED choice, set
above the 5-minute `deferPhaseTimeout` plus
claim and sweep delays, so that in phase A a run in its defer phase is settled or expired before the rule can fire; and
above `deferPhaseTimeout` plus the
deployment's reclaim window plus one reaper interval, so that in the ordinary case a run held by a worker that died
during phase A is reclaimed and settles before the
rule fires. That is a sizing choice, **not a guarantee**: reclaim needs an eligible worker, is skipped on a tick whose
own pass looked like a database stall, and is
capped per tick (rule 2 cites each). When it does not happen in time, the rule fires and the operator gets
`ErrDrainBlocked`, which is the intended bound. This document says
a deployment with a long `--reclaim-timeout` raises `StallAfter` with it), it returns `ErrDrainBlocked{Phase:
"live"|"suspended", Unsettled, Visible, Internal, NewRuns
int, Runs []RunRef{ID, Status, DefName}, Incarnation int64}`: `Visible`, `NewRuns` and `Runs` from the listings,
`Internal` from S5b (`-1` on a worker without it);
`Incarnation` the record's, or on an unbound record the last current `drop-plan` read's (`0` when none was read: step 0
binds the first, so `0` means
nothing was sent), on every path, the already-suspended one included. It reads only the
count, so a visible `terminating` run that never settles ends the wait exactly as an invisible one does. The caller's
context bounds the whole drain on top. The
internal count is diagnosis only: an internal run that is executing settles on its own (`tenant_list.go:68-75`,
`suspendtenant.go:25-33`), so equal counts never end the
wait early. **`ErrDrainUnsupported`, defined here once** (elsewhere only cited): `ErrDrainUnsupported{ErrDrainBlocked;
Unguarded, NoFence, LegacyPlans,
GateRefusals, LockUnavailable, UnguardedListings int}`, returned **in place of** `ErrDrainBlocked` when the rule fires and the last round
met any of six causes, each counted **per reply** (a round during a rolling upgrade can mix an older worker's `404` for
a schedule route with a newer worker's guarded reply: cause (1) needs at least one unguarded reply and **no guarded
reply** among that round's sends, so a mixed round is not cause (1) while a guarded reply was seen): (1) **unguarded
replies**:
at least one guarded-route send in the last round, whether `cancel-guarded`, a step-1 `set-enabled-guarded` or a drained
route, and every reply to it without `guarded`, `Unguarded` being their number (a round that sent none is never this, S5
(f)'s (e) variant); (2) **no
fence**: every `drop-plan` reply without `fence` while not `ClockOnly`; (3) **legacy plans**: a legacy `drop-plan` reply
(step 0), or a key probe reply without `X-Cleat-Tenant-Incarnation` (step −1); (4) **gate refusals**: a `403` read
by step 3's three-part rule, or a `501` from the provisioner gate on any drain route (step 0); (5) **lock unavailable**: a guarded `501 incarnation_lock_unavailable`; (6) **unguarded listings**: a round whose listing on either backend was not authoritative (below), `UnguardedListings`. `DropTenantDrained`
returns it at once, nothing sent, on a legacy reply. It says the fleet cannot yet do this drain, not that a run is
stuck. On `ErrDrainBlocked` (or `ErrDrainUnsupported`) the app stops, sends no `DELETE`, never force-fails, and raises
an operator request carrying the error's fields, `Incarnation` among them: the incarnation the drain observed, which
rule 5(i) uses.

**Operator escalation (admin scope): act on each remaining run's STATE, never on its visibility.** The stall can fire
with visible runs left: ones in their defer
phase, ones a source keeps starting, ones an older worker kept refusing. So "what remains is internal" is not assumed.
The operator reads each remaining run over the
DSN with the predicate `drop-plan` counts with (`internal/tenantdrop/plan.go:48-58`; no HTTP route lists a tenant's
internal runs). Four fields per run: `status`,
`pending_terminal_status`, `assigned_to` (a claim lease, cleared by every terminal write, `engine/store_types.go:430`,
`:444-446`), and `generation`. A force-fail is
`POST /api/admin/tenants/{tenant}/instances/{id}/force-fail`, `X-Confirm: force-fail`, body `{"generation": <read>,
"error_message": "…", "error_code": "…"}`
(`ForceFailRequest`, `wire_core.go:528-533`; handler `api_admin.go:372-390`; routes `routes_core.go:617-624`, tenant
form `:698`). For a run that owes defers it only
**marks** the run `terminating` and bumps the generation, yet answers `{"status":"failed"}` (`store_admin.go:372-374`,
`:462-481`; SQL Server `:876-878`, `:944-960`;
reply `api_admin.go:389`). **Its replies, told apart (`api_admin.go:469-487`):**
- `200` → re-read the row before deciding anything more (it may only be marked);
- `409 {"detail":"state_conflict"}` → the run is settled; re-read to confirm, nothing more;
- `409 {"detail":"generation_mismatch"}` → another writer moved the run. **Re-read it and apply the rules below
  from the start.** Never resend with the new generation by reflex, because the move may have been a claim of
  its defer phase;
- `404` → gone; `400` → the request is wrong (no `X-Confirm`, bad body); fix it, do not retry blind.

**The rules, per row, in this order:**
1. **Settled** → nothing.
2. **`assigned_to` set: decide FRESH or STALE, in the database, never staler than the reaper's own
   test.** A claim is a lease, not proof of a live worker (`engine/store_types.go:444-446`). The operator's DSN read
   adds `heartbeat_at`, `generation` and `held_generation`, and evaluates the reaper's **whole** predicate **in SQL,
   against the database clock**. It never compares a timestamp with a local clock.
   - **The predicate (READ), two arms.** PostgreSQL, on `workflow_leases` (`engine/store_lifecycle.go:2129-2138`):
     `status = 'running' AND heartbeat_at < now() - <held> AND (heartbeat_at < now() - <timeout> OR
     held_generation = generation)`. SQL Server, on `workflow_instances` (`engine/mssql_operations.go:74-78`): the
     same two arms in the `DATEADD(…, SYSUTCDATETIME())` form. The second arm is the held-run fast path (cleat#4275,
     `engine/held_reclaim.go:9-18`): a row its holder marked held (`held_generation = generation`) is stale at
     `<held>`, and every other row at `<timeout>`. With no fast path `<held>` equals `<timeout>` (`heldStaleness`,
     `held_reclaim.go:31-37`), and the predicate reduces to the one-arm form. The implementing slice names the join from
     `drop-plan`'s predicate (on `workflow_instances`) to `workflow_leases` on PostgreSQL, as READ.
   - **The two values, and how the operator learns them.**
     - `<timeout>` is `reclaimAfter()`: `--reclaim-timeout` if set, else a floor derived from `--heartbeat`
       (`cmd/cleat-worker/setup.go:5867-5869`; `reclaimWindow` `:6769-6774`; `minimumReclaimAfter` `:6356-6359`).
     - `<held>` is `heldReclaim()`: `--held-reclaim-after`, derived by default, negative for off (`setup.go:5871-5874`;
       flag text `config.go:184`).

     The operator reads them from **the deployment's worker configuration**. No route reports them, and the log lines
     that name the window are all conditional: the flush-retry advice
     (`cmd/cleat-worker/main.go:2546-2549`), the start-up grace line (`setup.go:7343-7344`) and the database-trouble
     skip (`:7350-7351`). Workers may differ, so the operator uses the **largest** `<timeout>` and `<held>` of any
     worker that serves the tenant. A row the operator calls stale is then stale to every reaper. The error runs only
     one way: a row the operator calls fresh may already be stale to some reaper, and that costs a pass, never a
     wrong action. **The SQL predicate is the only test of stale.** A `heartbeat_at` that is unchanged across
     two passes does not override it, because that could call a row stale that the database's own clock and
     window call fresh, and send an unneeded `resume`. Unchanged observations feed only the `not-reclaimed`
     diagnosis below.
   - **Fresh** → executing. Skip it **this pass** and re-read it next pass. It settles on its own; a run already
     claimed keeps running after a suspend too (`tenant_list.go:68-75`). A force-fail of a claimed defer segment
     (`running` with `pending_terminal_status` set) would re-mark it and fence out its worker, which is the hazard
     S5c closes for the app.
   - **Stale, phase `live`** → skip, re-read next pass. A reaper will reclaim it, but **no deadline is promised
     (UNMEASURED)**. Reclaim needs a worker that reaps this tenant: its own tenant, or `--claim-across-tenants`
     (`setup.go:7288-7290`). It is skipped on any tick whose own-store pass looked like a database stall
     (`:7383-7398`). It is capped per tenant per tick (`--max-reclaim-per-tick`, default 200, `config.go:83`; the
     warning at `setup.go:7295-7299`). The reaper ticks every `max(heartbeat, 10s)` (`:6868`). Once reclaimed the row
     is `ready` or `terminating` with no claim (`store_lifecycle.go:2124-2126`), and rules 3-4 apply.
   - **Stale, phase `suspended`.** **Only a worker whose OWN tenant this is reaps it.** That worker's own-store pass
     runs whatever the flag says (`setup.go:7366-7367`). Every other worker reaches the tenant only through
     `forEachOtherTenantStore` (`:7288-7295`) → `listTenantsToServe` → `ListTenantIDs` (`rotating_claim.go:271-283`,
     `:303-306`), which omits a suspended tenant (`tenant_list.go:76-80`, `:110-114`). So:
     - if the deployment runs a worker whose own tenant this is, treat the row as in the live phase above;
     - otherwise nothing will reclaim it while the tenant stays suspended. Its comment's "nothing is left half-run
       for the reclaim loop to find" (`:68-75`) holds for a run that keeps executing, not for a worker that dies.
       **The path is rule 5(i): admin `resume`, and then the app re-runs `DrainTenant` from step −1 with the SAME
       `DrainID`.** The drain record, its saved schedules and its state carry over unchanged, so if the drain is
       abandoned later, back-out restores what the first attempt disabled. Phase A cancels the reclaimed run (or its
       defers run, since the tenant is live), and phase B suspends again.

     Skipping the row and waiting for 0 is never the answer: on a suspended tenant served only across tenants, that
     wait has no end.
   - **After the `resume`, the wait is bounded, and the bound has a named outcome.** Each pass the operator
     re-reads the row and **re-evaluates the SQL predicate above; the predicate alone classifies the row**. The
     heartbeat's history is used for one thing only: deciding when to stop waiting and look.
     - reclaimed (`assigned_to` cleared, `generation` bumped) → the app's re-run handles it;
     - the predicate says **fresh** → executing, whatever its history: a worker claimed it legitimately, or the
       deployment's values differ from the ones assumed. Wait as for any fresh row. No action follows from it;
     - the predicate still says **stale**, and `heartbeat_at` is **unchanged** across passes spanning `3 × (<timeout>
       + reaper interval)` → outcome **`not-reclaimed`**. This bound is UNMEASURED: a point to stop and look, not a
       latency promise. An unchanged heartbeat never turns a row the predicate calls fresh into a stale one, so it
       can never cause a `resume` or any other action: it only ends the wait in a diagnosis.

     On `not-reclaimed` the escalation stops with the tenant **live** (resumed). Its sources stay stopped, and its
     drain record stays in `draining` with the saved list intact. The operator works three named causes, in order:
     1. **No eligible reaper.** No running worker has this tenant as its own or `--claim-across-tenants` on. Start one.
        A new worker reclaims nobody's run during its start-up grace period (`startingUp`,
        `setup.go:7335-7344`), so the check-again bound restarts from the new worker's first reaper tick after that
        grace. The next pass inside the bound is not a second `not-reclaimed`.
     2. **The reapers are holding back.** Their logs show the suspected-stall suppression (`setup.go:7393-7395`), a
        database-trouble skip (`:7349-7351`), or chronic skips (`:6856-6857`). The database's trouble is fixed first.
     3. **The per-tick cap.** The cap warning names this tenant (`:7297-7298`). Wait more ticks.

     Then the operator re-reads the row. If none of the three applies and the row stays held, the case goes to an
     incident with the row's four fields and `heartbeat_at`. Nothing is stranded meanwhile, because the tenant is
     live. The app may also abandon the drain (back-out), which needs no reclaim.
   - **Not offered: a force-fail of a held row, fresh or stale.** A heartbeat that merely looks stale may belong to
     a worker stalled on the database. The reaper's window is built to tolerate that stall (`minimumReclaimAfter`
     and its `maxTolerableStall` term, `setup.go:6356-6359`), and the operator should not substitute a judgement of
     their own. `resume` hands the decision back to the mechanism that owns it.
3. **Phase `live`, `pending_terminal_status` set** → skip. It is in or owes its defer phase on a live tenant,
   so a worker claims it or the sweep expires it (`defer_phase.go:52-64`).
4. **Phase `live`, anything else** (no claim, nothing pending — an internal run the tenant cannot cancel,
   `server.go:2037-2042`, or a visible one the app's cancels never reached) → **one** force-fail with the read
   generation. Its defers then run or expire as any run's do, because the tenant is still enumerated.
5. **Phase `suspended`, not claimed** — whether or not `pending_terminal_status` is set, it cannot be claimed
   now. Two named choices:
   - (i) **keep the defers:** `resume-drained` with the escalation request's `Incarnation`, the one the drain observed
     (the
     operator never looks it up by id; on `0` nothing was sent, and an operator who resumes anyway reads `drop-plan` and
     passes its
     `incarnation`: the route's compare under the row lock then guards only the gap between that read and the write, and
     cannot tell a replacement made before
     the read, so this document says to resume on `0` only for a tenant the operator has identified by other means)
     (`cleatctl resume-drained`, S5c-2b; a fleet that can
     drain serves it, since a drain mutates only off current replies), never the id-only `/resume` or `cleatctl
     resume-tenant`, which can reach a replacement; admin-only,
     `operator_scope.go:147-150`, `api_admin_suspend.go:44-52`), and the app re-runs from phase A. That reopens
     the new-start window, and phase B repeats.
   - (ii) **skip the defers, explicitly:** force-fail with the read generation. If the re-read shows the run
     only **marked** (`terminating`, `pending_terminal_status` set, not claimed), force-fail it **again** with
     the re-read generation. A `terminating` run owes no phase (`defer_phase.go:182-209`) and gets `failed`
     directly under the generation fence (`store_admin.go:376-394`). **This document names that second call as the
     authorisation to skip the run's defers**, so it is never made by accident: the app's helper never makes it.
- **Then:** if repeated reads show run ids that were not there before, a source is still starting runs (step
  1's residue). The operator tells the app which definitions (`DefName`) so it removes the source. In the live
  phase the operator polls `drop-plan` under the same stall rule and hands back to the app, which resumes
  phase A with a fresh stall clock. In the suspended phase, it hands back at step 4 once `drop-plan` reads 0.
- **Back-out, in this order. The drain record's state serializes it against every attempt, the fence and
  the deadline settle every suspend and drop this drain authorized, and the admin `resume-drained` is the commit
  point.**
  **`BackOutDrain` runs it** (Q5's code block): steps 1 and 3-8 are the helper's, **decided from the record
  returned by the flip, never from any option** of the back-out or of any attempt; the app supplies `Flip`, step 2
  (`AttemptsDone`), the operator's reported `resume-drained` (`Resume`, given the record's incarnation) and `Finish`.
  S5's (o6)-(o9) test this helper.
  1. **Flip the state** `draining` → `restoring`, under the lock on the drain's row that `Checkpoint` takes. From
     that commit on, every `Checkpoint` for the `DrainID` returns `ErrDrainAbandoned`, so no attempt sends another
     disable, suspend or drop. The flip returns the record: `SuspendAuthorized`, `AuthorizedWait`, `Fenced`,
     `Unfenced`, `LastDrop`, complete, since no authorization can be recorded after it.
  2. **Wait for the attempts to end.** The app runs attempts as its own jobs and knows which are running. It waits
     for each one to return, and for at most `AttemptTimeout` from that attempt's start, since the helper runs every
     request under a context bounded by it. This bounds the disables; it does not bound a request already on the
     wire, which is what steps 3-4 are for.
  3. **Settle the unfenced authorizations by the clock: only if the record is `Unfenced`** (skipped, with
     step 4, on a store with no suspension, MySQL, `engine/tenant_list.go:181-192`). A record that is only `Fenced`
     skips this step whatever the clock reads; one that is both runs it **and** step 4's fence rule. Read `drop-plan`
     once and keep its `now` as `T0`; then poll
     `drop-plan` until a reply's `now` is **strictly greater than** `T0 + AuthorizedWait`, the largest
     `SuspendDeadline + 2 × ClockStepBackBound` any authorization recorded (never an option). `T0` and every
     reading come only from **current** replies naming the record's incarnation. A legacy reply, a transport error or a
     `5xx` is **unresolved**: no `T0`, no progress, never `droppedResult`; after `UnresolvedReports` of them in a row,
     `ErrBackOutUnsupported{Phase: "wait"}`, state `restoring`, operator request raised. Ordinary polls (current, clock
     not
     yet past) are not counted; the loop is bounded by the context, and a database clock that does not advance is the
     operator's request, not a helper outcome.
     **Why that is enough (argued from the route's contract, UNMEASURED end to end):** every unfenced request this
     drain sent carries `not_after = N + SD`, `N` read **before** its `Checkpoint`, which
     committed before the flip, with `SD + 2B ≤ AuthorizedWait`; `T0` was read after the flip. With `B` the most any
     reading may fall below an earlier one, `N ≤ T0 + B`, so every `not_after ≤ T0 + AuthorizedWait − B`. Once a reading
     exceeds `T0 + AuthorizedWait`, every later one exceeds `T0 + AuthorizedWait − B`, and the routes check `clock ≥
     not_after` after the lock, so nothing this drain authorized without a fence can commit later. Both clocks are the
     database's, read through one route, so no app-to-database skew enters. **`B` is `ClockStepBackBound`, an
     independent statement about the database clock**; raising `SuspendDeadline` instead moves every `not_after` and
     the wait together and adds no margin. A fenced authorization's `Wait` is not in `AuthorizedWait`: step 4's
     bump settles it. **A poll that reads `404`, or another current `incarnation`, ends the wait in `droppedResult`
     (step 5)**: outcome `dropped`, with `LastDrop`'s resend when there is one, and **no** step 4 (there is no tenant of
     this incarnation to resume). It is the same path step 4's guarded `404` takes, so the result does not depend on
     which observation came first.
  4. **The admin `resume-drained`: the commit point that settles deletion (only if `SuspendAuthorized`; always
     then, even if `drop-plan` reads live).** `POST /api/admin/tenants/{id}/resume-drained` with an admin key and the
     strict body `{"incarnation": <record's>}` (`Resume(ctx, tenantID, record.Incarnation)`). **Never the plain
     `/resume`**: a worker without S5c executes that by tenant id and ignores any body (`api_admin_suspend.go:30-72`,
     `auth/tenant_store.go:489-516`), so after a drop and a reuse it would clear the replacement's flag.
     `resume-drained`
     (S5c) is admin only (not in `provisionMayReach`), requires `incarnation` (`400` without it), and is one
     transaction:
     the drop's tenant-row lock (`auth/tenant_drop.go:137` PG `FOR UPDATE`, `:145` SQL Server `UPDLOCK, ROWLOCK`; no row
     →
     `404`), the incarnation compare (`409 incarnation_moved`, nothing written), then `suspended = false` with S5d's
     bump; every reply carries `guarded: true`, and the `200` carries `fence` and `incarnation`. A worker without the
     route answers the admin key with the tenant-tail miss `404 {"error":"not found"}`, no `guarded`, before any
     handler (`cmd/cleat-worker/api_admin.go:88-97`): **no older worker can execute it.** It is an operator action: the
     app holds no admin key, so it raises the request, keeps the state `restoring`, and continues from the reply the
     operator reports. **Not** `cleatctl resume-tenant`: that verb reads the flag first, without a lock, and writes
     nothing when the tenant already reads live (`cmd/cleatctl/suspendtenant.go:85-100`, `:107-113`). The row lock is
     the one the drop takes first and `suspend-drained` takes, so whichever commits first decides, and the reply says
     which:
     - **guarded `200`** → the tenant of this incarnation exists and is live from this commit on. On a `Fenced` record
       it must carry `fence` (it always does when S5d ships with the route, D-G; a guarded `200` without it settles
       nothing). A suspend that passed its checks held the row lock until it committed, so it committed before this
       write and was overwritten.
       **What settles a late request, per request, and with the route contract's precedence:** a request sent
       **with** a fence meets, after the lock, the deadline first: past its `not_after` → `request_expired` (order step
       3);
       inside it → `fence_moved` (step 5), because the bump moved `drain_fence` to a new value of a global sequence,
       past
       every value this tenant id has held in any incarnation. Neither depends on the clock's direction, so a fenced
       request is refused **whatever the clock does and whatever suspends the tenant later, recreation included** (a
       recreated id also fails step 6). A worker without S5d refuses a fenced body `400` (strict decode). A request
       sent **without** a fence was recorded `Unfenced`, so step 3 ran, and its `not_after` is behind every reading
       after
       step 3 (within `ClockStepBackBound`): `request_expired` at step 3 (on an S5d worker that step precedes
       `fence_required`). A pre-S5c worker cannot execute either route (gate `403` or tail `404`, nothing written).
       **Deletion is settled: it did not happen, and it cannot.**
     - **guarded `404`** (a `DELETE` committed first) **or `409 incarnation_moved`** → **`droppedResult`** (step 5),
       outcome **`dropped`**. The app records it, never `restored`, and skips steps 5-7: the schedules went with the
       tenant. The cancelled runs and the drop are what the customer authorized when the app's step-5 `Checkpoint`
       succeeded before the flip, and this document says so: **abandoning after that `Checkpoint` can end `dropped`.**
     - **unresolved**: a report **without `guarded`** (an older worker's tail miss, nothing written; never read as
       `droppedResult`, since it says nothing about the tenant), a transport error, a `5xx`, or a guarded `200` without
       `fence` on a `Fenced` record (S5 (o6d) *fenceless*) → repeat step 4. **Bounded:** after `UnresolvedReports`
       (default 3) such
       reports **in a row** (a resolving report resets the count), `ErrBackOutUnsupported{Phase: "resume", Reports}`:
       the state stays `restoring`, `restored` is never
       written, the operator request is raised with the error, whose `Reports` say which cause each was (an old fleet
       or a balancer pinned to an old worker, against transient errors), and a later `BackOutDrain` continues from the
       same record. The app cannot waive any of this. A repeat is idempotent on the flag and only bumps again.
     A drain whose `SuspendAuthorized` is false skips steps 3-4: no suspend and no `drop-drained` was ever authorized
     (its `Checkpoint` also sets the bit). So does every drain on a store with no suspension (MySQL, D41).
  5. **`RestoreSchedules(record.Incarnation, saved)`: one guarded enable per saved reference, all of them.** **Every enable is the guarded route carrying the record's
     incarnation, compared under the tenant-row lock, and is
     sent only with a key resolving to it** (step 0): a replacement's key, even one published as `Current`, resolves
     elsewhere and sends nothing; a request held after
     authentication across a reuse is refused `409 incarnation_moved`; either way one `drop-plan` read, then
     `droppedResult`. After the resume, so the tenant is live and a lost key can go through the
     recovery route, which refuses a suspended tenant (`auth/tenant_recovery_key.go:100-104`). `Missing` entries
     are reported and need nothing more. **A definitive `401` is not retried, and the helper reads `drop-plan` before
     naming it:**
     `404` or another current `incarnation` → `droppedResult` (outcome `dropped`; the id may now name a replacement,
     which gets no request: no resume, recovery or restore);
     legacy or a transport error → unresolved, bounded as step 3's (`Phase: "final"`); the record's →
     `DrainKeyLostError` with it, and the app takes step −1's
     **incarnation-bound** recovery, then `BackOutDrain` again. The drain stays `restoring` meanwhile, so the record
     says the restore is owed.
  6. **`RestoreSchedules(record.Incarnation, saved)` again: the verify pass, run only after a pass 5 with no `Unproven`**, checking its key's incarnation afresh.
     Re-enabling is idempotent. This pass re-enables a
     schedule whose disable was already in flight at step 1 and landed after step 5.
  7. **The final read: a current `drop-plan` naming the record's incarnation must say `suspended: false`** (a `404` or
     another current `incarnation` here → `droppedResult`, outcome `dropped`; a legacy reply is
     unresolved and repeats the read, bounded as step 3's, `ErrBackOutUnsupported{Phase: "final"}`). After steps 3-4
     nothing this drain sent can
     suspend the tenant, so `true` here means someone else suspended it (an operator, outside the drain). The
     back-out does **not** resume a suspension it did not make: it leaves the state `restoring` and raises an
     operator request naming the tenant. A drain whose `SuspendAuthorized` is false reads the same field, for
     the same reason. **An unbound record (`Incarnation` 0) compares nothing and binds nothing:** it authorized and
     saved nothing (`Checkpoint`
     refuses `inc == 0` with `add` or `auth`), so step 7 needs only a current reply, whatever its `incarnation`:
     `suspended: false` → step 8; `true` → as above;
     `404` → step 8 with `Gone` set. It never reaches `droppedResult`: nothing ties the tenant the id names, or no
     longer names, to this drain.
  8. **State → `restored`.** This is the clearing rule's one back-out site. Steps 5 and 6 must have returned `nil`,
     step 4, when it ran, a guarded `200`, and step 7 `suspended: false` (or, unbound, `404`). A reference is settled only by a guarded `200` or `404` in **both** restore passes of the same call; no
     reply that is a `501` and no caller input settles one (below).

  **A guarded `501` on a restore settles nothing.** Pass 5 sends one guarded enable per saved reference, all of them,
  without stopping at the first `501`. If any ended `501`, `BackOutDrain` returns
  `ErrBackOutUnsupported{Phase: "restore", Unproven}` **without running pass 6**, and the state stays `restoring`.
  Pass 6 runs only after a clean pass 5, and a `501` there ends the same way. There is no retry loop inside a call: a
  `501` is a startup decision, so the same call cannot change it. Step 8 is reached only with `Unproven` empty in both
  passes. The reason is that a `501` is a reply about the request that carried it. Each worker decides its `501` at
  startup, so a fleet mid-deploy is mixed. A disable can commit at one worker with its reply lost, and the client, a
  transport or an intermediary can re-deliver it to another worker that answers `501`. Nothing the helper receives can
  show which delivery committed, so no record of replies can prove "never disabled". **No caller input settles a
  reference either:** `BackOutOptions` has no reference list, and no option, callback result or record field lets the
  app mark a reference restored. `Finish(…, "restored")` is called only when every saved reference ended `Enabled` or
  `Missing` in both passes of one call. The app owns its store and can write it directly, and the design's guarantee
  covers what the helper writes, as it does for every other rule. Three things are declined:
  - **Uniform wiring as a requirement.** A rolling deploy, or one worker restarted with `--plugin-db`, is non-uniform
    by construction, and nothing a worker records shows which worker an earlier disable was delivered to.
  - **Settling by a read of the schedule.** On a sharded store `GET /api/schedules` merges shards first-copy-wins
    (`engine/sharded_store.go:1371-1391`), so a read can show an enabled copy while another shard's copy is disabled.
  - **An operator attestation that the helper verifies.** It needs a new admin route, a server-side table and a
    migration, all to close an app record on topologies where the drain already cannot run.

  **What `Unproven` raises, and why no manual repair is prescribed.** The operator request names the tenant, the
  record's `Incarnation` and the `Unproven` references, and says what they are: **schedules that may be disabled on
  incarnation I1, which this deployment cannot re-enable under the incarnation guard.** It is a report and asks for
  no write; every reference stays in `Saved` and `Gens`. The only enable with an enforced incarnation guard is the
  guarded route, whose compare of the authenticated, requested and locked incarnation runs under the drop's
  tenant-row lock in the write's own transaction (`auth/tenant_drop.go:137`, `:145`), so a drop, tombstone clear and
  recreate that lands after any earlier check is refused by the write itself. The unguarded enable takes a name and a
  scoped store and compares nothing (`cmd/cleat-worker/server.go:3235-3241`; `auth: authTenant`,
  `routes_core.go:288-289`; the plugin `PUT /schedules/{id}`, `plugins/scheduler/routes.go:23`, `enabled` arm
  `:262-275`). A separate check before it is a time-of-check/time-of-use gap, and so is the tenant key on its own: a
  request authenticated before the drop and held to after a recreate reaches the replacement's same-named schedule.
  So this document names no unguarded write. Nothing in the design needs an operator to write in a tenant's data
  plane, so no act-as is relied on and the 2026-09-15 decision is untouched. The request is acted on by one of two
  follow-ups:
  1. **A later `BackOutDrain`, sent by the app with I1's tenant key from its own `KeyStore`** (step 0's binding), once
     the operator reports that the fleet serves the guarded route (for example after removing `--plugin-db`, or a
     rolling deploy finishing). Both passes answer guarded `200` and the record ends `restored`. A lost key goes
     through step −1's incarnation-bound recovery route first, then `BackOutDrain` again (the recovery route refuses a
     suspended tenant, `auth/tenant_recovery_key.go:100-104`, and the tenant is live after step 4).
  2. **The tenant's removal**, which retires the record (the clearing rule above).

  The record stays `restoring` meanwhile: it is the visible record that a restore is owed, and **a history of `501`
  replies does not close it**. Independent evidence would have to show that no delivery of any disable this drain sent
  can ever commit: no worker served the guarded schedule route from the first send onward, and no held delivery can
  still reach one. The guarded schedule routes carry no deadline, and a fleet that later serves the route could
  commit a held delivery, so this document offers no app-side close and names no condition for one. The cost is one
  `restoring` row per drain whose restore met a `501`, with the tenant live and nothing waiting on it. An app avoids it
  by not starting another guarded drain on such a fleet: the first `ErrDrainUnsupported{LockUnavailable}` or
  `{UnguardedListings}` tells it the fleet cannot serve the drain, and D-H sends it to the plain two-step drop on an
  unsharded deployment that meets the co-location precondition (Q5), whose completion retires the
  record. With `--plugin-db` the route remains reachable as an engine-only delete, and a completed deletion on a
  separate plugin database is outside this design. This is not a deadlock: the tenant is already live (step 4
  precedes step 5) and nothing waits on a `restoring` record.

  The runs cancelled in phase A stay cancelled. That is the drain's one irreversible effect short of the drop, and
  the step-0 preview is where the customer sees it.
  **The residual, stated (UNMEASURED): a disable request still on the wire after step 6**, which means one held past
  `AttemptTimeout` and past two restore passes. **It can land only on the bound incarnation** (the route's compare),
  never on a replacement. A suspend or a `drop-drained` cannot commit after step 4 (above). The schedule routes carry no deadline, so no
  client-side check closes
  the disable case, for the same reason the rotation section gives for a lease recheck (the pause can fall after the
  check). If it happens, the schedule is in the saved list (`Checkpoint` ran before the send), so it is visible, and
  one more `RestoreSchedules` repairs it. Closing it would need the two schedule routes to take the same
  `not_after` as `suspend-drained`; that is two routes in two places (core and the scheduler plugin), and a
  disabled schedule is visible and repairable where a late suspend was not, so it is not proposed.
**The app's point of no return is the suspend's `Checkpoint`, not the suspend itself.** A provision key may suspend but
not resume: the gate leaves resume out on
purpose (`operator_scope.go:147-150`) and the handler refuses it again (`api_admin_suspend.go:44-52`). Before any
authorizing `Checkpoint` has succeeded, the app
abandons alone: back-out steps 1-2 and 5-8, with nothing to undo but the cancelled runs. From that `Checkpoint` on, a
suspend may be on the wire whether or not one ever
landed, so back-out needs the admin `resume-drained` of step 4 to settle it (D-F). This document says so in the
customer-facing flow's warning, at step 3.

**Residue to state:** egress allowlist honoured up to 30 s; audit row not atomic with the drop; a start that read the
flag before the suspend can insert a run that the
drop deletes (`tenant_drop.go:33-37`). A suspension made outside the drain with the plain `/suspend` or `cleatctl
suspend-tenant`, which check nothing, can
land just after a cancel marked a run, and strand that run's defers. The remedy is procedural: an operator suspends a
draining tenant with `suspend-drained` or not at
all. The same holds for the plain `/cancel` (untouched) and a run cancelling its own children: neither takes the
tenant-row lock, so either can mark a
start-after-count run just before a suspension commits. The start-after-count run that no cancel reaches stays `pending`
and unclaimable on the suspended tenant: that
is a **deliberate trade**, a visible stall that rule 5 handles, in place of stranded defers. An `Unfenced` record
assumes the database clock never steps
back by more than `ClockStepBackBound`; a `Fenced`-only one assumes nothing about the clock. A `resume` made outside the
drain by a pre-S5d binary does not move the
fence; back-out's own `resume-drained` is verified by its guarded reply. **The guarantee is the drain's, not the
server's:** the plain `DELETE` stays reachable by
an admin key and by a provision key on a tenant its principal created (`auth/operator_scope.go:172-173`), with no
deadline and no fence, so a second caller can still
drop a tenant mid-drain; the helper never sends it. Likewise back-out never asks for the plain `/resume`; an operator
who answers the request with it (or
`cleatctl resume-tenant`) instead of `resume-drained` is outside the guarantee, and the report then lacks `guarded`, so
it never settles step 4. **`cleatctl
drop-tenant` (DSN) stays as the operator break-glass; no HTTP drop verb in cleatctl.** It writes no tombstone itself
(the Go route does, `tenant_drop.go:24`); the
routine itself does not check either (READ: `cmd/cleatctl/droptenant.go:260-300` goes from the row-count preview and
confirmation straight to `admin.drop_tenant`; the current routines, `migrations/postgres/024_a_retention_sweep_leaves_a_cutoff_record.sql:76-219`
and `migrations/mssql/026_the_change_feed_tables_exist_and_are_off.sql:267-374`, contain no suspension or unsettled-run
test). **An operator using it to delete a tenant must first establish the co-location precondition (Q5, before the plain
two-step drop's steps), then suspend the tenant and confirm zero unsettled runs, by hand; none of the HTTP route's
preconditions or its tombstone apply** (the Go route writes the tombstone, so a DSN drop leaves none). The
co-location precondition is not optional here. `cleatctl drop-tenant` runs `admin.drop_tenant` on one connection,
dispatched by dialect, and exits 1 on the routine's error (`cmd/cleatctl/droptenant.go:280-305`). Each routine deletes
only within the one database that connection names. On PostgreSQL that is the core tables and the tables in the
**local** `admin.plugin_tables` registry (`migrations/postgres/024_a_retention_sweep_leaves_a_cutoff_record.sql:167-199`).
On SQL Server it is every local table with a `tenant_id` column, found through the catalogs
(`migrations/mssql/026_the_change_feed_tables_exist_and_are_off.sql:324-349`). So where a separate plugin database
holds the tenant's rows, the command can succeed and leave them, enabled schedules among them: the same engine-only
gap as the HTTP drop. Without the precondition it is an engine-only delete, and this design has no completed deletion
for that deployment. Run once per shard, it is the declined sharded procedure (above). End-to-end behaviour is
UNMEASURED.
**The break-glass exports first.** The export is taken immediately before it, with 3a-3d and the same stop rule,
over the same database it will use. **Its export DSNs carry `search_path=<schema>` exactly as in 3a** (on PostgreSQL;
the login's default schema on SQL Server), and 3a's `SHOW search_path` and `to_regclass` checks run over each of them:
`drop-tenant` takes the schema as its own `--schema` and pins its connection's `search_path` itself
(`cmd/cleatctl/droptenant.go:168-176`), and `audit export` does neither (`cmd/cleatctl/main.go:111`), so the same
`--db` without `search_path` exports nothing on a non-`public` schema. Its output reports no chain end
(`droptenant.go:308-314`; its usage text says to export first, `:327-329`), so the comparison cannot be made there:
no chain end is reported, so a record written after the export is not detected; only the held full-stop path, whose
role or login hold is shown by a refused connection and lasts until the delete commits, makes the export complete;
session lists alone do not. 3a's binding checks (both tables) and 3c's count reconciliation run over each export DSN
here too. **And the relation set is fenced and checked through it.** On PostgreSQL, the routine runs **inside**
*Quiescence* step 5a's fence session, which takes the registry lock and then the inventoried relations' locks,
re-inventories them to show the lock covers them, refuses its probes, and commits only if the relations the routine
holds `RowExclusiveLock` on are the exported ones, read from `pg_locks` (5a (vii)). `cleatctl drop-tenant` itself is
not the PostgreSQL break-glass on this path, because it commits the routine on its own connection before anything can
check it (`droptenant.go:299`); its `--dry-run` preview still applies. On SQL Server, where no such fence exists,
`cleatctl drop-tenant` goes ahead only with the owner's acceptance of loss in a relation made eligible after 3a.
Without the check, whatever each registered name resolves to when the routine runs decides what is deleted, after the
last export (the break-glass deletes from the relations registered, and named, **when it runs**, not when 3a ran); a
schema rename rebinds a name with no lock an operator can hold, so on PostgreSQL only the identity check in the drop's
own transaction closes it. backendkit
gets `SuspendTenant`, `DropPlan`, `DropTenant` (S5a; the plain `DELETE`, with a required audit disposition:
`AcceptAuditLoss()`, and from S5k `ExpectAudit(…)`, which sends `drop-checked`; a completed deletion only under the
co-location precondition, established with evidence covering past workers, Q5; called after the operator's audit
export, D-E) and, gated on D-I (S5), `RestoreSchedules`, `SuspendTenantDrained` (the fenced suspend; the
helper's only suspend), `DropTenantDrained` (step 5; the helper's only drop; bound by the co-location precondition
like `DropTenant`), `BackOutDrain` (back-out steps 1, 3-8),
and the drain helper `DrainTenant`, which runs steps −1 to 3 and
returns `ErrTenantKeyLost` (as `DrainKeyLostError`) / `ErrRecoveryInProgress` / `ErrKeyManagementUnavailable` (step −1,
nothing sent), `ErrDrainBlocked` /
`ErrDrainUnsupported` (the stall rule), or `ErrDrainAbandoned` (a `Checkpoint` refused; nothing further sent).

## 7. Q6 Fairness at scale
**Measured (cleat#4712, idle database, one worker, every tenant empty):** a pass is 63 ticks at N=1,000 and 626 at
N=10,000; one pass 1.3-1.4 s (PG) / 1.5-1.9 s (SQL
Server) warm at N=1,000, 18.9-19.2 s / 32.6-53.2 s at N=10,000; SQL Server cold first pass 9.6-13.5 s at N=1,000;
4.3-4.4 (PG) and 5.5 (SQL Server) statements per
tenant visit; a SQL Server login cohort every 5 minutes reopens every tenant pool (`mssql_store.go:517`) and slows that
pass 3-13×. The run names are the note's.

**Separate the two clocks.**
- *Sweep time:* ceil(N/16) ticks back to back while a pass is incomplete (`setup.go:4225-4229`). For N in the hundreds
  that is 19-38 ticks; DERIVED from the measured per-tick p50 (20-28 ms at N=1,000) as roughly
  0.4-1.1 s, idle, one worker.
- *Sleep:* after a completed empty pass, 1×-5× `--poll` then `--idle-pass-period` (30 s). On SQL Server, and on PG with
  NOTIFY down, a new run in an idle tenant waits up to sweep + period.

**The busy-tenant bound (READ, then DERIVED).** `limit` is at most 20 (`setup.go:4031`) and at most the free slots
(`:11046-11064`), minus sticky claims. The share is
`limit / len(chosen)`, min 1 (`rotating_claim.go:199-203`), over the ≤16 tenants **visited**, not the tenants with work,
and unused share is not redistributed. With the defaults the share is 1. **[Superseded, READ 2026-12-27: a second round after the visit loop (`rotating_claim.go:233-243`) gives tenants that used their full share more, so "unused share is not redistributed" and "at most `share` per visit" do not hold in the tree.]**
- **The ceiling the code fixes (READ): claims per visit.** One bursting tenant among N idle ones gets at most `share`
  claims per visit — 1 with the defaults — whatever the tick costs.
- **Ticks between visits (READ, argued):** with a stable list and every tick visiting its full 16
  (`rotating_claim.go:97-127`, `:189`), about N/16 ticks — 19 at N=300, 38 at N=600 (ceil). More when a tick
  stops early because the batch filled (`:211-213`; the cursor resumes after the last tenant visited, `:246-250`), and
  the exact gap varies with where the cursor wraps. So it is not a fixed number.
- **Rates, a conditional illustration (DERIVED, UNMEASURED under load):** the idle p50 tick row of cleat#4712
  (`idle-pass-burst-and-idle-cost-measured.md:92`) prices a tick; the loop does not sleep while work is found (10 ms
  after a full batch, `setup.go:4289-4290`).
- **Per worker, not per deployment.** The cursor is worker-local (`tenantRotation` with its `lastServed`,
  `rotating_claim.go:31`, `:46-48`, `:102`, `:141`), so each worker visits the bursting tenant on its own
  schedule. This document gives no deployment total: workers' visits are not coordinated, so it is neither a multiple of
  the per-worker figure nor bounded by it in any way the code fixes.

**Assumptions behind "every tenant is reached":** a stable list (a cursor tenant that disappears restarts the rotation
at the front, `rotating_claim.go:110-118`, which
under steady create/drop churn favours the front — UNMEASURED); free capacity (`reserveClaim` 0 ⇒ no claim); a tick that
fills the batch early stops early and the
cursor resumes after the last visited (`:211-213`, `:249`); a tenant whose store will not open still advances the cursor
(`:220-229`).

**Recommendation.** For idle sweep cost at N in the hundreds: acceptable, on the cleat#4712 evidence (N in the hundreds
is below the N=1,000 row), **conditional on**
the under-load measurement the owner already chose (`cleat-4712-burst-under-load`) showing no harm. No weighting, no
shared counters. **What has to change:** the
per-visit share for the case clew meets — one org bursting while hundreds idle. Make the share work-conserving inside a
tick: after the visit loop, give remaining **[Superseded, READ 2026-12-27: the "extra bounded round" this recommends is already in the tree (`rotating_claim.go:233-243`).]**
capacity to tenants that returned their full share this tick (one extra bounded round). Worker-local, unweighted, adds
statements only when work exists. Slice S7, with
its own before/after measurement. On SQL Server also note the session-per-tenant and login-cohort cost from cleat#4712,
recommendation 4. All of this is UNMEASURED beyond the cited rows.

## 8. Routes, auth and named errors
Each route lists its replies from its own handler:
- Every route below that calls `provisionActor` answers `403` to a key without operator scope and `501` to an
  authorized operator request on MySQL or a sharded worker (`api_admin_provision.go:94-104`, `:307-317`).
- create: 403 non-operator / 501 (MySQL or a sharded worker, `provisionActor`), 400 body/ids, 409 RLS bypass (D82), 409
  `name_taken`/`tenant_differs`(+`fields`)/`tenant_exists`/`tenant_id_dropped`, 404 org, 413 body
  (`writeProvisionError` `:283-298` covers only the create).
- confirm: 403/501 (MySQL or a sharded worker), 400 tenant id / body / `key_id`, 404 (missing or not this creator), 409 `no_provisional_key`
  (`:224-281`).
- suspend / resume: 405 method, 403/501 (MySQL or a sharded worker, `provisionActor`), 400 tenant id, 403 resume by a non-admin key
  (`api_admin_suspend.go:44-52`), 404 (absent, not this creator, or made offline: one body), 500
  (`api_admin_suspend.go:30-65`), and on success `200` with `{tenant_id, suspended}` (`SuspendTenantReplyWire`,
  `:71`) for both suspend and resume.
- drop-plan: 400 id / default tenant, 404, 403/501 (MySQL or a sharded worker, `api_admin_drop_plan.go:36`), 500
  (`api_admin_drop_plan.go:31-96`).
- drop: 403/501 (MySQL or a sharded worker, `api_admin_drop.go:59-62`), 400 id / default / `X-Confirm`, 404, 409 `not_suspended`/`unsettled_runs`(+count), 200 `already_dropped`
  (`api_admin_drop.go:54-122`).
- proposed (S5t): the tombstone route's `409 audit_rows_remain` (a row of the id remains in a registered audit schema) and
  `409 audit_moved` with `phase: "release_inventory"` (the inventory changed under the lock) or
  `"comparison_identity"`; `drop-checked`'s audit refusals `409 audit_unchained`, `409 audit_moved` (S5k).
- the tenant key routes the helpers call: mint `409 key_limit` at 25 live keys (`api_keys.go:218-224`); revoke `409
  last_key` without `force` (`api_keys.go:258-276`), `404` for a key id that
  is not the tenant's; list capped at 200 rows (`tenant_keys.go:32-33`). Scope: tenant key only.
- tenant cancel: `404` for an internal run, same body as a miss (`server.go:2037-2042`); pre-emptive cancel of a settled
  run `409` (`server.go:2070-2072`). Admin `force-fail`: `400` without `X-Confirm: force-fail`
  (`api_admin.go:373-376`); admin scope only.
- `GET /api/keys` (the helpers' liveness probe): `501` key management not available, `403` without `--require-auth`,
  `401` no or bad tenant key (`api_keys.go:95-106`) — mapped to `ErrKeyManagementUnavailable`
  (403, 501) and the reload rule (401).
- admin `force-fail` body `{generation, error_message, error_code}` (`wire_core.go:528-533`); a stale generation is
  refused by the store's fence; a run owing defers answers `200 {"status":"failed"}` while only
  marked `terminating` (`store_admin.go:372-374`, `api_admin.go:389`).
- admin `force-fail` `409`s are two: `{"detail":"generation_mismatch"}` (another writer moved the run) and
  `{"detail":"state_conflict"}` (settled) (`api_admin.go:469-487`); the operator re-reads before anything else (Q5).
- the schedule listings, `GET /api/schedules` and `GET /schedules`, carry **no** `X-Cleat-Schedules-Guarded` header in
  this design (reserved for D-I, Q5 step 1). The plugin list answers
  `500 {"error":"failed to list schedules"}` on a scan error or `rows.Err()` instead of a partial `200` (S5p). No new route
  carries coverage.
- plus the proposed quota routes', `?live=true`'s, `unsettled_internal_runs`' and `cancel-guarded`'s (`409
  defer_phase_in_progress`, `409 state_conflict`, `404`, each with `guarded: true`) behaviour (marked proposed).
- proposed: `cancel-guarded` `409 {"detail":"tenant_suspended"}` (with `guarded: true`), decided under the tenant row
  lock; `suspend-drained`: `200`, `409 {"detail":"unsettled_runs", "unsettled":n}`, `409
  {"detail":"request_expired"}`, `409 {"detail":"fence_moved"}` (S5d), `400` (bad tenant id, `not_after` or
  `fence`), `404` (as `/suspend`'s miss), `403` at the scope gate for any method but POST from a provision key, and on
  an older worker the tenant-tail miss `404 {"error":"not found"}` with nothing written (`api_admin.go:88-97`);
  `drop-plan` gains `"now"` and `"fence"` (S5d); with S5d every write of `false` bumps `drain_fence`.
- proposed: `drop-drained` (`POST`, `X-Confirm`, `{not_after, fence}`); served on PostgreSQL and SQL Server; not built
  until D-I (S5c-2b); a completed deletion only under the co-location precondition (Q5), whoever sends it: the drop's replies (`api_admin_drop.go:54-122`)
  plus `409 request_expired` and `409 fence_moved`, decided after the lock and before
  `not_suspended`/`unsettled_runs`; both drained routes mark every reply `guarded: true`; on an older worker the
  tenant-tail miss `404` (no `guarded`), nothing written. Both drained routes: `400` for an unknown body
  field (strict decode, from the first release) and, with S5d, `409 {"detail":"fence_required"}` for an absent `fence`;
  `drop-drained`'s `already_dropped` is answered only to the creator and only for the tombstone's own fence
  (another fence → `409 fence_moved`). Both require `incarnation` (`400` when absent) and answer `409
  {"detail":"incarnation_moved"}` for another one, live row or tombstone; `drop-plan` gains `"incarnation"`. proposed:
  `resume-drained` (`POST`, admin only, strict `{"incarnation"}` required): `200 {suspended, fence,
  incarnation}`, `400`, `404` (no row), `409 incarnation_moved`, all with `guarded: true`, and on MySQL `501`, as the
  create route (D41; back-out never sends it there); on an older worker the
  tail miss `404` (no `guarded`), nothing written. The plain `/resume` is unchanged and takes no body.
- proposed: `recovery-key` with S5c-2b's optional `incarnation`: `409 {"detail":"incarnation_moved"}` for another
  incarnation and an older worker's `400` (strict
  decode, `cmd/cleat-worker/api_admin_recovery_key.go:141-147`), nothing minted in either; its other replies unchanged
  (`auth/tenant_recovery_key.go:47-48`, `:100-113`).
- proposed, tenant key only: `set-enabled-guarded` (core `POST /api/schedules/{name}/…`, plugin `POST
  /schedules/{id}/…`; strict `{"enabled", "incarnation"}`): `200`,
  `400` (unknown or missing field), `404` (no such schedule), `403 {"detail":"incarnation_unauthenticated"}` (the key's
  resolution reported no incarnation) and `409 {"detail":"incarnation_moved"}` (the authenticated, requested and locked
  incarnations disagree, or no tenant row), nothing written in either, MySQL `501`, all
  `guarded`; an older worker's unguarded `404`, nothing written; on `--plugin-db` or a sharded deployment whose lock
  cannot be taken in the schedule store's database, `501 {"detail":"incarnation_lock_unavailable"}`, `guarded`, nothing
  written (Q5 step 1; S5e (o9)). `cancel-guarded` adds `400` without `incarnation`, `403 incarnation_unauthenticated`,
  `409 incarnation_moved` and, with S5e, MySQL `501`, under the same contract (Q5 step 0). `GET /api/keys` and these
  routes reply with `X-Cleat-Tenant-Incarnation` (absent on MySQL and on an older worker). Which refusal a request gets
  is decided by Q5's route-contract order, which this document states once and this table cites.
Scope column: admin / provision (with the creator rule). `suspend-drained`'s and `drop-drained`'s rows read "admin;
provision (own tenant), POST only", which needs their entries in `provisionMayReach`
(`auth/operator_scope.go:175`, slice S5c).

## 9. Owner decisions
One table. A recommendation starts with its verb. Paragraphs below it carry only reasoning that does not fit a cell.

| ID | Question | Recommendation | If the other answer | Blocks |
|---|---|---|---|---|
| **D-A** | May any non-tenant credential act in a tenant's data plane **beyond the two paths that exist** (admin instance operations, `routes_core.go:609-638`; the creator's replay-mint while the tenant has no live permanent key, `tenant_provision.go:421-437`)? | Refuse: no general act-as, no data-plane (c). Nothing in this design writes in a tenant's data plane with an operator credential, so the 2026-09-15 decision stands. | Reopens the 2026-09-15 invariant (a grouping grants visibility, never access). | Q2, Q5 |
| **D-B** | The creator's replay already issues a key under the condition Q2 states as an access property (`tenant_provision.go:428-437`). Accept that as a recovery path, or add a rule? | Accept. The condition is one the app controls (it keeps a permanent key live), each use is audited on the tenant's chain (`api_admin_provision.go:189-193`), and the alternative sends every lost key's replacement secret, among hundreds of tenants, through an admin operator (the `recovery-key` reply, `admin-api.md:296`). Until it is decided the default lost-key path is the `recovery-key` route with `AdoptRecoveryKey`, which works under either answer (Q2). | Replay mints only for a tenant that has never had a confirmed key, which sends every later recovery through the admin `recovery-key` route (slice S8). A provision key does not get that route itself either way. | S4b, S8 |
| **D-C** | May a provision key set quotas on tenants it created? | Allow, with the same creator rule as D54. | Quotas stay admin-only. | quota routes |
| **D-D** | Does `--create-tenant` stay as the bootstrap? | Keep it; the Q1 table lists what it does not do. | Remove it once the API exists. | none |
| **D-E** | Is the audit trail exported before **any** drop (the plain `DELETE`, `cleatctl drop-tenant`, `drop-drained`, and once S5k ships `drop-checked`; app-initiated or operator-initiated), as an operator step over the DSN, or accepted as lost? Until S5k, is a record appended after the drop's sampled head kept by a **held** full stop (writer roles or logins refused until the delete commits), or is its possible loss accepted by the owner for each drop? After S5k, who accepts loss on an unchecked drop, and where is that recorded? And is a dropped tenant's id ever reused? | Export it, after the suspend and before the drop (Q5's plain steps, step 3), from the drop's own database: first **inventory every audit relation the drop will delete** (every registered, existing `audit_events` and `audit_chain_heads`, in every schema, step 3a), then export **each schema that holds any of the tenant's rows**, each over a DSN bound to that schema and repeated until two exports agree on each chain's head, and compare the drop's reply (`seq` and `hash`) with the export of the schema the drop reads. A schema holding the tenant's rows that cannot be exported stops the procedure unless the owner has accepted that schema's loss for that drop. Only where the inventory finds no audit relation, or none holding any of the tenant's rows, is there nothing to export, and the stop rule does not apply. **Matching heads show coverage through the sampled head, not that nothing was lost**, and equal heads without equal counts are not even that: each export's per-stream `events` must equal the inventory's count for that stream (step 3c), or a row the export does not select is deleted while every head agrees. **Each kept file is verified** with the tree's reference verifier, so every drop's 3c, and every disposal, needs `python3` and a checkout of the fleet's release: a standing operator cost. The verifier, its `--require-full` and `--expect-unchained` flags and `cleatctl audit export` itself arrived in one commit (`c4304a51`, 2026-09-24; first in v0.3.0, by `git tag --contains c4304a51`), so every fleet whose trail this procedure can export has them; the disposal also needs S5t's `compare-deleted`. **Verification narrows the swap hole; it does not close it for unchained rows.** A row with no `seq` is covered by no hash, so an export binds it by count alone, and a substitute holding the same chained rows and the same number of other unchained rows passes every check. So a drop whose inventory or kept export counts any unchained row deletes them only with the owner's acceptance, for that drop, of their loss, with their count, recorded with the drop; from S5k, `drop-checked` refuses `409 audit_unchained` without it. **And a chained row edited in place** (its `row_hash` and the head left alone) and hidden from both exports by the same kind of swap is deleted by the drop with contents no export holds. Those contents do not hash to the row's own stored hash, and the export's copy does, so nothing the chain authenticates is lost; the drop does not re-hash what it deletes, which would read every row of the tenant inside the drop's locks. The disposal, whose sets are a post-drop chain's, does (step 4). **Until S5k ships**, an append can commit after the drop reads the head and before it deletes (step 3's *Quiescence*). So a drop whose trail must be kept whole uses the **held full-stop path**: every login that can write the audit tables, directly, through a role it can `SET ROLE` to, or through a definer function, and that a cleat process has used or might have used, is refused new logins (`NOLOGIN`; `ALTER LOGIN … DISABLE`) from before the final exports until the post-drop re-inventory. Named administrator logins that no cleat process uses are listed in the drop's record and not held. The hold is shown by a refused test connection, and the drained sessions by a session query that listed the workers while they ran. The drop then goes through the break-glass, with the relation set fenced from before the inventory until it commits. On PostgreSQL the routine runs inside an operator session that holds the registry and every inventoried audit relation, shown by refused lock probes, and that commits only if the relations the routine locked for deletion, read from `pg_locks`, are the exported ones, which no schema rename can evade. The post-drop re-inventory waits until every session the fence held back has ended. On SQL Server, where no lock can fence the catalogue, the break-glass goes ahead only with the owner's acceptance of loss in a relation made eligible after the inventory. Every other drop, including any where the hold cannot cover every write path the listing finds, goes ahead only with the owner's **explicit acceptance, for that drop, of possible loss of records appended after the sampled head**, recorded with the drop. **Build S5k before routine app-initiated drops.** It adds `POST /api/admin/tenants/{id}/drop-checked`, which requires the exports' heads and counts in `X-Audit-Expect` and refuses with nothing deleted unless it reads exactly those under the writer's locks, over the same relation set it then deletes from, and only for the tenant incarnation step 1's `drop-plan` reported (`X-Tenant-Incarnation`; a delayed request reaching a reused id is refused `409 incarnation_moved`); a drop that accepts loss is incarnation-bound only on the same route, with `X-Audit-Loss: accepted` in place of the expectation, and the plain `DELETE` stays bound to the id. A worker without S5k answers that route a `404` with no `reason` (or `403` to a provision-scoped key), so in a rolling upgrade a checked drop either runs checked or does not run; backendkit never retries it as a `DELETE`. **After S5k the owner's acceptance is in the request**: the plain `DELETE` requires `X-Audit-Loss: accepted` and answers `400` without it, and the worker logs every accepted-loss drop at WARN with the tenant, the caller and the operator. The caller that sends that header is the one accepting the loss, so an app sends it only where its owner has decided that tenant's trail may be lost; backendkit offers no drop without one of the two dispositions. A post-drop chain (an append that waited out the drop) is exported and then deleted over the DSN, in a transaction that holds the tombstone row (step 4). **A dropped id is not reused**: the tombstone stays as its reservation, and reuse is never needed, because the provisioning key is a random `tenant_id` the app generates per org creation and persists before its first request (Q1), so an org re-created after a drop gets a new id. Where the owner wants an id back, the tombstone is released only after every process that ran before the drop committed has exited, under a held full stop, and then only through the tombstone route, whose own transaction is the last check that no audit row of the id remains (S5t). Every app-initiated drop is an operator-assisted flow until an HTTP export exists. | Accept the loss. The tombstone keeps only where each chain ended, in the first registered audit schema only (`auth/tenant_drop.go:23-31`, `:366-370`), which proves an export of that schema complete through the sampled head but cannot replace one, and says nothing about a second schema. **Or keep the plain `DELETE` unchanged after S5k**, with `audit_expectation: none` in the reply and a WARN line: scripts that drop today keep working, at the price that the call an app makes by default is the one that may lose records, and the only record that its owner accepted that is a reply that can be lost. **Or allow reuse after two empty re-inventories**: an append queued before the drop can still arrive after both and join the new tenant's chain (step 4). | S5k (the checked route, the plain drop's `X-Audit-Loss` requirement, the head locks, the count, the refusal, the unchained rows' refusal) is recommended before routine app-initiated drops; S5t (the reservation's lock and the tombstone route's audit check) before any tombstone release; S5a's doc comments name both |
| **D-F** | May a provision key resume a tenant it suspended itself? | Refuse for now. Resume is admin-only on purpose (`operator_scope.go:147-150`), and a self-only resume needs the tree to record **who** suspended; it records only the flag (`auth/tenant_store.go:507-516`; a boolean column, `migrations/postgres/001_schema.sql:231`), a schema change for a back-out an operator can already perform. The consequence, stated in Q5: the suspend's `Checkpoint` is the app's point of no return, because back-out then needs an admin `resume-drained` (step 4). | Add a suspender column and a self-only resume. | S5c |
| **D-G** | Ship S5d (`drain_fence` from a global sequence, one migration per dialect) with the drained routes, or rely on a stated `ClockStepBackBound`? | Ship S5d, and the helper authorizes only with a fence by default: a back-out whose record is fenced needs no clock wait and no clock assumption, and the default fails closed (`ErrDrainUnsupported`) until the fleet answers with `fence`. | Drop S5d and make `ClockOnly: true` the only way to drain (every record `Unfenced`, every back-out waits), leaving a stated residue: a clock step beyond the bound after back-out can let a delayed suspend or `drop-drained` commit after `restored`. | S5d |
| **D-H** | No listing worker can establish fleet-wide schedule coverage from its own dialect, flags or validator, or from this repository's history (Q5 step 1). Gate the guarded drain (S5c-1, S5c-2a, S5c-2b, S5d, S5e, S5) on D-I's enforced mechanism, and ship the plain two-step drop, under the co-location precondition, as the only deletion for every unsharded deployment on both dialects? | Accept. Both classes use settle, suspend, export the audit trail (D-E), then `DELETE` with `X-Confirm` (`api_admin_drop.go:54-122`), in Q5's order. The classes are (1) an unsharded worker that links the scheduler plugin and (2) a plugin-less build on an unsharded store, on PostgreSQL and SQL Server. Each verb is a deletion **only when no worker that serves or has served the engine database, whatever it links and whatever build it is, runs or has run with `--plugin-db`, or with a shards file listing the engine database beside another database**, or every such other database holds no row of the tenant. The operator establishes that from evidence covering past workers and every shards file ever deployed, as well as current ones (Q5's precondition): today's flags cannot show what a worker ran with before (`plugin_db.go:16-48` has no plugin condition; `server.go:3796-3801`), and a shard removed from a shards file keeps what was written to it (`engine/sharded_store.go:1364-1369`, `:1400-1405`). **Where that history is missing, it is not established.** Otherwise the `DELETE` is an engine-only delete (`auth/tenant_drop.go:239-243`): it can record the tombstone and leave plugin rows, another shard's runs, and enabled schedules on either. The operator's `cleatctl drop-tenant` break-glass is bound the same way (`cmd/cleatctl/droptenant.go:280-305`). So is `drop-drained`, whoever sends it. Admission, once D-I enables it, is an observation of schedule coverage from the admitting listings, with step 1's residual (a schedule created or re-enabled after them), and **never** proof of co-location for deletion. **S5r is not built:** this design adds no startup check, migration, startup exit, privilege requirement or marked database on any topology, so neither S5r's rollout cost (a sharded worker refusing to start on a shard without its migration, (r3)) nor its permanent marking of every shard a registry-aware sharded worker touched, a database later used unsharded included ((r4)), arises. If D-I adopts a registry like S5r, both are D-I's costs (Q5 step 1), separate from the `--plugin-db` cost. The drop route is operator-only by default; a provision-scoped key may drop a tenant its principal created (D54, `cmd/cleat-worker/api_admin_drop.go:35-39`) and sees only that tenant's tombstone (`auth/tenant_drop.go:195`, `:202`), so the steps above are the same for either caller. Its guarantee is `auth/tenant_drop.go:20-38`'s, for that worker's one database: refused unless the tenant is suspended and settled, atomic with the tombstone. It has no schedule pass, no fence and no guarded back-out. It deletes only the engine database, so it completes a deletion only under the co-location precondition (Q5, "what the plain drop deletes"). A sharded worker answers `501` on every one of those routes (`api_admin_provision.go:94-104`, `:307-317`), so it has no tenant drop at all, guarded or plain (D-J). **Today this takes the guarded drain away from every deployment, and the plain two-step drop is the only deletion.** UNMEASURED: how many of clew-service's deployments are PostgreSQL depends on how it deploys cleat, which the tree does not show. | Build the guarded drain now. Every drain would end `ErrDrainUnsupported{UnguardedListings}` after disabling the tenant's listed schedules until back-out restores them, so the routes are unreachable work. Or accept a coverage claim that nothing enforces (the store's dialect, or a self-check of the worker's own validator), which a mixed fleet defeats (Q5 step 1). | S5c-1, S5c-2a, S5c-2b, S5d, S5e, S5 |
| **D-I** | Design an enforced fleet-wide coverage mechanism that lets condition 3 hold, on SQL Server and PostgreSQL alike: something a released or unverified binary cannot bypass, not a claim each worker makes about itself? | File one issue for it. It must meet (r1)-(r5) (Q5 step 1, "The registry of an earlier draft"). It designs (1) an enforced exclusion of every binary that does not apply the rule and (2) coverage of every non-co-located schedule backend (`--plugin-db` once cleat#4879 releases it, and new sharded workers). Its starting facts, all UNMEASURED as a design: `ShardedStore.GetDueSchedules` returns at the first shard's error (`engine/sharded_store.go:1414-1417`), so a refusal of the released due-schedule read on a database stops a released sharded worker that includes that database from firing from **any** shard, and the refusal must be opted into per database and be statement-level so that it holds on an empty table; an insert-only record shaped like the pool capability record (`engine/capability_record.go:3-22`) is the candidate for (2); and any key built on `probeDatabaseIdentity` needs `EXECUTE` on `pg_catalog.pg_control_system()` for the runtime role (`plugin_db.go:135-138`), which a managed service may refuse (`docs/explanation/change-feed-database-tier.md:56`), so that issue states what a `42501` does on each path. | The seal, on either dialect: an operator's one-time per-database statement, refused while a pre-header worker row is visible on that database. It cannot see a released sharded worker whose row is on another database, so a sealed listing would carry the header while such a worker fires from B, and a rollback after the seal is just as invisible. It is named so that the cost of choosing it is on the record, and is not recommended. Not filing it leaves the guarded drain specified and unbuilt, and the plain drop the only deletion. | the guarded drain on every dialect (through D-H) |
| **D-J** | Every tenant admin route answers `501` on a sharded worker, whatever `--driver` says (create, confirm, suspend, resume, drop-plan, `DELETE`, tombstone, recovery-key; `api_admin_provision.go:94-104`, `:307-317`; `main.go:2899`), and `tiers.yaml`'s `cross-tenant-claim` component records that a sharded worker cannot rotate and serves its own tenant only. Is creating, suspending and dropping tenants on a sharded store in D44's scope? | Leave it out of this design. A topology-wide tenant drop on a sharded store is unsupported, and two look-alike procedures are declined: a `DELETE` sent to an unsharded worker on one shard's database (its transaction, lock and unsettled-run refusal hold for that database only), and `cleatctl drop-tenant` run once per shard (one connection each time, `cmd/cleatctl/droptenant.go:285-300`, no suspend of every shard first, no atomicity, no stated partial-failure outcome). File a separate issue if clew-service will run a sharded store; it starts from the rotating-claim gap, because a tenant created there would never run anything (`api_admin_provision.go:301-306`). | That issue designs a cross-shard suspend-then-drop: every shard suspended before any drop, a per-shard order, and what a failure part-way leaves. | Nothing in this document's slices; only tenant lifecycle on a sharded store |

**D-B outcome, 2026-12-17.** The [owner accepted creator replay as a recovery path](https://github.com/cleat-team/cleat/issues/3552#issuecomment-7806580754).
A matching creator replay issues a fresh provisional key when the tenant holds no live confirmed key.
The existing rule stands, so S8 is cancelled.

**D-G, reasoning.** D-G does not decide the incarnation: it ships in S5c under either answer, so a reused id is safe
from every drain either way. Because the drained routes decode strictly from their first release, adopting S5d later
needs no flag day. Under the recommended answer an unfenced request never executes (`fence_required` on every S5c
worker, gate `403` or tail `404` on older ones), so `ClockOnly` and clock-only safety matter only under the other
answer, where they rest on the route's step 6 (S5c (o2) *unfenced*, through the check function) and back-out step 3's
wait.

## 10. Slices (depends on; size S/M, UNMEASURED; done-when)

| Slice | What | Depends on | Size (UNMEASURED) | Done when |
|---|---|---|---|---|
| S1 | `cleatctl provision-tenant` / `confirm-tenant` over HTTP | none | M | both verbs run against a fake worker with no DSN and the key never in argv, stdout or stderr |
| S2 | create route refuses `501` under `--tenant-isolation=role` | none | S | an API create under role mode is refused with a named reason |
| S2b | create the tenant role from the route | S2 | M | an API-created tenant runs a plugin host call under role mode |
| S3 | backendkit `KeyRecord`, `KeyStore`, `EnsureAndConfirm`, the reload rule | none | M | the S3 cases (1)-(12) are green |
| S4a | `GET /api/keys?live=true` | none | S | a tenant with 200+ history rows lists its live key |
| S4 | `ListKeys`, `MintKey`, `RevokeKey`, `RotateKey` | S3, S4a | M | the S4 cases are green and `force` is never sent |
| S4b | `AdoptRecoveryKey`, `ErrRecoveryKeyLapsed` | S4 | S to M | cases (9a)-(9o) and (9l) are green |
| S5c (split as S5c-1, S5c-2a, S5c-2b) | S5c-1 the guarded cancel; S5c-2a the incarnation column and read side; S5c-2b the drained suspend and drop and `resume-drained` | **D-I (gated; not started until D-I's mechanism exists)**; S5c-2a also S5k | M | the S5c cases are green on PostgreSQL and SQL Server |
| S5e | key names its incarnation; guarded schedule routes; the `501`-never-settles rule; the listing header, set only under D-I's condition 3 | S5c-2a, S5c-1, **D-I (gated; not started until D-I's mechanism exists)** | M plus about one small step | the S5e cases ((o6) to (o9), with the lock legs) are green on PostgreSQL and SQL Server, each skippable test with its skip-ledger fragment |
| S5d | the drain fence | S5c, **D-I (gated; not started until D-I's mechanism exists)** | M | the S5d cases are green |
| S5b | `drop-plan` reports `unsettled_internal_runs` | none | S | one internal and one ordinary unsettled run report 2 and 1 |
| S5a | backendkit `SuspendTenant`, `DropPlan`, `DropTenant` (the plain `DELETE` with `X-Confirm`; `DropTenant(ctx, id, d AuditDisposition)`, whose zero value is refused with `ErrNoAuditDisposition` before any request, and whose only S5a constructor is `AcceptAuditLoss()`, which sends `X-Audit-Loss: accepted`, a header a worker without S5k ignores); `DropTenant`'s doc comment names the co-location precondition in its short form (plugin databases and other shards; past workers and past shards files included; missing history means not established) and says the operator's audit export (D-E) comes first, and that the helper can check neither | none | S | each sends its existing route with the operator key against a fake worker; `DropTenant` sends `X-Confirm` equal to the id and never retries a `409`; the zero disposition sends nothing; `AcceptAuditLoss()` sends `X-Audit-Loss: accepted`; `DropTenant` returns the reply's `audit_chain` and `audit_domain_chain` to the caller unchanged (`cmd/cleat-worker/wire_core.go:405-413`), so the export comparison (Q5) can be made; the comment's two sentences are present |
| S5p | plugin `handleList` answers `500` on a scan error and on `rows.Err()`; the never-marks legs | none | S | *partial enumeration* (i)/(ii) and the never-marks legs green, PostgreSQL as `cleat_app` and SQL Server as a `cleat_app_role` login, each skippable test with its `scripts/skip-ledger.d/` fragment; (n1), (n2), (c4), (c5) each turn their named leg red |
| S5s | the drop's reach beside a former shard: a test only, no code change | none | S | *drop on A beside a former shard B* (S5s) green on PostgreSQL, hand-SQL setup as the owner and the drop through the real `auth.TenantStore` as the worker's runtime role, with its `scripts/skip-ledger.d/` fragment; its known-positive (B read before the drop shows `P` enabled and the run) shown red with B unseeded |
| S5k | the tenant incarnation (sequence, column, tombstone column, `drop-plan`'s field, seeded at 1); the new `drop-checked` route, in `provisionMayReach`, requires `X-Tenant-Incarnation` and exactly one of `X-Audit-Expect` and `X-Audit-Loss: accepted`; under the tenant-row lock the drop compares the incarnation, then serialises the registry, takes the writer's head locks in every registered audit schema (ensure, then lock), counts the tenant's audit rows under them, each read bound to the relation it compared (PostgreSQL, its own `pg_locks` after each statement, with one ensure and one lock-and-read per schema covering both streams; SQL Server, a one-row pin held to commit), and refuses with nothing deleted unless they equal the expectation, and refuses `409 audit_unchained` over any row with no `seq` unless the expectation accepts their loss, and after deleting rolls back unless every audit relation it locked for deletion is one it compared and every compared `audit_events` was locked for deletion (PostgreSQL, `pg_locks`) and the relation set is unchanged; `404 tenant_not_found`; the plain `DELETE` requires `X-Audit-Loss: accepted`, refuses `X-Tenant-Incarnation`, and stays bound to the id; `cleatctl audit expect`; backendkit's `ExpectAudit` and `.ForPlan`, both on `drop-checked`; the reply's `audit_chains`, `audit_expectation` and `incarnation`; `tenantdrop.RunBound`, shared with S5t; the five seams; the drift guard | S5a | L | (k1)-(k15) green on PostgreSQL and SQL Server under the runtime role ((k10)(ii), (iv), (v), (vii), (viii) and (ix) on PostgreSQL only, which alone has a registry and a schema rename; (vi) on both; (k14) on SQL Server only, whose pin it measures; (k12) is dialect-free), with their skip-ledger fragments; (k-m0)-(k-m15), (k-m0b), (k-m0c), (k-m1b), (k-m8b), (k-m8c), (k-m9b), (k-m9c), (k-m10b), (k-m10c), (k-m10d), (k-m10e), (k-m10f), (k-m10g), (k-m10h) and (k-m13b) each turn their named case red for the stated reason, and the restored tree runs green (rule 6); every existing sender of the plain `DELETE` in the tree gains `X-Audit-Loss: accepted` in the same PR and stays green; the candidates to read come from `git grep -l 'X-Confirm' -- '*_test.go' | xargs grep -l 'MethodDelete'` rather than a list (at `6e34bcc9` seven files under `cmd/cleat-worker/`, among them `a_tenant_is_dropped_over_http_test.go` and `a_tombstone_is_deleted_over_http_test.go`; backendkit sends no tenant `DELETE` there, `cleat/backendkit/client.go:634` being the workflow one), with the `tests/chaos` and `tests/crash` helpers that set `X-Confirm` read to see whether they call this route; §2.10's *Quiescence* paragraph is reworded in the same PR from 'until S5k' to 'since S5k', keeping 'only `drop-checked`' |
| S5t | the tombstone route takes the tombstone row by deleting it first (rolled back on any refusal), then locks the id's heads in every registered audit schema, each read bound to the relation inventoried (PostgreSQL through S5k's `RunBound`; SQL Server by held reads and a by-name re-inventory before the commit), and refuses `409 audit_rows_remain` while any row of the id remains; the published disposal locks the same tombstone row, refuses a tombstone other than the drop's own reservation record by either arm (read schema-aware, so it runs before S5k's migration), binds each statement to the identity record, compares the locked heads with the kept exports' verified checkpoints, compares the rows its `DELETE` returns with the kept files (`compare-deleted`, added to the reference script), and never deletes the tombstone | S5k | M | (t1)(i)-(v) green on PostgreSQL and SQL Server under the runtime role, (t2)(a) on PostgreSQL, (t2)(b) and (t4) on SQL Server, (t3)(a)-(d) and (t5)(a)-(e) on both, each asserting its error with its phase, arm or rule, with their skip-ledger fragments (the verifier's `python3` skip included); `compare-deleted`'s self-test; the seams `afterReleaseInventory` and `beforeTombstoneDelete`, nil in production; the SQL Server staging helper `stageAuditPairMSSQL` shared with S5k's (k10)(vi); (t-m1) to (t-m15), (t-m10a) and (t-m10b) each turn their named leg red for the stated reason, and the restored tree runs green (rule 6) |
| S5 | the drain and back-out helpers only: rule 1 (every add increments `Gen`), rule 2 (admission only on authoritative, empty listings), D-H, D-I and D-J. Release note: the guarded drain is available on no deployment until D-I; unsharded deployments that meet the co-location precondition use the plain two-step drop through S5a, after the operator's audit export (D-E). The precondition: no worker that serves or has served the engine database ran with `--plugin-db` or with a shards file listing it beside another database, or every such other database holds no row of the tenant; established from evidence covering past workers and every shards file ever deployed, as well as current ones (configuration history, or a read of each such database); where that history is missing, it is not established, and the `DELETE` is an engine-only delete; a sharded worker serves no tenant drop (`501`), and that does not cover a `DELETE` served by an unsharded worker on a database that is or was a shard | S5c, S5e (soft: S5d, S5b), **D-I (gated; not started until D-I's mechanism exists)** | M | the S5 cases, the schedule legs and the (o9) back-out legs are green against the fake worker |
| S6 | admin quota routes and backendkit methods | D-C | M | the scope matrix shows provision scope reaching a created tenant's quota |
| S7 | work-conserving share in `claimRotating` | none | M | a before/after measurement of one bursting tenant among N idle |
| S8 | cancelled by the 2026-12-17 D-B decision accepting creator replay for recovery | D-B | S | no rule change |
| S9 | stale prose; separate tasks, including the D-B Admin API replay and recovery rewrite, the D-I issue (an enforced exclusion that would unlock PostgreSQL), and the D-J issue (tenant lifecycle on a sharded store) | D-B for the Admin API rewrite | S | each is its own task, never a slice of this design |

- **S1** `cleatctl provision-tenant` / `confirm-tenant` over HTTP, dispatched before the DSN check (M; —).
  **Done when** tests against a fake worker show both verbs run with no DSN and the key never in argv, stdout or
  stderr, plus cases **(a) occupied `--key-out`** (zero requests, file unchanged, two messages), **(b) lost write**
  (exit 3, partial file removed only if this run's inode, the next run's replay revokes the first key), **(c) keyless
  replay**, **(d) `--key-file` incomplete**, **(e) refusal** (`409 name_taken`, `403`), **(f) no reply** (exit 4),
  **(g) usage error**, **(h) replaced reservation**. Mutations: drop `O_EXCL` → (a); print the confirm command before
  the fsync → (b); skip the removal on a refusal → (e); drop the inode check → (h). The slice's implementation task
  writes each case out.
- **S2** create route refuses `501` under `--tenant-isolation=role` (S; —; done when an API create under
  role mode is refused with a named reason).
- **S2b** create the tenant role from the route through a privileged connection (M; S2; done when an API-
  created tenant runs a plugin host call under role mode).
- **S3** backendkit `KeyRecord` (with `StoredKey.Recovery`), `KeyStore` (CAS on version, plus an in-memory
  implementation for tests), `EnsureAndConfirm`, the liveness check (authenticated `200`) and permanence check
  (`Confirmed`, else idempotent `ConfirmKey`), the `401` reload rule, `ErrConcurrentProvision`,
  `ErrTenantKeyLost`, `ErrKeyManagementUnavailable`, `ErrRecoveryInProgress` (M; —). **Done when** cases (1) the
  R1/R2 race, (2) the three-way replay, (3) crash between swap and confirm, (4) crash after confirm, (5) a `Retiring`
  key finished at step 0, (8) a confirmed `Current` older than 200 history rows,
  (10) `403`/`501` → `ErrKeyManagementUnavailable` with nothing sent, (11) version above every earlier one after a
  row is recreated, (12) a `Recovery` `Current` → `ErrRecoveryInProgress`, zero requests. Mutations: liveness read
  from the listing → (8); step 0 falls through on a `Recovery` `Current` → (12).
- **S4a** (server) `GET /api/keys?live=true` returns only live keys and adds `"live_only": true` to
  `KeyListWire` (S; —). Done when a tenant with 200+ history rows and a live key older than all of them lists
  that key, the wire test (`cmd/cleat-worker/wire_core_test.go:388`) carries the field, and a request without
  the parameter is unchanged.
- **S4** backendkit `ListKeys`, `MintKey`, `RevokeKey`, `RotateKey` with the generation-fenced intent protocol,
  `RotateOptions` (lease default 3 × `VerifyTimeout`), `ErrRotationKeyLimit` (M; S3, S4a). **Done when**, each case
  asserting `Current` is always live and permanent at the fake, the old key is eventually revoked, and `force` is never
  sent: (1) each crash point in the Q3 table; (2) an interleaving in which X's publish is refused; **(2b) the stale
  cleaner** (no revoke of B, `ErrRotationSuperseded`, plus the already-retired variant); (3) `Pending` published
  before takeover is resumed; (4) concurrent `RotateKey` → `ErrRotationInProgress`; (5) cleanup's exclusions;
  (6) `401` on retire → `ErrTenantKeyLost`; (8) 200+ history rows without and with S4a; (9) 25 live keys, with and
  without orphans. Mutations: drop the version check from the publish CAS → (2); cleanup filter `intent id != R`
  → (2b).
- **S4b** backendkit `AdoptRecoveryKey` and `ErrRecoveryKeyLapsed`: the recovery key stored first as a
  `Recovery` `Current` behind the step-1 retry fence (`Consumed`, `RetiringRecovery`, and the install
  gate's two probes: every named key dead, `rk` live), then `RotateKey` from it (Q3) (S→M; S4, which it runs on).
  S4b owns the two new record fields. It adds `RetiringRecovery` and `Consumed` to `KeyRecord`, and
  sets the flag at `RotateKey` step 5. Every CAS in the package builds its next record through **one helper that
  applies the record's rule**: a next record that clears a `Retiring` with `RetiringRecovery` set appends that id
  to `Consumed`, and every other CAS copies `Consumed`. The helper covers `RotateKey` step 6, S3's whole-record
  replacement and the adoption's install. **(9l)** For each CAS path, started from a record whose `Consumed` is
  non-empty, `Consumed` equals the old list plus exactly the id the rule names: the cleared `Retiring` when its
  flag was set, and nothing otherwise. Done when tests against a fake
  worker — which models the recovery route's guard (refused while any key is live) and the 15-minute lapse on a
  fake clock — and the in-memory store show:
  **(9a)** adoption ends `{Current: N, Confirmed}`, `rk` revoked, one live key; **(9b) lost mint reply** (the orphan
  revoked before the second mint); **(9c) crash before the publish CAS** (a second replica resumes without the key
  being handed over again); **(9d) the recovery key lapses with an orphan live** (`ErrRecoveryKeyLapsed`, then the
  operator's reconciliation and success); **(9e) no record**; **(9f)** a record moved by another writer
  (`ErrRotationSuperseded`); the retry fence: **(9g)** duplicate after promotion and retirement (zero CAS, zero
  requests), **(9h)** duplicate between promotion and retirement, **(9i)** a CAS loser reloading after the winner,
  **(9j)** duplicate after the adopted key is lost, **(9k)** stale input against an advanced record (`rk` live, K
  made by a fake admin path), **(9m)** a recovery key cleared by a replacement, then a duplicate,
  **(9n)** a superseded input against a live `Pending`, **(9o)** a superseded input against an all-dead record.
    Mutations per CLAUDE.md rule 6: skip cleanup when `Current` is a recovery key (case 9b goes red: two live
  permanent keys, the orphan unrevoked); mint before storing the recovery key in the record (case 9c goes red:
  the second replica has no key to resume with); **the fence's mutations, each with the case it turns red
  and on what assertion:**
  - delete guard (a), the `Consumed` row → (9g) red: `ErrRotationSuperseded` and one request instead of `nil` and
    zero. (9j) red: `ErrRecoveryKeyLapsed` instead of `nil`. Both records stay intact, because (b) and (c) still
    refuse. The cases assert the **sentinel and the request count**, not only the record (CLAUDE.md "Assert on the
    TEXT");
  - append to `Consumed` only at step 6 → (9m) red **on one sentinel**: the duplicate gets
    `ErrRotationSuperseded` instead of `nil`. The fake holds the new `Current` live (`rk1` in one setup, the replacement
    elsewhere), so guard (b) answers before (c) is reached. The case asserts that
    sentinel, not "`ErrRotationSuperseded` or `ErrRecoveryKeyLapsed`";
  - narrow (b) to `Current` only → (9n) red on the sentinel: `ErrRecoveryKeyLapsed` from (c) instead of
    `ErrRotationSuperseded`. The record is still unchanged, and the PR says that (c) is what kept it;
  - narrow (b) to `Current` only **and** delete (c) → (9n) red on the record: `Pending` B cleared and `rk0`
    installed. That is the end state to avoid, and the implementing PR shows it;
  - delete (c) → (9o) red on the record: `rk0` installed, C's id gone;
  - delete (b) altogether → (9k) red: the live key is replaced.

  Each mutation must turn its **own** case red, and the PR body names which case went red for which mutation and on
  which assertion.
- **S5c** (server) the guarded cancel route `POST /api/workflows/{id}/cancel-guarded`: body
  `CancelRequest`; both cancel forms on all three stores gain the predicate (refuse, under the existing row lock,
  a run whose `pending_terminal_status` is set — `409 {"detail": "defer_phase_in_progress"}` — and write
  nothing); every reply of the route carries `"guarded": true`; continued-run forwarding as `/cancel` does; the
  route inventory, the OpenAPI document and the wire test carry it; `/cancel` is untouched (size UNMEASURED, was M; **D-I (gated; not started until D-I's mechanism exists)**, and S5k for S5c-2a;
  split rule below). It also carries `cancel-guarded`'s suspended-tenant refusal, the fenced suspend `POST
  /api/admin/tenants/{tenant}/suspend-drained` (body `{"not_after": "<RFC 3339>"}`; the same scope and creator rule as
  `/suspend`, `api_admin_suspend.go:35-52`, `SuspendTenantByCreator` `auth/tenant_suspend.go:39`; one
  `tenantTailOperation` beside `/suspend`, `routes_core.go:678-681`), `drop-plan`'s new `"now"` field (the database
  clock, `clock_timestamp()` / `SYSUTCDATETIME()`, on `Plan`, `internal/tenantdrop/plan.go:142`), and `drop-drained`
  (`POST …/drop-drained`, `X-Confirm`, body `{"not_after"}`; a `tenantTailOperation` beside `/suspend`,
  `routes_core.go:678-681`; `DropRequest`, `auth/tenant_drop.go:65`, gains `NotAfter`, checked after the lock). Done
  when:
  **(a)** on each dialect, a `terminating` run and a claimed defer segment (`running` with
  `pending_terminal_status` set) each answer `409 defer_phase_in_progress` with status, `pending_terminal_status`,
  `defer_phase_deadline` and `generation` unchanged;
  **(b)** a `running` run with nothing pending is cancelled exactly as `/cancel` cancels it, and a settled run
  answers `409 state_conflict`, both with `guarded: true`;
  **(c)** an internal run and a foreign run answer the same `404` body, with `guarded: true`;
  **(d) mixed workers:** the router built from the operation table **without** the new operation (today's
  worker) answers `POST …/cancel-guarded` on a run that owes defers with `404 {"error":"not found"}`, no
  `guarded`, and a store double records **zero** calls and the row is unchanged; plus a check that no POST
  operation under `/api/workflows/{id}/` has a wildcard second segment (so the path stays unmatched on an older
  worker);
  **(e)** `/cancel`'s existing tests stay green unchanged;
  **(f) suspended tenant:** on each dialect, `cancel-guarded` on a suspended tenant's `running` run that owes
  defers answers `409 tenant_suspended` with `guarded: true`, and status, `pending_terminal_status`, `generation`
  and `assigned_to` are unchanged;
  **(g) `suspend-drained` decides under the lock:** one unsettled run → `409 unsettled_runs` with its count, flag
  unchanged; zero → `200`, flag set; `not_after` in the past → `409 request_expired`, flag unchanged; a provision
  key on a tenant it did not create → the `/suspend` miss (`404`); a dropped tenant → `404`;
  **(h) the clock is read after the lock, not at transaction start:** a test hook between the lock and the check
  holds the transaction while the database clock passes `not_after` (`not_after` = database now + 1 s, hold 2 s).
  The route answers `request_expired`. Run on both dialects;
  **(i) the overlap, in lock order:** two connections. One holds a `cancel-guarded` transaction open after its
  mark (the tenant row locked, the run `terminating`, uncommitted); the other sends `suspend-drained`, which is
  **observed waiting** (no reply while the cancel is open); the cancel commits, and the suspend answers `409
  unsettled_runs` with the flag unchanged;
  **(j) older worker:** the router built from the table without the new tail answers `POST …/suspend-drained`
  `404 {"error":"not found"}` with zero store calls (the tenant-tail miss, `api_admin.go:88-97`), and the tenant
  stays live; **and through the full old chain** (today's `OperatorMiddleware` with today's allow-list, then
  that router): a provision key's `POST …/suspend-drained` → `403` with the gate's body
  (`operator_middleware.go:117-119`),
  no `guarded`, zero store calls; an admin key's → the tail-miss `404`; the tenant live after both;
  **(k) the back-out's commit point, pinned (today's behaviour, which back-out step 4 relies on):** a drop held
  after its lock (`tenant_drop.go:137`/`:145`) makes a concurrent admin `resume` wait, then answer `404`. A resume
  committed first makes the drop answer `409 not_suspended`;
  **(l)** `drop-plan`'s `now` lies between two database clock reads the test takes before and after the call.
  **Mutations:** drop the predicate (case a goes red: a settled row with its markers cleared); drop `guarded`
  from the `404` (case c goes red); drop the suspended check from `cancel-guarded` → (f) red, the run marked
  `terminating`; drop the unsettled count from `suspend-drained` → (g) and (i) red, the flag set with a run
  unsettled; read the deadline with `now()` instead of `clock_timestamp()` → (h) red on PostgreSQL, `200`.
  **Additions.** `cancel-guarded` takes the tenant row lock first (Q5's S5c bullet: the drop's statement, then
  the flag, then the run's predicate). `provisionMayReach` admits the new tail: `routeOK = tail == "confirm" ||
  tail == "suspend" || tail == "suspend-drained"` (`auth/operator_scope.go:175`), and
  `auth/a_scoped_operator_key_reaches_only_its_routes_test.go` gains rows beside `suspend`'s (`:49`, `:74`): provision
  POST `200`, provision GET `403`; the same rows for `drop-drained` (`|| tail == "drop-drained"`). Further done-when:
  **(f)** the refusal is read under the lock: the same case with the tenant row held by a test transaction
  shows the cancel blocked until that transaction ends;
  **(g2) the gate:** through the full chain (scope gate, then handler), a provision key's `POST …/suspend-drained`
  on a tenant its principal created answers `200` and sets the flag; a `GET` of the same path answers `403` from
  the gate with **zero** store calls. The case asserts the gate's refusal body, so it cannot pass on the handler's
  creator rule (case (g)'s `404`); the same pair for `drop-drained` (POST reaches the handler, GET `403`);
  a provision key's `POST …/resume-drained` → the gate's `403`, zero store calls (admin only; mutation: admit
  it in the allow-list → red);
  **(m) `drop-drained`:** a suspended, settled tenant with `not_after` in the future → `200`, tombstone written;
  `not_after` in the past → `409 request_expired`, tenant and flag intact; every reply carries `guarded: true`; the
  router without the new tail answers `404 {"error":"not found"}`, no `guarded`, zero store calls; the full old
  chain as in (j), provision `403` and admin `404`, tenant intact;
  **(i2) start after the count:** on each dialect, a test hook holds `suspend-drained` after its zero count and
  before its commit; a run R is inserted then (no tenant-row lock); `cancel-guarded` on R is **observed waiting**
  (no reply when the hook releases); the suspension commits, and the cancel answers `409 tenant_suspended`, R's
  status, `pending_terminal_status` and `generation` unchanged.
  **Mutations:** delete the lock statement from `cancel-guarded` → (i2) red, R marked `terminating` on a
  suspended tenant (and (f)'s blocked variant red: the cancel returns at once); drop `suspend-drained` from the
  allow-list switch → (g2) red on the gate's `403` for the POST, not on the handler's `404`; drop the
  deadline check from `drop-drained` → (m) red, the tenant dropped past `not_after`.
  **Both drained routes decode strictly** (`DisallowUnknownFields` plus the trailing-data check, as create,
  `api_admin_provision.go:127-138`), so that a worker without S5d refuses a `fence` rather than ignoring it.
  **(n)** each drained route given `{"not_after": <future>, "x": 1}` answers `400`, flag unchanged and (for
  `drop-drained`) tenant intact, zero store calls past the decode. Mutation: drop `DisallowUnknownFields` → (n) red,
  `200` and the flag set.
  **The incarnation's columns are S5k's (so no checked or drained route ships without them); this slice adds the drained routes'
  requirement and compare.** Both drained
  routes require it (`400` when absent) and compare it at the route contract's step 6, and the no-row arm the
  tombstone's (Q5 step 5). The route checks are **one function, `checkDrained(locked, req, now, requireFence bool)`**,
  steps 3-7 of the order; the handlers call it with `true` (S5d ships with them). `resume-drained` (Q5 back-out
  step 4: admin only, a `tenantTailOperation` beside `/resume`, `routes_core.go:682-685`, absent from
  `provisionMayReach`; strict body, `incarnation` required; lock, compare, write with the bump; every reply `guarded`,
  the `200` carrying `fence` and `incarnation`). The plain `/resume` keeps reading no body
  (`api_admin_suspend.go:30-72`).
  The OpenAPI document and wire test carry `drop-plan`'s `incarnation` and `resume-drained`. `recovery-key`'s request
  (`recoveryKeyRequest`,
  `api_admin_recovery_key.go:74-76`) gains an optional `incarnation`, passed to `MintRecoveryKey` (a new `incarnation
  *int64` parameter, and in `recoveryKeyMinter`, `:64`) and compared after its lock
  (`auth/tenant_recovery_key.go:92-97`): another →
  `RecoveryRefusedError{Reason: "incarnation_moved"}`, `409`, nothing minted, logged but **not** written to the tenant's
  audit chain (the request was aimed at another incarnation); absent → today's behaviour. **`cleatctl resume-drained
  <tenant> --incarnation <n>`**
  (HTTP, admin key, dispatched before the DSN check as S1's verbs; soft: S1) prints `status`, `detail`, `guarded`,
  `fence`, `incarnation` as one JSON object (the
  `ResumeReport` the operator relays) and exits 0 only on a guarded `200`; `docs/operations/admin-api.md` documents
  `resume-drained`, the `incarnation` field and those fields.
  Done when, on each dialect:
  **(o1)** after migrating an existing database every row holds a distinct value, and a tenant created afterwards a
  larger one; a `resume` and a suspend leave it unchanged;
  **(o2) a reused id, the deciding check named per leg:** create T (incarnation `I1`, fence `F1`), suspend, settle,
  `drop-drained`; the admin deletes the tombstone and the same creator recreates T (`I2`, `F2`), then suspends and
  settles it. `suspend-drained` and `drop-drained` carrying `I1` and a future `not_after`: **fenced** with `F2` (the
  request a helper bound only to the id would build) → `409 incarnation_moved` (step 6; this is the leg the route's
  incarnation mutation turns red on the shipped build); **unfenced** → `409 fence_required` (step 4, the shipped build:
  an unfenced request never executes); **unfenced through `checkDrained(…, requireFence: false)`** against the real
  locked row (the build D-G's other answer ships) → `incarnation_moved` (step 6); each past `not_after` →
  `request_expired` (step 3). The new T intact and its flag unchanged in every leg, asserted before the reply is read.
  `resume-drained` with `{"incarnation": I1}` → `409 incarnation_moved`, the flag unchanged; with `I2` → `200`;
  **(o3)** the no-row arm: the replacement dropped too, then the first `drop-drained` body resent → `409
  incarnation_moved`, not `already_dropped`;
  **(o4) a held `resume-drained` meets an older worker after recreation:** the back-out's request (admin key,
  `{"incarnation": I1}`) is held, T is dropped, the id recreated and the replacement suspended; the request is then
  released at the **full old chain** (today's middleware, allow-list and router): `404 {"error":"not found"}`, no
  `guarded`, zero store calls, **the replacement's flag still `true`**; released at the new chain → `409
  incarnation_moved`, flag still `true`;
  **(k2)** `resume-drained` held after its lock makes a concurrent drop wait, then answer `409 not_suspended`; a drop
  held after its lock makes `resume-drained` wait, then answer the guarded `404` (as (k) pins for `/resume`).
  **(o5) recovery bound to the incarnation:** T (`I1`) dropped and the id recreated (`I2`), live, with no live key:
  `recovery-key` with
  `{"reason", "incarnation": I1}` → `409 incarnation_moved`, zero keys minted, the replacement's key list and audit
  chain unchanged; with `I2` → `201`; without the field → today's `201`;
  through the full old chain with the field → `400`, zero minted. ***Held*:** a test hook immediately after
  `MintRecoveryKey`'s compare; a concurrent drop of `I1` and
  recreation of `I2` waits on the tenant-row lock (`auth/tenant_recovery_key.go:92-97`), the key is minted for `I1` and
  goes with `I1`'s drop, and `I2`'s key list stays empty.
  *Verb leg:* `cleatctl resume-drained` against a fake worker sends `{"incarnation": n}`, exits 0 on a
  guarded `200` printing the five fields, and non-zero on the unguarded tail-miss `404`, printing `"guarded": false`.
  Mutations: drop the route's incarnation compare → (o2) *fenced* and *unfenced-through-the-function* red, the new T
  dropped; drop the no-row arm's compare → (o3) red, `200 already_dropped` with the replacement's heads; drop
  `resume-drained`'s compare → (o2)'s and (o4)'s new-chain legs red, the flag cleared; drop `MintRecoveryKey`'s compare
  → (o5) red, a key
  minted for the replacement; print the verb's reply without
  `guarded` → (o5)'s verb leg red; **lock order, per route:** `resume-drained`, take the lock after the compare → (k2)
  red on SQL Server's and PostgreSQL's wait observation; `MintRecoveryKey`, compare before taking the lock → (o5) *held*
  red, a key minted for `I2`.
  **Size and split.** Size **UNMEASURED**. If the PR comes out large it splits three ways: **S5c-1**
  (`cancel-guarded`: predicate, lock, suspended refusal; cases (a)-(f)); **S5c-2a** (schema and read side, both
  dialects: the two sequences, `incarnation` and `drain_fence` with the tombstone columns, migrations `031`/`046`,
  `drop-plan`'s `now`, `fence`, `incarnation`, S5d's bump rule; cases (l), (o1), S5d (a), (c), (c2), (e)); **S5c-2b**
  (the
  three drained routes with `checkDrained`, the allow-list edit, `recovery-key`'s `incarnation`, the `cleatctl
  resume-drained` verb and the `admin-api.md` section;
  (the key's incarnation, the lock function, the guarded schedule routes and (o6), (o7) are S5e's);
  every other case of S5c and S5d), S5c-2b depending on
  S5c-2a (its columns) and on S5c-1 (because (i) and (i2) need both routes); S5c-1 no longer depends on S5c-2a:
  `cancel-guarded`'s `incarnation` moved to S5e. S5c-2a ships no route, so no worker ever
  serves a drained route without its compares. A test that can skip per dialect carries a skip-ledger fragment (rule 1).
- **S5e** (server) **the key names its incarnation, and every drain write compares it** (Q5 step −1, step 0's
  *guarded-write route contract*, step 1). **M, UNMEASURED; depends on S5c-2a** (the `incarnation` column) **and S5c-1**
  (`cancel-guarded`, whose body it extends). **Its own PR**, because it changes the statement every authenticated
  request on every tenant runs, so it can be reverted apart from the drained routes: reverted, every drained route still
  works and every drain fails closed (no header, so legacy at step −1, nothing sent). It carries: `resolveAPIKeyStmt`
  (`auth/tenant_store.go:322-333`) joining `admin.tenants` for `incarnation` (SQL Server `WITH (REPEATABLEREAD)` on the
  key table; MySQL unchanged, D41); a sibling of `GrantResolver` (`auth/middleware.go:128-132`), `IncarnationResolver`,
  which `resolveKey` (`:164-181`) prefers and only `auth.TenantStore` implements, so the engine stores are untouched and
  legacy; `Ia` on the context; `X-Cleat-Tenant-Incarnation` on `GET /api/keys` and the guarded routes;
  `admin.lock_tenant_incarnation()` (migrations `032`/`047`, after S5c-2a's `031`/`046`); the two `set-enabled-guarded`
  routes, core and `plugins/scheduler`; `cancel-guarded`'s required `incarnation`, its first lock replaced by the
  function; the route contract's three-way compare (Q5 step 1; D-H). **Gated on D-I** (D-H). Its PR states the statement's cost (Q5, UNMEASURED). **What S5 needs
  from it:** the header on `GET /api/keys`, the two schedule routes, the listing header, which only D-I's mechanism sets, and `cancel-guarded`'s `incarnation` with its
  `403`/`409` replies; against a worker without it the helper sends nothing. Done when, on PostgreSQL and SQL Server (a
  test that can skip per dialect carries a skip-ledger fragment, rule 1):
  **(o6) held after authentication:** a **test-only** hold between the middleware's key resolution and the handler (no
  hook in the serving path: the test passes `composeAuthChain`, `cmd/cleat-worker/auth_chain.go:46-53`, an `inner` that
  blocks on a channel and then calls the real router, which serves the plugin routes too) holds, with `I1`'s key and
  body `"incarnation": I1`, `set-enabled-guarded` (core and plugin, `enabled` true and false) and `cancel-guarded`.
  Meanwhile T (`I1`) is suspended and dropped, its tombstone deleted, and the id recreated (`I2`) with a core schedule
  of the same name, a plugin schedule inserted with the same id (both disabled, and enabled for the disable leg), and a
  `running` run inserted with the same id. On release each request answers `409 incarnation_moved` with `guarded`, and
  `I2`'s schedules, run status and `generation` are unchanged, asserted from the database before the reply is read.
  Without the reuse, the same release answers `200`. Strict decode: an unknown field or a missing `incarnation` → `400`,
  nothing written. The router and plugin mux without the new paths answer the unguarded `404`, zero store calls. A drop
  held after its lock makes a `set-enabled-guarded` wait, then answer `409 incarnation_moved`. Known-positive: today's
  `POST …/enable` held the same way answers `200` and `I2`'s schedule is enabled, which is the end state of a held write
  measured.
  **(o6) *current named by an earlier key*:** the same hold with `I1`'s key and body `"incarnation": I2`, released after
  the reuse → `409 incarnation_moved` **with no transaction opened** (the store's transaction counter is zero: the early
  refusal, asserted apart from the status); `I2`'s schedules, run status and `generation` unchanged, asserted from the
  database. ***No authenticated incarnation*:** the guarded routes behind (i) a resolver double that reports no
  incarnation, and (ii) each of the four engine stores as the `auth.GrantResolver` (`PostgresStore`, `MSSQLStore`,
  `MySQLStore`, `ShardedStore`, `auth/middleware.go:128-132`; not a hand-written fake, so the test goes red if an engine
  store later starts reporting an incarnation by accident and the "legacy" claim quietly becomes untrue) → `403
  incarnation_unauthenticated`, zero store calls; `GET /api/keys` there carries no header. Known-positive for the first
  leg: a rule comparing the body against the locked row only → `200`, `I2`'s schedule enabled.
  **(o7) the key names its incarnation:** `GET /api/keys` with `I1`'s key replies with `X-Cleat-Tenant-Incarnation: I1`.
  The same request, held between resolution and handler while T is dropped, its tombstone cleared, the id recreated and
  suspended as `I2` and a live key for `I2` provisioned, and released after all of it, **still replies `I1`**: the value
  is the key's own resolution statement's, never a later read of `admin.tenants`. A probe with `I2`'s key replies `I2`.
  On SQL Server the same leg runs with the `REPEATABLEREAD` hint present. Known-positive: reading the header from
  `admin.tenants` in the handler → the held probe replies `I2` (red).
  **(o8) the lock takes no tenant:** the catalog shows `admin.lock_tenant_incarnation` with no input parameter
  (PostgreSQL `pg_proc.pronargs = 0` and no `EXECUTE` for `PUBLIC`; SQL Server one parameter, the `OUTPUT` incarnation).
  Session 1 under tenant A's context calls it in an open transaction; session 2 runs the drop's lock statement
  (`auth/tenant_drop.go:137`, `:145`) without waiting (PostgreSQL `NOWAIT`, SQL Server `SET LOCK_TIMEOUT 0`): for tenant
  B → the row, for A → the lock error. Called with no tenant context → an error, and session 2 gets both rows. The
  assertion is about which row the function locks under the selected context for requests through the handler; it makes
  no claim about a role that can set the context itself (the trust assumption above).
  **(o9) the lock is not proven co-located with the authoritative row:** (i) the guarded plugin route with its pool on
  a different database from `auth.TenantStore`'s (`--plugin-db` set), and (ii) the core route behind a sharded store
  with two shards. In both, **the other database has the function and its own `admin.tenants` with a row for the
  tenant whose incarnation matches the request's**, so the lock call would succeed; (iii) and (iv) below. (i) and (ii) each answer `501
  incarnation_lock_unavailable` with `guarded`, before any lock call, and the fakes record **zero** writes on every
  shard, the first included, even though the authenticated and requested incarnations agree. A co-located database
  with the function present and **no row** answers `409 incarnation_moved`, so the two are told apart. The helper
  against the `501` makes its first `Checkpoint` add (the reference is saved before the request that discovers the
  `501`), then ends `ErrDrainUnsupported{LockUnavailable: 1}` with **zero further adds, zero settles, zero `Checkpoint`
  with `auth`**, no suspend and no schedule write. **The back-out legs of (o9) run the helper against a fake worker** and are listed after the never-marks legs below. **Co-located legs:** (iii) the function absent
  and (iv) the default configuration both run on a **co-located** topology, so the request reaches the lock call.
  (iii) the injected `42883` / 2812 is then observed: `501`, zero writes. (iv) **the default configuration:** no
  `--plugin-db`, the plugin pool a separate `*sql.DB` on the engine DSN, same database as `auth.TenantStore`'s, function
  present and a matching row → served, `200` with the write landed, **not** `501`. Mutation: compare handle equality
  instead of database identity → (iv) red, `501` with no write.
  Mutations: decide co-location from the function's presence alone → (i) and (ii) red, the separate database's lock
  succeeds and a row is written; map the absent function to `409 incarnation_moved` → the helper ends
  `ErrIncarnationConflict` (red); fall back to the unguarded write on `42883` → (iii)'s row count written is non-zero
  (red). Whether a real distinct plugin database or shard behaves as the fakes do is UNMEASURED.
  **Never-marks legs (S5p; real handlers).** Every leg that opens a database connects as the worker's runtime role,
  never a superuser or the migration owner: `cleat_app` on PostgreSQL; on SQL Server a login whose user is a member
  of `cleat_app_role` and of nothing else. Hand-SQL setup may use the owner, and says so. Each test that skips
  without a DSN adds one `scripts/skip-ledger.d/<test-name>.tsv` fragment naming only its dialect. Each leg reads
  the reply's header directly. **Known-positive, once per leg:** the same reply through a test-only wrapper that
  adds `X-Cleat-Schedules-Guarded: true` makes the leg fail, so the assertion can see a header.
  ***Inspected worker beside an unverified peer*** (SQL Server, runtime login): worker W1 is the most favourable
  fixture (unsharded, co-located, scheduler plugin linked, this build, no schedule) and serves **both** listing
  legs; a second database D2 stands for an unverified peer's separate schedule backend and holds an enabled `P`
  (known-positive first: read D2, see `P` enabled). W1's core and plugin listings → `200 []`, **no header**.
  ***PostgreSQL never marks*** (`cleat_app`): the same W1 fixture on PostgreSQL, no D2 → `200 []`, no header.
  ***Second active plugin database*** (PostgreSQL): that fixture plus D2 holding an enabled `P` (read first) →
  both listings `200 []`, no header.
  ***Mixed version, legacy sharded worker on B*** (PostgreSQL): A served by an unsharded new worker; B shard 0 of
  a released sharded store over `[B, A]`, holding a pre-header `admin.workers` row (hand SQL, the released
  insert's columns) and an enabled `P` written on B only, as `SetScheduleEnabled` leaves it when the next shard's
  write fails (`engine/sharded_store.go:1400-1405`); read B first. A's two listings → `200 []`, no header, in
  (i) while the released worker runs, (ii) after it stops (row deleted, `P` still enabled), (iii) after a legacy
  restart. One assertion in three fixtures. No registry exists, so this is the empty-registry case.
  ***Partial enumeration*** (no database; a `rows` double): known-positive first, with today's `continue` the
  double makes the plugin list answer `200 []`. (i) a scan error → `500 {"error":"failed to list schedules"}`;
  (ii) `Err()` set after zero rows → the same `500`.
  **Never-marks mutations, each on shipped code.**
  - Mutation (n1): the core `handleScheduleList` writes the header on a complete `200` → the four never-marks
    legs red on the core route only.
  - Mutation (n2): the plugin `handleList` writes the header on a complete `200` → the same legs red on the plugin
    route only.
  - Mutation (c4): restore the plugin list's `continue` → *partial enumeration* (i) red, a `200 []`.
  - Mutation (c5): drop the `rows.Err()` check → *partial enumeration* (ii) red.
  **(o9) back-out, helper against a fake worker.** Every leg asserts **call counts on the fake** and whether `Finish` was
  called, and none relies on a deadline.
  - *back-out, `501`:* the step-1 disable answers guarded `501`, ending `ErrDrainUnsupported{LockUnavailable: 1}`.
    `BackOutDrain` sends **exactly 1** enable, answered `501`: `ErrBackOutUnsupported{Phase: "restore", Unproven: [ref]}`,
    state `restoring`, the reference in `Saved` with its `Gens` entry unchanged, `Finish` never called, and the operator
    request carries `Incarnation` I1 and `[ref]`. *Then served:* a second call to a fake now answering guarded `200` sends
    **exactly 2** enables and ends `restored`.
  - *committed, reply lost, restore `501`:* worker A commits the disable and the reply is dropped; restore pass 5 hits a
    worker answering guarded `501`. Result as above (exactly 1 enable, `Unproven: [ref]`, `restoring`, no `Finish`), and
    the fake shows the schedule **still disabled**. *Crash variant:* the helper is discarded after the committed disable
    and before any acknowledgment; a fresh `BackOutDrain` built from the record alone gives the same result.
  - *replayed disable:* one logical disable commits at worker A; a fake intermediary drops A's reply and returns worker B's
    guarded `501` for the **same** request. The drain ends `ErrDrainUnsupported{LockUnavailable}`, back-out gives the
    result above, and the schedule stays disabled.
  - *enabled out of band, two shards:* after the first back-out a write this design does not prescribe enables the
    schedule on shard 1 only, so the fake's merged listing shows it enabled while shard 2's copy is disabled. A second
    `BackOutDrain` holding `[ref]` sends **exactly 1** enable (`501`), returns `Unproven: [ref]`, stays `restoring` and
    never calls `Finish`. *Both shards variant:* both enabled out of band, same result; the record closes only through
    *then served*.
  - *no caller input:* a reflection test fails if `BackOutOptions`, or any argument of `BackOutDrain` or
    `RestoreSchedules`, has a field or parameter of type `[]ScheduleRef` other than `RestoreSchedules`' `saved`.
  - *crash between add and send:* the record holds the add and no request reached any worker; restore gets `501`, giving
    `Unproven` and `restoring`. This leg tests the cost: the record cannot tell this case from a committed disable.
  - *pass 6 `501`:* pass 5 answers guarded `200` and pass 6 guarded `501`: **exactly 2** enables,
    `ErrBackOutUnsupported{Phase: "restore", Unproven: [ref]}`, `restoring`. *Mixed fleet:* a disable acknowledged by a
    guarded `200` at worker A, then a restore at worker B answered `501`, gives `Unproven` and `restoring`.
  - *I1 replaced after the check, zero writes to I2.* Setup: the first `BackOutDrain` ends
    `ErrBackOutUnsupported{Phase: "restore", Unproven: [core C, plugin P]}` on I1; the fake then drops I1, clears its
    tombstone and recreates the id as I2 with a **disabled** core schedule C and a **disabled** plugin schedule P, and counts
    every request that reaches an I2 schedule route. Each leg asserts **zero writes to I2** (I2's C and P disabled, write
    count 0) and the I1 record `restoring` or ended `dropped`, never `restored`. (i) *the app's key:* a second
    `BackOutDrain` with the `KeyStore` holding I1's key; the key no longer authenticates (`401`), one `drop-plan` read
    sees I2, and the result is `droppedResult`. (ii) *the replacement's key published:* the `KeyStore` publishes I2's live
    key as `Current`; `Ik` (I2) differs from the record's I1, so nothing is sent with it, then `drop-plan`, then
    `droppedResult`. (iii) *held request:* the replacement lands after the helper's `Ik` compare and before the guarded
    enable executes (the fake holds the request after authentication, performs drop, tombstone clear and recreate, then
    releases it); the route's locked compare answers `409 incarnation_moved`, nothing written, the helper's retry is a new
    guarded request and gets `401`, then `droppedResult`. Known-positive first: run (iii) with the route's lock compare
    switched off and confirm the fake shows I2's C enabled, so the leg can see the write it guards against. (iv) *a `501`
    restore with the unguarded route live:* the fake answers the guarded enable `501 incarnation_lock_unavailable` and
    also serves the unguarded `POST /api/schedules/{name}/enable` and plugin `PUT /schedules/{id}`. Any unguarded request
    is **held after authentication** (it authenticates as I1); while it is held the fake drops I1, clears the tombstone and
    recreates I2 with disabled C and P, then releases it. This leg reverses the shared setup's order: the second
    `BackOutDrain` runs on I1 **before** the replacement, and if no unguarded request arrives the fake performs the
    replacement after `BackOutDrain` returns. Assert exactly 1 guarded enable per reference (`501`), `Unproven: [C, P]`,
    `restoring`, **0** unguarded requests, and I2's C and P still disabled. Known-positive first: the test sends one
    unguarded enable for C itself, with I1's key, through the same hold, and after the release the fake shows **I2's C
    enabled**; this is the one place an unguarded request with I1's key can reach I2, and it can see that write.
  - *no unguarded write:* across every (o9) leg the fake counts requests to the unguarded `POST /api/schedules/{name}/enable`
    and plugin `PUT /schedules/{id}`; the count is **0** on every leg.

  **(o9) mutations.** (1) Infer "never disabled" from `SettledGen == 0` → *committed, reply lost* red: `restored` over a
  disabled schedule. (2) Run pass 6 after an `Unproven` pass 5 → *back-out, `501`* red: 2 enables, not 1. (3) Retry a `501`
  inside `BackOutDrain` → *back-out, `501`* red on the **count**. (4) Treat any `501` as settled → *mixed fleet* and
  *replayed disable* red. (5) Settle a `501` reference that the merged listing shows enabled → *enabled out of band, two
  shards* red: `Finish` called while shard 2 is disabled. (6) Add a `Confirmed []ScheduleRef` to `BackOutOptions` and
  honour it → *no caller input* red. (7) On a restore `501`, fall back to the unguarded enable with the app's I1 key →
  leg (iv) red for the stated reason (the fallback is the held request, so **I2's C is enabled** and the unguarded count
  reads 1, not 0); the other legs go red **on the count only** (*no unguarded write*), because in (i)-(iii) the fallback
  never fires or gets `401`. Leg (iv) is red only under this mutation: with no unguarded request arriving the replacement
  happens after `BackOutDrain` returns, and its assertions hold trivially on correct code. (8) Remove the locked compare
  `Il ≠ Ia` from the guarded enable (compare only at authentication) → (iii) red: the held request writes I2's C. (9) Send
  the restore with the key the `KeyStore` holds for the **id**, skipping the `Ik` compare → (ii) red on the **count**: one
  guarded request reaches I2's route, is answered `409 incarnation_moved` and writes nothing, so the safety assertion
  stays green; the client's `Ik` compare is defence in depth and the route's compare is the guard.
  Mutations (each names the leg that turns red and why): **both comparisons removed, the body compared with the locked
  row only (both removed at once)** → (o6) *current named by an earlier key* red: body `I2` equals the
  locked `I2`, so the write lands and `I2`'s schedule is enabled; **only the early `Ia`/body compare removed** → that
  leg still answers `409` (the locked compare refuses), so only its no-transaction assertion goes red; **only the `Il`
  compare removed** → (o6) *held after authentication* red (`Ia` and the body agree on `I1`, so only the locked row
  refuses): `I2`'s schedule enabled; read an absent `Ia` as a match → *no authenticated incarnation* red; drop
  `cancel-guarded`'s compare → (o6) red on the run; read the header's value in the handler from `admin.tenants` instead
  of the key's statement → (o7) red, `I2`; give the function a `tenant` parameter that locks that row unchecked, the
  test passing B → (o8) red: `pronargs = 1`, and B's lock refused.
- **S5d** (server) the drain fence, **in the same PR as the drained routes** (S5c; when split, its columns and bump in
  S5c-2a and its compares in S5c-2b), so
  no worker ever serves `suspend-drained` or `drop-drained` without the compare; listed apart so its cases are named.
  **The fence is a value of one global sequence, never a per-row counter**, because an admin may reuse a dropped
  id (`api_admin_tombstone.go:15-24`): PostgreSQL `CREATE SEQUENCE admin.tenant_drain_fence_seq` and
  `admin.tenants.drain_fence bigint NOT NULL DEFAULT nextval('admin.tenant_drain_fence_seq')`; SQL Server `CREATE
  SEQUENCE admin.tenant_drain_fence_seq AS bigint` and `DEFAULT (NEXT VALUE FOR admin.tenant_drain_fence_seq)`; and
  `admin.tenant_tombstones` (`migrations/postgres/007_a_dropped_tenant_leaves_a_tombstone.sql:28`) gains
  `drain_fence bigint NULL`, written by the drop from the locked row (NULL for tombstones written before S5d). In
  migrations `031` (postgres) and `046` (mssql), the next numbers on `1f85b189` (UNMEASURED against concurrent
  work; re-list before writing; the same files as S5c's incarnation). The grants `cleat_app` needs on both
  sequences are READ by the implementing slice, not assumed. MySQL's `tenants`
  (`migrations/mysql/001_schema.sql:275-280`) gets no
  column and its branch of `setTenantSuspendedStmt` (`auth/tenant_store.go:510`) is unchanged (D41; drains never
  suspend there). `drop-plan` reports it as `"fence"` (`internal/tenantdrop/plan.go:142`); `suspend-drained` and
  `drop-drained` read it under their row lock and refuse `409 {"detail":"fence_moved"}` on a `fence` that differs and
  `409 {"detail":"fence_required"}` on an absent one, nothing written. `drop-drained`'s no-row arm compares
  the request's `fence` with the tombstone's (`auth/tenant_drop.go:185-198` plus the column): equal → `200
  already_dropped`; different or NULL → `409 fence_moved`. **The bump rule: every write of `suspended = false` sets
  `drain_fence` to the sequence's next value, whatever the old value; a write of `true` never changes it** — the
  PostgreSQL branch (`:507-516`) becomes `SET suspended = $1, drain_fence = CASE WHEN $1 THEN drain_fence ELSE
  nextval(…) END … RETURNING drain_fence, incarnation`; **the SQL Server branch never writes `NEXT VALUE FOR`
  inside a `CASE`** (reported refused there, unverified; UNMEASURED, and the form below needs no answer):
  the statement batch first reads `DECLARE @f bigint = NEXT VALUE FOR admin.tenant_drain_fence_seq;`, then `UPDATE …
  SET suspended = @p1, drain_fence = CASE WHEN @p1 = 1 THEN drain_fence ELSE @f END OUTPUT INSERTED.drain_fence,
  INSERTED.incarnation WHERE …`, in one transaction (a suspend spends a sequence value and writes none; gaps are
  harmless). No row → `ErrTenantNotFound`, as `:498-500`; `resume-drained`'s reply carries it as `"fence"`.
  `cleatctl resume-tenant` bumps when it writes. **The OpenAPI document and the wire test
  (`cmd/cleat-worker/wire_core_test.go`) carry `drop-plan`'s `"now"` and `"fence"` and `resume-drained`'s `"fence"`**,
  as S5c's
  routes do. (S; **S5c**: extends its routes and `Plan`.) Done when, on each dialect:
  **(a)** the column exists after migrating an existing database, every existing row holds a sequence value, and a
  tenant created afterwards holds a larger one;
  **(b)** `suspend-drained` with the current fence → `200`; with a stale one → `409 fence_moved`, flag unchanged;
  **(c)** (on SQL Server, through the variable form above, so the first red is never a syntax error) a
  `resume` (plain, read back from `drop-plan`, and `resume-drained`, whose reply carries it) of a suspended tenant
  raises `drain_fence`; a suspend leaves it
  unchanged; **(c2)** (the same form) a `resume` of a **never-suspended** tenant raises it too, and a `suspend-drained`
  carrying the old fence then answers `fence_moved`;
  **(d)** a `resume` held after its `UPDATE` makes a concurrent `suspend-drained` carrying the old fence wait, then
  answer `fence_moved` once the `resume` commits;
  **(e)** `drop-plan` reports the value;
  **(f)** `drop-drained` with a stale fence → `409 fence_moved`, tenant intact, no tombstone;
  **(g)** suspend, read the fence, `resume`, then the plain `/suspend` (a later legitimate suspension): `drop-drained`
  with the first fence → `409 fence_moved`, tenant intact;
  **(h)** each drained route with no `fence` → `409 fence_required`, `guarded: true`, flag and tenant unchanged;
  and with no `fence` **and** `not_after` in the past → `409 request_expired`, not `fence_required` (the route
  contract's order: the deadline is step 3, the presence check step 4); and with a stale `fence` and `not_after` in
  the past → `request_expired`;
  **(i) a recreated id:** create T, read its fence `F1`; drop T (suspend, settle, `drop-drained`); the admin
  deletes the tombstone and the same creator recreates T; suspend and settle it; `drop-drained` and `suspend-drained`
  carrying `F1` → `409 fence_moved`, the new T intact. Variant: T resumed once before the first drop, the request
  carrying the bumped value, and the new T resumed once too (so a per-row counter would read equal). Each
  request also carries the first T's incarnation `I1`, with `not_after` in the future, and the case names the check
  that decides: **held** (`F1`, `I1`, the request the first drain had on the wire) → `fence_moved` (step 5);
  **restart** (the new T's current fence `F2` with `I1`, the request a helper bound only to the id would build after
  reading the new T's `drop-plan`) → `incarnation_moved` (step 6); both past `not_after` → `request_expired` (step 3).
  In every leg the new T is intact and its flag unchanged, asserted before the reply is read. **The fence, per leg:**
  each *held* leg asserts the
  new T's fence differs from the one it carries (`F1`, or the variant's bumped value), directly, so a per-row counter
  cannot pass; the *restart* leg asserts its fence **equals** the new T's (step 6 decides);
  **(j) a lost drop reply:** `drop-drained` commits; the identical request again → `200 already_dropped` with the
  first reply's tombstone and audit heads, nothing written, even past its `not_after`; with another fence → `409
  fence_moved`; from a provision key of another principal → `404`.
  Mutations: drop the compare → (b) and (d) red, the flag set after a `resume`; drop the bump → (c) and (d) red;
  bump only when the old value is `true` → (c2) red, the stale suspend admitted; drop the `drop-drained` compare →
  (g) red, the tenant dropped after its drain was backed out; accept an absent `fence` → (h) red, the flag
  set; a per-row `DEFAULT 0` and `+ 1` bump → (i)'s variant red **on its assertions, not on the tenant**: the *held* leg
  answers `incarnation_moved` where `fence_moved` is asserted (equal fences fall through to step 6, which still keeps
  the new T intact), and the *held* leg's direct assertion that the new T's fence differs from the one it carries goes
  red
  drop the incarnation compare → (i)
  *restart* red, the new T dropped; check `fence` presence before the deadline → (h)'s expired leg red,
  `fence_required`; skip the tombstone's fence compare → (j) red
  on the other-fence leg, `200`. A test that can skip per dialect carries a skip-ledger fragment (CLAUDE.md rule 1).
- **S5** **Gated on D-I** (D-H). The backendkit drain and back-out helpers only: `SuspendTenantDrained`, `CancelGuarded`, the schedule
  disable/enable
  calls the drain needs, sentinels for `tenant_id_dropped`, `not_suspended`, `unsettled_runs`, and the drain
  helper `DrainTenant` (steps 0-3 of Q5, the stall rule, `ErrDrainBlocked` with `NewRuns`,
  `ErrDrainUnsupported`; step −1's key check, `DrainOptions.DrainID`/`Checkpoint`/`AttemptTimeout`, `ErrDrainAbandoned`,
  `SuspendDeadline`, `ClockStepBackBound`, the `fence` sent when `drop-plan`
  reports one, `ClockOnly`, `AuthorizedWait`, `DropTenantDrained`, `Checkpoint`'s `Authorization` and `DrainRecord`
  (`Fenced`, `Unfenced`, `LastDrop`), `BackOutDrain` with `BackOutOptions`/`ResumeReport`, the lost-reply resend,
  `Checkpoint`'s `inc` bind, `ErrTenantReplaced`, `droppedResult`, `UnresolvedReports` and `ErrBackOutUnsupported`,
  `AuthorizedWait` over unfenced authorizations, the current/legacy `drop-plan` rule, `GateRefusals`/`LegacyPlans`,
  `ErrDrainForbidden`, `Resume`'s incarnation and `Guarded`, `DrainKeyLostError` with its `drop-plan` read, the unbound
  step-7 rule, step 0's bind, `ErrDrainUnbound`, `ErrDrainBlocked.Incarnation`, the proven-key rule and
  `RestoreSchedules`' `inc`, the `Ik` compare and the guarded schedule calls (never the unguarded ones),
  `CancelGuardedOptions` with its `Incarnation`, the guarded-write refusal rule with `ErrIncarnationConflict`, step 1's
  settle rule and the classifier's schedule sends, Phase A's `tenant_suspended` rule, the
  `SuspendAuthorized` rule, the fenced suspend with its replies (`fence_moved` beside the three),
  `RestoreSchedules` with `RestoreResult` and its `Unproven`, rule 1 (every add increments `Gen`) and rule 2 (admission only
  on authoritative, empty listings), the
  plugin-absent `404` rule). `SuspendTenant`, `DropPlan` and `DropTenant`, which the helpers call, are S5a's. (M; **S5c**, **S5e** (the header, the schedule routes, `cancel-guarded`'s `incarnation`), **D-I (gated; not started until D-I's mechanism exists)**;
  **soft: S5d** — sends `fence` only when `drop-plan` reports it; **soft: S5b** — reads `unsettled_internal_runs` when
  present, `-1` when
  absent, so it may ship before or after S5b). Done when tests against a fake worker — which
  models the store: `/cancel` on a run with an owed phase clears its markers, an old-worker mode answers
  `cancel-guarded` with the unguarded `404` and changes nothing, a suspended tenant's `terminating` runs never
  settle, a live tenant's settle after a set number of polls — and a fake clock show:
  **(a)** phase A: a visible run is cancelled once, enters its defer phase, settles two polls later; no cancel
  is sent to a row listed `terminating`; the suspend is sent only after a poll reads 0;
  **(b)** the list-then-move race: a run listed `running` enters its defer phase before the cancel arrives; the
  fake's owed-phase marker is intact after five more polls and the run settles with its defers run; the helper
  never sent `/cancel`;
  **(c)** an ambiguous cancel reply (the fake applies the cancel and drops the reply): the resend gets `409
  defer_phase_in_progress`, the run settles, the drain proceeds;
  **(d)** after the suspend, `drop-plan` counts a tenant-**visible** `terminating` run that never settles —
  `ErrDrainBlocked{Phase: "suspended", Unsettled: 1, Visible: 1, Incarnation: I}` after `StallAfter`, **no cancel
  sent after the
  suspend**, no `DELETE`;
  **(e)** phase A with one internal run that owes defers (`drop-plan` 1, listing 0): `ErrDrainBlocked{Phase:
  "live", Visible: 0, Internal: 1}` only after `StallAfter`, never sooner; then the fake applies one operator
  force-fail and a re-run of the helper reaches the suspend; and a variant where the internal run settles on its
  own before `StallAfter` — no error;
  **(f)** every worker in old-worker mode → each round's cancels come back unguarded, nothing changes at the
  fake, and the helper returns `ErrDrainUnsupported` after `StallAfter`; case (e) (no cancel sent in the
  last round) returns `ErrDrainBlocked`, never `ErrDrainUnsupported`, with the fake in old-worker mode too;
  **(g)** `409 unsettled_runs` on the `DELETE` returns to polling with no cancel; **(h)** a helper started on
  a tenant whose `drop-plan` already says `suspended: true` sends **no** cancel and returns
  `ErrDrainBlocked{Phase: "suspended", Incarnation: I}` after `StallAfter` if the run does not settle (the record bound
  to `I` before
  the first poll, call log);
  **(i) a schedule that starts a run every round** (core and, separately, scheduler-plugin): the helper
  passes it to `Checkpoint` before disabling it, and the drain reaches the suspend; a `Checkpoint` that
  returns an error stops the drain before that schedule's disable; a fake without the scheduler plugin answers
  `GET /schedules` with the JSON `404 {"error":"not found"}` and the drain proceeds with core schedules only, while a
  `200` with an HTML body stops the drain with an error;
  **(j) mixed workers:** the fake alternates old and new workers per request; old-worker replies change
  nothing, the helper resends, never sends `/cancel`, and every run settles with its defers run;
  **(k) an unknown source** that starts a new run every round: `ErrDrainBlocked{Phase: "live", NewRuns > 0}`
  after `StallAfter`, no suspend sent;
  **(l) paging:** 250 visible unsettled runs with the fake's page cap at 100: all 250 cancelled in one round,
  `Visible: 250`, `len(Runs) == 100`;
  **(m) key lost:** the record's `Current` answers `401` and the reload shows the same version → `ErrTenantKeyLost`.
  The fake records **zero** cancel, schedule, suspend and `DELETE` requests: only the one authenticated read and one
  `drop-plan` read, whose `incarnation` the `DrainKeyLostError` carries. Variants: no record → the same error after only
  that read; a `Recovery` `Current` →
  `ErrRecoveryInProgress`, zero requests;
  **(n) a worker dies holding a run after the suspend:** phase A reaches 0, and the suspend is sent. The
  fake then reports one unsettled run whose lease is held (`assigned_to` set) with a `heartbeat_at` older than the
  fake's reclaim window, and the fake models "a suspended tenant is reaped only by its own-tenant worker", with no
  such worker running. The helper sends no cancel and returns `ErrDrainBlocked{Phase: "suspended", Unsettled: 1,
  Incarnation: I}`
  after `StallAfter`. The test then acts as the operator and sends `resume-drained` with the error's `Incarnation`,
  reading nothing else. The fake reaps the lease once
  its reaper ticks after the window (fake clock), and the run reads `ready`. A re-run of `DrainTenant` **with the
  same `DrainID`** cancels it in phase A, suspends again, and reaches step 4. **The saved schedule set is identical
  before the resume, after it, and after the re-run** (asserted). Variants:
  **(n2) own-tenant worker:** the fake runs a worker whose own tenant this is, so the lease is reaped while the
  tenant is still suspended and no `resume` is needed: the run reads `ready` unclaimed, and rule 5 applies;
  **(n3) not reclaimed:** the fake has no eligible reaper even after the `resume`, and the lease stays held with
  `heartbeat_at` unchanged past `3 × (window + reaper interval)`. The operator step records `not-reclaimed`. The
  tenant is live, the drain record is still `draining` with the same saved set, and **no force-fail was sent**. The
  fake then starts an eligible worker; the lease is reaped, and the re-run reaches step 4.
  Known-positive: the same test with the operator step "skip a row with `assigned_to` set" in place of the resume
  never reaches step 4 within the fake clock's bound. That rule hangs;
  **(n4) reuse before the operator acts:** after the error, the fake drops T and recreates and suspends the id (`I2`);
  the operator's `resume-drained` with the error's `I1`
  → `409 incarnation_moved`, `I2`'s flag unchanged. Known-positive: an operator who looks the incarnation up by id
  (`drop-plan`) and passes it → `I2` resumed, red. Mutation:
  leave `Incarnation` 0 on the already-suspended path → (h) and (n4) both red (the mutation belongs to the two cases together);
  **(o) the restoration list across retries, overlaps and back-out:** five schedules (three core, two
  plugin), and an in-memory drain record that implements `Checkpoint` atomically. A subcase passes only if, at its
  end, all five are enabled at the fake after back-out, or the saved set is all five when the drain proceeds.
  **(o1) serial:** the fake fails the fourth disable with a `503`, and the call returns the error with three
  disabled and three saved. A retry with the same `DrainID` sees two enabled, checkpoints and disables them, and the
  saved set is five. Back-out then leaves all five enabled. A variant where the retry reaches the suspend shows the
  saved set still at five.
  **(o2) overlap, a delayed smaller write:** attempts X and Y run together under one `DrainID`. X checkpoints and
  disables 1-5. Y's `Checkpoint` for {4, 5}, which it computed from an earlier listing, is delivered last (the test
  holds it on a gate). The saved set is still {1..5}, and back-out restores all five.
  **(o3) a stale attempt after the flip:** back-out flips the state while attempt Y is between two disables. Y's
  next `Checkpoint` returns `ErrDrainAbandoned`, Y sends no further disable, suspend or `DELETE`, and all five end
  enabled.
  **(o4) a disable in flight across the restore:** Y's `Checkpoint` for schedule 5 succeeds before the flip, and the
  fake holds Y's disable request until after back-out step 5 (numbering), then applies it. Step 6's verify pass
  re-enables it, and all five end enabled. The state ends `restored` only after both restores returned `nil`.
  **(o5) `RestoreSchedules` and a deleted schedule:** one saved entry answers `404`. It is in `Missing`, the error is
  `nil`, and the back-out completes;
  **(o6)-(o9) drive `BackOutDrain`**, with the fake operator answering `Resume`.
  **(o6) a delayed suspend :** attempt Y reads 0 with the fake's database clock at `N`, its
  authorizing `Checkpoint` succeeds, and the fake holds Y's `suspend-drained` on a gate. Back-out flips, waits out
  Y, and starts step 3. Variant a: the gate opens after step 3's wait. The fake answers `409 request_expired`, the
  flag never changes, step 4's `resume-drained` answers `200`, and the state ends `restored` with the tenant live.
  Variant b:
  the gate opens during step 3's wait. The suspend commits, step 4's `resume-drained` lifts it, and the state ends
  `restored`
  with the tenant live. **In both, the state is never `restored` while the held request is unresolved** (asserted at
  every fake-clock tick), and no tick shows `restored` beside `suspended: true`. (o6) and (o7) run with
  the attempt `ClockOnly` against a fake without the fence (record `Unfenced`) and with it fenced (record `Fenced`); in
  the second "after step 3's wait" reads "after step 4's `200`", and variant a, released with the fake's clock held
  inside its `not_after`, answers `fence_moved` (the order's step 5 decides);
  **(o7) an ambiguous `drop-drained`:** the step-5 `Checkpoint` succeeds before the flip, and the fake holds
  the request on a gate, tenant suspended, 0 unsettled. Variant a (`Unfenced`): the gate opens during step 3's wait; the
  drop commits and **the next step-3 poll reads `404`**: `droppedResult` resends `LastDrop` once, gets `200
  already_dropped`, and the outcome is `dropped` **with the heads**; **no `resume` request is made** (asserted on the
  `Resume` call log), `restored` is never written, and no `RestoreSchedules` request is sent. Variant a (`Fenced`, no
  step 3): the gate opens before step 4; `resume-drained` reports the guarded `404`; the same `droppedResult`, and **the
  returned
  `DropResult` has the `Unfenced` variant's fields** (`AlreadyDropped`, the tombstone's heads; one path). Variant b: the
  gate opens after step 4's `200`: refused with nothing
  written, the tenant intact and live, the state `restored` (the reply is the order's for the fake's clock —
  `Unfenced`, past `not_after`, `request_expired`; `Fenced` with the clock inside it, `fence_moved` — and the state is
  asserted first);
  **(o8) a drain that never authorized a suspend:** abandoned in phase A. Back-out sends **no** `resume` and waits no
  deadline (steps 3-4 skipped), and the state ends `restored`. A variant where an operator suspended the tenant
  meanwhile ends at step 7 in `restoring` with an operator request, and no `resume` sent. ***Unbound*** (a drain that
  read no current preview, so sent nothing; `Incarnation` 0):
  step 7's current read, tenant live → `restored`; *replaced id* (the fake drops T and recreates the id, `I2`, live,
  before step 7) → `restored`, **never `dropped`**, no
  request to the replacement but that read; *gone* (`404`) → `restored` with `Gone`;
  **(p) two attempts, one suspending while the other has a live-phase cancel outstanding :**
  attempts A and B under one `DrainID`. B's poll reads 0, then the fake starts run R (with a recorded defer), A lists
  R, and the test holds A's `cancel-guarded` on a gate. B sends `suspend-drained` → `409 unsettled_runs`, and B
  returns to phase A. The gate opens: R is marked `terminating` on the **live** tenant, its defers run, it settles,
  and a later `suspend-drained` commits. Asserted: no fake-clock tick shows the tenant suspended while R is
  unsettled, and R's defers ran. **(p2)** the same, but the gate opens after an out-of-drain plain `/suspend`
  (the fake's operator) has committed: A's cancel answers `409 tenant_suspended`, R is unchanged, A sends no further
  cancel and moves to phase B's polling, and the drain ends `ErrDrainBlocked{Phase: "suspended"}` after
  `StallAfter`;
  **(o6c) `Unfenced`, the clock steps back after the `resume`, within the bound (fake without the fence):** as
  (o6), with the gate opening after step 4's `200` and step 7's read. The fake's database clock passes step 3's wait,
  then is stepped back by `ClockStepBackBound − 1 s`. The held suspend answers `409 request_expired`, and the state
  stays `restored` with the tenant live at every later tick.
  **(o6d) `Fenced` only, a clock that never reaches any threshold:** the fake's database clock is **frozen** at `T0`
  through the back-out, then stepped back by `ClockStepBackBound + 1 min`. Back-out sends no step-3 poll, step 4's
  guarded `200` carries `fence`, and the state reaches `restored`; the held suspend, released after, answers `409
  fence_moved` (clock inside its `not_after`). **Variant *old worker first*:** the first report is an older
  worker's unguarded `404` (nothing written, the flag still `true`), the second a guarded `200` with `fence`: the
  outcome is **not** `dropped`, `restored` is written only after the second, and `Resume` received the record's
  incarnation both times (call log). **Variant *never capable*:** every report is the unguarded `404` for the
  whole bound (`UnresolvedReports`, 3): `ErrBackOutUnsupported{Phase: "resume"}` with three reports marked unguarded,
  the state `restoring` at every later tick, the tenant's flag unchanged at the fake, the operator request raised once,
  no fourth `Resume` call; a guarded `200` with `fence` given to a second `BackOutDrain` call ends `restored`. A third
  variant with three transport errors ends the same, its `Reports` carrying `Err` instead. **Variant *fenceless*:**
  every report is a guarded `200` without `fence` on the
  `Fenced` record (the flag cleared, the bump unproven: an S5d binary rolled back after the drain began), for the whole
  bound: `ErrBackOutUnsupported{Phase:
  "resume"}`, three reports each with `Guarded` true and `Fence` nil, the state `restoring` at every later tick,
  `restored` never written, no
  `RestoreSchedules` request, no fourth `Resume` call; a guarded `200` with `fence` given to a second `BackOutDrain`
  call ends `restored`.
  **(o6e) `Unfenced`, attempts with different options:** the fake's clock is fixed near `T0` until back-out
  starts. Attempt X authorizes with `SuspendDeadline` 10 min (`not_after ≈ T0 + 10 min`), then attempt Y with 2 min;
  both `suspend-drained` requests are held. X's, released at `T0 + 2 min + 2B + 1 s`, is inside its `not_after` and
  **commits**; back-out is still in step 3 (it waits past `T0 + 10 min + 2B`); step 4's `resume-drained` lifts it;
  `restored`
  is never written while it is unresolved, and the state ends `restored`, tenant live. Y's, released after
  `T0 + 10 min + 2B`, answers `request_expired`. Mutation: record the last `Wait` instead of the max (back-out then
  waits to `T0 + 2 min + 2B`) → red: `restored` written, then X's commit lands after it (`suspended: true`).
  **(o6f) `Unfenced`, the second bound:** the clock steps back `B − 1 s` between the attempt's `N` read and the
  back-out's `T0` read, and `B − 1 s` again after the wait; the held suspend answers `request_expired`.
  **(o6g) mixed authorizations, both directions:** (1) attempt X runs `ClockOnly` while the fake's
  `drop-plan` carries no fence (a fleet without S5d) and sends an unfenced `suspend-drained`, held in the fake's
  pre-S5d worker (which checks no fence when it executes it); the fake then gains the fence, and attempt Y, fenced,
  authorizes and is held too. The record is `Fenced` and `Unfenced`. **Asserted independently of which refusal
  comes back:** `BackOutDrain` polled `drop-plan` until a `now` past `T0 + AuthorizedWait` (step 3 ran, on the
  record's `Unfenced`); step 4 accepted only a `200` carrying `fence`, and the fake's `drain_fence` moved; X and Y,
  released after `restored`, are each refused with nothing written, the flag false and the tenant live at every later
  tick. The reply each gets is the route contract's for the fake's clock (both are past `not_after` here, so both
  `request_expired`) and is not asserted beyond "a refusal". **(1b) the fence decides:** the same, with X's
  `SuspendDeadline` 2 min and Y's 30 min. `AuthorizedWait` is X's `2 min + 2B` (Y's is fenced and not in it), so step
  3 ends near `T0 + 2 min + 2B`; both are released after `restored`, at `T0 + 5 min`: X → `request_expired` (step 3 of
  the order), Y, inside its `not_after`, → `fence_moved` (step 5 decides). (2) the reverse: X fenced, then Y
  `ClockOnly` against a worker that now omits the fence: the same assertions. (3) a fenced send that reaches a worker
  without S5d gets `400` (strict decode), nothing written, the attempt polls again. Mutations: run step 3 only when
  the record is not `Fenced` (or decide it from any option) → (o6g)(1) red: no step-3 poll, X commits after
  `restored`; drop the fence compare at the fake's route → (1b) red, Y commits after `restored`.
  **(o7c) the delayed `drop-drained`:** after (o6c) and (o6d), the app's `drop-drained`, authorized before
  the flip and held on a gate, is released **after a later legitimate suspension** (the fake's operator's plain
  `/suspend` once `restored` is written): `Unfenced` `409 request_expired`, `Fenced` `409 fence_moved`; tenant survives.
  **(o9) a lost `drop-drained` reply:** the fake commits the drop and drops the reply. The helper resends the
  identical body and returns `200 already_dropped` with the tombstone's audit heads; the record's call log shows one
  authorizing `Checkpoint`. Variant **restart**: a fresh `DropTenantDrained` call reads `drop-plan` `404`, makes one
  read-only `Checkpoint`, resends `LastDrop`, and returns the same heads; no second authorizing call. Variant **not
  ours**: `LastDrop` nil and `drop-plan` `404` → `ErrTenantNotFound`, zero `drop-drained` sends. Variant **back-out**:
  the flip comes after the lost reply; `resume-drained` reports the guarded `404`; `BackOutDrain` ends `dropped` with
  the heads. Variant **clock-only**: the same, the fake without the fence and the record `Unfenced`; the lost reply, the
  restart
  and the back-out each end as above, and the back-out finds the drop **in step 3's polls** (`404`), not in step 4.
  **Variants *replaced*, each in fenced mode and `ClockOnly`:** the drop commits, the reply is lost, the fake's
  admin deletes the tombstone, and the same creator recreates the id (a new incarnation), which is then suspended and
  settled. **Restart:** a fresh `DropTenantDrained` reads the record, reads `drop-plan` (live, another `incarnation`),
  and returns `ErrTenantReplaced` with `DropResult{Replaced: true}`; the fake records **zero** requests to the new
  tenant after that read, and the record shows no authorizing call. **Held request:** the first drain's identical
  `drop-drained`, held since before the drop, is released while still inside its `not_after`: the fake's route refuses
  it (fenced: `fence_moved`; `ClockOnly`: `incarnation_moved`), and the new tenant is intact. **Back-out:** the flip
  after the recreation; step 3's poll (`ClockOnly`) or step 4's `resume-drained` with the old incarnation (fenced:
  guarded `409 incarnation_moved`) ends in `droppedResult`, outcome `dropped`, and the new tenant's flag is unchanged.
  ***Replaced, old resume*:** the same, fenced, with the fake's `resume` served by an older worker (no
  `resume-drained`: unguarded `404`, nothing written): step 4 stays unresolved, `ErrBackOutUnsupported{Phase:
  "resume"}`, the replacement's flag `true` at every tick. Known-positive: the fake modelling that older worker as
  executing a plain `/resume` by id (today's handler) turns this red, flag cleared, which is the end
  state and why the helper never names `/resume`.
  Mutations: return `ErrTenantNotFound` on the restart's `404` → restart red; take a new authorization for the resend
  → red on the call log (two authorizing calls); drop `Checkpoint`'s incarnation bind and the read compare
  (bind to the id only) → *replaced-restart* red: an authorizing `Checkpoint` and a `drop-drained` that drops the new
  tenant; end step 3 on a `404` without `droppedResult` → (o7)a `Unfenced` red, no heads and a `DropResult` unequal to
  the `Fenced` variant's; pass no incarnation to `Resume` (the fake answers `400`, unresolved) → *replaced* back-out
  red:
  `ErrBackOutUnsupported` where `dropped` is asserted.
  **(o10) reuse after the guarded resume, before the restore:** fenced, `SuspendAuthorized`, two saved schedules; step
  4's `resume-drained` answers the guarded
  `200`; then a second caller **suspends and drops** T (a plain `DELETE` refuses a live tenant, `409 not_suspended`),
  the fake's admin deletes the tombstone and the creator recreates the id (`I2`) with two enabled schedules, in two
  variants: *suspended*, and *live with no live key*. Step 5's restore meets the definitive `401` (the old keys went
  with T): `BackOutDrain` reads `drop-plan` (another
  `incarnation`) and ends `dropped`, `DropResult{}` (`LastDrop` nil: the drop was not this drain's); the operator call
  log is empty. Leg *after the read*: the reuse lands after the helper returned
  `DrainKeyLostError{I1}`, and the fake operator follows it: `resume-drained` and `recovery-key` carrying `I1` → each
  `409 incarnation_moved`. In every leg the
  replacement's flag, key list and schedules are unchanged at the fake at every tick. Known-positive: a fake operator
  following an id-only path (`cleatctl
  resume-tenant`, `recovery-key` without `incarnation`, `AdoptRecoveryKey`) → red: the replacement resumed and holding
  an adopted key. Mutation: name the lost key
  without the `drop-plan` read → the first leg red (`DrainKeyLostError` and an operator request where `dropped` is
  asserted).
  ***Published key* legs:** `I2` is created **live** by the creator's other replica, whose `EnsureAndConfirm` publishes
  `I2`'s confirmed key as `Current` in the **same**
  `KeyStore`, and holds a core schedule with a saved entry's name and a plugin schedule with a saved id, both
  **disabled**. Timings: *before pass 1* (the reuse lands before step
  5); *mid-pass* (after step 5's first enable, so the next write meets `401` and the reload yields `I2`'s key); *between
  passes* (after step 5 returned, before step 6). In each
  the probe's `GET /api/keys` replies `X-Cleat-Tenant-Incarnation: I2` and the `drop-plan` read names `I2`: outcome
  `dropped`, `DropResult{}`, no operator request, and the
  fake counts **zero** schedule requests of any route authenticated with `I2`'s key, whose schedules stay disabled at
  every tick. Known-positive: a restore client built from
  `ks.Load` with no check, sending today's `/enable` → red, `I2`'s schedule enabled. Mutations: skip the key check at a
  pass's start → *before pass 1* and
  *between passes* red (requests with `I2`'s key); skip it after a `401` reload → *mid-pass* red.
  ***Held after authentication*:** no new key is involved. The fake resolves the first restore `set-enabled-guarded` to
  `I1` and holds it, then performs the reuse
  (suspend, drop, tombstone deleted, `I2` recreated live with a disabled core schedule of a saved name and a disabled
  plugin schedule of a saved id). On release it applies the
  route's semantics: `409 incarnation_moved` with `guarded`. The helper makes one `drop-plan` read and ends `dropped`,
  `DropResult{}`, sending no further schedule request; `I2`'s
  schedules stay disabled at every tick and the fake records **zero** writes to `I2`. (The database-side version,
  through the real routes, is S5e (o6).) *Older worker*: both
  guarded paths answer the unguarded `404`; zero `/enable`, `/disable` or `PUT` sent, in step 1 and in both restore
  passes
  and a back-out stays `restoring`. ***Step 1 only*:** 0 unsettled runs, one enabled core and one enabled plugin
  schedule, both disables unguarded every round: after `StallAfter` (fake clock) exactly `ErrDrainUnsupported{Unguarded:
  2, NoFence: 0, LegacyPlans: 0, GateRefusals: 0}`, with `Phase: "live"` and `Incarnation: I1`; both refs saved, no
  schedule disabled, zero cancels, zero `Checkpoint` with `auth`, zero suspends (S5 (f)'s (e) variant stays the no-send
  control). Mutation: the classifier (cancel and drained-route sends only) → *step 1 only* red, `ErrDrainBlocked`.
  ***Mixed round*:** one schedule answers guarded `200` and the other an unguarded `404` in the same round, repeated to
  the stall rule → `ErrDrainBlocked`, not `ErrDrainUnsupported` (a guarded reply was seen); mutation: count the
  unguarded reply alone → red.
  **Schedule legs (slice S5; the helper against a fake worker).** A record leg asserts the record (`Gen`,
  `SettledGen`); an admission leg asserts **cancels**: at the first `cancel-guarded` the fake has no schedule enabled
  that was enabled when the admitting listings were served, in any database the fake's script holds. Every leg also
  counts disables on the fake. The fake answers each listing with or without `X-Cleat-Schedules-Guarded` **as the leg's
  script says** and never decides it, so S5's legs prove only that the helper refuses to admit on a reply without the
  header. Every mutation that changes how the header is decided lives in S5e and mutates shipped code.
  ***Lost disable reply*:** the fake commits the disable and drops the reply. The second round's listing does not show
  it, so part 4 re-sends it under the `Gen` from its authorizing read, and a guarded `200` settles it (`SettledGen` 1).
  The third round is quiet and cancels. `Saved` holds it, so back-out restores it. **Restart variant:** a fresh helper
  reads the record (pending at `Gen` 1), the listing does not show the schedule, so it re-sends without an add, settles
  `Gen` 1, then cancels.
  ***Rediscovery and a stale acknowledgment*:** `S` is settled at `Gen` 1 and a new enabled `S` appears. The add makes
  `Gen` 2, and a late `Gen` 1 acknowledgment from an overlapping attempt leaves `SettledGen` at 1.
  ***Rediscovery before the earlier acknowledgment*:** `S` is pending at `Gen` 1. X's disable gets a guarded `404` (the
  old `S` was deleted) and X's settle is held. The fake creates a new enabled `S`. Y's listing shows it, Y's add makes
  `Gen` 2, and Y's disable fails at transport. X's held `{S, Gen 1}` is released. Record right after: `Gen` 2,
  `SettledGen` 0. The next round's listing still shows `S`, so its add makes `Gen` 3, its disable gets a guarded `200`
  that settles `Gen` 3, and the round after is quiet and cancels: final `Gen` 3, `SettledGen` 3, and the fake shows `S`
  disabled before the first cancel. **Restart variant:** Y is discarded and a fresh helper is built from the record
  alone (`Gen` 2, `SettledGen` 0): it lists first, sees `S`, adds (`Gen` 3), disables, settles, then a quiet round
  cancels, with the same final record.
  ***Paused observer, plugin-less worker*:** nothing is pending. Y's plugin listing reaches a worker with the plugin
  and sees enabled plugin schedule `P`; Y is paused before its first `Checkpoint`. X's round finds nothing pending, its
  core listing is authoritative and empty, and its plugin listing reaches a worker without the plugin and gets
  `apiAware404`. **Zero `cancel-guarded`** while `P` is enabled, and every such round counts toward `UnguardedListings`;
  after `StallAfter` (fake clock) with only such rounds the result is `ErrDrainUnsupported{UnguardedListings > 0}` with
  zero cancels. Variant: Y resumes, adds `P` and disables it; X's next round reaches a plugin worker, gets an
  authoritative empty list and is quiet, and the fake shows `P` disabled before the first cancel.
  ***Unmarked core listing*:** the core listing is a `200` without the header (every worker of this design),
  the plugin leg authoritative. Same assertions.
  ***A listing without the header*:** the fake answers both listings `200` with **no header**, the core listing is empty
  and the fake's second database D2 holds an enabled `P`. **Zero `cancel-guarded`**, every round counting toward
  `UnguardedListings`; after `StallAfter` the result is `ErrDrainUnsupported{UnguardedListings > 0}` with zero cancels
  and zero suspends. *Plugin `500` variant:* the plugin listing answers `500`, same assertions. ***Inspected worker beside an
  unverified peer* variant:** the fake's W1 answers **both** listings `200 []` without the header, as every worker of this
  design does, while the fake's peer W2 holds an enabled `P` in D2 that no listing shows. Zero authoritative listings,
  zero `cancel-guarded`, zero suspends, zero `drop-drained`; after `StallAfter`, `ErrDrainUnsupported{UnguardedListings >
  0}`. ***Mixed version, legacy
  sharded worker on B* variant:** the fake's A lists nothing and its B holds an enabled `P` that a released worker can
  fire; the script answers both listings `200 []` **without** the header on every round. *Legacy restart sub-variant:*
  between the second and third rounds the fake re-enables `P` on B, standing in for a rolled-back released worker, and
  the script still answers without the header. For the variant and the sub-variant: zero authoritative listings, zero
  `cancel-guarded`, zero suspends, and `ErrDrainUnsupported{UnguardedListings > 0}` after `StallAfter`. *Positive
  control:* both listings answer `200 []` **with** the header (a reply as D-I's mechanism would mark it; no worker of this design sends one), so the round is quiet and a cancel
  is sent; without it the leg cannot tell "refused for the header" from "never admits".
  ***Paused observer, same backend*:** X's round k re-sends a pending `S`, gets a guarded `404`, and its settle is held.
  The fake creates enabled `S'`. Y lists, sees `S'`, and is paused. X's settle is released. X's round k+1 finds nothing
  pending, its listing shows `S'`, and it adds, disables and settles `S'`. Round k+2 is quiet, and the fake shows `S'`
  disabled before the first cancel. Y then resumes: its add reopens `S'` (`Gen`+1) and its disable is idempotent;
  `Saved` holds `S'` once. A schedule created after the admitting listings, by anyone and recorded by no one, is outside
  the guarantee: this leg's cancels wait because `S'` existed when round k+1 listed, not because Y saw it.
  ***Add between the read and the listing*:** X's part 1 finds nothing pending; Y then adds `S` and sends its disable
  before X lists. (i) Y's disable has committed when X's listing is served: the listing shows nothing, X may admit, and
  the fake shows `S` disabled at the first cancel, which shows that a second read is not needed. (ii) Y's disable has not
  committed: X's listing shows `S` and that round is not quiet, with no cancel in it.
  ***Flip before a re-send*:** `S` is pending because its reply was lost, and back-out's `Flip` commits. The attempt's next
  round: part 1 returns `ErrDrainAbandoned`, and **zero disables** reach the fake after the flip. Variant: the flip lands
  between part 2 and part 4; part 4's authorizing `Checkpoint` returns `ErrDrainAbandoned`, and again zero disables
  follow.
  **Mutations (each with the leg that goes red and why):** (a) an add of a pending reference keeps `Gen` → *rediscovery
  before the earlier acknowledgment* red on the record (`SettledGen` 1 after the release, 0 expected). (b) settle by
  reference alone, ignoring `Gen` → the same leg red on the record. (c) treat a non-authoritative listing leg (`404`,
  no header) as empty for admission → *paused observer, plugin-less worker* red (a cancel while `P` is enabled), and red
  on *a listing without the header*, its mixed-version variant and the legacy-restart sub-variant. (d) accept a core
  `200` without the header → *unmarked core listing* red. (e) admit without clause (a) → *lost disable reply* red on
  **order** only (a cancel before the re-send's guarded `200`); safety does not go red because the schedule is disabled,
  so clause (a) is defence in depth. (f) re-send without part 4's `Checkpoint` → *flip before a re-send* red (one
  disable after the flip). (g) authorize the re-send with the `inc == 0` read form → the same leg red. (h) re-send a
  pending reference that the listing shows, under its old `Gen`, without an add → *rediscovery before the earlier
  acknowledgment, restart variant* red on the record (final `Gen` 2, 3 expected); whether that is also a safety defect
  is UNMEASURED, since rule 2's listing would still block. (n3) rule 2(b) admits an empty `200` without the header →
  *inspected worker beside an unverified peer* red: a `cancel-guarded` is sent. Also: never send `settle` → stall, the reference stays
  pending; read `Saved` as settled on restart → order, a cancel before the re-send's guarded answer; send only what the
  latest listing shows → stall, the lost-reply reference is never re-sent; disable a listed reference without the add →
  back-out leaves it disabled because it is not in `Saved`. Known-positive: a helper sending today's `/enable` through
  the same hold → red, `I2`'s schedule enabled. Mutations: send `/enable` from `RestoreSchedules` → *held* red; fall back
  to the unguarded route on a tail miss → *older worker* red.
  **(o11) already suspended at preview, a fresh helper after the audit handoff:** T (`I1`) suspended before the drain, 0
  unsettled. `DrainTenant` previews `suspended:
  true`, makes the bind-only `Checkpoint` first (call log), sends no cancel, schedule write or suspend, and returns
  ready (step 4). The audit export runs; then a **new** helper,
  holding only the `DrainID` and the record, calls `DropTenantDrained`. *(a) no reuse* → `drop-drained` with `I1` and
  its fence, T dropped. *(b) reuse during the handoff:* an
  admin drops `I1` (plain `DELETE`; it is suspended), deletes the tombstone, and the creator recreates and suspends the
  id (`I2`, 0 unsettled): the read names `I2` → `droppedResult` with `LastDrop` nil:
  `ErrTenantReplaced`, **zero** `Checkpoint` calls with `auth` and zero `drop-drained` requests, `I2` present and
  suspended. *(c) an unbound record*
  with (b)'s reuse → `ErrDrainUnbound` before any request, `I2` present; run with the in-memory record and with a record
  double that would bind on `auth`, so the helper's own
  refusal is what is tested; and the record leg: `Checkpoint` with `add` or `auth` on an unbound record →
  `ErrDrainUnbound`, the record unchanged. **(d) reuse between the
  key check and the preview:** a fresh `DrainTenant` whose step −1 probe replies `X-Cleat-Tenant-Incarnation: I1`;
  before step 0, an admin suspends and drops `I1`, deletes the tombstone, and
  the creator recreates and suspends the id (`I2`, 0 unsettled); step 0's preview names `I2` → `ErrTenantReplaced`,
  **zero** `Checkpoint` calls (bind-only included), zero
  cancels, schedule writes, suspends and `drop-drained`; a fresh `DropTenantDrained` then → `ErrDrainUnbound`, `I2`
  present and suspended. Variant: the probe reply has no
  header → `ErrDrainUnsupported{LegacyPlans > 0}`, nothing bound or sent. Known-positive: a step 0 that binds the first
  current preview → (d) red, `I2` bound and then dropped by
  the fresh helper. Mutation: bind without comparing to `Ik` → (d) red. Known-positive for (a)-(c): a step 5
  (an unbound record binds the read's incarnation) → (c) red, `I2` dropped under the old `DrainID`. Mutations: skip step
  0's bind → (a) red (`ErrDrainUnbound` where a drop is
  asserted); let `DropTenantDrained` proceed on an unbound record → (c) red, `I2` dropped; drop `Checkpoint`'s unbound
  refusal → the record leg red.
  **(p4) a cancel refused for its incarnation:** phase A, three listed runs; every `cancel-guarded` body sent carries
  `"incarnation": I1` (asserted). The fake answers the first with guarded `409 incarnation_moved` (between the round's
  poll and the cancel, T was suspended, dropped and recreated live as `I2`). The helper sends **no** second cancel, no
  `Checkpoint` with `add` or `auth`, no `suspend-drained`, and makes one `drop-plan` read: names `I2` →
  `ErrTenantReplaced`; variant `404` → `ErrTenantNotFound`; variant names `I1` → `ErrIncarnationConflict`, nothing more
  sent. Variant: the first cancel answers guarded `403 incarnation_unauthenticated` → `ErrDrainUnsupported{LegacyPlans:
  1}`, no read, nothing more sent. Mutation: read `409 incarnation_moved` as `409 state_conflict` (skip, go on) → (p4)
  red: two more cancels sent.
  **(p3) a late suspend while another attempt is in phase A:** B's held `suspend-drained` commits with 0
  unsettled while A is mid-round; then the fake inserts a **new, unmarked** run R2 (the start window, never claimed).
  A lists R2, its `cancel-guarded` answers `409 tenant_suspended`; A sends no further cancel and makes **no**
  authorizing `Checkpoint` call (asserted on the drain record's call log), polls, and ends `ErrDrainBlocked{Phase:
  "suspended", Unsettled: 1}` after `StallAfter`. (The already-marked stall is (p2).)
  **(q) the default fails closed:** no `drop-plan` reply carries `fence`: phase A reaches 0, no authorizing
  `Checkpoint` or suspend is sent, `ErrDrainUnsupported` after `StallAfter`;
  **(s1) a legacy `drop-plan` at the initial preview:** every reply has no `now`, `fence` or `incarnation` (a
  worker without S5c), one enabled schedule and one visible run: zero cancels, schedule disables, suspends and drops,
  zero `Checkpoint` calls with `add` or `auth` (call log), the record's `Incarnation` still 0, `ErrDrainUnsupported{
  LegacyPlans > 0}` after `StallAfter`. Variant: legacy and current replies alternate; a mutation is sent only in a
  round whose latest reply was current (asserted per round), and the drain reaches the suspend. Variant: an
  `incarnation` of `0`, `-1` or `"x"` is read as legacy;
  **(s2) legacy after the drain is bound** (record `Incarnation` = `I`, `SuspendAuthorized`, tenant live at the fake):
  `DropTenantDrained` on a legacy reply → `ErrDrainUnsupported`, no `Checkpoint` with `auth`, no `drop-drained`, not
  `ErrTenantReplaced`; `BackOutDrain` whose step-3 polls (`Unfenced`) and step-7 read are legacy → never `dropped`,
  `ErrBackOutUnsupported{Phase: "wait"}` (then `"final"`, with step 3 served current), the state `restoring`; served
  current afterwards, a second call ends `restored` with every saved schedule enabled;
  **(f2) the old allow-list's `403`:** `drop-plan` current and `200`, both drained `POST`s answered with the gate's
  `403` body and no `guarded`: nothing changes at the fake, the helper resends next round, `ErrDrainUnsupported{
  GateRefusals > 0}` after `StallAfter`. Legs that are genuine: `drop-plan` itself answers `403`, or a drained `POST`
  answers `403` with another body → `ErrDrainForbidden` at once, zero further requests;
  Mutations per CLAUDE.md rule 6: fall back to `/cancel` on an unguarded `404` (case j goes red: the old worker
  clears a marker); suspend before phase A (case a goes red); make the stall rule require an empty visible list
  (case d goes red: no outcome within the fake clock's bound); skip the schedule disable (case i goes red:
  `ErrDrainBlocked{NewRuns > 0}`); read only the first page (case l goes red: 100 cancelled); skip step −1 (case m goes
  red: cancels and
  schedule writes are sent with a dead key, and a `401` surfaces mid-drain); make `Checkpoint` in the test's
  drain record *replace* the saved set instead of unioning (case o2 goes red: two of five restored); drop the state
  check from `Checkpoint` (case o3 goes red: Y disables schedule 5 after the restore); drop back-out step 6, the
  verify pass (case o4 goes red: schedule 5 ends disabled); skip step 3's wait on an `Unfenced` record (case o6 variant
  a goes red: the
  late suspend lands after the `resume`, and the back-out ends at step 7's refusal instead of `restored`); skip step 3
  **and** step 7 (o6a red on the end state `restored` beside `suspended: true`); treat the `resume`'s `404`
  as done and write `restored` (case o7a goes red: `restored` over a dropped tenant); send the plain `/suspend` from
  the helper (case p goes red: the tenant suspended with R unsettled, and R then marked by A's cancel); give the re-run
  after `resume` a fresh `DrainID` (case n goes red: the
  saved set differs); return a non-nil error for a `404` entry (case o5 goes red: the back-out never completes);
  define `ErrDrainUnsupported` as "every reply
  unguarded" without the at-least-one clause (case f's (e) variant goes red). Wait to `T0 +
  SuspendDeadline` without the bound terms → (o6c) red: the held suspend commits after `restored`; wait to `T0 +
  SuspendDeadline + B` → (o6f) red the same way; record the last `Wait` instead of the max → (o6e) red; record `Fenced`
  for a send without a fence → (o6g)(1) red the same way; run step 3 on a `Fenced`-only record →
  (o6d) red, no `restored` within the fake's bound; read an unguarded `404` as `droppedResult` → (o6d) *old
  worker first* red: outcome `dropped` over a live tenant, no `RestoreSchedules`; drop `UnresolvedReports` →
  (o6d) *never capable* red, no return within the fake clock's bound; accept a guarded `200` without `fence` as settling
  on a
  `Fenced` record → (o6d) *fenceless* red, `restored` written after the first report; decode an absent `incarnation` as
  `0`
  and compare → (s2) red, `dropped` over a live tenant; pass `0` to `Checkpoint` with an `add` → (s1) red, a disable
  sent off a legacy reply; read every `403` as an older allow-list → (f2)'s genuine legs red, no `ErrDrainForbidden`;
  put a fenced authorization's `Wait` into `AuthorizedWait` → (o6g)(1b)
  red: `restored` only past `T0 + 30 min + 2B`, so Y is released expired (`request_expired`, not `fence_moved`); send
  the plain `DELETE` from `DropTenantDrained` →
  (o7c) red, the tenant dropped after `restored`; authorize off a reply without `fence` when not `ClockOnly` → (q)
  red; treat `409 tenant_suspended` in phase A as "skip this run" and keep cancelling → (p3) red on the cancel count
  after the first refusal; make an authorizing `Checkpoint` on that transition → (p3) red on the call log; the
  (o6g) and (o9) mutations above; compare an unbound record's `0` with step 7's reply → (o8) *unbound, replaced* red,
  `dropped` over a live tenant;
  the (o10) mutation above; the (o10) *held*/*older worker* and (o11) (d) mutations above; the (p4) and (o10) *step 1
  only* mutations above.
- **S5b** (server) `drop-plan` reports `unsettled_internal_runs` beside `unsettled_runs`, counted with the same
  settled set (`internal/tenantdrop/plan.go:54-58`) restricted to internal definitions, both dialects (S; —).
  Done when a tenant with one internal and one ordinary unsettled run reports 2 and 1. S5 uses it for
  `ErrDrainBlocked.Internal` only; the stall timer applies whatever the two counts are, because an executing
  internal run settles on its own.
- **S5a** (backendkit) `SuspendTenant`, `DropPlan` and `DropTenant`, the plain two-step drop's three calls (S; —). `DropTenant`
  sends the plain `DELETE` with `X-Confirm` equal to the id and never retries a `409`. `DropTenant(ctx, id, d
  AuditDisposition)` refuses the zero value of `d` with `ErrNoAuditDisposition` before any request; the only constructor
  S5a adds is `AcceptAuditLoss()`, which sends `X-Audit-Loss: accepted`, a header a worker without S5k ignores. S5a does
  not depend on S5k: an absent field in the reply is the pre-S5k reply, and the doc comment says that `AcceptAuditLoss()`
  is the owner's acceptance of D-E's loss, made by whoever calls it. `DropTenant`'s doc comment also names the
  co-location precondition in its short form (plugin databases and other shards; past workers and past shards files
  included; missing history means not established), says the operator's audit export (D-E) comes first, and says the
  helper can check neither. Done when each method sends its existing route with the operator key against a fake worker,
  `DropTenant` returns the reply's `audit_chain` and `audit_domain_chain` to the caller unchanged
  (`cmd/cleat-worker/wire_core.go:405-413`) so the export comparison (Q5) can be made, and the comment's two sentences
  are present. No S5 case had one of these three methods alone as its subject, so no case moved here (READ: `grep -n
  'SuspendTenant\b\|DropPlan\b\|DropTenant\b'` over the S5 entry's cases found no hit; the only hit was its method list).
- **S5p** (server) the plugin `handleList` answers `500 {"error":"failed to list schedules"}` on a scan error and on
  `rows.Err()` instead of a partial `200`, on every dialect for every caller, because a partial `200` is wrong whether or
  not anything reads a header; and the never-marks legs, which assert that neither listing route has a code path that
  writes `X-Cleat-Schedules-Guarded` (S; —). Done when *partial enumeration* (i)/(ii) and the never-marks legs (in S5e's
  entry, above) are green, on PostgreSQL as `cleat_app` and on SQL Server as a `cleat_app_role` login, each skippable test
  with its `scripts/skip-ledger.d/` fragment, and (n1), (n2), (c4) and (c5) each turn their named leg red.
- **S5s** (test only) the drop's reach beside a former shard (Q5, the co-location precondition's shards half).
  ***Drop on A beside a former shard B*** (PostgreSQL, two databases, `cleat_app` for the drop): A is the engine
  database of an unsharded worker and holds tenant T (provisioned there). B stands for the other shard of a
  released sharded store over `[B, A]`: as the owner, by hand SQL in the columns the released store writes (said so),
  B holds T's schedule `P` enabled, as `CreateSchedule` leaves it on every shard (`engine/sharded_store.go:1364-1369`),
  and one non-terminal run of T, as a run whose id hashes to B (`:255-267`). Known-positive first: read B, see `P`
  enabled and the run. Then T is suspended on A and dropped through `auth.TenantStore` on A: **the drop succeeds and
  is not refused for unsettled runs** (B's run is not counted), A holds no row of T and a tombstone; **B still holds
  `P` enabled and the run.** It pins a limit, not a fix: the change that turns it red makes A's drop reach B.
- **S5k** (server, `auth`, `internal/tenantdrop`, `cmd/cleat-worker`, `cmd/cleatctl`, backendkit, migrations) the
  drop checks the export's expected coverage under the audit writer's own head locks, in every registered audit
  schema, for the tenant incarnation the operator previewed, over the relation set it then deletes from, on a
  route an older worker cannot run unchecked (Q5 step 3's *Quiescence*; D-E).
  **The incarnation** (n9's S5c schema half, moved here so that no checked or drained route ships without it;
  S5c-2a depends on S5k for it). PostgreSQL `CREATE SEQUENCE admin.tenant_incarnation_seq AS bigint START WITH 1
  MINVALUE 1 NO CYCLE`, `admin.tenants.incarnation bigint NOT NULL DEFAULT nextval(…)`; SQL Server the same sequence
  `AS bigint START WITH 1 MINVALUE 1 NO CYCLE` (without `START WITH`, SQL Server starts a sequence at its type's
  minimum, which for `bigint` is negative, and the route accepts only a positive value), the column added NULL,
  filled by `UPDATE … SET incarnation = NEXT VALUE FOR …`, then NOT NULL with `DEFAULT (NEXT VALUE FOR …)`. An
  incarnation is unique **within one database's history without a restore**: restoring `admin.tenants` from a backup
  without its sequence can hand out a value again, so a restore re-baselines every kept `drop-plan` output, which
  is read again before any drop. `admin.tenant_tombstones.incarnation bigint NULL`, written by the drop's `insertTombstone`
  (`auth/tenant_drop.go:139`, `:147`) from the locked row; NULL on older tombstones. Nothing updates either column
  after its insert (a tombstone has no `UPDATE` grant, `011_a_tombstone_cannot_be_rewritten.sql`). MySQL: nothing
  (D41). One migration per dialect after the highest present (`030`, `045` at `6e34bcc9`; re-list before
  writing). `lockTenant` (`:137`, `:145`) and `readTombstone` (`:138`, `:146`) read it; `drop-plan`'s reply carries
  `"incarnation"`.
  **The routes.** New `POST /api/admin/tenants/{id}/drop-checked`, a tenant tail registered beside `drop-plan`
  (`cmd/cleat-worker/routes_core.go:674-675`), its wire fill beside `wire_core.go:748`, and the OpenAPI document
  and `docs/operations/admin-api.md` changed with it. **The scope gate:** `provisionMayReach`'s `POST` case
  becomes `tail == "confirm" || tail == "suspend" || tail == "drop-checked"` (`auth/operator_scope.go:174-175`), so
  a provision-scoped key reaches the route in the canonical spelling only; which tenant it may drop is the
  handler's check, as for the `DELETE`. Before any transaction, in order: the `DELETE`'s checks 1-3
  (`api_admin_drop.go:16-22`); `X-Tenant-Incarnation`, a positive decimal (absent → `400 incarnation_required`,
  malformed → `400`); and **exactly one disposition**: either
  `X-Audit-Expect`, base64url, unpadded, of
  `{"schemas":[{"schema":"s1","streams":[{"stream":"access","seq":41,"hash":"<hex>","events":41,"unchained":0},…]},…]}`
  with an optional top-level `"unchained_loss":"accepted"` (the owner's acceptance of the unchained
  rows' loss, step 3c; any other value → `400`), at
  most 16 KiB **as received**, so its decoded JSON is at most 12 KiB by construction, decoded with
  `DisallowUnknownFields` (oversized or malformed → `400`), or `X-Audit-Loss: accepted` (neither, or `X-Audit-Loss`
  with another value → `400 audit_disposition_required`; both → `400`). With `X-Audit-Loss: accepted`,
  `drop-checked` is the **incarnation-bound accepted-loss drop**: (0) below, then the plain `DELETE`'s body (today's
  two head reads and privileges), `audit_expectation: none`, and the same WARN line as the `DELETE`. It exists so
  that a drop that accepts loss can still be bound to an incarnation on a route a worker without S5k cannot run: such
  a worker ignores any header on a `DELETE` (`api_admin_drop.go:54-83`), so an incarnation sent there binds nothing.
  The plain `DELETE` **requires** `X-Audit-Loss: accepted` (absent or another value → `400
  audit_disposition_required`), answers `X-Audit-Expect` **or `X-Tenant-Incarnation`** with `400` naming
  `drop-checked` (on that route the header would bind only on an S5k worker, so it is refused rather
  than trusted), logs `admin: dropped tenant with audit loss accepted` at WARN with tenant, caller and operator, and
  is bound to the id alone on every worker, as today. A repeat answering `already_dropped` deletes nothing, so the
  `X-Audit-Loss: accepted` it carries accepts nothing; it stays required, because it is checked before the
  transaction, where a repeat cannot yet be told apart.
  **Answers a pre-S5k worker cannot produce.** On `drop-checked`, a tenant the store cannot find or the caller may
  not act on (absent; not created by a provision-scoped key's principal; offline; a tombstone the key may not see)
  answers `404` `{"error":"not found","reason":"tenant_not_found"}`, one body for all, so a provision-scoped key
  learns nothing new. A worker without S5k answers an admin key `{"error":"not found"}`, with no `reason`, before
  reading anything (`api_admin.go:95-97`; `server.go:454-456`), and a provision-scoped key `403` from its scope
  gate, whose allow-list has no such tail (`auth/operator_middleware.go:117-119`). backendkit maps
  `tenant_not_found` to `ErrTenantNotFound`, **only a `404` with no `reason`** to `ErrCheckedDropUnavailable`, any
  other `404` to `ErrUnexpectedNotFound`, and a `403` to its forbidden error. None is retried; none falls back to a
  `DELETE`.
  **`cleatctl audit expect --file <schema>=<export.jsonl> …`** reads kept exports' `checkpoint` lines and prints the
  header value; backendkit's `AuditExpectationFromExports` does the same. `ExpectAudit(e, plan)` is the disposition
  with which `DropTenant` sends `drop-checked` with `plan.Incarnation`, `plan` being step 1's `DropPlan` reply; a
  plan without one (a pre-S5k worker) is `ErrCheckedDropUnavailable` before any request. `AcceptAuditLoss()`
  (S5a) gains `.ForPlan(plan)`, which sends **`drop-checked`** with `X-Audit-Loss: accepted` and
  `X-Tenant-Incarnation`, and maps the answers exactly as `ExpectAudit` does (a
  reason-less `404` to `ErrCheckedDropUnavailable`, a `403` to its forbidden error), with no fallback.
  `ErrCheckedDropUnavailable`'s text names the route rather than the check, because an accepted-loss request asked
  for no check: `backendkit: this worker does not serve drop-checked, the incarnation-bound drop route;
  nothing was deleted`. `AcceptAuditLoss()` alone stays
  the plain `DELETE`, bound to the id. A `409 incarnation_moved` is `ErrIncarnationMoved`, never retried.
  **In `TenantStore.DropTenant`'s transaction, on `drop-checked`** (the plain `DELETE` keeps today's two head reads,
  `auth/tenant_drop.go:218-227`, and so today's privileges; `drop-checked` with `X-Audit-Loss: accepted` runs (0)
  only, then the same), in this order:
  - (0) **Lock the tenant row** (`lockTenant`, now reading `incarnation`). No row: a tombstone the caller may see
    (`mayActOn`, `auth/tenant_drop.go:195`) whose `incarnation` equals the request's → `already_dropped`; no
    tombstone, or one it may not see, whatever its incarnation → `404 tenant_not_found`; a tombstone **the caller
    may see** of another or a NULL incarnation → `409`, `reason: incarnation_moved`, nothing written. A row the caller may not act on → `404 tenant_not_found`. A row of another incarnation → `409
    incarnation_moved`, nothing deleted, no tombstone. Then the `DELETE`'s checks 5-6 (`409 not_suspended`, `409
    unsettled_runs`). The claim check comes before the compare, so a `409` and its body reach only a caller that
    may act on the tenant. The body names the request's incarnation, never the current one.
  - (1) **Serialise the registry, then inventory.** On PostgreSQL, `LOCK TABLE admin.plugin_tables IN SHARE MODE`
    (`cleat_app` holds `UPDATE` and `DELETE` on it, `001_schema.sql:2995`), so no registration, `tenant_scoped` flip
    or removal (`plugin/migration.go:1171-1173`, `:1199-1200`; `plugins/scheduledbackup/migrations.go:413`) commits
    until the drop does. Then inventory every registered, existing `audit_chain_heads` **and** `audit_events` as
    `(schema, table, oid)`: the registry query without `LIMIT 1` (`:366-370`) and `to_regclass`. On SQL Server,
    which keeps no registry, the tables of those two names with a `tenant_id` column, joined to `sys.schemas`, as
    `(schema, table, object_id)`: the universe `admin.drop_tenant`'s cursor deletes from (`026_…:325-337`).
  - (1a) **Each comparison read is bound to (1)'s relation, empty reads included** (the repeat is not issued). Every statement in (2) and (3) names a relation by `<schema>.<table>`, and the name is resolved when
    the statement runs. On PostgreSQL a schema rename rebinds every name in the schema and locks no table in it, so a
    name (1) recorded can reach another relation by (3) and be restored before the routine runs. A count read from
    staging would then be compared, and the original deleted. A head statement that reached another relation would
    lock that relation's rows and not the ones T's writer uses. **The drop's own head locks are what close the append
    window**, so a head the writer can still take leaves the window open. A returned `tableoid` cannot
    bind an empty read, which returns no row. The statement's relation lock can: it is taken whether or not a row
    matches, and held to `COMMIT`. **PostgreSQL:** before (2), and after each statement of (2) and (3), read the
    transaction's own granted relation locks with 5a (vi)'s query (§2.10), which lives in `internal/tenantdrop`. The
    check is one helper there, `tenantdrop.RunBound(ctx, tx, rel, mode, query, args…)`, which runs one statement and
    returns `ErrAuditMoved{Phase: "comparison_identity", …}` unless it added exactly what the rule below requires; S5t's
    release uses the same helper. A
    statement's mode is `RowExclusiveLock` for the ensure, `RowShareLock` for the lock-and-read and `AccessShareLock`
    for the count. (2) issues exactly one ensure and one lock-and-read per schema, each covering both streams, and (3)
    exactly one count per `audit_events`, so **no statement repeats a mode on a name**. Each must therefore add
    exactly the pair (oid (1) recorded for its name, its mode), plus only (1)'s recorded children of that oid. One
    that adds nothing reached a relation the transaction already holds in that mode, which is another schema's. One
    that adds another oid reached a relation (1) did not record. Either rolls back with nothing deleted: `409`,
    `reason: audit_moved`, `phase: "comparison_identity"`, naming the name, the expected oid and what was added (or
    "nothing added"). Issuing the head statements once per stream and letting the `domain` repeat add nothing
    would bind the repeat only to some relation already held, so a rename in the gap between a schema's two streams
    left its real `domain` head unlocked while the drop answered `matched`. Splitting the count per stream would
    reopen the same hole, which is why (3) is one statement per table. (7a) binds deletion to the same oids, so the
    relation compared is the relation deleted from, by identity on both sides. (k1)-(k6) running green under this rule
    is the known-positive that the normal path locks nothing more. A lock the rule does not expect, a foreign key's
    for one, fails closed and names the relation. **SQL Server:** a name lives on the object, and `ALTER SCHEMA …
    TRANSFER` and `sp_rename` need `Sch-M` on it, which any lock held on the object refuses. The runtime role cannot
    read its own locks there (`sys.dm_tran_locks` needs `VIEW SERVER STATE`, vendor documentation, UNMEASURED), so
    identity there rests on held locks keeping names in place, and on (7b). (2)'s `UPDLOCK, HOLDLOCK` hold each head
    table from its first statement, so a later statement on that name reaches the same object, and the writer's
    per-stream statements stay. (3) begins with the **pin** described there, which holds `audit_events`
    the same way without holding other tenants' rows. The object a comparison read reached then keeps its name until
    the drop ends, so a substituted source is still under the name at (7b), whose by-name re-inventory refuses it. All
    of this lock behaviour is the vendors' documentation and source, UNMEASURED until (k10)(vi), (viii) and (k14) run.
  - (2) For each schema in name order: **ensure** both streams' head rows, then **lock and read** them, with the
    writer's own statements (`plugins/auditlog/chain_store.go:198-208`, `:212-217`), schema-qualified. On
    PostgreSQL each is **one statement for the schema, covering both streams** ((1a)). The ensure is
    `INSERT INTO <s>.audit_chain_heads (tenant_id, seq, hash, stream) VALUES ($1, 0, $2, $3), ($1, 0, $2, $4) ON
    CONFLICT (tenant_id, stream) DO NOTHING`, with `$3` and `$4` the two streams. The lock-and-read is `SELECT
    stream, seq, hash FROM <s>.audit_chain_heads WHERE tenant_id = $1 AND stream IN ($2, $3) FOR UPDATE`, with `$2`
    and `$3` the two streams. **It must return exactly two rows, one per stream**: the ensure
    guarantees both exist, so fewer means a head was removed between the two statements, and the drop rolls back with
    nothing deleted, `409`, `reason: audit_moved`, `phase: "comparison_identity"`, naming the schema and the missing
    stream. A missing head is never read as "no chain" with no lock held on it. On SQL Server the drop uses the
    writer's per-stream statements as they stand, `access` then `domain`, with `WITH (UPDLOCK, HOLDLOCK)` and `WITH
    (UPDLOCK, ROWLOCK)` (`:203`, `:214`), and each lock statement must return exactly one row, with the same refusal.
    The ensure covers
    a chain with no head yet: a first append's `ensureHead` (`:267`, `:284-293`) then waits on the drop's
    uncommitted row. A writer holds one head at a time (`:309-315`), and (0)'s row lock serialises two drops of one
    tenant, so the drop's two-row lock cannot wait in a cycle with either, whatever order it takes the two rows in
    (argued, UNMEASURED). The ensure runs under the drop's tenant scope (`beginDropTx`,
    `auth/tenant_drop.go:319-348`). The statements live in `internal/tenantdrop` (which `auth` already imports).
    They run as the runtime role, so `drop-checked` needs the writer's privileges in every registered audit schema;
    a schema it cannot write (an older one never granted) rolls back with nothing deleted, `auth: ensure the
    tenant's audit chain head in <schema>: …`, answered `500` ((k13)).
  - (3) **Count**, under those locks, with exactly **one statement per inventoried `audit_events`** ((1a)): `SELECT
    stream, count(*) AS events, count(*) - count(seq) AS unchained FROM <s>.audit_events WHERE tenant_id = $1 GROUP
    BY stream`. The predicate is the tenant
    alone, so rows with a `NULL` `seq` are counted too, because the routine and the cursor delete every row of T
    whatever its `seq` (`024_…:193-194`; `026_…:343-345`). On PostgreSQL the count is checked by (1a). On SQL Server
    the **pin** runs first: `SELECT TOP (1) 1 FROM <s>.audit_events WITH
    (INDEX(idx_audit_events_tenant_ts), FORCESEEK, HOLDLOCK) WHERE tenant_id = @p1`. The count then takes no hint
    and holds nothing past its statement. The pin reads at most one row through the `(tenant_id, [timestamp] DESC)`
    index (`plugins/auditlog/migrations.go:76`). So it holds one key-range lock, with its table intent lock, to
    `COMMIT`, and never enough locks to escalate, and that keeps the object's name in place for the count and the
    cursor. `HOLDLOCK` is not put on the count itself, because no index carrying `stream` is usable for that count
    (`:76-80` lack it; `:308` is filtered on `seq IS NOT NULL`, which the count's predicate does not imply), so the count
    could scan the clustered key (`:62`) or escalate, and hold every tenant's appends to `COMMIT`. **What the pin
    costs other tenants** (argued, UNMEASURED until (k14) runs). The pin's one key-range
    lock covers the gap from the key before T's first key up to and including that first key. When T has a row there,
    its first key is T's newest row (the index is `[timestamp] DESC`), and the gap starts after the oldest row of the
    nearest tenant below T that has rows. Three kinds of append land in it. T's own newer appends sort before T's
    newest row, which is harmless: T's head lock already holds them. A neighbour with rows sorts a new append at the
    front of its own range, outside the gap, unless its timestamp is older than every row that tenant holds. And the
    first append of **any tenant with no row in that table (a rowless tenant) whose id sorts between that tenant and
    T** has no range of its own to sort to the front of, so it lands in the gap and **waits for the drop**. When T
    has **no** row there, the empty seek locks the next key, the newest row of the next tenant with rows: that
    tenant's new appends wait, and so does the first append of any rowless tenant between the tenant with rows below
    T and it. When no tenant with rows sorts above T, the range runs to the end of the index, and every rowless tenant
    above that lower tenant waits. A just-provisioned tenant is the likeliest rowless neighbour, and this design
    creates tenants on demand. **The ensure in (2) has the same shape in `audit_chain_heads`**: the writer's `WITH
    (UPDLOCK, HOLDLOCK)` (`:203`) on a stream T has no head for is an empty seek on the `(tenant_id, stream)` key
    (`migrations.go:319`), which locks the next key to `COMMIT`. So that key's tenant, and any tenant with no head row
    between it and T, wait for the drop at their head statements. Where T's head row exists, the seek is an equality
    match on a unique key and takes that key's lock only (argued). Every such wait lasts at most the drop, which the
    drop request's context bounds, or less if the waiting request's own context ends first. It affects one table, for
    one drop. That cost is accepted: without the pin, the name of T's table would be unbound, and holding the count's
    locks instead could hold every tenant's appends. (k14)(ii) and (iii) pin it. An `audit_events`
    without the index fails the pin, which rolls back with nothing deleted and answers `500`. Nothing inserts there
    without the stream's head lock (`chain_store.go:227`, executed only at `:373`, after the lock at `:309-315`;
    `git grep -n -i 'insert into audit_events' -- '*.go' '*.sql'` outside tests has one hit), so the count cannot
    grow under the locks. Retention can lower it, which refuses the drop.
  - (4) A head at `seq` 0 (the ensure in (2) inserts one in every registered schema where the tenant had none) is
    recorded as **no chain**, as an absent row is today. A schema **holds the tenant's rows** iff its count in (3)
    is above 0 for some stream **or** it has a head of the tenant with `seq` above 0. So the seq-0 head
    the ensure left in a schema the tenant never wrote to does not make that schema hold rows, and
    `AuditExpectationFromExports`, given no export for it, lists nothing for it either ((k1)(b)).
  - (5) The observation must equal the expectation exactly, before the tombstone: the same schemas holding the
    tenant's rows by (4)'s rule, the same `{seq, hash}` per stream (no chain ↔ `seq` 0), the same `events` and the same
    `unchained`. Otherwise roll back with nothing deleted and answer `409`, `reason: audit_moved`, with the observation
    (schema, stream, `seq`, `hash`, counts; no record content). Then **unchained rows need the owner's
    acceptance**: no hash covers a row with no `seq`, so the expectation binds it by count alone, and a same-count
    substitute read by the exports would pass every comparison above. If any stream's observed `unchained` is above 0
    and the header lacks `"unchained_loss":"accepted"`, roll back with nothing deleted and answer `409`, `reason:
    audit_unchained`, with the per-stream counts. With it, the drop proceeds, `audit_unchained_loss` in the reply
    gives the count, and the worker logs `admin: dropped tenant with unchained audit rows' loss accepted` at WARN with
    tenant, caller, operator and count. `cleatctl audit expect` gains `--accept-unchained-loss`, and backendkit's
    expectation `.AcceptUnchainedLoss()`. `drop-checked` with `X-Audit-Loss: accepted` compares nothing, so it
    accepts these rows' loss with every other, under its own WARN line.
  - (6) The tombstone keeps the **first** schema's chain ends and the row's `incarnation`. The reply gains
    `audit_chains`, `{schema, stream, seq, hash, events}` per schema holding rows, in lock order, `audit_expectation`
    (`"matched"`, or `"none"` on the plain `DELETE`) and `incarnation` (`cmd/cleat-worker/wire_core.go`, beside
    `AuditChainWire`). `audit_chain` and `audit_domain_chain` are unchanged.
  - (7) **After `admin.drop_tenant`, before `COMMIT`, check what was deleted from, then re-inventory** (adds (7a)).
    (7a) *PostgreSQL, by identity.* Read the audit relations (`audit_events`, `audit_chain_heads`, and every relation
    inheriting from one) on which the transaction holds a granted `RowExclusiveLock`, from `pg_locks` for
    `pg_backend_pid()`: §2.10 *Quiescence* 5a (vii)'s query, in `internal/tenantdrop`. Every one must be in (1)'s set
    by oid, together with the children `pg_inherits` gave those oids at (1), **and every compared `audit_events` oid
    must be among them**. The routine resolves each registered name when it runs (`024_…:193-194`). A
    schema rename rebinds the name without locking any table in the schema (`RenameSchema`, PostgreSQL source;
    UNMEASURED here), so a name compared in (1)-(5) can reach another relation by the time the routine runs, and be
    renamed back before (7b). The lock the `DELETE` took is held to `COMMIT` and names the relation it actually
    deleted from. The `DELETE` takes it whether or not a row matches, and nothing else in the transaction takes that
    mode on an `audit_events` ((3) takes `AccessShareLock`). So a compared `audit_events` without it is one the
    routine did not reach: a schema renamed away before the routine, whose loop then raises its `WARNING` and
    `CONTINUE`s (`024_…:186-190`), and renamed back before (7b). Its rows are still there, and the drop would
    report them deleted. For `audit_chain_heads` the include half cannot be read from locks, because (2)'s ensure
    takes `RowExclusiveLock` on every compared one, so **a heads-only rename and reversal is not detected**. The
    exposure is narrow. A schema holding both tables is caught through its `audit_events`, and (2)'s lock refuses a
    table-level rename of a head relation. What stays open is a registered `audit_chain_heads` whose schema has no
    compared `audit_events`, and what it leaves is T's head rows, not lost events. The reservation keeps the id from
    inheriting them, and step 4's disposal re-inventory reads them. Reading reach from
    `pg_stat_xact_user_tables.n_tup_del` was considered and not taken: it would add a statistics dependency
    (UNMEASURED) and a fixture to a section already over its size target. An oid outside the set, or a missing
    compared `audit_events` oid → roll back whole, tombstone included, `409`, `reason: audit_moved`, `phase:
    "post_delete_identity"`, naming each relation by oid and current name. `pg_locks` is readable by any role (vendor
    documentation, UNMEASURED; (k10)(v)'s known-positive reads it as the runtime role). SQL Server has no schema
    rename (`ALTER SCHEMA … TRANSFER` moves one object and takes `Sch-M` on it), and (1)'s universe there is already
    every table with a `tenant_id` column. So (7b), with (1a)'s held read locks, applies there.
    (7b) *Both dialects, by name.* Re-inventory with (1)'s query and require the same set of
    `(schema, table, oid)`. Any difference rolls the whole drop back, tombstone included, and answers `409`,
    `reason: audit_moved`, `phase: "post_delete_inventory"`, naming each relation added or missing. The routine
    scans the registry itself (`024_a_retention_sweep_leaves_a_cutoff_record.sql:172-199`, the latest definition)
    and SQL Server's cursor scans the catalogue, so (7) is what makes the set compared the set deleted from.
    Argued, UNMEASURED: with (1)'s lock, the change left on PostgreSQL is a registered table that comes into
    existence (or is renamed into place); before the routine's scan, it is deleted from and (7) sees it, so the
    drop rolls back; after, it was not deleted from. On both dialects a table the routine deleted from cannot be
    dropped, renamed or lose `tenant_id` before the commit, because the `DELETE`'s lock conflicts with each. The
    lock in (1) makes a starting worker's registration, or a down migration's, wait for the drop, bounded by the
    request's context; a deadlock with a migration that holds an audit table is broken by the database and answered
    as (9).
  - (8) A repeat answering `already_dropped` carries the tombstone's ends only. The `admin: dropped tenant` log line
    gains `audit_expectation` and `incarnation`, so after a lost reply the log says whether the committed drop was
    checked, and of which incarnation; a missing line counts as unverified coverage.
  - (9) A lock wait is bounded by the request's context; a timeout or deadlock rolls back with nothing deleted
    (`auth: lock the tenant's audit chain head in <schema>: …`), answered as any store error today.
  - (10) Test-only seams on `TenantStore`, nil in production: `afterDropHeadLock func(schema string)` after the
    statement of (2) that locks that schema's `access` head row, and before the next statement (with
    (2)'s PostgreSQL form that statement locks both rows, and the next is the next schema's ensure or (3)). On SQL
    Server, where the `access` ensure and the `access` lock statement both touch that row, the seam follows the lock
    statement (`:214`'s `WITH (UPDLOCK, ROWLOCK)` read) and precedes the `domain` ensure; no SQL
    Server leg uses it; `beforeDropCount func()` after (2) and before (3)
   ; `beforeDropDelete func()` after (5) and before the tombstone; `afterDropRoutine func()` after `admin.drop_tenant` and before (7); `beforeDropCommit
    func()` after (7) and before `COMMIT`.
  Cases, each on PostgreSQL as `cleat_app` and SQL Server as a `cleat_app_role` login, hand-SQL setup as the owner
  (said so), each skippable test with its `scripts/skip-ledger.d/` fragment. Every expectation is built by
  `auditlog.ExportTenant` over the fixture and `AuditExpectationFromExports`, the way 3c and 3d build it, and every
  `drop-checked` carries the incarnation `drop-plan` reported, unless the case says otherwise:
  ***(k1) Second audit schema, first pair matches the tombstone:*** both audit tables in `s1` and `s2`; T has an
  access chain in each (`s1` at 3, `s2` at 5). Known-positive first: an export over `search_path=s1` equals `s1`'s
  head, and a read of `s2` shows T's 5 rows. `drop-checked` with both: the tombstone and `audit_chain` equal `s1`'s
  head, **`audit_chains` lists `s2` at 5**, and neither schema holds a row of T afterwards. **(b)**
  both schemas registered, T's chain in `s1` only, at 3, and no row of T in `s2`; the expectation built from `s1`'s
  export alone. `drop-checked` → `200 matched`, `audit_chains` lists `s1` only, and `s2` holds no row of T
  afterwards (the drop deletes the seq-0 head its own ensure inserted there).
  ***(k2) An append that waits for the drop's locks:*** T's access chain at 41, the expectation `(41, h41, 41)`. The
  seam starts one access append for T, with a known event id `E`, through the plugin's real `appendChained`, in a
  goroutine, on a connection opened with `application_name=cleat-k2-append` (SQL Server `App Name=cleat-k2-append`).
  It returns once the append has returned, or once that connection waits on a lock (`pg_stat_activity` for that
  `application_name` with `wait_event_type = 'Lock'`; `sys.dm_exec_requests` with `blocking_session_id <> 0` for the
  session whose `program_name` it is), bounded at 10 s. Assert: the append was waiting when the seam returned; the
  reply says `matched` and the tombstone 41; **none of the 41 original event ids** is present after the drop; **`E`
  is present**, on a new chain of T.
  ***(k3) A first append for a tenant with no chain:*** as (k2), with no head for T and the expectation "no chain,
  0 events". The append's `ensureHead` waits, the tombstone records no chain, and `E` is present after the drop.
  ***(k4) No audit tables:*** nothing registered. `drop-checked` with an empty expectation matches, with neither chain
  and `audit_chains` empty; the `DELETE` with `X-Audit-Loss: accepted` answers `audit_expectation: none`.
  ***(k5) A second schema advances after 3d:*** as (k1), the expectation taken, then one access append for T commits
  in `s2`, then `drop-checked`. Assert `409 audit_moved` naming `s2`, every original event id in both schemas, the
  tenant row present, and no tombstone.
  ***(k6) A row the export does not select:*** T's access head in `s1` at 41 with 41 rows; the owner inserts a chained
  row at `seq` 43 with no head move. The expectation says 41 and 41. Assert `409 audit_moved` naming `s1`'s access
  count, 42 against 41, and the row at 43 and the tenant row present.
  ***(k7) A checked drop reaching a worker without S5k:*** as (k5), the head advanced after the expectation. Serve
  the request with the tenant subtree's operations less `drop-checked` (the table at `6e34bcc9`, which has no such
  tail), and serve the `DELETE` with a **pre-S5k stand-in**: a handler with the shape of `DropTenant`
  at `6e34bcc9` (`cmd/cleat-worker/api_admin_drop.go:54-83`, which checks method, actor, UUID and `X-Confirm` and
  reads no other header), calling the store's id-bound drop, the body the post-S5k `DELETE` runs with `X-Audit-Loss:
  accepted`. The post-S5k handler refuses `X-Tenant-Incarnation` with `400`, so a `DELETE` sent to it could not show
  the property this fixture exists for, a worker that ignores the header. Assert `404` with no `reason`, the tenant
  row, every event id in both schemas, no tombstone. Then backendkit's `DropTenant(ExpectAudit(e, plan))` against
  that server: `ErrCheckedDropUnavailable`, and the server saw one request, a `POST`, and no `DELETE`.
  ***(k8) Dispositions:*** on a suspended, settled tenant that a valid request would drop: the `DELETE` without
  `X-Audit-Loss`, with `X-Audit-Loss: yes`, with `X-Audit-Expect`, and with `X-Tenant-Incarnation` → `400` each, the
  last two naming `drop-checked`, the tenant present; `drop-checked` with neither disposition → `400
  audit_disposition_required`, with both → `400`, and with a matching expectation but **without
  `X-Tenant-Incarnation` → `400 incarnation_required`**, the tenant present each time; `drop-checked` with
  `X-Audit-Loss: accepted` and the right incarnation → `200`, `none`, and the WARN line; the `DELETE` with
  `X-Audit-Loss: accepted` → `200`, `none`, and the WARN line, and repeated → `200 already_dropped` with no second
  WARN line; `DropTenant` with the zero disposition → `ErrNoAuditDisposition` and no request.
  ***(k9) A delayed checked drop after the id is reused, with an empty expectation:*** (k4)'s fixture, nothing
  registered. Known-positive first: two tenants created before the migration hold distinct incarnations, and one
  created after it a third, **each `>= 1` on both dialects** (on SQL Server this is what shows the sequence was
  seeded with `START WITH 1`). X is provisioned (I1), suspended, its `drop-plan` read (`n1`); `drop-checked` with `n1`
  and the empty expectation → `200 matched`, and the reply is discarded. An admin deletes the tombstone, provisions
  I2 with `tenant_id` X and a live key, seeds one workflow row through the store, and suspends it. The identical
  request, re-sent → `409 incarnation_moved`; I2's row, key and workflow row present; no tombstone. Legs: (b)
  re-sent before the reuse → `200 already_dropped`, nothing changed; (c) after I2 is dropped too → `409
  incarnation_moved`, I2's tombstone unchanged; (d) the **mixed fleet**: backendkit's
  `DropTenant(AcceptAuditLoss().ForPlan(plan1))` re-sent after the reuse (i) to the S5k server → one `POST
  …/drop-checked`, `409 incarnation_moved`, `ErrIncarnationMoved`; (ii) to (k7)'s pre-S5k route table and `DELETE`
  stand-in → `404` with no `reason`, `ErrCheckedDropUnavailable`, the server saw one `POST` and no
  `DELETE`; (iii) the plain `DELETE` with `X-Audit-Loss: accepted` and `X-Tenant-Incarnation: n1` to the S5k server
  → `400` naming `drop-checked`; after each, I2's row, key and workflow row present; (e) a tombstone written
  before the migration (NULL incarnation) → `drop-checked` for it → `409 incarnation_moved`; (f) backendkit's
  `DropTenant(ExpectAudit(e, plan1))` re-sent after the reuse → `ErrIncarnationMoved`, one request; (g) the
  identical request with `X-Tenant-Incarnation` removed, re-sent after the reuse → `400 incarnation_required`, I2
  intact.
  ***(k10) A relation made eligible after the comparison:*** (k1)'s fixture plus `s3`, whose two audit tables hold
  T's rows (an event id `F` among them) but are not yet eligible (PostgreSQL: named `audit_events_stage` and
  `audit_chain_heads_stage`, with registry rows for the final names present; SQL Server: the final names, with the
  tenant column named `tenant_ref`).
  Known-positive: (1) run before the drop lists no `s3` relation, and a read shows `F`. (i) `beforeDropDelete`, as
  the owner on its own connection, commits the change that makes `s3` eligible (PostgreSQL: rename both tables into
  place; SQL Server: `sp_rename` the column to `tenant_id`). Assert `409 audit_moved`, with the phase per dialect
 : on PostgreSQL `post_delete_identity`, naming `s3`'s two oids as outside (1)'s set, because the
  routine deleted from them and (7a) runs before (7b); on SQL Server `post_delete_inventory`, naming `s3`. Then
  `F` and every `s1`/`s2` event id present; the tenant row present; no
  tombstone. (ii) PostgreSQL: with `s3`'s tables in place but unregistered, `beforeDropDelete` starts the plugin's
  registry upsert that `registerTenantScopedTables` issues (`plugin/migration.go:1171-1173`) for `s3` in a goroutine on `application_name=cleat-k10-register`, returning once
  it waits on a lock, observed as in (k2), or has returned, bounded at 10 s. Assert it was waiting; the reply
  `matched`; after the registration completes, `F` present. (iii) The (i) change made in `beforeDropCommit` instead
  → `200 matched`, and `F` present.
  (iv) PostgreSQL, **a schema rebound**: `s1_stage` holds T's rows in tables named `audit_events` and
  `audit_chain_heads`, unregistered, with an event id `G` among them. `beforeDropDelete`, as the owner on its own
  connection with `lock_timeout = '5s'`, runs `ALTER SCHEMA s1 RENAME TO s1_old; ALTER SCHEMA s1_stage RENAME TO s1`
  and commits. The leg first asserts that both renames completed. Its premise, from the PostgreSQL source, is that
  nothing the drop holds refuses them; if they time out, the leg fails, and (7a)'s stated reason is corrected rather
  than the leg passing. Assert `409 audit_moved`; `G` present; every original `s1` and `s2` event id present (in
  `s1_old` and `s2`); the tenant row present; no tombstone. (7b) refuses this too, so (iv) is not (7a)'s leg.
  (v) As (iv), and `afterDropRoutine` renames both back (`s1` to `s1_stage`, then `s1_old` to `s1`) before (7), so
  every name agrees with (1) again. Assert `409 audit_moved`, `phase: "post_delete_identity"`, naming `s1_stage`'s
  `audit_events` by oid; `G` present in `s1_stage`; every original event id present; the tenant row present; no
  tombstone. Known-positive for (7a)'s read, first: in a transaction as the runtime role, `DELETE FROM
  s1.audit_events WHERE false`, then (7a)'s query returns `s1.audit_events`'s oid.
  (vi) **The count's source substituted**, on both dialects, on (k6)'s fixture: `s1`'s access head at
  41, 41 exported rows and the unexported row at `seq` 43, with the expectation 41 and 41. A staging relation holds
  41 of T's access rows and is outside (1)'s universe at (1). On PostgreSQL that is schema `s1_count` with one table
  `audit_events`, unregistered. On SQL Server it is `s1.audit_events_x`, with `tenant_id`. `beforeDropCount`, as the
  owner on its own connection with a 5 s lock timeout, makes the staging relation answer to `s1.audit_events` and
  commits. On PostgreSQL: `ALTER SCHEMA s1 RENAME TO s1_old; ALTER SCHEMA s1_count RENAME TO s1`. On SQL Server:
  `sp_rename` the original to `audit_events_o`, then `audit_events_x` to `audit_events`. The leg asserts that the
  substitution completed. `beforeDropDelete`, if reached, restores the names the same way, and records a lock
  timeout instead of failing. Whatever happens, the leg's cleanup restores them afterwards. Assert `409
  audit_moved`; the row at 43 and every original event id present; the tenant row present; no tombstone. On
  PostgreSQL also assert `phase: "comparison_identity"` naming `s1.audit_events`, with the expected oid and
  `s1_count`'s. On SQL Server also assert `phase: "post_delete_inventory"`, and that the restore at
  `beforeDropDelete` timed out (1222), because the pin's `HOLDLOCK` held the staging object under its name.
  On PostgreSQL the staging table is made with the plugin's own DDL under `search_path=s1_count`, where index names
  are unique to that schema. **On SQL Server the plugin's DDL cannot make a second copy**:
  its migrations test for a table by bare name in every schema (`IF NOT EXISTS (SELECT 1 FROM sys.tables WHERE name
  = 'audit_events')`, `plugins/auditlog/migrations.go:60-61`) and add named constraints (`DF_audit_events_stream`,
  `:296`; `DF_audit_chain_heads_stream`, `:311`; `pk_audit_chain_heads_tenant_stream`, `:319`), and a constraint's
  name is unique within its schema (vendor documentation, UNMEASURED here). The staging tables of this leg, of S5t's
  (t2)(b) and of (t3) are therefore built by one test helper, `stageAuditPairMSSQL(t, db, schema, suffix, heads
  bool)`: hand-written `CREATE TABLE <schema>.audit_events<suffix>` (and `audit_chain_heads<suffix>` when `heads`)
  with the columns, types and nullability the plugin's SQL Server migrations leave at their latest version (the
  implementer reads them from `migrations.go` and cites the lines in the helper's comment), every named constraint
  given the suffix (`DF_audit_events_stream<suffix>`, `pk_audit_chain_heads_tenant_stream<suffix>`), and the index
  names unchanged (`idx_audit_events_tenant_ts`, `idx_audit_events_tenant_seq`), which are unique per table, so the
  pin's `INDEX(idx_audit_events_tenant_ts)` resolves once the staging table holds the name. It grants the runtime
  role what `sys.database_permissions` shows on the original. Its first assertion is its own known-positive: S5k
  (3)'s pin, run against `<schema>.audit_events<suffix>` by that name, completes without an error naming the index.
  No leg relies on the plugin's security policy following either table, because every row in these legs is T's.
  Known-positive for (1a), first, as the runtime role, in its own transaction: `SELECT stream, count(*)
  FROM s1.audit_events WHERE false GROUP BY stream` returns no row and adds `(s1.audit_events's oid,
  AccessShareLock)` to 5a (vi)'s query ((3)'s grouped form, because an ungrouped `count(*)` returns a
  row). On SQL Server the pin's premise comes first: the pin, run for a tenant with no row in `s1.audit_events`, then
  `SET LOCK_TIMEOUT 2000; EXEC sp_rename 's1.audit_events', 'audit_events_y'` from a second session, which fails
  with 1222.
  (vii) PostgreSQL, **a compared schema the routine did not reach**: (k1)'s fixture. `beforeDropDelete`
  runs `ALTER SCHEMA s2 RENAME TO s2_x` and commits, and `afterDropRoutine` renames it back before (7). Assert that
  both renames completed; `409 audit_moved`, `phase: "post_delete_identity"`, naming `s2.audit_events` by oid as
  missing; every `s2` event id present; the tenant row present; no tombstone.
  (viii) PostgreSQL, **a head statement pointed at an already-compared schema**: (k1)'s fixture, with
  T's `access` chain in `s1` at 3 and in `s2` at 5, and no `domain` chain for T in either, so the two schemas'
  `domain` heads compare equal as "no chain". The renames run as the owner, on its own connection, with `lock_timeout
  = '5s'`, and the leg first asserts that each completed. (a) `afterDropHeadLock("s1")` runs `ALTER SCHEMA s2 RENAME
  TO s2_x; ALTER SCHEMA s1 RENAME TO s2`, and `beforeDropCount`, if reached, reverses both. Assert `409 audit_moved`,
  `phase: "comparison_identity"`, naming `s2.audit_chain_heads` with nothing added; every event id in both schemas
  present; the tenant row present; no tombstone. (b) The review's interleaving: the same two renames at
  `afterDropHeadLock("s2")`, reversed at `beforeDropCount`. At `beforeDropDelete`, one `domain` append for T, with
  a known event id `D`, through the plugin's real `appendChained`, on a connection with `search_path=s2` and
  `application_name=cleat-k10-viii`, returning once it waits on a lock (observed as in (k2)) or has returned,
  bounded at 10 s. Assert: the append was waiting when the seam returned; the reply `200 matched`; **`D` present
  after the drop**, on a new chain of T in `s2`; none of T's original event ids present. With the fix, `s2`'s heads
  are locked by oid before the rename, so the rename changes nothing the drop relies on.
  (ix) PostgreSQL, **a heads-only schema renamed away and left away** (the leg (7b) alone refuses on
  PostgreSQL): (k1)'s fixture plus `s4`, registered with `audit_chain_heads` only and holding no row of T.
  `beforeDropDelete` runs `ALTER SCHEMA s4 RENAME TO s4_x` and commits, and nothing renames it back. The routine
  skips `s4` (`024_…:186-190`), and (7a) passes, because `s4`'s only compared relation is a head table, whose
  absence (7a) cannot read. Assert `409 audit_moved`, `phase: "post_delete_inventory"`, naming
  `s4.audit_chain_heads` as missing; every `s1` and `s2` event id present; the tenant row present; no tombstone; no
  row of T in `s4_x`.
  Every leg that renames records each fixture schema's oid (on SQL Server, each table's `object_id`) at creation.
  Its cleanup renames until each name holds that oid again, and asserts the mapping by content before the next leg
  runs, so no leg inherits another's swap.
  ***(k11) Not found is not "cannot check":*** on an S5k worker, `drop-checked` (i) for an id with no tenant and no
  tombstone, as an admin key; (ii) for a suspended, settled tenant another principal created, as a provision-scoped
  key, in two sub-legs that each move exactly one compared value: (ii-a) the right incarnation and an
  expectation its head has moved past; (ii-b) a stale incarnation and an expectation that matches; (iii) for the
  key's own tenant after its tombstone was released; (vii) for a tombstone of a tenant another principal created,
  as a provision-scoped key, with an incarnation other than the tombstone's → each `404` `reason:
  tenant_not_found`, with no observation and no incarnation in (ii)'s and (vii)'s bodies, and backendkit returns
  `ErrTenantNotFound`. (iv) (k7)'s server → no `reason`
  → `ErrCheckedDropUnavailable`; a fake answering `404` with `reason: other` → `ErrUnexpectedNotFound`. (v) a
  provision-scoped key against the pre-S5k gate → `403`, no `DELETE` sent. (vi) the key's own tenant with a moved
  head → `409 audit_moved` with the observation.
  ***(k12) The scope gate admits `drop-checked`:*** rows in
  `auth/a_scoped_operator_key_reaches_only_its_routes_test.go` beside the `drop-plan` rows (`:51`, `:76-79`):
  provision `POST …/drop-checked` → 200; provision `GET` and `DELETE` on it, `…/drop-checked/x`, and the upper-case
  id → 403; admin `POST` → 200. Which tenant the key may drop is the handler's check, (k11)(ii).
  ***(k13) A registered audit schema the runtime role cannot write:*** as (k1), with `INSERT` and `UPDATE` on
  `s2`'s two tables revoked from the runtime role. `drop-checked` → `500` naming `s2`, the tenant row, every event
  id in both schemas, no tombstone; `drop-checked` with `X-Audit-Loss: accepted`, and the `DELETE` with it, → `200`
  each (on two tenants), as today.
  ***(k14) Other tenants' appends while a SQL Server drop holds its pin***, SQL Server only: (k1)'s
  `s1`, with tenants `P`, `Q`, T and `U`. Known-positive first: the fixture picks ids until `P < Q < T < U` in SQL
  Server's `uniqueidentifier` order (a `CASE` over `CAST`s, read back), and `SELECT DISTINCT tenant_id FROM
  s1.audit_events ORDER BY tenant_id` lists no other tenant between `P` and `U`. `P` and `U` each hold an access
  chain in `s1`, and a seq-0 `domain` head there. `Q` holds both seq-0 head rows in `s1` and **no row in
  `s1.audit_events`**, so its head statements are equality matches and only the pin can hold its
  append. At `beforeDropDelete`, one access append for `P` and one for `U`, each through `appendChained` on its own
  connection (`App Name=cleat-k14-P`, `cleat-k14-U`). (i) T holds rows in `s1` and both head rows there, so the
  drop's ensure locks T's own keys only: each append returns within 5 s, and its row is read back committed from a
  third connection while the drop is still held; then the seam returns and the reply is `200 matched`. (ii) The
  stated cost, pinned: T holds no row in `s1` (its chain is in `s2`). `P`'s append commits within 5 s, `U`'s is
  observed waiting (as in (k2)), and `U`'s row is committed after the drop returns. `U` waits on both the pin and the
  ensure's head range in this leg, and (ii) does not separate the two. (iii) **A rowless neighbour, with T holding
  rows**: as (i), plus one access append for `Q`, its first in `s1.audit_events` (`App
  Name=cleat-k14-Q`). `P`'s and `U`'s appends commit within 5 s as in (i). `Q`'s is observed waiting, and its row is
  committed after the drop returns. The S5k PR body says that (ii) and (iii) pin a limit, as rule 6 asks of such a
  test.
  ***(k15) Unchained rows behind a same-count substitute***, on PostgreSQL as the runtime role and on
  SQL Server as a `cleat_app_role` login, each with its fragment. T's access chain in `s1` at 41 with 41 rows, plus
  two rows of T with no `seq`, `U1` and `U2` (the owner's `INSERT`, standing in for rows written before the chain
  existed). The staging pair (PostgreSQL `s1_stage`, the plugin's DDL under `search_path=s1_stage`; SQL Server
  `stageAuditPairMSSQL`, (k10)(vi)) holds a copy of T's 41 chained rows and head rows and two other unchained rows,
  `V1` and `V2`. The owner swaps it in (as in S5t's (t3)), both exports run and agree, and the owner restores it
  before 3d; the leg asserts the swap and the restore completed, and the cleanup restores the names whatever
  happened. Every number agrees: both checkpoints carry head 41, `events` 43 and `unchained` 2, and so does the
  table, which still holds `U1` and `U2`. (i) `drop-checked` with that expectation and no acceptance → `409
  audit_unchained` naming `s1` `access` 2, nothing deleted: the tenant row, `U1`, `U2` and the chain present, no
  tombstone. (ii) The positive control: the same request with `"unchained_loss":"accepted"` → `200 matched`,
  `audit_unchained_loss` 2, the WARN line, and `U1` and `U2` gone, which shows the refusal in (i) was this check's.
  - Mutation (k-m0): move (0)'s claim check after (5) → (k11)(ii-a) red: `409 audit_moved` with the
    observation in its body; and (ii-b) red: `409 incarnation_moved`. Each sub-leg moves one value, so a mutant
    that moves only one compare before the claim still turns one of them red.
  - Mutation (k-m0c): `drop-checked` with `X-Audit-Loss: accepted` skips (0)'s incarnation compare →
    (k9)(d)(i) red: `200`, I2's row and key gone, where `409 incarnation_moved` was expected.
  - Mutation (k-m0b): the no-row arm compares the tombstone's incarnation before `mayActOn` →
    (k11)(vii) red: `409 incarnation_moved`, telling a provision-scoped key that another principal's tombstone
    exists.
  - Mutation (k-m1): restore `LIMIT 1` to the inventory → (k1) red, `audit_chains` lacks `s2`; (k5) also red.
  - Mutation (k-m1b): count a seq-0 head as holding rows in (4) → (k1)(b) red: `409 audit_moved`
    naming `s2`.
  - Mutation (k-m2), **per dialect**, removing the lock that holds an existing head row; the tree still compiles.
    *PostgreSQL:* a plain `SELECT` instead of `FOR UPDATE` (the ensure, `ON CONFLICT DO NOTHING`, locks no existing
    row), **and in the same mutant (1a)'s expected mode for that statement changed from `RowShareLock` to
    `AccessShareLock`, the plain read's mode, with the oid check kept**. Without that
    second change (1a) refuses with `comparison_identity` before `beforeDropDelete`, so (k2) would go red at a `409`,
    not at the loss of the row lock. With it, the drop reaches the seam holding no row lock on T's head.
    *SQL Server:* remove the hints from **both** statements, the ensure's `WITH (UPDLOCK, HOLDLOCK)`
    (`chain_store.go:203`) and the read's `WITH (UPDLOCK, ROWLOCK)`, because the ensure alone holds an existing head
    row, and mutating the read alone would leave (k2) green. → (k2) red on each dialect: the append commits inside
    the seam, after (5) matched, and "`E` is present" fails. The drift guard also goes red; (k2)'s red is the one
    this mutation is for.
  - Mutation (k-m3): skip the ensure → (k3) red: the append creates the head inside the window and `E` is absent.
  - Mutation (k-m4): treat any expectation as matched → (k5) red: `s2`'s rows are deleted.
  - Mutation (k-m5): drop the count comparison from (5) → (k6) red: the row at 43 is deleted.
  - Mutation (k-m7): backendkit retries a `404` from `drop-checked` as the `DELETE` with `X-Audit-Loss: accepted`
    → (k7) red: the server saw a `DELETE`, and the tenant and `s2`'s new row are gone.
  - Mutation (k-m8): the `DELETE` handler proceeds when `X-Audit-Loss` is absent → (k8) red at its first leg: `200`,
    the tenant gone.
  - Mutation (k-m8c): the plain `DELETE` ignores `X-Tenant-Incarnation`, as a worker without S5k does
    (the `400` removed, the header unread) → (k9)(d)(iii) red: `200`, I2's row, key and workflow row gone. (k8)'s
    header leg also goes red at `200`, but (d)(iii)'s red is the one this mutation is for. A mutant that **honours**
    the header instead turns only (k8)'s leg red, at `409` where `400` was expected, and leaves I2 intact. The
    refusal exists so that no sender learns to trust a header on the route a pre-S5k worker ignores, and (k8)'s status
    assertion is the leg for that.
  - Mutation (k-m8b): `drop-checked` treats an absent `X-Tenant-Incarnation` as "skip the compare" →
    (k8)'s `incarnation_required` leg red (`200`, the tenant gone) and (k9)(g) red (`200`, I2's row and key gone).
    (k9)(g)'s red is the one this mutation is for: it is the unbound delayed request this revision exists to stop.
  - Mutation (k-m9): (0) skips the live row's incarnation compare → (k9) red: `200`, I2's row and key gone.
  - Mutation (k-m9b): the no-row arm answers `already_dropped` without comparing → (k9)(c) red: `200`.
  - Mutation (k-m9c): backendkit's `.ForPlan(plan)` sends the plain `DELETE` with
    `X-Tenant-Incarnation` → (k9)(d)(ii) red: (k7)'s pre-S5k stand-in saw a `DELETE` and ran
    it by id, and I2's row and key are gone (the stand-in is what makes this the red; the post-S5k
    handler would have answered `400`).
  - Mutation (k-m10): skip (7) → (k10)(i) red: `200 matched`, and `F` is gone.
  - Mutation (k-m10c): skip (7a), keeping (7b) → (k10)(v) red: `200 matched`, and `G` is gone. (k10)(iv)
    stays green under it, because (7b) refuses (iv); that is why (v) exists.
  - Mutation (k-m10d): skip (1a)'s PostgreSQL check → (k10)(vi) red on PostgreSQL: the count reads
    `s1_count`'s 41, (5) matches, `beforeDropDelete` restores the names, and the routine deletes the original's rows.
    (7a) sees only the original oids locked for deletion, and (7b) sees the names restored, so the reply is `200
    matched` and the row at 43 is gone.
  - Mutation (k-m10e): (7a) back to the subset rule, without the include half → (k10)(vii) red: `200
    matched`, a tombstone, and T's `s2` rows still present.
  - Mutation (k-m10f): drop `HOLDLOCK` from (3)'s SQL Server pin → (k10)(vi) red on
    SQL Server: the restore at `beforeDropDelete` succeeds, the cursor deletes from the original under its own name,
    (7b) sees the names as (1) did, and the reply is `200 matched` with the row at 43 gone.
  - Mutation (k-m10g): skip (7b) on PostgreSQL only → (k10)(ix) red: `200 matched`, a tombstone, and
    T's seq-0 head committed in `s4_x`. No other PostgreSQL leg turns red under it, because (7a) refuses each of them
    first; that is why (ix) exists.
  - Mutation (k-m10h): (2) back to the earlier form on PostgreSQL, the writer's per-stream
    statements with (1a)'s "a repeat of a mode adds nothing" rule → (k10)(viii)(b) red: `s2`'s `domain` statements
    reach `s1`'s heads and add nothing, so they pass. The real `s2` `domain` head is never ensured, the append does
    not wait, and `D` is deleted under `200 matched`. (viii)(a) also goes red under it, but as a store error, not a
    refusal. In the earlier order the seam fires after
    `s1`'s `access` lock statement, and `s1`'s next statement, its `domain` ensure, names `s1`, which (a)'s renames
    have just moved to `s2`. It fails on a missing schema, answered `500`, before any `s2` statement runs. That red is
    not the one this mutation is for. (b)'s is, which is why (b) exists.
  - Mutation (k-m10b): drop (1)'s registry lock → (k10)(ii) red: the registration was not waiting when the seam
    returned (the drop then refuses at (7), so its reply is not `matched` either).
  - Mutation (k-m11): backendkit maps every `404` to `ErrCheckedDropUnavailable` → (k11)(i) red.
  - Mutation (k-m12): remove `|| tail == "drop-checked"` from `provisionMayReach` → (k12)'s provision row red: `403`.
  - Mutation (k-m13): the plain `DELETE` runs (1)-(4) → (k13)'s `DELETE` leg red: `500`.
  - Mutation (k-m13b): `drop-checked` with `X-Audit-Loss: accepted` runs (1)-(7) as if it carried an
    expectation → (k13)'s accepted `drop-checked` leg red: `500` naming `s2`.
  - Mutation (k-m14): on SQL Server, the pin removed and its three hints put on the count, which is
    the earlier `HOLDLOCK` with the seek forced onto the same index → (k14)(i) red: the count's range locks run
    from T's newest row to `U`'s newest, so `U`'s append is still waiting at 5 s. The hints are carried over so that
    the red does not depend on which plan the optimizer picks for an unhinted count.
  - Mutation (k-m15): (5) ignores `unchained` → (k15)(i) red: `200`, and `U1` and `U2` deleted while
    the kept exports hold `V1` and `V2`.
  **Drift guard:** `TestTheDropLocksTheHeadTheWriterLocks`, in `plugins/auditlog` (which already imports `auth`; the
  reverse would be a cycle), renders `internal/tenantdrop`'s ensure and lock statements for a schema `s` on
  PostgreSQL and SQL Server, strips the `s.`, maps `@pN` to `$N` and collapses whitespace. On SQL Server it requires
  each to equal `ensureHeadSQL` and `lockHeadSQL`. On PostgreSQL it derives the expected per-schema statements from
  the writer's by three named rewrites and requires equality: `VALUES ($1, 0, $2, $3)` → `VALUES ($1,
  0, $2, $3), ($1, 0, $2, $4)` in the ensure, and `SELECT seq, hash` → `SELECT stream, seq, hash` and `stream = $2`
  → `stream IN ($2, $3)` in the lock. Each anchor must occur exactly once in the writer's text. The guard names any
  statement that differs, and any anchor it cannot find: an anchor not found means the writer changed shape, and
  the rewrite is re-read rather than adjusted to pass. Mutation (k-m6): the plugin's
  PostgreSQL `lockHeadSQL` to `FOR NO KEY UPDATE` → the guard is red naming PostgreSQL's lock statement. Restore and
  verify by content.
  **What S5k does not do.** It does not prove that the stored contents were preserved. `matched` means the verified
  exports, the heads and the counts agree. A chained row whose stored fields were altered in place, with its
  `row_hash` left, can still be exported and compared equal (D-E's residual; (t3)(d) is the disposal's version of it),
  so a `matched` reply is not evidence of that stronger guarantee (argued, UNMEASURED). Where the stored contents
  themselves must be preserved, the operator does not drop: the database, or a backup of it, is kept, and the drop
  waits (D-E). It does not export: an HTTP export is still D-E's open item. It does not stop a post-drop
  chain, because an append that waits for the drop's locks writes one after the commit. (k2) and (k3) assert that such
  a chain is written, so the operator's post-drop re-inventory has something to find, and step 4's disposal removes
  it. The tombstone route's check is S5t's. Its one tombstone column is the incarnation: a migration for per-schema
  tombstone ends is not proposed, because the reply and the log carry them. It does not protect a drop sent with
  `X-Audit-Loss: accepted`: that drop is the pre-S5k drop, chosen in the request, and `audit_expectation: none` in its
  reply and the WARN line say so; it is incarnation-bound only on `drop-checked` (backendkit's `.ForPlan`), never on
  the `DELETE`, which a worker without S5k serves whatever it carries. It does not lock the registry or
  re-inventory on the plain `DELETE`, or on `drop-checked` with `X-Audit-Loss: accepted`, which keep today's reads and
  privileges ((k13)). It does not change the break-glass: on PostgreSQL the operator runs the routine inside the fence
  session and applies (7a)'s check by hand (*Quiescence* step 5a (vii)). A rolling upgrade's old workers keep
  answering `drop-checked` a reason-less `404`, or a provision-scoped key `403`, until they are replaced. **That `403`
  is the diagnosis to check first** for a provision-scoped `drop-checked` refused mid-upgrade: backendkit reports it
  as its forbidden error, which reads like a wrongly scoped key; listing the fleet's worker versions tells the two
  apart, and either way nothing was deleted.
- **S5t** (server, `auth`, `internal/tenantdrop`) the reservation: releasing a dropped id waits for, and refuses
  over, the dropped tenant's audit rows (Q5 step 4, *The reservation*; D-E).
  **The release.** `TenantStore.DeleteTombstone` (`auth/tenant_tombstone_delete.go:40-50`) runs in one transaction:
  (1) take the tombstone row by **deleting it first**, with today's statement (`DELETE … RETURNING`, `OUTPUT
  DELETED.…`, `auth/tenant_tombstone_delete.go:24-35`), which locks the row to `COMMIT` and returns what the reply
  needs; `ErrTombstoneNotFound` when it deletes nothing; every refusal below rolls this delete back, so the
  tombstone stays (the earlier `SELECT … FOR UPDATE` cannot run as `cleat_app` on PostgreSQL, which
  requires `UPDATE` privilege for `FOR UPDATE`, vendor documentation, UNMEASURED, and `011_…:36` revokes it there;
  the `DELETE` needs only the `DELETE` the role holds, `:35`); (2) inventory every registered audit
  relation as S5k (1), and lock the id's existing head rows with S5k's lock statement, without the ensure (an
  ensure would create a head for a dead id); (3) count the id's rows in every inventoried `audit_events` and
  `audit_chain_heads`, under the id's tenant scope as `beginDropTx` sets it (`auth/tenant_drop.go:319-348`), since
  the runtime role reads through row-level security and would otherwise count zero ((t1)(i) is the known-positive); (4) any row → roll back, `ErrAuditRowsRemain{Schema, Table, Count}`, which the route answers
  `409`, `reason: audit_rows_remain`, with the counts; (4a) **on SQL Server, re-inventory before committing
  anything**: run S5k (1)'s SQL Server inventory again, by name, and require exactly (2)'s set of
  `(schema, table, object_id)`. A relation added, a relation missing, or a recorded name now on another `object_id`
  → roll back with the tombstone kept, `ErrAuditMoved{Phase: "release_inventory", …}`, which the route answers
  `409`, `reason: audit_moved`, `phase: "release_inventory"`, naming each relation with (2)'s id and the current
  one; (5) otherwise commit, which makes (1)'s delete of the tombstone take effect.
  **Each statement of (2) and (3) is bound as S5k's are**: it runs through S5k (1a)'s
  `tenantdrop.RunBound`, the same helper, against the oid (2)'s inventory recorded for its name. On PostgreSQL each
  must add exactly (that oid, its mode): `RowShareLock` for the lock statement, one per schema covering both streams
  as in S5k (2), and `AccessShareLock` for each count, one per table. The plugin's row-level policies reference no
  other relation (`USING (tenant_id = cleat.assert_tenant_set())` and `USING (true)`, `plugin/migration.go:900`,
  `:908`; the function reads only `current_setting`, `migrations/postgres/001_schema.sql:2333-2345`), so evaluating
  a policy adds no lock the rule does not expect. No statement repeats a mode on a name, so the
  heads count after the lock statement still adds its own pair. S5k (2)'s two-row rule does not apply here: with no
  ensure, a dead id may have no head, and (3)'s count is what reads one. Without this, a schema rename between the
  inventory and the reads would let the count read a staging relation empty and release the tombstone while the
  real relations hold rows. It would also leave the head lock on a relation the writer does not use, so an old
  queued event on an existing head could commit after the empty reads (an absent head is (t1)(v)'s stated limit). Those are the same holes as S5k's, with a smaller consequence: nothing
  is deleted, but a reused id would inherit, and through row-level security read, the dropped tenant's audit rows. A
  failed check rolls back with the tombstone kept, `ErrAuditMoved`, which the route answers `409`, `reason:
  audit_moved`, `phase: "comparison_identity"`. On SQL Server, where a held lock keeps a name, S5t reads each
  stream's head with the writer's ensure-side read, `SELECT 1 … WITH (UPDLOCK, HOLDLOCK)` (`chain_store.go:203`,
  without its `INSERT`), so an absent head still holds its key range and the table's name to `COMMIT`. Each
  `audit_events` count is preceded by S5k (3)'s pin. The waits that S5k (3) states for rowless neighbours apply for
  the length of a release. **Those held locks keep a name on whatever object it reached, so they bind nothing by
  themselves**: a table swapped in after (2)'s inventory is what the pin and the count reach, and the
  pin then keeps the substitute under the name to `COMMIT`. (4a) is the comparison, as (7b) is S5k's; the runtime
  role cannot read its own locks there (S5k (1a)), so the `object_id` under each name is what binds. (t2)(b) is its
  leg, and (t4) the held reads'. A rename completed before (2)'s inventory and left in place moves the rows out of the
  registered universe, which no release can see; that is the same boundary as the drop's. Test seams, nil in
  production: `afterReleaseInventory func()` after (2)'s inventory and before its first read, and
  `beforeTombstoneDelete func()` after (4) and before (4a) (before (4a), so a leg can attempt a restore
  that (4a) must still see). The name is historical: the tombstone's delete is made at (1), and the seam sits after
  (4) and before (4a), the last point before that delete can commit.
  **The disposal statements** (Q5 step 4, *Dispose of it*) are published in the doc, and S5t's case runs that text
  through a helper in the test file, `runDisposal(t, db, res, rec, files)`.
  `res` is the **reservation record** (the drop reply's `dropped_at`, and its `incarnation`, absent from a pre-S5k
  reply); `rec` is the **identity record** (each disposed schema's `audit_events` and `audit_chain_heads` ids, read
  before the first export and after the second); `files` are the kept exports, one per schema. Before any
  transaction it splits each file per chain and runs the reference verifier on each with `--require-full
  --expect-unchained 0`, exactly as `plugins/auditlog/chain_export_test.go:343-352` does, with that test's skip when
  `python3` is absent (an environmental precondition, with its skip-ledger fragment); a break or an exit 2 →
  `errDisposalContent{Phase: "verify"}`, nothing locked. Then one transaction, in this order: (i) the reservation,
  schema-aware: the tombstone row locked reading `dropped_at`, then the `incarnation` column's presence
  (`information_schema.columns`; `COL_LENGTH`), then, only where it exists, `incarnation`: absent row → roll back;
  either arm disagreeing with `res` (the `dropped_at` arm always; the `incarnation` arm `IS NOT DISTINCT FROM` where
  the column exists; a `res` carrying an incarnation where it does not) → `errDisposalReservation{Arm}`, `Arm`
  being `dropped_at`, `incarnation` or `no_column`, the first that disagrees in that order, before any audit
  statement; (ii) per recorded schema in name order, the head lock, then on SQL Server S5k (3)'s pin; (iii) the
  identity check, **bound to `rec`**: on PostgreSQL 5a (vi)'s lock query after the tombstone lock and after each
  statement, each adding exactly (the recorded oid for its name, its mode), `RowShareLock` for the head lock,
  `RowExclusiveLock` for each `DELETE`, no mode repeated on a name; on SQL Server `OBJECT_ID` of `audit_events` and
  then of `audit_chain_heads`, after the pin, each equal to `rec`; a mismatch → `errDisposalIdentity` naming the
  relation, the recorded id and the one reached; (iv) the heads check: each stream's locked head `(seq, hash,
  floor_seq, floor_hash)` equals its verified file's checkpoint (no row: a checkpoint with `head_seq` 0 and `events`
  0), else `errDisposalContent{Phase: "heads"}`; (v) the bound events `DELETE` (replacing the grouped
  re-count): `RETURNING`/`OUTPUT` the export's columns, written to a temporary file, and the reference script's new
  `compare-deleted` run on it with the kept files while the transaction stays open; exit 1 or 2 →
  `errDisposalContent{Phase: "rows", Detail}`, `Detail` naming the first row it refused and which of its three
  rules refused it (`unchained`, `own_hash`, `set`); (vi) the heads `DELETE`. On PostgreSQL (iii) applies after
  each statement. Any error rolls the whole disposal back (`disposal_reservation`, `disposal_identity`,
  `disposal_content` with its phase in the doc's procedure). Each leg below asserts the error **and** its phase,
  arm or rule, because the checks overlap and a refusal by the wrong one would leave the right one untested. **The published text's own gate.** `runDisposal` is Go and
  reads every check's result directly, so its legs do not exercise the published text, which runs the checks
  from the operator's SQL session. psql's `\!` does not stop a script and sqlcmd cannot branch on `:!!`, and a
  gate on the comparer alone would commit past a refused identity check. The published text therefore has no
  script commit: the operator types `COMMIT` at one checkpoint after the heads `DELETE` and the last identity
  check, only when every check affirmed and both `DELETE`s completed, and `ROLLBACK` otherwise (step 4, *The commit
  checkpoint*; UNMEASURED). A refusal
  by any identity check also ends in `ROLLBACK`. So the
  first relation an identity check names is `s1.audit_chain_heads` on PostgreSQL (the head lock is the first bound
  statement) and `s1.audit_events` on SQL Server (the first `OBJECT_ID` compared).
  **`compare-deleted`** (new in `plugins/auditlog/testdata/audit_chain_reference.py`): `compare-deleted
  --tenant <id> --deleted <file> --kept <stream>=<file> …`. For each deleted row it requires a `seq`
  (`unchained`), recomputes the hash from the row's own fields and `prev_hash` with the script's `row_hash`
  (`:129-135`), the timestamp rendered from `micros` and then through `canonical_timestamp` (`:54-66`), and requires
  it to equal the row's stored `row_hash` (`own_hash`), and it requires the deleted `(stream, id, row_hash)` set to
  equal the kept files' `(stream, id, hash)` set (`set`), hashes lower-cased and trimmed as `export.go:342-347`
  renders them. Exit 0, 1 naming the row and rule, or 2 for an input it cannot read, the reference script's own
  convention. Its own self-test, in `chain_export_test.go` beside `:343-352`: a chain exported and its rows read
  back by the disposal's `RETURNING` form compare 0 (the known-positive that the rendering from `micros` matches
  the export's), and one with `path` changed in the deleted file, one with a row dropped from it and one with a
  `seq` blanked each exit 1 naming their rule. Its `unchained` and `set` rules have no acceptance path: where the
  disposal's verify phase refuses an unchained row or a failed file unless the owner accepts that schema's loss,
  acceptance there means the operator keeps the chain (does not dispose of that schema), not that these rules are
  bypassed. Post-drop chains are chained, so the case does not arise from the reservation's own rows.
  A disposal with no binding to the relation it reads would delete rows no export held. Binding its statements to `rec`
  alone is not enough, because `rec` is read outside the export sessions: a swap made after `rec`'s first read and
  reversed before its second leaves `rec` equal while both exports read the substitute ((t3)(b)). A tombstone lock that
  took any tombstone of the id would let a disposal delayed across a release, a reuse and a second drop accept the new
  incarnation's tombstone and same-count chain ((t5)). Binding the exported rows to the locked head leaves an original
  row edited in place and hidden by the same swap deleted with contents no file holds ((t3)(d)), and a reservation
  read that names a column a pre-S5k database lacks fails there ((t5)(e)). Each check now closes one hole: `rec` keeps the statements on one relation per name
  ((t3)(a)); the verified files and the locked heads bind the exported rows to that relation's chain, because a
  row's hash covers its id, `seq` and every recorded field (`plugins/auditlog/chain.go:103-137`) ((t3)(b), (c));
  the bound `DELETE` binds the deleted rows to the files ((t3)(d)); `res` keeps the disposal on the drop it was
  exported under ((t5)). **The disposal never deletes the tombstone**: the id is released only through the route, (1)-(5). Its seam
  follows (i). In (t1), where nothing is renamed, each disposal takes `res`, `rec` and its files directly before it.
  ***(t1) An old queued event after both empty reads, with reuse and cleanup racing:*** on PostgreSQL as `cleat_app`
  and SQL Server as a `cleat_app_role` login, each with its `scripts/skip-ledger.d/` fragment. T is dropped through
  `drop-checked`; two re-inventories read empty. One access append for T, event id `E`, is held on a channel before
  `appendChained`'s transaction: the old queued event. Legs: (i) `E` released, committed (a post-drop chain), then
  the release → `409 audit_rows_remain`, the tombstone present; (ii) as (i) with a disposal started first and held
  at its seam after its lock → the release waits (the seam observes it blocked on the tombstone row, read as in
  (k2)), the disposal commits, the release then counts zero and commits; provisioning T then succeeds and T's
  chain holds no `E`; (iii) the release first and held at its seam, then a disposal started concurrently (its tombstone lock blocks
  on the release's uncommitted delete, observed as in (k2)), then the release resumed and committed → the
  disposal's lock then returns no row and it rolls back, deleting nothing (the leg resumes the release, or it hangs); (iv) the exit rule: the plugin holding `E` is shut down gracefully
  (its drain writes `E`) before the release → (i)'s refusal, then a disposal, then the release; T's new chain holds
  no `E`; (v) the limit, stated and pinned: `E` released only after the release and a new provision of T → `E` is on
  the new tenant's chain. (v) is the reason for the exit rule, not a regression, and the S5t PR says so as rule 6
  asks of a test that pins a limit.
  ***(t2) A relation substituted between the release's inventory and its reads.*** (a) PostgreSQL as
  `cleat_app`, with its skip-ledger fragment: as (t1)(i), `E` committed in `s1` on a post-drop chain of T. `s1_stage`
  holds empty `audit_events` and `audit_chain_heads`, made with the plugin's DDL and unregistered.
  `afterReleaseInventory`, as the owner on its own connection with `lock_timeout = '5s'`, runs `ALTER SCHEMA s1 RENAME
  TO s1_old; ALTER SCHEMA s1_stage RENAME TO s1` and commits; the leg asserts both completed. `beforeTombstoneDelete`,
  if reached, reverses both, and the cleanup restores the mapping by oid as in (k10). Assert `409 audit_moved`,
  `phase: "comparison_identity"`, naming `s1.audit_chain_heads` with the expected oid and `s1_stage`'s; the tombstone
  present; `E` present. Known-positive: S5k (k10)(vi)'s, which exercises the same helper. (b) SQL Server
  as a `cleat_app_role` login, with its fragment: as (t1)(i), `E` committed in `s1` on a post-drop chain of T, so `s1`
  holds T's head and `E`. `s1.audit_events_x` and `s1.audit_chain_heads_x` are empty, built by `stageAuditPairMSSQL`
  ((k10)(vi)), which keeps the pin's index name.
  `afterReleaseInventory`, as the owner on its own connection with `SET LOCK_TIMEOUT 5000`, renames each original to
  `…_o` and each `…_x` to the original name with `sp_rename`, and the leg asserts all four completed. The release's
  head reads, pin and counts then reach the empty substitutes and (4) passes. `beforeTombstoneDelete` attempts the
  restore (each substitute back to `…_x`, each original back to its name) and records a 1222 rather than failing,
  because the head reads and the pin hold the substitutes under their names. The cleanup restores all four names
  whatever happened. Assert `409 audit_moved`, `phase: "release_inventory"`, naming `s1.audit_chain_heads` and
  `s1.audit_events`, each with (2)'s `object_id` and the substitute's; the tombstone present; T's head and `E` present
  after the cleanup. If the restore at the seam completed instead, (4a) reads the original ids again, the zero counts
  came from the substitutes, and the leg fails on the deleted tombstone: the held reads' premise is wrong, and
  (k10)(vi)'s known-positive, run first, is where that shows.
  ***(t3) A substitute under the disposal*** , on PostgreSQL as the role 3a
  uses and on SQL Server as that login, each leg with its fragment. T is dropped through `drop-checked`; a post-drop
  chain of two access events, `E1` and `E2`, is committed in `s1` through (t1)'s append path. The staging pair is
  schema `s1_stage` on PostgreSQL (the plugin's DDL run under `search_path=s1_stage`, where index names are unique
  to that schema; unregistered) and `s1.audit_events_x` and `s1.audit_chain_heads_x` on SQL Server, built by
  `stageAuditPairMSSQL` ((k10)(vi)). The swap, as the owner on its own connection: PostgreSQL `ALTER SCHEMA s1
  RENAME TO s1_old; ALTER SCHEMA s1_stage RENAME TO s1`; SQL Server `sp_rename` each original to `…_o` and each
  staging table to the original name. The restore reverses it. Each leg asserts that its swap, and its restore,
  completed, and the cleanup restores the names by id whatever happened. In every leg the asserted error is the one
  named, not merely a refusal.
  (a) **Swapped after the records.** The staging pair holds a copy of `s1`'s head rows for T and two other events,
  `F1` and `F2`, so its heads and per-stream counts equal the checkpoints, and only the identity check can tell it
  apart. The exports, `rec` and `res` are taken with nothing swapped and the files verify; the swap is made after
  `rec`'s second read and before `runDisposal`. Assert `errDisposalIdentity` naming `s1.audit_chain_heads` on
  PostgreSQL and `s1.audit_events` on SQL Server, with `rec`'s id and the substitute's; rolled back; `E1`, `E2`,
  `F1` and `F2` present; the tombstone present.
  (b) **Swapped and restored around the exports, a valid chain** (a valid chain built beside the original). The swap is made after
  `rec`'s first read; while it stands, (t1)'s append path writes `F1` and `F2` for T, which build a valid chain with
  its own head in the staging pair; both exports run and agree; the restore is made before `rec`'s second read,
  which equals the first. The files verify. Assert `errDisposalContent{Phase: "heads"}` at (iv): `s1`'s locked head is `E2`'s, not
  the checkpoint's; rolled back; `E1` and `E2` in `s1`, `F1` and `F2` in the staging pair; the tombstone present.
  (c) **Swapped and restored around the exports, a forged copy.** As (b), but the staging pair holds a copy of `s1`'s
  rows and head rows for T with `E2`'s `path` changed and its `hash` left as copied (the owner's `INSERT … SELECT`,
  then an `UPDATE`). The exports agree and carry `s1`'s head, and the counts match, so every check of the earlier form
  passes. Assert `errDisposalContent{Phase: "verify"}`, the verifier reporting a break at `E2`, before any
  transaction: nothing locked; `E1`, `E2`, the forged pair and the tombstone present.
  (d) **Swapped and restored around the exports, the original edited in place** (the inverse of (c)). The staging pair holds an exact copy of `s1`'s rows and head rows for T (the owner's `INSERT …
  SELECT`). Then the owner's `UPDATE` changes `E2`'s `path` in `s1`, leaving its `row_hash` and T's head as they
  were. The swap is made after `rec`'s first read; both exports read the copy, agree and verify; the restore is made
  before `rec`'s second read, which equals the first. The reservation, `rec` and the locked heads (the copy's are
  `s1`'s) all agree, so every earlier check passes. Assert `errDisposalContent{Phase: "rows"}` with rule
  `own_hash` naming `E2` (its fields do not hash to its stored `row_hash`); rolled back; `E1` and the edited `E2` in
  `s1`, the copy in the staging pair, the tombstone present.
  ***(t4) The release's held reads on SQL Server***, as a `cleat_app_role` login, with its fragment. T
  is dropped through `drop-checked` with no post-drop chain, so `s1` holds no head and no row of T. `Q`, a tenant with
  no head row in `s1`, sorts next after T in `(tenant_id, stream)` (`plugins/auditlog/migrations.go:319`). T has no
  row because a release with rows refuses at (4) and gives up its locks before `beforeTombstoneDelete`, the only seam
  after the reads; with none it reaches that seam holding every read lock. The release is held there. Then, each on
  its own connection: (a) as the owner, `SET LOCK_TIMEOUT 2000; EXEC sp_rename 's1.audit_chain_heads',
  'audit_chain_heads_y'` fails with 1222; (b) the same for `s1.audit_events` fails with 1222; (c) as the runtime role
  in `Q`'s tenant context, the ensure's statement for `Q`'s `access` head (`chain_store.go:203-204`), run directly
  rather than through `appendChained` so it touches the heads table only, is observed waiting on the release's
  session, read as in (k14). The release resumes and commits, the tombstone's delete with it; `Q`'s insert then commits. Assert
  (a), (b), (c), `Q`'s head present, the tombstone gone. (a) and (c) are the absent-head claim (a hinted read that
  finds no row still holds the name and the key range), and (b) is the pin.
  ***(t5) A delayed disposal across a release, a reuse and a second drop***, on PostgreSQL as the role
  3a uses and on SQL Server as that login, each with its fragment. T, incarnation `i1`, is dropped through
  `drop-checked`; the reply's `incarnation` and `dropped_at` are `res1`. A post-drop chain of one access event `E1`
  is committed in `s1` through (t1)'s append path, exported twice and verified, with `rec` taken. Disposal A is
  prepared with `res1`, `rec` and the files, and not run. Then a second disposal, with `res1` and its own fresh `rec`
  and files, removes `E1` and commits; the release (S5t (1)-(5)) deletes the tombstone; T is provisioned again (`i2`),
  suspended and dropped through `drop-checked`; a post-drop chain of one access event `E2` is committed in `s1`, the
  same physical tables, with the same per-stream count as `E1`'s. Then disposal A runs. Every leg asserts
  `errDisposalReservation` **with the arm named**, not `errDisposalIdentity` or
  `errDisposalContent`: the reservation check is first and is the one that must decide, and each arm must be shown
  to decide alone. Each asserts rolled back, `E2` present and `i2`'s tombstone present. (a) **Both arms differ**, as
  above → arm `dropped_at` (the first compared). (b) **A pre-S5k record against pre-S5k tombstones**: after `i1`'s
  drop, the owner's `UPDATE admin.tenant_tombstones SET incarnation = NULL WHERE dropped_tenant_id = '<T>'` stands
  in for a drop by a worker without S5k (an S5k worker never writes a NULL one; the owner holds the `UPDATE` that
  `011_…:36` revokes from the runtime role only), and `res1` is `dropped_at` alone, as such a worker's reply
  carries it. The second disposal, with `res1`, finds a NULL `incarnation` and its own `dropped_at`, and the leg
  asserts it **committed** and removed `E1` (the earlier leg could not get here: it ran a NULL record against
  `i1`'s non-NULL tombstone). `i2`'s drop is an S5k one, so disposal A meets a non-NULL `incarnation` and another
  `dropped_at` → arm `dropped_at`. (c) **Only `dropped_at` differs**, the legacy case, whose only guard it is: as
  (b), and after `i2`'s drop the same `UPDATE` nulls `i2`'s `incarnation` too, so the record and the tombstone agree
  on `incarnation` (NULL and NULL) → arm `dropped_at`. (d) **Only `incarnation` differs**: as (a), and after `i2`'s
  drop the owner's `UPDATE … SET dropped_at = <res1's dropped_at>`, standing in for a database clock that stepped
  back between the drops → arm `incarnation`. (e) **A database without the column** (the pre-S5k schema), on a
  scratch database the leg then drops: as (b) up to `E1` committed, exported and verified, then the owner's `ALTER
  TABLE admin.tenant_tombstones DROP COLUMN incarnation`, which leaves the table S5k's migration found, since that
  migration adds only that column to it (S5k entry); the leg first asserts the column is absent, by the disposal's
  own (i-2) read. On SQL Server the `DROP COLUMN` fails if a constraint or an index depends on the column, and that
  it succeeds there is **UNMEASURED**: the leg asserts the column is absent after the statement rather than
  assuming it. (e1) `res1` with its `dropped_at` one microsecond later → arm `dropped_at`, `E1` present (both asserted); (e2) a
  record carrying an incarnation → arm `no_column`, `E1` present; (e3) `res1` → **committed**, `E1` gone, the
  tombstone present (the positive control that the statement runs where the column does not exist).
  - Mutation (t-m1): skip (2)-(4) → (t1)(i) red: the release succeeds over `E`'s chain.
  - Mutation (t-m3): the release runs (2)'s and (3)'s statements directly instead of through
    `RunBound` → (t2)(a) red: the reads reach `s1_stage`'s empty tables, the tombstone is deleted, and `E` remains
    with no tombstone. (t1) stays green under it, because nothing is renamed there; that is why (t2)(a) exists.
  - Mutation (t-m4): skip (4a) → (t2)(b) red: `200`, the tombstone deleted, and T's head and `E`
    present under their names once the cleanup restores them, where a replacement T would read them.
  - Mutation (t-m5): `runDisposal` without its identity checks, its
    statements still schema-qualified and in the same order → (t3)(a) red on its asserted error: the heads check
    passes on the copied heads, and the refusal is `errDisposalContent{Phase: "rows"}`, rule `set` (the deleted `F1`
    and `F2` are not the files' `E1` and `E2`), where `errDisposalIdentity` is asserted.
  - Mutation (t-m14): (t-m5), and `compare-deleted` without its `set` rule → (t3)(a) red: the
    disposal commits and `F1` and `F2`, which no export holds, are deleted. (t-m5) and (t-m14) together show the
    identity check decides first and that, without it, the rest are one rule from the loss.
  - Mutation (t-m8): (iv) without the head comparison → (t3)(b) red on
    its asserted phase: the refusal is `rows`, rule `set`, where `heads` is asserted.
  - Mutation (t-m13): (t-m8), and `compare-deleted` without its `set` rule → (t3)(b) red: the
    disposal commits and `E1` and `E2` are deleted, though the kept files hold `F1` and `F2`.
  - Mutation (t-m9): `runDisposal` skips the verifier → (t3)(c) red: the heads match, and
    `compare-deleted` passes, because `s1`'s authentic `E2` hashes to its own `row_hash`, which is the hash the
    forged file carries; the disposal commits, and `E2` is deleted while the kept file holds a forged `E2`. So the
    verifier is not redundant with the bound `DELETE`: the one binds the file to its hashes, the other the deleted
    rows.
  - Mutation (t-m12): `compare-deleted` without its `own_hash` rule → (t3)(d) red: the disposal
    commits, and the edited `E2` is deleted with a `path` that neither export holds.
  - Mutation (t-m10): (i) without the reservation check → (t5)(a) red on its asserted error: the
    refusal is `errDisposalContent{Phase: "heads"}`, so the check named in the leg decided nothing. `E2` survives
    here only because (iv) refused too, which is why every leg asserts the error and not the survival alone.
  - Mutation (t-m10a): (i) without the `dropped_at` arm → (t5)(c) red: the arms agree on a NULL
    `incarnation`, and the refusal is `errDisposalContent{Phase: "heads"}`; and (t5)(e1) red, but not that way: (e) has one drop, and
    `E1` is the disposed tombstone's own chain, so the files verify, the heads equal the checkpoints and
    `compare-deleted` passes. Without the `dropped_at` arm the disposal **commits and deletes `E1`**, so (e1) is red on
    its assertions that the arm refused and that `E1` is present. (t5)(a)
    is red too, naming arm `incarnation`. The `dropped_at` arm is the only guard of a pre-S5k record, and this is
    the mutation that shows it decides.
  - Mutation (t-m10b): (i) without the `incarnation` arm → (t5)(d) red: the `dropped_at` values agree,
    and the refusal is `errDisposalContent{Phase: "heads"}`.
  - Mutation (t-m11): (i) without the reservation check, (iv)
    without the head comparison, and `compare-deleted` without its `set` rule → (t5)(a) red: `E2`, which hashes to
    its own `row_hash`, is deleted, the hazard the reservation check exists for. (t-m10) and (t-m11) together show
    the check decides first and that, without it, the remaining checks are two comparisons from the loss.
  - Mutation (t-m15): (i) reads `incarnation` unconditionally → (t5)(e3)
    red: an undefined-column error (PostgreSQL `42703`, SQL Server `207`) where a commit is asserted.
  - Mutation (t-m6): the release's SQL Server head reads as a plain `SELECT 1`, without `UPDLOCK,
    HOLDLOCK` → (t4) red at (a): the rename completes; and at (c): `Q`'s head commits at once.
  - Mutation (t-m7): the release's pin removed → (t4) red at (b): the rename of `s1.audit_events`
    completes. Each of (t-m6) and (t-m7) leaves the other's step green, so each red is its own guard's.
  - Mutation (t-m2): the disposal helper drops its tombstone lock → (t1)(iii) red: the disposal deletes after the
    release committed. Restore and verify by content.
- **S6** admin quota `GET`/`PUT` with ETag preconditions, plus backendkit methods (M; D-C for provision
  reach). If D-C is yes, the same slice adds both methods to `provisionMayReach`'s switch and a scope-matrix
  row per method; done when the matrix shows provision scope reaching a created tenant's quota and refused
  (`404 not found`, the shape `cmd/cleat-worker/api_admin_suspend.go:59-71` gives a tenant it cannot find; success there is `200` with `{tenant_id, suspended}`) on another principal's.
- **S7** work-conserving share in `claimRotating`, with a before/after measurement of one bursting tenant
  among N idle (M; —; the under-load measurement `cleat-4712-burst-under-load` runs independently).
- **S8** cancelled. On 2026-12-17 D-B accepted creator replay for recovery under the existing rule (S; D-B).
- **S9** stale prose, **separate tasks** (S; D-B for the Admin API rewrite): the D-I issue
  (an enforced exclusion that would unlock PostgreSQL), the D-J issue (tenant lifecycle on a sharded store); the "Two
  routes" comment at
  `auth/operator_scope.go:136-139`; the "no platform-operator identity" header at
  `cmd/cleatctl/droptenant.go:20-37`; and the Admin API's
  [replay](../operations/admin-api.md#creating-a-tenant) and
  [recovery](../operations/admin-api.md#recovering-a-tenant-that-has-locked-itself-out) sections,
  which document the 2026-12-17 D-B decision and its live-confirmed-key condition.

## 11. UNMEASURED and not done
Everything argued is UNMEASURED: the handshake and rotation race walks, the stale-cleaner interleaving, the generation
proof and
the adoption's lost-mint walk; the lease and `StallAfter` defaults (choices, not measurements); the drain end to end
(that phase
A's runs settle within `deferPhaseTimeout` plus claim and sweep delays on a live tenant, that a suspended tenant's
`terminating`
run stays unsettled: each link READ, the whole UNMEASURED); the size of the new-start window; every proposed route and
column
(designs, none built): `cancel-guarded`, `suspend-drained`, `drop-drained`, `resume-drained`, `drain_fence` and its
global
sequence, the incarnation, the guarded schedule routes and `admin.lock_tenant_incarnation`; the migration numbers
`031`/`046`
and `032`/`047` (a listing at `1f85b189`); whether one statement reads one version of both rows on SQL Server with the
`REPEATABLEREAD` hint (argued); the statement's cost on every authenticated request; **how a distinct `--plugin-db`
database or a
sharded deployment behaves against the lock function** (the fake pins the `501`, not those deployments);
`SuspendDeadline`'s
2-minute and `ClockStepBackBound`'s 30-second defaults (choices); the bound of `3 × (window + reaper interval)` for a
`not-reclaimed` run (a choice); whether the write-first drain steps fit a fixed time budget; that a tenant's own runs
stop
publishing events once cancelled; whether the scheduler plugin's own loop honours suspension; SQL Server's `NEXT VALUE
FOR`
behaviour per row (S5c (o1) asserts it); the role-mode end-to-end failure; every claim rate under load (the
illustrations are
DERIVED from idle tick times); the per-deployment total for a bursting tenant (not derivable); quota route sizing; and a partial failure of any per-shard tenant drop on a sharded store.

**Not done.** No code. No enforced exclusion for PostgreSQL (D-I's separate issue, not designed here). No tenant lifecycle on a
sharded store, including a topology-wide drop: unsupported, every tenant admin route answers `501` there (D-J's separate
issue, not designed here).

## 12. Citation audit (2026-12-27, at `484413106`, a commit of this branch)

**What was done, and what the number means.** A semantic audit of the present-day code cites in sections 1 to 9 (lines 1 to 3158 as they stood on 2026-12-27). The extractor regexes, over backtick spans, were
`[A-Za-z0-9_./-]+\.[A-Za-z0-9]+:[0-9]+(-[0-9]+)?` for path cites and `:[0-9]+(-[0-9]+)?` for bare continuations attached to the last path, plus cites it missed (backticks pairing across lines), found by hand. Each cite was read at the
tree and judged against its sentence. **The audit's six parts reported 368 cites confirmed, 306 with the right claim and wrong lines and 11 sentence-level claims the tree no longer supports, out of 682 cites. Those do not partition the 682 (368 + 306 + 11 = 685), and whether the 11 are also counted among the cites was not kept, so this note claims no total.** What is reproducible is the two written lists: the table holds 241 corrections on 196 lines (`awk '/^\*\*Cite corrections the audit found/{f=1;next} /^\*\*Cites found wrong with no single/{f=0} f && /^- /' docs/design/tenant-provisioning-api.md | tee >(grep -c . >&2) | grep -o '→' | grep -c .` prints 196 on stderr and 241), and the no-single-replacement list holds 36 entries of about 53 cites (the cite count is the audit's). 241 + 53 = 294, not 306: about 12 of the 306 are in neither list, and which is UNMEASURED. Of the files cited here only `plugins/auditlog/chain_export_test.go` and `plugins/auditlog/testdata/audit_chain_reference.py` differ between `484413106` and base `f35cb5698` (`git diff --name-only`), so every other range holds after a squash. It is a reading, not a run.

**What changed in the note.** No cite was corrected in place: 241 corrections on 196 lines were prepared and then withdrawn from the text, because rewriting that many long lines made this pull request's diff 285 KB against the 153.6 KB review limit
(MEASURED 2026-12-27, `git diff f35cb5698 | wc -c`). They are the table below instead (each entry: the line of the note as it stands, the cite as written, the range that holds at `484413106`; 29 of the 241 were re-read against the tree afterwards and
all 29 held, the other 212 are the audit's reading and were not read a second time). Twelve sentences the tree contradicts (the audit's 11 sentence-level findings, and the recommendation at line 3048 that describes a round now in the tree) carry a bracketed
`**[Superseded|Narrowed|Corrected, READ 2026-12-27: …]**` note at the end of the line, in the sentence's own place (lines 62, 90, 653, 828, 944, 1172, 1492, 1913, 2327, 2372, 3021, 3048). Section 10 was not edited apart from one cross-reference renamed to follow the checkpoint's new name (lines 4779-4780, *The commit gate* to *The commit checkpoint*).

**Confirmed (READ), one line per file, the cite ranges as the note writes them:**

- `cleat/backendkit/provisioner.go`: 167-182, 90-128, 167-177
- `cleat/backendkit/tenants.go`: 25, 58
- `cleat/backendkit/config.go`: 17
- `cmd/cleatctl/quota.go`: 260-295
- `cmd/cleatctl/queue.go`: 36-40
- `cmd/cleatctl/revokeapikey.go`: 102, 46-47
- `cmd/cleat-worker/api_admin_suspend.go`: 30-60, 44-52, 69, 35-38, 30-72, 30-65, 71
- `cmd/cleat-worker/api_admin_drop_plan.go`: 31-96, 36
- `cmd/cleat-worker/api_admin_drop.go`: 54-122, 72-95, 72-83, 54-83
- `cmd/cleat-worker/routes_core.go`: 156-173, 698, 300-311, 283-311, 288-299
- `cmd/cleat-worker/api_admin_provision.go`: 54-63, 51-52, 230-234, 116, 94-104
- `cmd/cleat-worker/tenant_isolation.go`: 14
- `cmd/cleat-worker/api_keys.go`: 95-103, 95-106
- `auth/tenant_provision.go`: 35-50, 55-59, 145, 147, 152, 166, 330-357, 434-490, 168, 153, 169, 494-504, 148-168
- `auth/tenant_recovery_key.go`: 106-113, 110-113, 92-97, 47-48, 100-104, 100-113
- `auth/tenant_keys.go`: 32-33, 159, 158, 28-30
- `auth/operator_middleware.go`: 21-28
- `engine/store.go`: 40-41, 42-44
- `plugin/tenant_db.go`: 239-243
- `migrations/postgres/006_a_tenant_records_who_created_it.sql`: 21
- `migrations/mssql/006_a_tenant_records_who_created_it.sql`: 11-14
- `engine/deployment_secrets.go`: 326-330
- `engine/tenant_secrets.go`: 714-718
- `engine/queue_store.go`: 600-604
- `plugins/notifications/routes.go`: 236-243, 289
- `auth/operator_scope.go`: 170-181, 159-163, 176-177, 170-180, 147-150
- `auth/tenant_drop.go`: 20-25, 23-31, 20-38, 33-37, 239-243, 33-36
- `cmd/cleatctl/audit_export.go`: 44-47, 27-34, 110, 154, 162-164, 176-179, 36-38
- `engine/tenant_list.go`: 63-75, 79, 113, 68-75, 156-180, 150-155, 181-192, 76-80, 110-114
- `auth/middleware.go`: 164-181, 269-276, 128-132
- `auth/tenant_store.go`: 322-333, 489-516
- `cmd/cleat-worker/api_admin.go`: 479-480, 77-97, 243, 326, 88-97, 372-390, 389, 469-487, 373-376
- `cmd/cleat-worker/api_admin_recovery_key.go`: 141-147, 201, 110
- `cmd/cleat-worker/main.go`: 188-195, 1124-1124, 1242-1244
- `cmd/cleat-worker/plugin_db.go`: 15-47, 16-48, 20-20, 21-23, 36-37, 135-138
- `cmd/cleat-worker/rotating_claim.go`: 271-283, 282-282, 303-308, 46-48, 97-127, 102, 110-118, 141, 189, 220-229
- `cmd/cleat-worker/routes.go`: 295-304
- `cmd/cleat-worker/setup.go`: 7511-7516
- `cmd/cleat-worker/sharded_factory.go`: 92-97
- `cmd/cleat-worker/wire_workflows.go`: 247-250
- `engine/db.go`: 2104-2150, 2172-2224, 360-360
- `engine/defer_phase.go`: 52-64, 182-209
- `engine/mssql_deployment.go`: 225-240
- `engine/mssql_operations.go`: 586-624, 510-510, 674-674, 74-78
- `engine/mssql_schedules.go`: 180-185, 120-123, 131-131
- `engine/mssql_store.go`: 79-79, 517
- `engine/mysql_store.go`: 988-988
- `engine/plugindb_tenant.go`: 224-235
- `engine/sharded_store.go`: 2369-2393, 136-141, 1400-1405, 1371-1391, 1364-1369, 394-404, 1407-1425, 255-267, 1408-1417
- `engine/store_admin.go`: 462-481, 372-374, 876-878, 944-960, 376-394
- `engine/store_deployment.go`: 142-153
- `engine/store_lifecycle.go`: 337-349
- `migrations/mssql/001_schema.sql`: 697-697
- `migrations/postgres/001_schema.sql`: 3003-3003, 1635-1723, 1632-1635, 2192-2195, 2333-2345, 236-246, 2995, 864-867, 231
- `plugins/scheduler/routes.go`: 23-23, 70-70, 244-250, 262-275, 305-317, 25-25, 23
- `Caveats on 'Confirmed'`: 756 resolves to cmd/cleat-worker/routes.go:295-304. 1176 and 947 cover SetScheduleEnabled's header at 1404-1405; the fan-out body is 1406-1409. 688 `:271-283` holds listTenantsToServe's doc comment and head; 893 n/a
- `cmd/cleat-worker/worker_membership.go`: 195-225
- `cmd/cleatctl/droptenant.go`: 41-44, 60-70, 249, 265, 280-305, 308-314, 299, 285-300, 168-176, 260-300, 327-329
- `plugins/auditlog/export.go`: 91-99, 100-108, 111-119, 118, 130, 155-157, 162-163, 164-165, 155-165, 213, 228, 264, 255
- `plugins/auditlog/chain_store.go`: 39-43, 198-208, 212-217, 270-277, 284-293, 309-315, 404-412, 414, 183-191, 267-291, 227
- `plugins/auditlog/queue.go`: 39-43, 47-52, 52, 76, 111-112, 185, 216-245, 296-298, 298, 362, 425
- `plugins/auditlog/plugin.go`: 60, 105, 154
- `plugins/auditlog/middleware.go`: 63-66, 86-89, 90-93, 99-101
- `plugins/auditlog/background.go`: 12-14, 30-32
- `migrations/postgres/024_a_retention_sweep_leaves_a_cutoff_record.sql`: 172-199, 193-194, 223-224, 77, 213-216, 186-190, 76-219, 167-199
- `migrations/mssql/026_the_change_feed_tables_exist_and_are_off.sql`: 325-337, 325-349, 324-349, 267-374
- `docs/contributor/plugins/plugin-security.md`: 60-63, 65
- `plugins/auditlog/chain.go`: 103-137
- `plugins/auditlog/chain_export_test.go`: 343-352
- `migrations/postgres/011_a_tombstone_cannot_be_rewritten.sql`: 36
- `migrations/mssql/007_a_dropped_tenant_leaves_a_tombstone.sql`: 19-20
- `auth/tenant_tombstone_delete.go`: 78
- `plugin/migration.go`: 1171-1173, 1199-1200
- `plugins/scheduledbackup/migrations.go`: 413
- `plugins/eventtriggers/publish.go`: 70, 175-298
- `plugins/jobqueue/background.go`: 296, 361
- `cleat/backendkit/client.go`: 686
- `internal/tenantdrop/plan.go`: 48-58
- `engine/held_reclaim.go`: 9-18, 31-37
- `cmd/cleatctl/suspendtenant.go`: 25-33, 85-100, 107-113
- `engine/capability_record.go`: 3-22
- `docs/design/idle-pass-burst-and-idle-cost-measured.md`: 92
- `docs/explanation/change-feed-database-tier.md`: 56

**Cite corrections the audit found (not applied in the text; see above).**

- 19: `api_admin_provision.go:54-221→:54-322; auth/tenant_provision.go:394-445→:315-492`
- 20: `tenant_provision.go:421-437→:372-381`
- 22: `cleat/backendkit/webhooks.go:14-15→:15-26; cleat/backendkit/library.go:134-146→:226`
- 28: `tenant_provision.go:394-412→:413-431`
- 33: `:127-138→:158-170`
- 35: `:144-153→:181-183`
- 39: `:155-166→:184-197`
- 41: `:195-221→:237-253; :214→:255`
- 46: `tenant_provision.go:428-437→:476-486`
- 49: `wire_core.go:511-513→:532; api_admin_provision.go:242-251→:283-290`
- 50: `wire_core.go:372-377→:377-383`
- 58: `api_admin_provision.go:170-182→:201-212`
- 62: `main.go:870-912→:903-940`
- 68: `:1006→:1037`
- 76: `tenant_provision.go:196-199→:211-214`
- 77: `admin-api.md:89→:112`
- 91: `cmd/cleat/worker_target.go:243-275→:236-269`
- 103: `tenant_provision.go:428-429→:476-486`
- 120: `tenant_provision.go:428-437→:476-486`
- 133: `tenant_provision.go:428-437→:476-486`
- 148: `main.go:921-922→:953-955`
- 149: `main.go:849-854→:882-887`
- 158: `routes_core.go:609-638→:646-690`
- 164: `tenant_provision.go:421-437→:476-486`
- 182: `api_keys.go:141-147→:147-153`
- 192: `tenant_keys.go:346-348→:338-340`
- 210: `tenant_provision.go:397-399→:416-418`
- 232: `api_admin_drop.go:35-39→:41-45`
- 249: `tenant_provision.go:416-445→:474-486`
- 325: `:169→:170`
- 337: `tenant_provision.go:463-509→:511-559`
- 339: `:168→:169`
- 350: `admin-api.md:322-329→admin-api.md:117, :326`
- 351: `tenant_provision.go:428-429→:475-486`
- 356: `tenant_provision.go:428→:475-486`
- 401: `api_keys.go:218-224→:222-229`
- 419: `tenant_keys.go:346-348→:363-365; api_keys.go:284→:290`
- 425: `tenant_keys.go:161→tenant_keys.go:162, :366-377`
- 470: `api_admin_recovery_key.go:188→:188-189`
- 501: `:90-92→:91-96`
- 613: `provisioner.go:239-258→:248-266`
- 618: `admin-api.md:94-95→:117`
- 621: `webhooks.go:14-15→:15-16`
- 625: `library.go:134-146→:216-217`
- 675: `auth/tenant_drop.go:33-37→:35-38`
- 685: `server.go:1167→:1188-1206; main.go:203→:189-210`
- 686: `setup.go:7366-7367→:7177-7192`
- 691: `engine/db.go:2175-2198→:2201-2224`
- 694: `internal/tenantdrop/plan.go:54-58→:48-52`
- 705: `engine/store_types.go:546-555→:595-599`
- 707: `db.go:2175-2198→:2201-2224`
- 713: `server.go:625-…→server.go:654`
- 719: `server.go:2070-2074→:2113-2119`
- 721: `db.go:2082→:2108; :2820→:2846`
- 725: `auth/tenant_drop.go:137→:153; :145→:161`
- 732: `cmd/cleat-worker/server.go:1167-1189→:1188-1206`
- 760: `server.go:2041→:2086-2088`
- 809: `internal/tenantdrop/plan.go:145→:157`
- 812: `api_admin_provision.go:94-104→:106-113`
- 846: `auth/tenant_keys.go:162→:163`
- 847: `:172→:174; :182→:185; auth/tenant_store.go:344→:351; :365→:372; :399→:406; :460→:467`
- 860: `auth/tenant_drop.go:137→:153; :145→:161`
- 869: `cmd/cleat-worker/main.go:1822→:1907; auth_chain.go:51→:52`
- 876: `auth_chain.go:52→:53`
- 879: `auth/tenant_keys.go:162→:163; :172→:174`
- 896: `server.go:1156-1176→:1188-1206`
- 904: `server.go:3243-3249→:3292`
- 910: `auth/tenant_drop.go:137→:153; :145→:161`
- 923: `cmd/cleat-worker/config.go:679→:682`
- 927: `engine/db.go:1076-1084→:1104-1112`
- 928: `engine/db.go:1086-1091→:1114-1119`
- 942: `cmd/cleat-worker/config.go:679→:682`
- 948: `cmd/cleat-worker/main.go:1822→:1907`
- 954: `main.go:1822→:1907`
- 965: `config.go:679→:682`
- 969: `server.go:3216-3221→:3266-3283`
- 1166: `cmd/cleat-worker/main.go:1918→:1940`
- 1167: `cmd/cleat-worker/server.go:3796-3801→:3879-3884`
- 1173: `engine/db.go:1020-1023→:1046-1049; :1036-1037→:1062-1064`
- 1174: `server.go:3190-3193→:3235-3239`
- 1179: `main.go:1205→:1236-1239`
- 1180: `:2141→:2352`
- 1195: `main.go:1242-1244→:1264-1265`
- 1200: `main.go:1918→:1940`
- 1259: `capability_admission_gate.go:53→:52; main.go:2926→:3129; main.go:2265→:2352`
- 1260: `main.go:1216→:1237-1238`
- 1267: `config.go:605-610→:612-613`
- 1268: `config.go:611-615→:615-617`
- 1296: `main.go:1205→:1237-1238`
- 1299: `config.go:611-615→:616-618`
- 1335: `cmd/cleat-worker/main.go:100→:101`
- 1336: `cmd/cleat-worker/config.go:721→:728`
- 1346: `:1400-1405→:1397-1409; cmd/cleat-worker/main.go:1211-1217→:1234-1238`
- 1349: `cmd/cleat-worker/server.go:3796-3801→:3879-3884; cmd/cleat-worker/main.go:1918→:1940`
- 1381: `:1400-1405→:1397-1409`
- 1382: `cmd/cleat-worker/main.go:1211-1216→:1234-1238`
- 1411: `auth/tenant_drop.go:21-25→:21-27`
- 1412: `:27-31→:30-33; admin-api.md:429-430→:511-513`
- 1421: `auth/tenant_drop.go:365-379→:414-419`
- 1422: `:387-391→:436-440`
- 1426: `plugin/migration.go:774-803→:823-841`
- 1427: `cmd/cleat-worker/config.go:389→:395`
- 1428: `main.go:1117-1122→setup.go:1806-1813`
- 1436: `:864-867→:865-866`
- 1438: `auth/tenant_drop.go:366-370→:416-419`
- 1440: `auth/tenant_drop.go:387-391→:436-440`
- 1444: `:229-258→:281-300`
- 1451: `cmd/cleatctl/main.go:212-213→:237-238`
- 1467: `api_admin_provision.go:191→:232; :275→:316`
- 1468: `api_admin_drop.go:41-45→:47-50`
- 1473: `cmd/cleat-worker/server.go:1150-1185→:1188-1225`
- 1491: `cmd/cleat-worker/api_admin_drop.go:31-33→:38-39`
- 1494: `auth/tenant_drop.go:185-198→:213-221`
- 1499: `routes_core.go:596→:617-619`
- 1536: `cmd/cleatctl/main.go:65-68→:68-70`
- 1564: `auth/tenant_drop.go:366-370→:416-419`
- 1565: `:387-391→:436-440`
- 1570: `main.go:1117-1122→setup.go:1806-1813`
- 1571: `cmd/cleatctl/main.go:111→:136`
- 1575: `:255-266→:285-290`
- 1671: `wire_core.go:409→:420-431; api_admin_drop.go:110→:153`
- 1692: `audit_chain_reference.py:197-216→:205-226`
- 1769: `audit_chain_reference.py:129-135→:121-143`
- 1845: `auth/tenant_drop.go:185-198→:209-221`
- 1854: `api_admin_drop.go:31-33→:37-39`
- 1862: `auth/tenant_provision.go:394-412→:196-250`
- 1869: `auth/tenant_drop.go:185-215→:204-227`
- 1892: `auth/tenant_tombstone_delete.go:40-50→:33-45`
- 2066: `chain_store.go:404-412→:394-404`
- 2328: `api_admin_drop.go:59-62→:69; api_admin_tombstone.go:51→:52`
- 2330: `api_admin_provision.go:94-104→:108-114`
- 2331: `:307-317→:342-356; main.go:2899→:3102`
- 2341: `cmd/cleatctl/main.go:174→:199`
- 2356: `cmd/cleat-worker/main.go:1853-1855→:1940; server.go:3796-3801→:3879-3885`
- 2366: `app.go:113-123→:137-146`
- 2369: `app.go:109-112→:135-136`
- 2385: `auth/tenant_store.go:507-516→:511-523`
- 2389: `server.go:798→:816`
- 2391: `internal/tenantdrop/plan.go:54-58→:48-58; server.go:896-906→:927-936`
- 2392: `server.go:844-857→:874-884`
- 2401: `client.go:684-701→:686-702`
- 2430: `auth/tenant_drop.go:137→:153; :145→:161`
- 2487: `cmd/cleatctl/main.go:212→:237-238`
- 2489: `admin-api.md:429-431→:511-512`
- 2517: `tenant_drop.go:163→:197-202`
- 2519: `:137→:153; :145→:161`
- 2525: `auth/tenant_drop.go:185-198→:209-221`
- 2609: `wire_core.go:528-533→:549-554; routes_core.go:617-624→:657-665`
- 2627: `engine/store_lifecycle.go:2129-2138→:2166-2177`
- 2637: `cmd/cleat-worker/setup.go:5867-5869→:5903-5905; :6769-6774→:6805; :6356-6359→:6392`
- 2638: `setup.go:5871-5874→:5908-5910`
- 2639: `config.go:184→:190`
- 2643: `cmd/cleat-worker/main.go:2546-2549→:2757-2762; setup.go:7343-7344→:7379`
- 2644: `:7350-7351→:7386`
- 2657: `setup.go:7288-7290→cmd/cleat-worker/setup.go:7321-7324`
- 2658: `:7383-7398→:7418-7433; config.go:83→:83-90`
- 2659: `:6868→:6904`
- 2660: `store_lifecycle.go:2124-2126→store_lifecycle.go:2125, 2162-2167`
- 2662: `setup.go:7366-7367→:7404`
- 2663: `rotating_claim.go:271-283→:281-293`
- 2664: `:303-306→:315`
- 2690: `setup.go:7335-7344→:7372-7381`
- 2693: `:7349-7351→:7385-7390; :6856-6857→:6892-6894`
- 2694: `:7297-7298→:7332-7334`
- 2706: `server.go:2037-2042→:2082-2088`
- 2720: `api_admin_suspend.go:44-52→:47-57`
- 2779: `auth/tenant_drop.go:137→:153; :145→:161`
- 2882: `auth/tenant_drop.go:137→:153; :145→:161`
- 2884: `cmd/cleat-worker/server.go:3235-3241→:3284-3289`
- 2885: `routes_core.go:288-289→:293-295`
- 2924: `api_admin_suspend.go:44-52→:52-57`
- 2947: `operator_scope.go:172-173→:170-171`
- 2975: `cmd/cleatctl/main.go:111→:136`
- 3012: `setup.go:4225-4229→:4239-4243`
- 3019: `:11046-11064→:11090-11106`
- 3026: `:211-213→:224-227; :246-250→:244`
- 3030: `setup.go:4289-4290→:4302-4305`
- 3032: `rotating_claim.go:31→:45-47`
- 3040: `:211-213→:224-227; :249→:244`
- 3060: `:283-298→:324-340`
- 3062: `:224-281→:265-322`
- 3064: `api_admin_suspend.go:44-52→:52-57`
- 3069: `api_admin_drop.go:59-62→:69-72`
- 3070: `api_admin_drop.go:54-122→:60-173`
- 3074: `api_keys.go:218-224→:222-229`
- 3075: `api_keys.go:258-276→:274-283`
- 3077: `server.go:2037-2042→:2082-2088`
- 3078: `server.go:2070-2072→:2115-2119`
- 3083: `wire_core.go:528-533→:549-554`
- 3101: `api_admin_drop.go:54-122→:60-173`
- 3130: `auth/operator_scope.go:175→:172-176`
- 3137: `tenant_provision.go:421-437→:471-488`
- 3138: `tenant_provision.go:428-437→:471-488; api_admin_provision.go:189-193→:230-232; admin-api.md:296→:312-320`
- 3144: `api_admin_drop.go:54-122→:82-86; cmd/cleat-worker/api_admin_drop.go:35-39→:41-47`
- 3145: `engine/sharded_store.go:1414-1417→:1419-1423`
- 3146: `main.go:2899→:3102; api_admin_provision.go:301-306→:342-347`

**Cites found wrong with no single replacement** (a replacement needed a second cite, another file, or a choice between candidates; each is still wrong in the text above, and the line is the note's line as of this audit):

- 19 `routes_core.go:156-173`: audit wants a second cite added (`:712-713`, the /confirm route); not a single-range fix.
- 20 `operator_scope.go:170-181`: creator rule is not in this file; needs a handler cite and sentence change.
- 32 `api_admin_provision.go:94-109`: audit gives `:94-123` OR `:117-123`.
- 35, 78, 1863 `provisioner.go:179-182`: part 1 says `202-209`, part 5 says `202-206`; audits disagree.
- 40 `:142`: `:173` (handler) / `:60-62` (struct field), two candidates.
- 41 `:65-85`: `:65-91` or `:81-85`, two candidates.
- 87 `main.go:65-80`, `:111`, `:117`, `:161`: audit gives a 5-way remap with no one-to-one mapping.
- 88 `:128-133` -> `:148-159`: `:71`/`:73` on line 89: audit remap is a different range kind (flag.Parse..DSN check).
- 120 `admin-api.md:94-102`: two replacement ranges (`:125-126` and `:135`).
- 159 `admin-api.md:516-540` -> `docs/operations/admin-api.md:648`: (the audit named line 158).
- 921 `main.go:1209`, `:1361`; 952 `main.go:1361`: audit maps `:1361` to `:1421` on 952 but to `:1476` on 921; inconsistent.
- 1182 `config.go:611-615`: replaced by two cites in two files.
- 1402, 2337, 2347 `tenant_drop.go:239-243`: replaced by `:283` plus `:297` (and `:197-202`), multi-cite.
- 1414 `wire_core.go:397-413`: replaced by `:403-407` plus `:430-431`. `api_admin_drop.go:115-120` -> `:160-166` is on line 1415, audit said 1414.
- 1416 `tenant_drop.go:160`, `:198`: two old cites collapse into one `:213-221`.
- 1422 `:350-358`: replaced by `:420-422` and `:437-438` (the `:387-391` -> `:436-440` on the same line is in the table above).
- 1424 `cmd/cleatctl/main.go:65-76` and `:111`: two old cites into one `:136`.
- 1443 `tenant_drop.go:218-227`, `:377-379`, `:391`: multi-way remap.
- 1498 `routes_core.go:666-698`: replaced by `:735-742` plus `:612-619`.
- 2365 `app.go:102-103`: replaced by `plugins/scheduler/routes.go:21` plus `app.go:126-128`.
- 2367 `:148-155` -> `:172-185`: (`app.go:113-123` on 2366 is in the table above.)
- 2393 `server.go:922-930`: `:923-927` or `:959-965` depending on which half of the sentence.
- 2519 `api_admin_drop.go:72-95`: audit re-points to a different file (`auth/tenant_drop.go:232-243`), not a moved range. (`:137`/`:145` on the line are in the table above.)
- 2605, 2606, 2624 `store_types.go:430`, `:444-446`: audit says "replace both with `:471, :489-491`", no per-cite mapping.
- 2610 `:698`: audit says "state which form is meant" (`:698` vs `:705`).
- 2659 `setup.go:7295-7299`: two candidates (`:7332-7335` other tenants, `:7466-7468` own). (`:6868` on the line is in the table above.)
- 2663 `:7288-7295`: call site `:7329` or definition `rotating_claim.go:313-340`.
- 2692 `setup.go:7393-7395`: two ranges (`:7277-7278`, `:7431-7432`).
- 2701 `setup.go:6356-6359`: two cites (`:6392-6395`, `:6454`).
- 2886 `plugins/scheduler/routes.go:262-275`: two ranges (`:268-271`, `:286-287`).
- 2954 `tenant_drop.go:24`: `:26` vs `:24-26`, audit offers both.
- 3018 `setup.go:4031`: two cites (`:4045`, `:4155`).
- 3057 `api_admin_provision.go:94-104`, `:307-317`: mapping unclear.
- 3137 `routes_core.go:609-638`: audit says re-point to a different file (`api_admin.go:95`).
- 3142 `tenant_store.go:507-516`: two ranges (`:496-509`, `:514-525`).
- 3144 `server.go:3796-3801` (drop or re-point), `tenant_drop.go:239-243` (two cites), `tenant_drop.go:195`, `:202` (three replacements), `api_admin_provision.go:94-104`, `:307-317` (multi); 3146 `:94-104`, `:307-317` (multi). (Other cites on 3144 and 3146 are in the table above.)

**Not read, or read in part (the audit is incomplete here):**

- Section 10 (lines 3159 to 4984, 1,826 lines) and everything after it: not audited. At base its text carried 584 path cites, 204 bare continuations and 72 path cites inside the section by the regex above (MEASURED 2026-12-27); none was read.
- Read in part (head and tail of a long range, claim judged from what the function does or from a targeted grep): `engine/db.go:2104-2150` and `:2172-2224`, `engine/mssql_operations.go:586-624`, `engine/sharded_store.go:2369-2393`,
  `engine/mssql_deployment.go:225-240`, `auth/tenant_drop.go:20-38`, `plugin_db.go:16-48`, `worker_membership.go:195-225`, `droptenant.go:260-300` (260-269 and 297-300 only) and `:280-305`, `mssql_store.go:517` (the gloss is unverified),
  `chain_export_test.go:343-352` and `api_admin.go:88-97` (marked confirmed on a loose reading), `droptenant.go:308-314` (from a printed summary), `tenant_provision.go:330-357` and the route gate scopes at line 31 (the line content, not the scope claims),
  and the reply cases of `api_admin_drop.go` at lines 3070 and 3101. The `024_…:N` and `026_…:N` migration cites (an ellipsis in the path) were judged by hand against the migration files. The Recommendation at lines 3045-3047 carries no cite.
- Cites written as `path`, lines N-M (words, not a colon) are outside the regex and were not extracted.

**Deviations from the agreed shape, recorded here so the document does not read as fully verified.**
- **Size.** Section 10 (the cases) was not cut to the agreed 600-650 lines. MEASURED 2026-12-27: `awk '/^## 10\./{s=NR}/^## 11\./{print s, NR; exit}'` prints `3159 4985`, so it is 1,826 lines and 196,163 bytes (`sed -n '3159,4984p' | wc -c`), and reaching 650 would delete at least 1,176 of them. The cut is **Not done**. Every normative guard, named case, leg and mutation in it is kept, and the proof a cut needs is the set of case identifiers `grep -oE '\((t|k)[0-9a-z-]+\)|\(t-m[0-9a-z]+\)|S5[a-z]+'` finds in the section (78 distinct), diffed before and after.
- **Citation audit (incomplete).** Sections 1 to 9 were audited on 2026-12-27 and the result, with the files and ranges read, the corrections applied and the cites found wrong and not corrected, is section 12. Section 10 was not audited. One wording is unchecked: the first release holding the audit-export verifier flags is given as
  v0.3.0 in D-E, and `git tag --contains c4304a51 --sort=creatordate` lists `v0.3.0` first (tag creation order, not release publication order). The S5d entry's "same files as S5c's incarnation" sentence is also unchecked.
- **Gates not run.** The cut of the case section, with a proof that nothing was lost, was not run on this text (Size, above). The semantic audit of the present-day citations ran for sections 1 to 9 and not for section 10 (section 12).
