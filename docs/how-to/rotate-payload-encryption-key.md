# Rotate the payload encryption key

`--encryption-key-file` (with `--encrypt-sensitive-payloads`) encrypts, at
rest, per tenant, on PostgreSQL: `event_history`'s sensitive columns
(`engine.EncryptedEventColumns` -- `request`, `response`, `error`,
`signal_payload`, `child_input`, `new_input`, `plugin_input`,
`plugin_output`, `promise_result`, `promise_error`, `payload`), plus
`workflow_instances` (`input`, `result`, `error_msg`, `error_code`,
`error_op`, `cancellation_reason`, `query_state`),
`workflow_signals.payload`/`.caller`, `workflow_promises.result`/`.error_msg`,
`workflow_update_requests.payload`/`.result`/`.error_msg`/`.caller` (the
caller columns: cleat#4514; READ, `encryptTextColumnForStorage` in
`engine/store_promises.go` and `engine/store_signals.go`),
`workflow_schedules.input`, `idempotency_keys.error_msg`, and
`workflow_payloads.compaction_state` (cleat#3774; cleat#2312 for the rest,
closing the doc's own former overstatement of this -- "workflow input, output
and error" read as covering all of these, and until cleat#2312 did not).
This is a **different key from the
per-tenant secrets master key** ([`use-secrets.md`](use-secrets.md),
`CLEAT_SECRET_MASTER_KEY`) -- different table, different threat model
(workflow data your own tenants generated, not third-party credentials they
gave you), different flag.

The same key also backs `plugin.Payloads`, the interface a plugin uses to
seal a value that does not fit `Secrets`' shape -- high-churn, no fixed
name, no operator-set-it-once step. `oauthprovider` was the first caller,
and cleat#2295/cleat#2296 removed it (a nil key with no
`--encryption-key-file` set made every login fail closed, since
`Payloads.Seal` refuses rather than falling back to plaintext -- and nothing
read the sealed columns back, so the fix was to stop sealing them rather than
to require the flag). As of cleat#4550, audit-log's `record_event` seals its
`details` with it under `--encrypt-sensitive-payloads`, and **the procedure
below does not apply to those rows identically**: they are never re-sealed,
because the audit chain hashes the ciphertext. See step 6.

## What rotating requires

`--encryption-key-file-previous` (cleat#1992 part 2, #2308) lets a worker
hold the current key and one previous key (and, since cleat#4843, any number
of further read-only retired keys, see below): `--encryption-key-file` is the current key (every
new seal uses it), `--encryption-key-file-previous` is a previous one,
read-only -- `engine.OpenAndClassify` tries it after the current key fails,
and reports a value opened that way as `PayloadFormPreviousKey` so a sweep
knows it still needs converting. `engine.PayloadEncryption` has supported
this ring shape since before the flag existed (`engine.NewKeyRing`,
`engine.NewPayloadEncryptionWithRing` -- `cleatctl reseal-payloads` was
already built on it); the worker just did not expose it.

That makes a **rolling** rotation possible, but only if the fleet moves
through it in the right order -- see "Rolling rotation" below. If you would
rather not manage that sequencing, or you are rotating before every worker
in the fleet is confirmed on a build that carries `--encryption-key-file-previous`,
the **stop-the-world** procedure is still the simpler and safer choice:

1. Stop every worker that has `--encrypt-sensitive-payloads` set.
2. Generate the new key the same way the first one was made:
   `head -c 32 /dev/urandom | base64`.
3. Run the sweep with both keys, current and previous, while nothing is
   writing:

       cleatctl reseal-payloads --db "$DSN" \
         --encryption-key-file /path/to/new.key \
         --from-key-file /path/to/old.key

   `--dry-run` first if you want a report before it writes anything. The
   sweep is online-safe against readers in the sense that it verifies each
   re-seal before writing it and is safe to interrupt and re-run -- the
   stop-the-world requirement here is about the **worker** deliberately not
   being given `--encryption-key-file-previous` in this procedure (that is
   what makes it simpler than "Rolling rotation" below), not about the
   sweep itself.
4. Confirm it converged: the command's own output reports `unreadable: 0`,
   and its exit status is non-zero while any row is still on the old form
   (`cmd/cleatctl/resealpayloads.go`'s own doc comment: "Exit status is
   non-zero if anything was left unconverted, so this can be run to
   completion in a loop and its exit code trusted").

   A non-zero `unreadable` count is not automatically a broken rotation: it
   also counts plaintext that happens to be valid base64, which the sweep
   leaves untouched and which needs no re-sealing. Only a value sealed under
   a key this ring holds neither as current nor previous, or a value that is
   genuinely corrupted, is a rotation the sweep could not finish.
5. Restart every worker with `--encryption-key-file` pointing at the new
   key. `--encryption-key-file-previous` (or its equivalent) is not needed
   at this step, because step 3 already moved every row.

**If you cannot accept the downtime in step 1**, use the rolling procedure
below instead -- but read the caveat in its step 0 first. It trades the
stop-the-world window for a sequencing requirement, not for a free lunch.

## Rolling rotation

**The single-phase version of this -- roll every worker straight from
"key A only" to "B current, A previous", in any order -- is broken, and
used to be documented here as safe.** cleat-review measured it on a real
worker (tests/crash, #2308): while the rollout is in progress, a worker
still on the old flags (key A only, no previous) can pick up or replay a
run whose event was already sealed under B by a worker that had already
rolled. The A-only worker has no way to open a B-sealed field, and what
happened next was worse than "an error" -- see cleat#2311: with checksum
verification on (the default), the run ended **FAILED permanently**, not
released for a worker that did hold the key; with
`--disable-checksum-verification`, it ended **DONE**, with
`[DECRYPTION_FAILED]` silently persisted into `workflow_instances.result`
in place of the real value. Neither was "fails closed, no stale data" --
that was this doc's old claim, and it was wrong.

> **cleat#2311 was closed `COMPLETED` on 2026-09-25 by #2325, and that removes
> the hazard this section rests on -- see cleat#3090.** A worker that cannot
> open a run's history now **releases it** rather than destroying or corrupting
> it: `cmd/cleat-worker/setup.go:3319-3325` calls
> `releaseForAnotherWorker(wf, …, "history_decrypt")`, whose own doc comment
> states the property directly — the run is *"deliberately a QUIESCENT STUCK
> STATE rather than a terminal one"*, served the moment a capable worker is
> deployed. So the failure mode above is historical, not current — a mixed fleet
> now costs a claim-and-release per backoff interval across the cluster, not the
> run. **Whether the two-phase procedure below is still
> required is open** (cleat#3090); it is left exactly as written until that is
> answered, because withdrawing a safety recommendation is not something a
> prose audit should do on its own.

The fix is to never let a worker that cannot open a B-sealed field coexist
with an already-B-sealed field. Do that by rolling every worker to a
**read-only** stage first, so the whole fleet can already decrypt B before
any worker starts writing it:

0. **This procedure is about sequencing, not about a poisoned run.** It works
   if every worker's phase-1 rollout genuinely completes, fleet-wide, before
   phase 2 starts. It was written to avoid cleat#2311, which **#2325 has since
   fixed** -- a worker that cannot open a B-sealed field now releases the run
   instead of failing it permanently, so a gap in this sequencing costs a
   release and a backoff rather than the run. Whether the two-phase sequence is
   still *required* is open (**cleat#3090**); it is kept here unchanged.
1. Generate key B.
2. **Phase 1 -- read-only rollout.** Roll every worker to
   `--encryption-key-file A --encryption-key-file-previous B`. Current stays
   A: nothing is written under B yet, nothing on any table is sealed under
   B yet, so there is nothing for an unrolled worker to fail to decrypt.
   This phase exists purely to get B loaded, as a previous key, onto every
   worker in the fleet before step 3 begins.
3. **Confirm phase 1 is complete fleet-wide** before proceeding -- however
   your fleet tracks its own rollout; there is no `admin.workers`-style
   registry query for this the way tenant-secret rotation has. Do not start
   phase 2 against a fleet you cannot confirm has finished phase 1.
4. **Phase 2 -- flip to current.** Roll every worker to
   `--encryption-key-file B --encryption-key-file-previous A`. Because
   every worker already has B loaded (from phase 1) before any of them
   begins sealing new fields with it, a worker that has not yet reached
   phase 2 can still open a B-sealed field -- it is running phase 1's
   flags, current=A/previous=B, and previous is exactly what serves that
   read. This is the guarantee `docs/how-to/use-secrets.md`'s tenant-secret
   rotation gives, applied here by construction rather than by an
   `admin.workers` gate; it is proven at the ring level by
   `engine/payload_key_rotation_test.go`. On a real worker,
   `tests/crash/payload_encryption_rotation_test.go`'s
   `TestPayloadEncryptionKeyRotationWiresIntoARealWorker` proves the single
   hop this step depends on -- a worker holding only A crashes mid-flight,
   and a worker started directly on phase 2's flags (B current, A previous)
   decrypts A's leftover event during replay and finishes the run -- **not**
   the full two-phase sequence above: no worker in that test ever runs
   under phase 1's flags (A current, B previous) at all, so it does not by
   itself demonstrate step 3's fleet-wide-completion requirement.
5. Once every worker reports phase-2 flags, run
   `cleatctl reseal-payloads --encryption-key-file B --from-key-file A`
   to move every remaining A-sealed row onto B. Until this runs, A remains
   load-bearing: a row written before phase 2 began is still sealed under
   it, openable only because A is still in the ring as previous.
6. Once the sweep reports `unreadable: 0` and nothing older than the
   current form, drop `--encryption-key-file-previous` from every worker's
   flags on the next restart. **A test proving this final step** -- two
   independently-configured `PayloadEncryption` values sharing one live
   database, the sweep, and the drop leaving everything readable -- is
   `cmd/cleatctl/reseal_payloads_two_workers_test.go`,
   `TestPayloadKeyRotationAcrossTwoWorkers`.

   Do not destroy a retired key file while any audit row sealed under it is
   still within `domain_retention_days`: archive it. Under
   `--encrypt-sensitive-payloads`, audit-log's `record_event` details are
   sealed into `audit_events.metadata` with the same key ring, and the audit
   chain hashes the ciphertext, so those rows can never be re-sealed:
   `reseal-payloads` does not touch `audit_events`, and its `unreadable: 0`
   says nothing about them. Dropping `--encryption-key-file-previous` from the
   flags is fine; the rows stay in place and the chain still verifies. What
   goes away is `GET /audit/events` opening them, on any worker that holds
   neither the sealing key as current nor as previous. To read such rows
   later, list the archived file in the retired-key manifest (next section),
   which keeps it readable on every worker at once. Before cleat#4843 a worker
   held one previous key, so loading an archived key displaced the one it held
   and two rotations inside `domain_retention_days` left the oldest audit rows
   unreadable on a normally configured fleet. Destroying the key file makes
   the rows permanently unreadable.

## Keep retired keys readable: `--encryption-key-file-retired`

`--encryption-key-file-retired=<manifest>` (cleat#4843) names a file listing
**retired** keys, one `<version> <key-file>` per line:

```
# retired payload keys -- open-only, never seal
3 key-2026-06.b64
4 /etc/cleat/keys/key-2026-09.b64
```

- Blank lines and lines starting with `#` are ignored. Each line has exactly
  two whitespace-separated fields; a key path containing a space is refused.
- A relative key path resolves against **the manifest's own directory**, not
  the working directory, so a manifest and its keys mounted together (one
  Kubernetes Secret, say) need no absolute paths.
- Every retired key is **open-only**: it opens what it sealed, is reported as
  `PayloadFormPreviousKey`, and is never used to seal anything. The current
  key is still the one `--encryption-key-file` names.
- The flag requires `--encryption-key-file`. A manifest listing no keys, a
  malformed line, a non-positive or duplicate version, a version equal to the
  current or `-previous` key's, an unreadable or wrong-length key file, or the
  same key bytes under two versions, stops the worker at start with an error
  naming the manifest line. Unset, the ring is exactly what it was before:
  the current key plus the optional `--encryption-key-file-previous` key.
- A worker may hold any number of retired keys. Every value that opens under
  none of them costs one decryption attempt per key held, on the read path and
  in `reseal-payloads`, so keep the list to the keys that still guard data,
  which is a handful, not hundreds.

**A missing retired key is a read failure, not a rotation.** Rows stay in
place and the chain still verifies, but those rows stop opening
(`GET /audit/events` returns them with `metadata_sealed: true`).

**Which keys must stay listed:**
- every key that sealed a row still inside `domain_retention_days`;
- every key that sealed an audit-log `record_event` row that must stay
  readable. Those are never re-sealed (the chain hashes the ciphertext), so
  for them the decision to drop is a retention decision, not a sweep result.

**When a key X may be dropped.** `cleatctl reseal-payloads` builds a ring of
`--encryption-key-file` plus ONE `--from-key-file`; it does not read the
manifest. So run it once per retired key that may still hold rows in the
generic tables, each with `--from-key-file <that key>`. A run can report a row
`UNREADABLE` (and exit non-zero) because it was sealed under *another* retired
key; that is expected until that key's own run. X may be dropped when (1) the
run for X converted every row it could open, (2) a final run after all the
per-key runs reports `unreadable: 0`, and (3) no audit-log row sealed under X
still needs to be read. Archive the key file anyway; never destroy it.

**Editing the manifest.**
- Replace it atomically: write a new file beside it and rename it over the old
  one. A SIGHUP that reads a manifest truncated at a line boundary applies the
  smaller ring and only warns about the drop.
- The manifest is re-read on every `SIGHUP`, so a retired key with a version
  the ring never held can be added with no restart.
- **The first retired key needs a restart.** The flag itself is fixed for the
  life of the process, so a worker started without `--encryption-key-file-retired`
  never reads a manifest on SIGHUP, and a SIGHUP that moves the previous key out
  of `-previous` would drop it (with a warning). Start the fleet once with the
  flag and a manifest listing at least one key; after that, edits are by SIGHUP.
  For the same reason an empty manifest is refused, and dropping the last
  retired key means unsetting the flag (a restart).
- **Demoting the previous key in one SIGHUP.** A key may not sit both in
  `--encryption-key-file-previous` and in the manifest, so the move is one
  edit of all the files, then one signal (use the `-version-file` forms, since
  flag values cannot change):

  | | current | previous | retired manifest |
  |---|---|---|---|
  | live | 3:B | 2:A | older keys |
  | after one edit + SIGHUP | 4:C | 3:B | older keys + `2 a.b64` |

  Pinned by `TestRetiredKeys_AReloadCanAddARetiredKey/demote_previous_in_one_step`.

**What a reload does with the manifest.** It never silently drops a key the
worker held:
- a manifest or key file it cannot read: the reload is refused, the live ring
  is kept, and an ERROR names the line;
- a key file whose bytes changed under a version the ring holds: refused, ERROR;
- an entry removed on purpose: applied, with a WARN naming the dropped version.

## SIGHUP can now execute the rolling rotation above, with the version flags

Since cleat#2298 (PR 2), every worker that catches `SIGHUP` re-reads
`--encryption-key-file`/`--encryption-key-file-previous` (and, since cleat#4843,
the `--encryption-key-file-retired` manifest) and tries to apply them, alongside the tenant-secrets reload `use-secrets.md` documents. Until
cleat#3203, that reload could **never** actually change which bytes
"current" and "previous" mean: `loadPayloadKeyRing` assigned the fixed
labels "version 2" to whatever `--encryption-key-file` held and "version 1"
to `--encryption-key-file-previous`'s, on every call, regardless of
content -- so a SIGHUP that found either file's content changed was refused
outright (`engine.ReloadableKeyRing.Reload` saw the same label carrying
different bytes and treated it as the operator mistake that check exists to
catch).

**cleat#3203 added `--encryption-key-file-version[-file]` and
`--encryption-key-file-previous-version[-file]`**, read fresh on every
reload exactly the way the key files themselves already were -- the same
file-sourced mechanism `CLEAT_SECRET_MASTER_KEY_VERSION_FILE` already gave
the secrets side. An operator who sets these can now run **both phases of
the Rolling rotation procedure above via SIGHUP instead of a restart**, by
giving each phase's key an unused version number:

1. **Phase 1 -- read-only rollout, via SIGHUP.** Write B to the path
   `--encryption-key-file-previous` names, and give it a version number the
   ring has never held (anything other than 1 and 2, if this worker has
   never set these flags before). Set `--encryption-key-file-previous-version`
   (or its `-file` form) to that number, leave `--encryption-key-file` and
   `--encryption-key-file-version` pointing at A unchanged, and send
   `SIGHUP`. Current stays A; B is now loaded as previous, with no restart.
2. **Confirm phase 1 is complete fleet-wide**, exactly as the restart-based
   procedure requires -- this sequencing requirement is unchanged by
   cleat#3203, only the mechanism for applying each phase is new.
3. **Phase 2 -- flip to current, via SIGHUP.** Swap which file
   `--encryption-key-file` and `--encryption-key-file-previous` name (B
   becomes current, A becomes previous), and swap `--encryption-key-file-
   version`/`--encryption-key-file-previous-version` to match. **This step
   needs no version number the ring has not already seen**: B is already
   at its version from phase 1 and A is already at its own, and
   `engine.ReloadableKeyRing.Reload`'s safety check compares version-to-bytes
   pairs only, never which slot (current/previous) a version occupies -- so
   moving two already-held, unchanged versions between slots can never be
   refused. Measured directly in
   `TestReloadKeyRingsOnSIGHUP_PayloadRotationViaNewVersionNumbersSucceeds`.
4. Steps 5 and 6 of the Rolling rotation procedure (the `reseal-payloads`
   sweep and dropping the previous-key flag) are unchanged -- they are
   about ciphertext on disk and a worker's own flags, neither of which this
   issue touches.

**A SIGHUP sent fleet-wide for a tenant-secrets rotation remains harmless to
a worker's payload key** that is not part of the change: its files and
version flags are untouched, and an untouched configuration reloads as a
clean no-op. **A worker that never adopts the new version flags keeps
today's behavior exactly** -- the zero value of every new flag resolves to
the historical hardcoded 2/1 labels, so a content change under those
defaults is still safely refused, not silently rotated; see
`TestReloadKeyRingsOnSIGHUP_PayloadChangedCurrentKeyIsSafelyRefused`.

## What is not covered, either way

- **An external KMS.** The key is supplied directly, from a file.
- **A plugin's own `Payloads`-sealed value.** One has existed since
  cleat#4550 (audit-log's `record_event` details), and unlike the generic case
  below those rows cannot be re-sealed at all: the operator's obligation is to
  archive the key (step 6) and keep it in the retired-key manifest for as long
  as the rows must stay readable (see "Keep retired keys readable").
  `cleatctl reseal-payloads` rewrites `event_history`'s own encrypted columns
  (`engine.EncryptedEventColumns`) and, since cleat#3241, the six tables
  cleat#2312 added encryption to (`workflow_instances`, `workflow_signals`,
  `workflow_promises`, `workflow_update_requests`, `workflow_schedules`,
  `idempotency_keys`) and, since cleat#4553, the change feed's copy of a run's
  state (`workflow_changes.state`, PostgreSQL) -- see `plugin.Payloads`'s own doc comment. Any other plugin
  storing a long-lived sealed value elsewhere is responsible for its own
  re-seal on rotation, the same way it is responsible for its own storage.
- **PostgreSQL only.** `--encrypt-sensitive-payloads` is refused unless
  `--driver=postgres`; the encrypting write path is Postgres-specific SQL.

## See also

- [`use-secrets.md`](use-secrets.md) -- the tenant-secrets master key, a
  different key with an already-shipped online rotation and an
  `admin.workers` gate this mechanism does not (yet) have.
- `cmd/cleatctl/resealpayloads.go` -- the sweep's own doc comment, for why
  it exists and why it cannot be a numbered migration.
- `engine/encryption.go` -- `PayloadEncryption`, `KeyRing`,
  `PayloadFormPreviousKey`.
- `tests/crash/payload_encryption_rotation_test.go` -- a real-worker crash
  test pinning the CLI wiring: a worker given only
  `--encryption-key-file-previous` refuses to start, and a worker crashed
  mid-flight under key A then restarted under key B with A as previous
  decrypts A's in-flight event and completes the workflow.
- cleat#2311 -- **fixed**: closed `COMPLETED` on 2026-09-25 by #2325, which
  turned a swallowed decrypt failure on replay into an error the worker acts
  on (the run is released for another worker) instead of one the store
  discarded. The "dangerous rather than merely inconvenient" framing above was
  written before that fix; cleat#3090 asks what replaces it.
