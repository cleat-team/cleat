# Tenant provisioning API: creating tenants on demand and acting for many

**Status:** design, not implemented. **Refs:** cleat#3552. **Date:** 2026-12-15. **Tree:** `6e34bcc9` (`develop`).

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
  (`main.go:870-912`, needs CREATEROLE). The create route does not: `grep -rn create_tenant_role --include='*.go' cmd auth` finds it only in `main.go` and a comment in `tenant_isolation.go:14`. The role pool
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
- No HTTP client exists in cleatctl (`grep -rln '"net/http"' cmd/cleatctl/` → `audit_test.go` only).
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

**Lost key — the published admin route is the default path; the creator's replay is D-B's.** "Lost" means
the app's record is gone, or holds a key the server no longer accepts, while the tenant still has a live
permanent key, so `EnsureAndConfirm` returns `ErrTenantKeyLost` carrying the key ids the record names (Q3).
- **Default, under either answer to D-B: the admin `recovery-key` route**, already published
  (`admin-api.md:281-336`): admin-scoped only, refused while the tenant holds any live key (`:296-297`), mints
  a 15-minute provisional key, and the published recipe is "use the recovery key to `POST /api/keys` for a
  permanent key, then `DELETE` … the recovery key" (`:318-319`). backendkit gets that recipe as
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
  key is live the route refuses a new recovery key (`tenant_has_live_keys`, `admin-api.md:297`).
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
- **The creator's replay.** A replay by the creator issues a key whenever the tenant holds no live confirmed
  key (`tenant_provision.go:421-437`; "live" is not disabled and not expired, `:147`/`:166`), and audits it on
  the tenant's chain with `key_issued` (`api_admin_provision.go:189-193`). `EnsureAndConfirm` handles a replay
  that returns a key by replacing the record (Q3 step 1). **Whether operators may rely on a replay as a recovery path is D-B**;
  until it is decided no operator procedure is built on it.

**Blast radius of a provision key, stated as an access model.** It can create tenants, and suspend and
drop the tenants its principal created (D54, `api_admin_drop.go:35-39`). It cannot reach a tenant's data
routes (`auth/operator_middleware.go:21-28`, `provisionMayReach` body). Because the creator's replay issues a
key for a tenant that holds no live confirmed key (READ, above), the provision key is to be held to the same
standard as the tenant keys of every tenant its principal created. This document's rules for the app: keep the
provision key in a secret store, not app config; keep a permanent tenant key live at all times (rotation is
mint-then-revoke, never `force`); alert on any `provision tenant` log or audit row with `outcome=replayed` and
`key_issued=true` that the app did not cause. D-B is where the condition is narrowed.

The replay condition is stated once, in this section's access-property paragraph. The published reference
(`admin-api.md:94-102`) covers a replay before confirmation; D-B decides how far the condition is relied on.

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

**Recommended caller sequence (the app): check the key, stop the sources, drain while live, then
suspend.**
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
   - **Hand the tenant to the operator:** the operator escalation below over the DSN, and `cleatctl drop-tenant`
     as break-glass.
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
   *legacy* reply (a worker without S5c: `Plan` has neither field, `internal/tenantdrop/plan.go:142-149`), or one whose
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
     (`cmd/cleat-worker/main.go:1601-1610`). (2) With `--shards-file` each shard that is a separate database can carry its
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
   - **Authoritative listings: a listing shows that nothing is enabled only where the store is SQL Server.** An empty
     listing can fail to show that nothing is enabled in four ways:
     - **A worker without the scheduler plugin** answers the plugin route with `apiAware404` (next bullet), which says
       nothing about plugin schedules held elsewhere. A sharded core list is a first-copy merge
       (`engine/sharded_store.go:1371-1391`) over a schedule written to every shard (`:1364-1369`), so it can miss a
       copy.
     - **A second schedule backend elsewhere in the fleet.** The plugin's database is `getPluginDB(db, pluginDB, …)`
       (`cmd/cleat-worker/main.go:1855`), the engine database only when `--plugin-db` is unset
       (`cmd/cleat-worker/server.go:3796-3801`). Worker A with no `--plugin-db` can list an empty engine database
       while worker B with `--plugin-db` holds and fires an enabled schedule in its own database, and A's wiring
       cannot see B.
     - **A partial enumeration.** The plugin's `handleList` logs and skips a row it cannot scan
       (`plugins/scheduler/routes.go:171-174`, `continue` at `:173`) and answers `200` without checking `rows.Err()`
       (`:178`), so a `200` can omit an enabled schedule. The core list does not have this gap: PostgreSQL returns on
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

     **Where a second backend or a cross-database worker can exist at all.** Only on PostgreSQL.
     `validatePluginDatabase` refuses `--plugin-db` unless the driver is `postgres` or a shards file is given, and it
     requires a `postgres://` URL (`cmd/cleat-worker/plugin_db.go:15-31`). Shards are always PostgreSQL (`:19`;
     `main.go:1231-1233`: "Sharding is a PostgreSQL configuration"). So every worker **whose store is SQL Server**,
     of any version, is unsharded, and its plugin database is its engine database by construction. **The `--driver`
     flag is not the store:** `--driver mssql --shards-file F` passes the same check, because `plugin_db.go:20`
     refuses a non-`postgres` driver only when there is no shards file. The shards branch opens PostgreSQL shards and
     does not consult `*driver` (`main.go:1048`, `:1231-1233`), and the sharded factory reports its first shard's
     dialect (`cmd/cleat-worker/sharded_factory.go:92-97`), which is PostgreSQL. Everything below therefore keys on the
     store's effective dialect, `factory.Dialect()`, which `getPluginDB` already receives (`main.go:1855`), and never
     on the flag. A schedule in database A is fired only by a worker whose engine database is A, from A's own tables.
     `--plugin-db` is in no tagged release (its flag text ends "Unreleasable until cleat#4879 S3–S6", `config.go:679`;
     `for t in $(git tag); do git show $t:cmd/cleat-worker/config.go | grep -c '"plugin-db"'; done | sort -u` → `0`
     over all 23 tags, 2026-12-15, which says the flag is absent from `config.go` at each tag and nothing about a
     binary built from an untagged commit). Sharding is released
     (`v0.7.1` has `--shards-file`, and opens its shards with the `postgres` driver: `git show
     v0.7.1:cmd/cleat-worker/main.go | grep -n 'sql.Open("postgres", dsn)'` → line 1105), which is what makes the
     fourth way above a present-day hazard. MySQL serves no guarded route (D41).

     **Rule.** Both listing routes gain one reply header, **`X-Cleat-Schedules-Guarded: true`**. A worker sets it on
     a `200` **only when all three hold**:
     1. **Wiring:** the worker serves that backend's guarded `set-enabled-guarded` route (the co-location rule
        above): for the core route the store is not sharded, and for the plugin route the plugin database is the
        engine database.
     2. **Complete enumeration of this reply.** The core list is as today. The plugin list changes in S5e: a scan
        error answers `500 {"error":"failed to list schedules"}` instead of `continue`, and so does `rows.Err() != nil`
        after the loop; neither reply carries the header. This changes the plugin list for every caller on every
        dialect: a partial list becomes a `500`, matching the core list.
     3. **Coverage, decided once at startup: the store's effective dialect is SQL Server.** `ScheduleCoverage` is
        `scheduleCoverageFor(factory, colocated)`, which is `factory.Dialect() == engine.DialectMSSQL && colocated`,
        with `colocated` the co-location decision of condition 1. It **never reads `*driver`**. It is `false` on every
        PostgreSQL store (unsharded, sharded or `--plugin-db`, co-located or not), including a sharded store started
        with `--driver mssql`, whose factory reports PostgreSQL, and `false` on MySQL. **There is no separate
        `sharded` conjunct:** a sharded factory always reports PostgreSQL, so such a conjunct could never decide on its
        own and no test could show that it works. The decision is right only while shards are PostgreSQL by
        construction (`main.go:1231-1233`); a change that brings sharding to SQL Server must revisit it, and no test
        here would catch that change (UNMEASURED). **UNMEASURED:** whether a `--driver mssql --shards-file` worker
        starts at all (`auth.NewOperatorStoreForDialect(db, *driver)`, `main.go:1847`, runs on shard 0's PostgreSQL
        handle). The decision does not depend on it: if the worker starts, the decision is `false`, and if it does
        not, nothing is listed.

     **`ScheduleCoverage` reads nothing.** It is computed once at startup from the store factory's dialect and the
     co-location decision, so no database handle, grant or read error enters it: a missing grant cannot make it fail
     closed for good, and a superuser test cannot hide such a failure. The listing queries themselves run as the
     worker's runtime role, so the positive control (S5e) connects as a login in `cleat_app_role` on SQL Server
     (`migrations/mssql/001_schema.sql:18-19`), and the PostgreSQL legs connect as `cleat_app`
     (`migrations/postgres/001_schema.sql:22`). A superuser run would show the header over a listing the runtime role
     might be unable to read. **This design does not add** a table, a migration, an `admin.workers` column, a startup
     check, a startup exit, an operator route or a `cleatctl` command for coverage. It adds no caller of
     `probeDatabaseIdentity` (callers stay `--plugin-db`'s startup checks, `plugin_db.go:110`, `:114`, `:126`) and no
     other use of `pg_catalog.pg_control_system()`, which the change feed's epoch probe already reads
     (`engine/store_change_feed.go:156`). **No topology, released or not, changes how it starts, and no database is
     marked.**

     **Where it is computed.** `handleScheduleList` (`server.go:3189-3212`) reads the worker's startup boolean. The
     plugin receives it through a new `plugin.Environment` field (`plugin/plugin.go:202`):
     ```go
     // ScheduleCoverage reports whether every schedule that can start a run in this worker's engine database is held
     // in the tables this worker's schedule listings read. It is decided once at startup by scheduleCoverageFor: true
     // only when the store's effective dialect is SQL Server, where no worker of any version is sharded or has a
     // separate plugin database. A listing handler sets X-Cleat-Schedules-Guarded only when this is true and its
     // enumeration completed. false: never mark.
     ScheduleCoverage bool
     ```
     and, in `cmd/cleat-worker` (new file `schedule_coverage.go`, S5e):
     ```go
     // scheduleCoverageFor is ScheduleCoverage's only source. It reads the factory's dialect, never *driver: with
     // --shards-file the flag can say mssql over PostgreSQL shards (plugin_db.go:20, sharded_factory.go:92-97).
     func scheduleCoverageFor(factory interface{ Dialect() engine.Dialect }, colocated bool) bool {
         return factory.Dialect() == engine.DialectMSSQL && colocated
     }
     ```
     `main.go` calls it once, after the store and the factory exist. The plugin's `handleList` reads the field after its
     `rows.Err()` check; the zero value is "never mark", so a host that does not set it (an older host, a test harness)
     never marks. The plugin developer guide's `Environment` block is updated in the same slice, because
     `plugin/environment_doc_drift_test.go:133` compares it with the struct.

     A listing leg is **authoritative** only if its reply is a `200` JSON body carrying the header. For **choosing what
     to disable**, a `404` adds nothing and a listed schedule is disabled whatever the header says. For **admission**,
     a round with a non-authoritative leg is not quiet. At admission, then, the header is set only where every worker,
     of any version, that can start a run in that database fires schedules from its tables: a store whose effective
     dialect is SQL Server. **Residual (UNMEASURED, argued):** a schedule created or re-enabled after the admitting
     listings were served is outside the guarantee, whoever wrote it, including a restore of the engine database and a
     hand edit. No other residual exists on SQL Server: a pre-header SQL Server worker fires only from the database it
     shares with the listing, and its own listing replies carry no header, so a load balancer that routes to it makes
     that round not quiet.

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
       only, so on its own it cannot exclude a released sharded worker. It is one of D-I's starting facts.

     **The real cost.** Phase A **never starts, for any tenant, including one with no schedules at all**, on:
     - **every unsharded PostgreSQL deployment**, with or without `--plugin-db`, released or not. This is the largest
       item and it is today's cost, not a future one (D-H, D-I). Those with no `--plugin-db` use the plain two-step drop
       below. Those with `--plugin-db` have no completed tenant deletion in this design: the route stays reachable as an
       engine-only delete, and a completed deletion on a separate plugin database is outside this design (see "what the
       plain drop deletes" below);
     - a deployment that links no scheduler plugin;
     - **a deployment behind a proxy or load balancer that strips the `X-Cleat-…` reply header.** That case is
       fail-safe, because phase A never starts, and the same place tells such an app;
     - **a sharded deployment never gets that far:** every tenant admin route answers `501` there (below), so the
       drain's first read, step 0's `drop-plan`, is refused before any listing, disable or cancel. D-J owns it.

     Each drain that reaches phase A's wait without authoritative listings ends after `StallAfter` as
     `ErrDrainUnsupported` with the new count **`UnguardedListings int`**, a sixth cause: "a round whose listing on
     either backend was not authoritative" (PostgreSQL, no plugin, or a stripped header). It comes with **zero cancels
     and zero suspends**. **The listing stall, and the schedule disables that may precede it, belong only to a call that
     reaches the listing loop.** Any disable that step 1 had already sent was guarded, and back-out restores it. **An app
     on an unsharded PostgreSQL worker should not call `DropTenantDrained`, and, where the plugin database is the
     engine database (no `--plugin-db`), uses the plain two-step drop below.** If
     it calls the helper anyway, the tenant's listed schedules are disabled until back-out restores them, and the drain
     ends as above. A worker built from the current `main.go` links the scheduler plugin (`cmd/cleat-worker/main.go:100`, a blank import; earlier releases are UNMEASURED), and `cleat-worker --list-plugins`
     (`cmd/cleat-worker/config.go:721`) shows a build's plugins.

     **What those deployments use instead (D-H), and where it is reachable.** An **unsharded** PostgreSQL or SQL
     Server worker serves the plain two-step drop (`auth/tenant_drop.go:20-38`):
     1. Stop the app's own starts and cancels, and let the tenant's runs settle while it can still claim them
        (`GET …/drop-plan` shows `unsettled_runs`).
     2. Suspend the tenant (`POST /api/admin/tenants/{id}/suspend`, `cmd/cleat-worker/api_admin_suspend.go:30-60`).
     3. `DELETE /api/admin/tenants/{id}` with `X-Confirm` (`cmd/cleat-worker/api_admin_drop.go:54-122`).

     Its guarantee, as `auth/tenant_drop.go:20-38` states it (READ) and for the one database that worker's store is:
     the drop runs in one transaction under the tenant-row lock, is refused unless the tenant is suspended and has no
     unsettled run, and is atomic with its tombstone. It does not stop an executing run (it refuses until the runs
     settle); a start that read the flag before the suspend can insert a run that the drop deletes; and there is no
     schedule disable pass, no incarnation fence and no guarded back-out (resuming is the admin's plain `/resume`).
     **Suspension is not a free first step, and the order matters.** A suspended tenant cannot have unclaimed work
     claimed, and a plain `/cancel` can leave a run awaiting the execution of its defers; the drop refuses while any
     run is unsettled (`auth/tenant_drop.go:33-36`), so cancelling again after the suspension may never reach the
     precondition. The order is therefore settle, suspend, delete: **before suspending, stop the app's own starts and cancels, and let the
     runs that can finish, and the defers of the runs that are cancelled, settle while the tenant can still claim them
     (`GET …/drop-plan` shows `unsettled_runs`); then suspend; then `DELETE`.** If a post-suspend `drop-plan` still
     reports an unsettled run, that run cannot be claimed: **resume the tenant (`POST …/resume`, which the admin key
     may send), let the work settle, and suspend again.** The operator escalation below (reading each remaining run's
     state over the DSN, then force-fail) applies unchanged and needs nothing from the guarded drain. UNMEASURED: how
     often the second case arises; it depends on whether a start can land between the cancel and the suspend, which
     the plain route does not exclude.

     **Not on a sharded worker (D-J).** Every tenant admin route answers `501` on a sharded worker, whatever
     `--driver` says: create, confirm, suspend, resume, drop-plan, `DELETE`, tombstone and recovery-key each call
     `provisionActor` first (`api_admin_provision.go:116`, `:229`; `api_admin_suspend.go:35-38`;
     `api_admin_drop_plan.go:36`; `api_admin_drop.go:59-62`; `api_admin_tombstone.go:51`;
     `api_admin_recovery_key.go:110`). `provisionActor` answers `501` when the provisioner is nil
     (`api_admin_provision.go:94-104`), and `tenantProvisionerFor` returns nil for an `*engine.ShardedStore`
     (`:307-317`, wired at `main.go:2899`), for the reason `tiers.yaml:1216-1219` records: a sharded worker cannot
     rotate and serves its own tenant only. This is the reply an **authorized operator request that reaches the
     provisioner gate** gets; a request without operator scope is refused earlier with `403`. So the plain two-step
     drop is unreachable there, and **a topology-wide tenant drop on a sharded store is unsupported by this
     design.** Two procedures that look like one are declined: a `DELETE` sent to an unsharded worker on one
     shard's database holds its transaction, tenant-row lock and unsettled-run refusal for that database only
     (UNMEASURED, argued from that scope: the other shards keep the tenant's rows and nothing on them was refused);
     and `cleatctl drop-tenant` (`cmd/cleatctl/main.go:174`), which runs `admin.drop_tenant` on one connection
     (`cmd/cleatctl/droptenant.go:285-300`), run once per shard, with nothing suspending every shard first, nothing
     making the drops atomic and nothing stating what a failure part-way leaves (UNMEASURED as a procedure, and not
     prescribed). The guarded drain is unavailable there too: the guarded routes answer `501` behind a sharded store
     (above), and *unmarked core listing* (S5) is the leg for a reply without the header. **What the plain drop
     deletes, and the boundary of the recommendation (READ, not run).** `admin.drop_tenant` is called inside the engine
     transaction (`auth/tenant_drop.go:243`). The PostgreSQL routine's highest definition is
     `migrations/postgres/024_a_retention_sweep_leaves_a_cutoff_record.sql:76-219` (re-derive: the last file that defines it,
     `grep -ln 'CREATE OR REPLACE FUNCTION admin.drop_tenant' migrations/postgres/*`), and it deletes
     from the core tables and from the tables listed in the **local** `admin.plugin_tables` registry
     (`:167-199`). With `--plugin-db` set, plugin access goes to the distinct database
     (`cmd/cleat-worker/main.go:1853-1855`, `server.go:3796-3801`), so a plugin's tenant rows, **including enabled
     schedules**, live there and the engine's `DELETE` neither reaches nor reports them: the drop can succeed, record
     its tombstone, and leave them. **So the plain two-step drop is recommended only where the plugin database is the
     engine database (no `--plugin-db`).** On a deployment with `--plugin-db` (unreleased today, above) this design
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
     only, `plugins/eventtriggers/routes.go:22-24`). A subscription starts a run only when an event is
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
5. **`DropTenantDrained`:** read the record (`Checkpoint(DrainID, 0, nil, nil, nil)`; `Incarnation` 0 →
   `ErrDrainUnbound`, nothing sent: this separate entry point requires step 0's binding and never binds what it reads),
   then `GET …/drop-plan`
   (keep `now` as `N`, `fence` as `F`, `incarnation` as `I`; `F` required unless `ClockOnly`; `404`, or a current `I` ≠
   the
   record's `Incarnation` → **`droppedResult`**, below, nothing else sent; a legacy reply →
   `ErrDrainUnsupported`, nothing sent), then `Checkpoint(DrainID, I, nil, nil, &auth)` with
   `Route: "drop-drained"` (a drain flipped to `restoring` stops here; the record also keeps it as `LastDrop`), then
   **`POST /api/admin/tenants/{id}/drop-drained`** with `X-Confirm` and that `{"not_after", "fence", "incarnation"}`.
   **The helper never sends the plain `DELETE`**, which no later event can fence. The route (S5c, fence S5d; strict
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
  unsharded worker whose plugin database is its engine database (no `--plugin-db`), whose completion retires the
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
test). **An operator using it must suspend the tenant and confirm zero unsettled runs first, by hand; none of the HTTP
route's preconditions or its tombstone apply** (the Go route writes the tombstone, so a DSN drop leaves none). backendkit
gets `SuspendTenant`, `DropPlan`, `DropTenant`, `RestoreSchedules`, `SuspendTenantDrained` (the fenced suspend; the
helper's only suspend), `DropTenantDrained` (step 5; the helper's only drop), `BackOutDrain` (back-out steps 1, 3-8),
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
and unused share is not redistributed. With the defaults the share is 1.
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
tick: after the visit loop, give remaining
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
- the schedule listings, `GET /api/schedules` and `GET /schedules`, carry **`X-Cleat-Schedules-Guarded: true`** on a
  `200` only when the worker serves that backend's guarded route, the enumeration completed, and the store's effective
  dialect is SQL Server (Q5 step 1): **never set on PostgreSQL or MySQL**. The plugin list answers
  `500 {"error":"failed to list schedules"}` on a scan error or `rows.Err()` instead of a partial `200`. No new route
  carries coverage.
- plus the proposed quota routes', `?live=true`'s, `unsettled_internal_runs`' and `cancel-guarded`'s (`409
  defer_phase_in_progress`, `409 state_conflict`, `404`, each with `guarded: true`) behaviour (marked proposed).
- proposed: `cancel-guarded` `409 {"detail":"tenant_suspended"}` (with `guarded: true`), decided under the tenant row
  lock; `suspend-drained`: `200`, `409 {"detail":"unsettled_runs", "unsettled":n}`, `409
  {"detail":"request_expired"}`, `409 {"detail":"fence_moved"}` (S5d), `400` (bad tenant id, `not_after` or
  `fence`), `404` (as `/suspend`'s miss), `403` at the scope gate for any method but POST from a provision key, and on
  an older worker the tenant-tail miss `404 {"error":"not found"}` with nothing written (`api_admin.go:88-97`);
  `drop-plan` gains `"now"` and `"fence"` (S5d); with S5d every write of `false` bumps `drain_fence`.
- proposed: `drop-drained` (`POST`, `X-Confirm`, `{not_after, fence}`): the drop's replies (`api_admin_drop.go:54-122`)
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
| **D-E** | Is the audit trail exported before an app-initiated drop (an operator step), or accepted as lost? | Export it. That makes app-initiated drops an operator-assisted flow until an HTTP export exists. | Accept the loss. | none |
| **D-F** | May a provision key resume a tenant it suspended itself? | Refuse for now. Resume is admin-only on purpose (`operator_scope.go:147-150`), and a self-only resume needs the tree to record **who** suspended; it records only the flag (`auth/tenant_store.go:507-516`; a boolean column, `migrations/postgres/001_schema.sql:231`), a schema change for a back-out an operator can already perform. The consequence, stated in Q5: the suspend's `Checkpoint` is the app's point of no return, because back-out then needs an admin `resume-drained` (step 4). | Add a suspender column and a self-only resume. | S5c |
| **D-G** | Ship S5d (`drain_fence` from a global sequence, one migration per dialect) with the drained routes, or rely on a stated `ClockStepBackBound`? | Ship S5d, and the helper authorizes only with a fence by default: a back-out whose record is fenced needs no clock wait and no clock assumption, and the default fails closed (`ErrDrainUnsupported`) until the fleet answers with `fence`. | Drop S5d and make `ClockOnly: true` the only way to drain (every record `Unfenced`, every back-out waits), leaving a stated residue: a clock step beyond the bound after back-out can let a delayed suspend or `drop-drained` commit after `restored`. | S5d |
| **D-H** | The drain's admission needs listings that show every schedule able to start a run in the engine database (Q5 step 1). That can be established only where the store's effective dialect is SQL Server, where no worker of any version is sharded or has a separate plugin database. Offer the guarded drain only there, with the scheduler plugin linked, and send every unsharded PostgreSQL deployment without `--plugin-db`, and every plugin-less build on an unsharded store, to the plain two-step drop? | Accept. An unsharded PostgreSQL worker with no `--plugin-db`, and a plugin-less build on an unsharded store, drop with settle, suspend, then `DELETE` with `X-Confirm` (`api_admin_drop.go:54-122`), in the order Q5 step 1 gives (settle first, while the tenant can still claim work). Its guarantee is `auth/tenant_drop.go:20-38`'s, for that worker's one database: refused unless the tenant is suspended and settled, atomic with the tombstone. It has no schedule pass, no fence and no guarded back-out. It deletes only the engine database, so it completes a deletion only where there is no separate plugin database (Q5, "what the plain drop deletes"); with `--plugin-db` the route remains reachable as an engine-only delete, and a completed deletion on a separate plugin database is outside this design. A sharded worker answers `501` on every one of those routes (`api_admin_provision.go:94-104`, `:307-317`), so it has no tenant drop at all, guarded or plain (D-J). **Today this takes the guarded drain away from every unsharded PostgreSQL deployment, released or not, and from plugin-less builds and header-stripping proxies. It adds no startup check, migration or privilege requirement on any topology.** UNMEASURED: how many of clew-service's deployments are PostgreSQL depends on how it deploys cleat, which the tree does not show. | Per-backend admission: a listing from every schedule database and a guarded write that locks the tenant row from another database. The co-location paragraph in Q5 step 1 explains why that cannot be done today; it is a separate issue. PostgreSQL support itself is D-I. | S5's admission rule, S5e's header |
| **D-I** | A released sharded worker that lists a database among its shards can fire, from another shard, a schedule that database's listing cannot see, and leaves on that database nothing a newer worker reads before it fires: its `admin.workers` row is on its shard 0 (`main.go:1205`, `:2141`), there is no version column (`001_schema.sql:236-246`), and it starts on a newer schema (`config.go:611-615`). Withhold the marker on PostgreSQL until an *enforced* exclusion exists, or accept an operator's per-database seal as the exclusion? | Withhold. File one issue that designs both (1) an enforced exclusion of every binary that does not apply the rule and (2) coverage of every non-co-located schedule backend (`--plugin-db` once cleat#4879 releases it, and new sharded workers). Its starting facts, all UNMEASURED as a design: `ShardedStore.GetDueSchedules` returns at the first shard's error (`engine/sharded_store.go:1414-1417`), so a refusal of the released due-schedule read on a database stops a released sharded worker that includes that database from firing from **any** shard, and the refusal must be opted into per database and be statement-level so that it holds on an empty table; an insert-only record shaped like the pool capability record (`engine/capability_record.go:3-22`) is the candidate for (2); and any key built on `probeDatabaseIdentity` needs `EXECUTE` on `pg_catalog.pg_control_system()` for the runtime role (`plugin_db.go:84-87`), which a managed service may refuse (`docs/explanation/change-feed-database-tier.md:56`), so that issue states what a `42501` does on each path. | The seal: an operator's one-time statement, refused while a pre-header worker row is visible on that database. It cannot see a released sharded worker whose row is on another database, so a sealed listing would carry the header while such a worker fires from B, and a rollback after the seal is just as invisible. It is named so that the cost of choosing it is on the record, and is not recommended. | Nothing in this document's slices; only the guarded drain on PostgreSQL |
| **D-J** | Every tenant admin route answers `501` on a sharded worker, whatever `--driver` says (create, confirm, suspend, resume, drop-plan, `DELETE`, tombstone, recovery-key; `api_admin_provision.go:94-104`, `:307-317`; `main.go:2899`), and `tiers.yaml:1216-1219` records that a sharded worker cannot rotate and serves its own tenant only. Is creating, suspending and dropping tenants on a sharded store in D44's scope? | Leave it out of this design. A topology-wide tenant drop on a sharded store is unsupported, and two look-alike procedures are declined: a `DELETE` sent to an unsharded worker on one shard's database (its transaction, lock and unsettled-run refusal hold for that database only), and `cleatctl drop-tenant` run once per shard (one connection each time, `cmd/cleatctl/droptenant.go:285-300`, no suspend of every shard first, no atomicity, no stated partial-failure outcome). File a separate issue if clew-service will run a sharded store; it starts from the rotating-claim gap, because a tenant created there would never run anything (`api_admin_provision.go:301-306`). | That issue designs a cross-shard suspend-then-drop: every shard suspended before any drop, a per-shard order, and what a failure part-way leaves. | Nothing in this document's slices; only tenant lifecycle on a sharded store |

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
| S5c (split as S5c-1, S5c-2a, S5c-2b) | S5c-1 the guarded cancel; S5c-2a the incarnation column and read side; S5c-2b the drained suspend and drop and `resume-drained` | none | M | the S5c cases are green on PostgreSQL and SQL Server |
| S5e | key names its incarnation; guarded schedule routes; **the listing header and the startup `ScheduleCoverage` decision** (`scheduleCoverageFor`: the factory's effective dialect plus co-location, never `*driver`); the `Environment` field and guide block; the plugin list's `500`; the `501`-never-settles rule | S5c-2a, S5c-1 | M plus about one small step | the coverage legs are green: the positive control on SQL Server and the PostgreSQL legs as `cleat_app`, each with its skip-ledger fragment, and the decision, partial-enumeration and coverage-false legs with no database |
| S5d | the drain fence | S5c | M | the S5d cases are green |
| S5b | `drop-plan` reports `unsettled_internal_runs` | none | S | one internal and one ordinary unsettled run report 2 and 1 |
| S5 | backendkit drain and back-out helpers: rule 1 (every add increments `Gen`), rule 2 (admission only on authoritative, empty listings), D-H, D-I and D-J. Release note: the guarded drain is available only where the store is SQL Server, unsharded PostgreSQL deployments with no `--plugin-db` use the plain two-step drop (with `--plugin-db` the route stays reachable as an engine-only delete and a completed deletion is outside this design), and a sharded worker serves no tenant drop (`501`) | S5c, S5e (soft: S5d, S5b) | M | the S5 cases, the schedule legs and the (o9) back-out legs are green against the fake worker |
| S6 | admin quota routes and backendkit methods | D-C | M | the scope matrix shows provision scope reaching a created tenant's quota |
| S7 | work-conserving share in `claimRotating` | none | M | a before/after measurement of one bursting tenant among N idle |
| S8 | replay mints only for a tenant with no confirmed key | D-B "add a rule" | S | the recovery section says lost keys go through `recovery-key` |
| S9 | stale prose; separate tasks, including the D-I issue (an enforced exclusion that would unlock PostgreSQL) and the D-J issue (tenant lifecycle on a sharded store) | none | S | each is its own task, never a slice of this design |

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
  route inventory, the OpenAPI document and the wire test carry it; `/cancel` is untouched (size UNMEASURED, was M; —;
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
  **The incarnation, in this slice and not in S5d, so no drained route ever ships without it.** PostgreSQL
  `CREATE SEQUENCE admin.tenant_incarnation_seq`, `admin.tenants.incarnation bigint NOT NULL DEFAULT nextval(…)`;
  SQL Server the same sequence `AS bigint`, the column added NULL, filled by `UPDATE … SET incarnation = NEXT VALUE
  FOR …` (that each row gets its own value is READ by the implementing slice, and (o1) asserts it), then NOT NULL with
  `DEFAULT (NEXT VALUE FOR …)`. No statement in the tree or this design updates it after create.
  `admin.tenant_tombstones` gains `incarnation bigint NULL`, copied by the drop from the locked row (NULL on older
  tombstones, which answer no drained resend). MySQL: nothing (D41). Migrations `031` (postgres) and `046` (mssql),
  with S5d's columns in the same files (re-list before writing). `drop-plan` reports `"incarnation"`; both drained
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
  function; the route contract's three-way compare; **the listing header `X-Cleat-Schedules-Guarded` on both
  listing routes with the startup `ScheduleCoverage` decision (`scheduleCoverageFor`: the factory's effective dialect plus
  co-location, never `*driver`; read by both handlers), the `plugin.Environment` field and its guide block, and the plugin
  list's `500` on a scan error** (Q5 step 1; D-H). Its PR states the statement's cost (Q5, UNMEASURED). **What S5 needs
  from it:** the header on `GET /api/keys`, the two schedule routes, the listing header `X-Cleat-Schedules-Guarded`, and `cancel-guarded`'s `incarnation` with its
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
  with `auth`**, no suspend and no schedule write. **The back-out legs of (o9) run the helper against a fake worker** and are listed after the coverage legs below. **Co-located legs:** (iii) the function absent
  and (iv) the default configuration both run on a **co-located** topology, so the request reaches the lock call.
  (iii) the injected `42883` / 2812 is then observed: `501`, zero writes. (iv) **the default configuration:** no
  `--plugin-db`, the plugin pool a separate `*sql.DB` on the engine DSN, same database as `auth.TenantStore`'s, function
  present and a matching row → served, `200` with the write landed, **not** `501`. Mutation: compare handle equality
  instead of database identity → (iv) red, `501` with no write.
  Mutations: decide co-location from the function's presence alone → (i) and (ii) red, the separate database's lock
  succeeds and a row is written; map the absent function to `409 incarnation_moved` → the helper ends
  `ErrIncarnationConflict` (red); fall back to the unguarded write on `42883` → (iii)'s row count written is non-zero
  (red). Whether a real distinct plugin database or shard behaves as the fakes do is UNMEASURED.
  **Coverage legs (S5e; real handlers and the startup decision).** Every leg that opens a database connects as the
  worker's runtime role, never a superuser or the migration owner: `cleat_app` on PostgreSQL, and on SQL Server a login
  whose user is a member of `cleat_app_role` and of nothing else. Hand-SQL setup may use the owner, and the leg says so.
  Each test that skips without a DSN adds one `scripts/skip-ledger.d/<test-name>.tsv` fragment naming only the dialect it
  is gated on; the positive control is SQL Server, and *PostgreSQL never marks*, *second active plugin database* and
  *mixed version* are PostgreSQL. *The startup decision*, *partial enumeration* and *plugin handler, coverage false* need
  no database and skip nowhere. Each leg asserts the reply's **header** directly.
  ***The startup decision*** (no database): a table over `scheduleCoverageFor`. Each row builds the factory the worker
  builds for that configuration and sets `*driver` (`config.go:75`) to the row's flag value, saved and restored, so that a
  mutant reading the flag sees it: `--driver mssql`, unsharded (an `*engine.MSSQLStoreFactory`), co-located → `true`;
  `--driver postgres`, unsharded, co-located → `false`; `--driver postgres` with `--plugin-db` (not co-located) →
  `false`; `--driver postgres` with a shards file (a `*shardedStoreFactory` over one `*engine.PostgresStoreFactory`),
  co-located → `false`; **`--driver mssql` with a shards file** (the same factory over PostgreSQL), co-located → `false`;
  **`--driver mssql` with a shards file and `--plugin-db`** (not co-located) → `false`, which is **held by
  co-location, not by the dialect**; `--driver mysql` → `false`. The factories are zero values, and their `Dialect()`
  methods read no database (`engine/db.go:2766`, `engine/mssql_store.go:558`, `cmd/cleat-worker/sharded_factory.go:92-97`).
  The same test asserts existing code as well as new: `validatePluginDatabase("mssql", "", "postgres://h/d", …)` and the
  same call with `"mysql"` return the PostgreSQL-only refusal, and `validatePluginDatabase("mssql", "F", "postgres://h/d",
  …)` does **not** refuse on the driver (`plugin_db.go:20`), so the flag can say `mssql` over a PostgreSQL store.
  ***Covered, positive control*** (SQL Server, as the runtime login): the worker is co-located, the plugin is linked and
  the tenant has no schedule. The header is **present** on both routes. Without this leg every "no header" below could
  come from a handler that never marks. *Enabled schedule listed* variant: one enabled `S`; the header is present and `S`
  is listed (the header speaks for coverage, not for emptiness, and rule 2(b) needs both).
  ***PostgreSQL never marks*** (as `cleat_app`): the most favourable fixture, unsharded, co-located, plugin linked, no
  `--plugin-db`, no schedule, every `admin.workers` row the new binary's. Both routes answer `200 []` with **no header**.
  Known-positive: the positive control above, the same handler code on SQL Server, carries the header.
  ***Second active plugin database*** (PostgreSQL): worker A is co-located, and a second database D2 holds an enabled `P`,
  standing in for B's `--plugin-db`. Known-positive first: read D2 and see `P` enabled. A's two listings are `200` with
  **no header**.
  ***Mixed version, legacy sharded worker on B*** (PostgreSQL): two databases. A is served by an unsharded new worker; B is
  shard 0 of a released sharded store over `[B, A]`. B holds a pre-header `admin.workers` row (hand SQL with the released
  insert's column list) and an enabled `P` written on B only, as `SetScheduleEnabled` leaves it when the write to the
  next shard fails (`engine/sharded_store.go:1400-1405`); A holds no schedule. Known-positive first: read B directly and
  see `P` enabled. A's core and plugin listings are `200 []` with **no header** in three states: (i) while the released
  worker runs; (ii) after every pre-header worker is stopped (B's pre-header row deleted, `P` still enabled on B), because
  nothing an operator does makes a PostgreSQL listing authoritative; (iii) legacy restart, a pre-header row inserted on B
  again, with A's listing served before and after. **These are one assertion (no header on A) in three fixtures, not three
  guards:** a PostgreSQL listing carries no header under any input, so each state can go red only through (c1).
  ***Partial enumeration*** (no database; a `rows` double; an `Environment` whose `ScheduleCoverage` is `true`, the SQL
  Server configuration where a truncated `200` would carry the header). Known-positive first: with today's `continue` the
  double makes the list answer `200 []` **with the header**. (i) a scan error → `500`, no header; (ii) `Err()` set after
  zero rows → the same `500`.
  ***Plugin handler, coverage false***: only the plugin `handleList` is mounted, with `ScheduleCoverage` false (the zero
  value) and no rows: a `200` with **no header**. The core handler is not in the fixture, so nothing else can withhold the
  marker. Known-positive: the same fixture with `ScheduleCoverage` true gives the header.
  **Coverage mutations, each on shipped code.** (c1) the startup decision ignores the dialect (`true` whenever
  co-located) → *the startup decision* red (the PostgreSQL co-located row reads `true`), and *PostgreSQL never marks*,
  *second active plugin database* and *mixed version* (states (i)-(iii), one assertion) red. (c2) the core handler sets the
  header from its wiring alone → *PostgreSQL never marks* red **on the core route only**, which tells (c2) from (c1). (c3)
  the plugin `handleList` sets the header without reading `Environment.ScheduleCoverage` → *plugin handler, coverage false*
  red on the plugin reply's own header. (c4) restore the plugin list's `continue` → *partial enumeration* (i) red, a
  header-bearing `200 []`. (c5) drop the `rows.Err()` check → *partial enumeration* (ii) red. (c6) `scheduleCoverageFor`
  reads the `--driver` flag (`*driver == "mssql"`) instead of `factory.Dialect()` → *the startup decision* red **on the
  `--driver mssql` + shards file row only** (`true`, `false` expected); every other row agrees with the flag or is refused
  by co-location, including `mssql` + shards + `--plugin-db`, which stays `false`, and the leg's failure message names the
  row. Every coverage mutation is also checked against the positive control: one that makes the control lose its header is
  the wrong mutation and is rewritten. No mutation is listed for withholding on SQL Server: a SQL Server worker that never
  marks is fail-safe, and the positive control is what catches it.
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
- **S5** backendkit `SuspendTenant`, `SuspendTenantDrained`, `DropPlan`, `DropTenant`, `CancelGuarded`, the schedule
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
  plugin-absent `404` rule) (M; **S5c**, **S5e** (the header, the schedule routes, `cancel-guarded`'s `incarnation`);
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
  ***Unmarked core listing*:** the core listing is a `200` without the header (a PostgreSQL, sharded or older worker),
  the plugin leg authoritative. Same assertions.
  ***A listing without the header*:** the fake answers both listings `200` with **no header**, the core listing is empty
  and the fake's second database D2 holds an enabled `P`. **Zero `cancel-guarded`**, every round counting toward
  `UnguardedListings`; after `StallAfter` the result is `ErrDrainUnsupported{UnguardedListings > 0}` with zero cancels
  and zero suspends. *Plugin `500` variant:* the plugin listing answers `500`, same assertions. ***Mixed version, legacy
  sharded worker on B* variant:** the fake's A lists nothing and its B holds an enabled `P` that a released worker can
  fire; the script answers both listings `200 []` **without** the header on every round. *Legacy restart sub-variant:*
  between the second and third rounds the fake re-enables `P` on B, standing in for a rolled-back released worker, and
  the script still answers without the header. For the variant and the sub-variant: zero authoritative listings, zero
  `cancel-guarded`, zero suspends, and `ErrDrainUnsupported{UnguardedListings > 0}` after `StallAfter`. *Positive
  control:* both listings answer `200 []` **with** the header (the SQL Server reply), so the round is quiet and a cancel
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
  is UNMEASURED, since rule 2's listing would still block. Also: never send `settle` → stall, the reference stays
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
- **S6** admin quota `GET`/`PUT` with ETag preconditions, plus backendkit methods (M; D-C for provision
  reach). If D-C is yes, the same slice adds both methods to `provisionMayReach`'s switch and a scope-matrix
  row per method; done when the matrix shows provision scope reaching a created tenant's quota and refused
  (`404 not found`, the shape `cmd/cleat-worker/api_admin_suspend.go:59-71` gives a tenant it cannot find; success there is `200` with `{tenant_id, suspended}`) on another principal's.
- **S7** work-conserving share in `claimRotating`, with a before/after measurement of one bursting tenant
  among N idle (M; —; the under-load measurement `cleat-4712-burst-under-load` runs independently).
- **S8** only if D-B is "add a rule": replay mints only for a tenant that has never had a confirmed key (a
  query change in `replay`, both dialects), and `admin-api.md`'s recovery section says lost keys go through
  `recovery-key` (S; D-B).
- **S9** stale prose, **separate tasks, not part of this document's change** (S; —, except the last item): the D-I issue
  (an enforced exclusion that would unlock PostgreSQL), the D-J issue (tenant lifecycle on a sharded store); the "Two
  routes" comment at
  `auth/operator_scope.go:136-139`; the "no platform-operator identity" header at
  `cmd/cleatctl/droptenant.go:20-37`; and, **after D-B is decided**, the "open question" line at
  `docs/operations/admin-api.md:291-292` and the replay sentence at `:101-102` — with D-B "accept", both are
  rewritten to state the replay condition; with D-B "add a rule", S8 makes `:101-102` true and only `:291-292`
  changes. Nothing in this PR or in S9 before D-B says `:101-102` is wrong.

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
DERIVED from idle tick times); the per-deployment total for a bursting tenant (not derivable); quota route sizing; **the coverage design:** that no worker of any version on a store whose effective dialect is SQL Server fires a
schedule from outside the database its listing reads (argued from `plugin_db.go:15-31` and `main.go:1231-1233`), whether a
`--driver mssql --shards-file` worker starts at all, and a partial failure of any per-shard tenant drop on a sharded store.

**Not done.** No code. No enforced exclusion for PostgreSQL (D-I's separate issue, not designed here). No tenant lifecycle on a
sharded store, including a topology-wide drop: unsupported, every tenant admin route answers `501` there (D-J's separate
issue, not designed here).

**Two deviations from the agreed shape, recorded here so the document does not read as fully verified.**
- **Size.** Section 10 (the cases) was not cut to the contract's 600-650 lines and is about 1,000 lines. Every
  normative guard, named case, leg and mutation in it is kept; a cut was not made without a way to prove that none
  was lost. A later pass applies plan §6.2 in order.
- **Citation audit.** Only the file and line cites added or changed in the review rounds, plus a reviewer's sample of
  about 75, were checked against the tree. The remaining present-day cites (`path:line` and statements of what the
  code does today) are UNMEASURED: a cite can point at the wrong line after any later change to the file, and a line
  in this document marked READ is a reading, not a run. Re-derive one before relying on it.
