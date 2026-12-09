cleat#4843: the worker loads an open-only list of retired payload keys, so sealed rows stay readable across two or more rotations

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/cleat-worker/config.go` (the payload-key flags), `cmd/cleat-worker/setup.go` (the key-ring functions `loadPayloadEncryption` / `loadPayloadKeyRing` and the SIGHUP reload plumbing), `cmd/cleat-worker/main.go` only where a call site must pass the new value, their tests, `docs/how-to/rotate-payload-encryption-key.md`, and one `changelog.d/` fragment. It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. The `cleat-4553-mssql-feed-sweeper-setter` task (run 5f0dc183) names `cmd/cleat-worker/setup.go` too, but only for the change-feed type-assertion wiring near the retention loop (it expects no change): if its pull request is open when you start and touches the key-ring functions or the reload plumbing, stop and say so; edits elsewhere in that file are not a conflict, but say which regions you touched. No migration.**

## Why this task exists

cleat#4843: an availability constraint, not a confidentiality gap. **The owner chose option 2 on 2026-12-09** (relayed by the coordinator): an open-only list of retired keys the worker loads for reads. The issue's option 1 (accept and document, archive keys by hand) was accepted at plan review by reviewer agents only, and a human maintainer has now sent it back to option 2.

1. **A sealed `record_event` `details` is never re-sealed.** The audit chain hashes the ciphertext, so a new ciphertext changes `row_hash` and every later `prev_hash`; `cleatctl reseal-payloads` does not cover `audit_events` (READ the issue's facts (a), and audit-log's `record_event` sealing).
2. **A worker holds the current key plus at most one previous key.** `loadPayloadKeyRing` (`cmd/cleat-worker/setup.go:2242`) reads one `--encryption-key-file-previous`; loading a third key displaces one of the two (issue fact (c)). Two rotations inside `domain_retention_days` therefore leave the oldest sealed audit rows unreadable on a normally configured fleet (fact (d)).
3. **The engine is already general.** `engine.NewKeyRing` (`engine/keyring.go:31`) accepts any number of previous keys and validates them; the worker's flag surface is the only limit. `engine.PayloadEncryption` opens with them and classifies a value they open as `PayloadFormPreviousKey` (`engine/encryption.go:414-420`, `:493`).

**READ at your head, and quote what you find:** every line above; the flags at `cmd/cleat-worker/config.go:425-426` and `:442-445`; `loadPayloadEncryption` / `loadPayloadKeyRing` (`cmd/cleat-worker/setup.go:2163-2290`) and the SIGHUP reload path (`setup.go:2790-2813` and `reloadKeyRingsOnSIGHUP`); `engine.NewKeyRing` and `Key`; `NewPayloadEncryptionWithRing` (`engine/encryption.go:345`) and `OpenAndClassify`'s previous-key form; `docs/how-to/rotate-payload-encryption-key.md` (the rolling-rotation phases and step 6); and how audit-log seals `record_event` details (cleat#4550).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4843` on a line of its own, whose body says "Closes nothing."**

1. **The design decision, stated and justified in the PR:** how the retired list is named — for example a repeatable `--encryption-key-file-retired=<path>` paired with `--encryption-key-file-retired-version=<n>`, or one file listing path/version pairs. Decide, and say why your shape is less error-prone to configure and to reload. **`--encryption-key-file`, `--encryption-key-file-previous` and both version flags keep their current meaning and defaults; unset everything means today's behaviour, and you state exactly what that is.**
2. **The list is open-only.** Every retired key is a ring *previous* key: it can open what it sealed, and it is **never** used to seal anything new. A test pins that the current version is still the one `--encryption-key-file` names after retired keys load, and that a seal made with the ring carries the current key.
3. **Validation fails closed at start with a named error:** wrong key length, non-positive or duplicate version, the same key bytes under two versions, a retired version equal to the current or previous version, an unreadable file. `engine.NewKeyRing` already refuses most of these — say which checks the loader adds and why.
4. **SIGHUP reload carries the retired list** (read `reloadKeyRingsOnSIGHUP` and its tests first, including `a_sighup_reload_test.go` and `payload_encryption_flags_test.go`). State and pin what a reload does when a retired key file disappears or changes: a reload must not silently drop keys the worker held without saying so.
5. **Reads:** a value sealed under a fully-retired key opens through the worker's payload path and is classified `PayloadFormPreviousKey` (so a sweep still knows to convert it, while audit rows simply stay readable). Test the engine boundary the plugin uses (`NewPayloadEncryptionWithRing` + `OpenAndClassify`); if audit-log has a plugin-level open path reachable without a database, test that too — otherwise say so.
6. **Docs:** `docs/how-to/rotate-payload-encryption-key.md` gains the procedure: which keys must stay in the retired list (everything still sealing rows inside `domain_retention_days`, and audit rows for as long as they must stay readable — they are never re-sealed), when a key may be dropped, and the warning that a missing retired key is a read failure, not a rotation. The new flags' help text says the same in one line each.
7. **Mutants, each shown red with its test name:** (a) load a retired key as the current key → the sealing test reddens; (b) drop the retired list on SIGHUP reload → the reload test reddens; (c) accept two entries with one version → the validation test reddens.
8. **One `changelog.d/` fragment** (`feat:`), naming the flag(s).

**Not for this task:** re-sealing audit rows or changing the chain format (option 3); any migration; the tenant-secrets master key (`CLEAT_SECRET_MASTER_KEY` / `SecretKeyRingFromEnv`); rotation automation; anything in clew.

## Acceptance

- The retired list loads read-only, validates and fails closed, survives SIGHUP, and never seals; a value sealed under a retired key opens and classifies as previous-key; each mutant is shown red and attributed to its test; unset flags behave exactly as today.
- The touched packages build and vet, and every test you ran is named with its output; `gofmt -l` is empty for the touched files; the tree-scanning guards are run and their output quoted, or named UNMEASURED.
- This task adds no database test; if one becomes necessary, PostgreSQL only locally, say so, and the per-dialect + `scripts/skip-ledger.d/` rule then applies.
- The body labels every claim READ / MEASURED / UNMEASURED, names the flag surface, and states that no real credential, key or sealed value appears in the PR.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
