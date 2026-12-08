cleat#4550: audit `details` are cleartext under payload encryption — measure every `audit_events` writer/reader, then seal them under the key ring or land the documented limitation

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `plugins/auditlog/` (the `record_event` host function and its insert/migration if the seal needs one), the sealing helper it would call (`engine/encryption.go` or the sanctioned accessor), `cmd/cleatctl/audit*` and the audit query route if a reader must decrypt, `docs/explanation/security-model.md` and the audit-log documentation, their tests, and one `changelog.d/` fragment if a behaviour change ships. It must not run beside another task or pull request that changes `plugins/auditlog/` or the sealing path: if you find one open when you start, stop and say so. No migration unless the chosen shape needs a column — say so before writing one.**

## Why this task exists

cleat#4550 (MEASURED on `release/v0.6.0` at `70e51029`, the prior-auth app, a HIPAA-covered use case): with `--encrypt-sensitive-payloads`, a run's input, result and query state are ciphertext — but whatever a workflow passes as `details` to `audit-log.record_event` is **stored and hashed in the clear** as `audit_events.metadata` (`plugins/auditlog/host_functions.go:83,:203`); the plugin has no encryption path. A denial's free-text reason was readable in `metadata->'data'` while the same reason was ciphertext in the run's query state.

**Read at your head, and quote what you find:** `plugins/auditlog/host_functions.go` (the `recordEvent` path and exactly what is stored and hashed); the plugin's insert and migration files and the `/audit/events` reader (`cmd/cleatctl/audit*`, the route); the encryption design — `engine/encryption.go`, `docs/explanation/security-model.md`, `docs/how-to/rotate-payload-encryption-key.md`; the design tension recorded in `docs/design/attested-actor.md` §7 (a plugin reading encrypted history "would need the tenant cipher or a public plugin lookup guarded by `plugin/environment_doc_drift_test.go`"); cleat#4543 (record_event semantics) and cleat#3776 (searching sealed state) for what must NOT change here.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4550` on a line of its own, whose body says "Closes nothing."**

**What to build:**
1. **Measure the blast radius first, and put it in the plan:** every writer and reader of `audit_events` — the plugin's insert, `cleatctl audit`, `checkdb`, `droptenant`, the audit query route, the migrations, tenant drop — each with file:line, and which of them are under encryption. Say what the seal would touch that the list does not show.
2. **Choose a shape and say why, then implement it:**
   - **(1) Seal `metadata` under the payload key ring when encryption is on, hash the ciphertext** — the issue's recommendation. The plugin must reach the tenant cipher **without a new unsafe path**: find the sanctioned accessor (or the guarded plugin lookup the design names) and say what guards it; the chain must still verify and an authorized reader must still read.
   - **(2) A `sensitive` part of `details`** — needs an ABI change; if that is the only correct shape, say so and do not build it here (file the follow-up).
   - **(3) The documented limitation** — the minimum that must land in every outcome: the encryption docs state exactly what `record_event` details are and are not covered, so an app knows to keep PHI out of them.
3. **Tests:** with encryption on, a `record_event` detail is either ciphertext at rest and readable through the authorized route (shape 1), or the documented limitation is asserted as the shipped behaviour (shape 3); the audit chain still verifies in both; a mutant that stores plaintext where the code claims to seal turns the test red (shape 1) or a mutant that changes the documented behaviour turns the doc test red (shape 3).
4. **One `changelog.d/` fragment** (`fixed:` for shape 1, `changed:`/none for shape 3 — say which).

**Not for this task:** `record_event`'s actor semantics (#4543), searching sealed state (#3776), a redesign of the audit log, any migration unless the chosen shape needs a column (state it before writing one), the run payload/query-state path (unchanged).

## Acceptance

- The blast-radius list is in the plan and the PR, with file:line.
- A shape is chosen and justified against the cipher-access constraint; the docs state truthfully what ships.
- The chain still verifies with encryption on; the tests and the mutant are shown; the reader (if shape 1) decrypts under the authorized path.
- `gofmt`, `go vet`, the touched packages' tests, the plugin's and per-dialect tests with skip-ledger fragments, the guards.

CONTRACT.md is binding and wins where this file and it disagree.
