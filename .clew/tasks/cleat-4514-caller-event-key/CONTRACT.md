# Contract: cleat-4514-caller-event-key: the opaque `caller` key on `update_received` and `signal_received` (items 1 to 3 of the parent)

**Parent:** cleat-4514-s0-s1-record-the-caller

Read `docs/design/attested-actor.md` in full first: section 1's question table, rows 1 and 8. Read the parent's TASK.md items 1 to 3, which this child implements verbatim. Estimate: about 90 minutes (planner's judgement, UNMEASURED).

## What this child delivers (the interface later children consume)

- `EventRecord.Caller json.RawMessage` with tag `json:"caller,omitempty"`, in `engine/types.go` beside `UpdateInterruptsWait`. Its doc comment states the convention in the past tense: the key is in the checksum payload only when set, and the value is an OPAQUE JSON document. The writer for 0.7.0 puts `{"sub":"<subject>"}` there, but the engine never decodes the document: design row 8 requires that a later `obo` or claim in the same value verifies without a second read-side release. `len(Caller) == 0` means "no caller".
- `engine/store_events.go`: `eventRecordToPayload` (about :379) writes `"caller"` only when `len(rec.Caller) > 0`. The decode (about :905) restores it **as raw bytes** (`json.RawMessage`, never via `map[string]any` or a struct, since a re-marshal reorders keys and changes the checksum). READ how the payload map is built and decoded, and keep the bytes exactly as written. If `encoding/json` compacts a `RawMessage` on marshal, say so (MEASURED) and make sure the checksum is computed over the same bytes the read path recomputes from.
- `engine/compaction.go`: a new field on the compacted struct (about :271). Its short JSON key must not collide with an existing one: READ all the tags, and `cl` is suggested. Copy it in the extract for **both** `EventTypeSignalReceived` (about :654) and `EventTypeUpdateReceived` (about :736), in expand (about :743), and in collapse (about :965). Without the signal-side copy, a delivery's caller is dropped silently.
- `engine/events.go` (item 2): READ at 307cec13 showed `EventRecordFromEvent`/`EventFromRecord` (and `EventsFromRecords`/`RecordsFromEvents`) with no non-test caller outside `engine/events.go` except `store_admin.go:214`, which builds an `AdminActionEvent` only. Re-run `grep -rn 'EventFromRecord\|EventRecordFromEvent\|EventsFromRecords\|RecordsFromEvents' --include='*.go' . | grep -v _test.go` at your head. If no persisted or replayed path passes a `signal_received`/`update_received` through the typed form, add nothing and quote the grep in the PR. If one does, carry the field and add a round-trip test (mutant: omit it, red).
- No signal or update record site is changed here: `engine/updater.go` and `engine/signaller.go` belong to `cleat-4514-caller-poll-and-handlers`. Tests construct `EventRecord`s with `Caller` set directly.

## Tests (each falsified with the stated mutant; never cut)

1. **(a) Only when set.** An event with no caller has exactly the checksum it had before this change. Pin it with a golden value computed on pristine `develop` BEFORE any edit, for one `update_received` and one `signal_received`; say the commit and the command. Keep the existing checksum tests green. Mutant: always write `"caller": null` → red.
2. **(b) It survives the store and compaction, for BOTH event types**, modelled on `TestTheMarkerIsInTheChecksumOnlyWhenSetAndSurvivesTheStoreAndCompaction` (`engine/an_update_that_arrives_in_a_wait_is_delivered_test.go` about :375). Mutants, each red: drop the key from expand (red on verification); drop it from collapse; leave it out of the checksum payload, so a tampered caller verifies.
3. **(c) Opaque.** `{"sub":"x","future":1}` is stored, read, compacted and verified with the extra key intact and in its original order. Mutant: decode into a struct and re-marshal → red.
4. **Replay safety (item 3).** A mixed history (events from before this change, events with a caller, and a compaction across both) replays identically: the same values reach the guest, and nothing re-verifies differently. Mutant: compute the checksum with the key always present → red.
5. **Old worker (item 3, cuttable).** Add a known-positive showing that an event whose stored payload carries a key the verifier does not model fails verification, if that is cheap. Otherwise label it UNMEASURED and say what would measure it. The maintainer waived this case.

If (b) uses a real store, it is dialect-gated: follow the dialect rule and ledger it.

## Files

`engine/types.go`, `engine/store_events.go`, `engine/compaction.go`, `engine/events.go` (only if item 2's READ requires it), new `engine/*caller*_test.go` test files of this child's own naming (prefix them `event_caller_` so siblings cannot collide), and `scripts/skip-ledger.d/` fragments for this child's tests.

## Coupling

- `cleat-4514-caller-store-interface`: LOOSE. No shared file or type. Both carry the same bytes (`engine.Caller.Document()`) as `json.RawMessage`, and `cleat-4514-caller-poll-and-handlers` joins the two. The pair runs side by side because their `## Files` are disjoint.
- `cleat-4514-caller-postgres-store`, `cleat-4514-caller-mysql-store`, `cleat-4514-caller-mssql-store`: LOOSE. Disjoint files. If this child needs PostgreSQL it may want a container at the same time as the postgres child; follow the container rule (wait if more than one other is up).
- `cleat-4514-caller-poll-and-handlers`: MEDIUM. It consumes `EventRecord.Caller` and its write, decode and compaction behaviour.

## Cut order (if the 180-minute limit nears)

Item 2's typed-event work, if no path exists (then quote the grep), then test 5 (mark it UNMEASURED). Never cut tests 1 to 4.

## Rules every child of this DAG inherits (from the parent's CONTRACT.md, binding)

- **Base and target:** current `develop`; ONE PR to `develop`, created READY, with `Refs #4514` on a line of its own and the words "Closes nothing." in the body. Never write a negated closing reference. Use `Closes #N` / `Refs #N`, never `cleat#N`. The branch is `feature/<this child's id>` and nothing else.
- **Every claim about behaviour**, in the PR body, a doc or a code comment, carries READ (read at a named place), MEASURED (command and output in the PR body) or UNMEASURED (say what would measure it). Never upgrade a status that the design (`docs/design/attested-actor.md`) or another PR gave a claim.
- **Every new test is falsified:** apply the stated mutant, run only that test with `-run` and `-timeout 2m`, see it go red FOR THE STATED REASON (not a compile error), restore, verify the restore by content (`git diff` against the commit), re-run green. The PR body lists each mutant, the red test name, why that test went red, and the green re-run. A mutant that no test turns red is reported as a finding.
- **Dialect rule:** every test over `registeredBackends` or one dialect is run once with ONLY the PostgreSQL DSN set, and its skip NAMES are read. Each test that can skip gets a `scripts/skip-ledger.d/` fragment in the same commit (READ that directory's README and one existing fragment for the shape). MySQL and SQL Server halves are UNMEASURED LOCALLY and measured by the PR's CI jobs: say so per test, and do not report done until those jobs have run on your head and you have read the result.
- **Containers:** at most ONE PostgreSQL container, named `cleat-<this child's id>-<random>`, on an ephemeral host port (`-p 127.0.0.1::5432`), removed with `docker rm -f -v` on every exit path. Do not start it if `docker ps` already shows more than one other database container (wait and say so), if `/Users/Shared/localssd/rcownie/DISK-LOW` exists, or if `df -k /System/Volumes/Data` shows under 55 GiB free. If it falls under 50 GiB, remove the container and stop. No MySQL or SQL Server container. The PR body names every container created and confirms each is gone.
- **Shared machine:** never `go clean -cache/-modcache`, never prune, never touch a container you did not create (`ws-cleat-*`, `ws1-*`, `wt*`, `clew-*`). Kill only processes you started, by PID. Run `make wasmtime-archive` once in your worktree before any `go` command. Quote globs (`--include='*.go'`). zsh is interactive and scripts run under bash.
- **Guards before the first push** (a guard not run is UNMEASURED in the body): `gofmt -l`, `go vet` on every package touched, `scripts/check-skips.sh`, the doc-comment guard (`scripts/check-doc-comment-reattachment.py`), `scripts/check-doc-consistency.sh`, and the whole-package tests (no DSN) of every package touched. Check package-level fail events too, as CLAUDE.md "Is this result real?" describes. Migration children also run `scripts/check_migration_numbers.py`, `scripts/check-migration-versions.sh` and `scripts/check-postgres-migration-citations.py`.
- **Changelog:** only `cleat-4514-caller-poll-and-handlers` adds the `changelog.d/` fragment. Every other child puts `no-changelog: part of #4514; the user-visible change and its fragment land with the poll-and-handlers PR` on a line of its own in its PR body. Never edit `CHANGELOG.md`.
- **Public wording** (CLAUDE.md rule 4); commit trailers as CLAUDE.md names them, contiguous and last. Quote peak memory of any `go test`/build (`/usr/bin/time -l`) or say "not measured".
- **The PR body carries:** the mutant list, every command with its Go version and result line, the per-claim statuses, a "Deviations" section (or "none"), a "Not done" section, and the containers statement.
- **Serial hold:** before starting, run `gh pr list --state open` and check that no PR outside this DAG changes a file in your `## Files`. If one does, stop and say so in your result. Siblings in this DAG own disjoint files (see `## Coupling`).
- **Not for any child:** `ABI.md`, `LANGUAGE_SUPPORT.md`, `tiers.yaml`, any SDK, the envelope or accessors (S2), any `obo`/token/key-scope change, `plugins/` (including `plugins/auditlog/` and `record_event`'s `actor`), the caller on start or cancel, the idempotency-key caller column (design row 6), `auth/` (read only), `.github/workflows/`, `go.mod`/`go.sum`, `engine/store_change_feed*.go`, `cmd/cleat-worker/changes_route.go`, and the in-memory test stores beyond what a compile error forces.
- **Review phases** read and think: they start no container and run nothing (parent CONTRACT.md, "Review phases").
- **Time:** the implementation phase has a hard limit of 180 minutes. Use this child's own cut order, and never cut a test this contract does not mark cuttable.
