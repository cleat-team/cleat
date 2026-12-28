# CONTRACT: cleat-3552-s5-5-restore-schedules: `RestoreSchedules`

**Parent:** cleat-3552-s5-drain-helpers

## Scope

This child implements `func (p *Provisioner) RestoreSchedules(ctx, tenantID string, inc int64, ks KeyStore, base *Client, saved []ScheduleRef) (RestoreResult, error)`, exactly as design 1105–1115 and back-out steps 5–6 describe (design 2822–2876). The exported function is a thin wrapper over an unexported core, `rsRestore(ctx, tenantID, inc, ks, base, saved, lastDrop *Authorization) (RestoreResult, DropResult, error)`. The wrapper passes `lastDrop == nil` and drops the `DropResult`. Child 6 calls the core with the record's `LastDrop`, so back-out's single `drop-plan` read after an `incarnation_moved` goes through `droppedResult` with `LastDrop` and is not a second read (design 2826–2827: "either way one `drop-plan` read, then `droppedResult`").

**Per call:**
- `inc <= 0` with `saved` non-empty → `ErrInvalidDrainOptions`, nothing sent. With `saved` empty, nothing is sent and the result is empty.
- Every write is the guarded `set-enabled-guarded` enable (core or plugin) and carries `inc`.
- The key loaded at the start of each call, and every key a `401` reload yields, must resolve to `inc` before its first write. Child 1's key probe reads it from `X-Cleat-Tenant-Incarnation`.
- No caller-supplied refs beyond `saved` (TASK.md item 1).
- It never sends `/enable`, `/disable` or a plugin non-guarded write, including on a tail miss.

**Per reply.** This child applies child 1's refusal classifier and resolver. It owns no copy of either. The answer to "stop or continue" is fixed here (review round 1):

| reply to one enable | that entry | rest of `saved` | error |
|---|---|---|---|
| guarded `200` | `Enabled` | continue | |
| guarded `404` | `Missing` | continue | (nil if nothing else) |
| **guarded `501 incarnation_lock_unavailable`** | **`Unproven`** | **continue**: one enable per saved ref, "all of them, without stopping at the first `501`" (design 2857–2858). This overrides the general rule's "stop" at design:890 for restores. The PR cites both. | non-nil |
| guarded `409 incarnation_moved`, or a key resolving to another incarnation | none | **stop**, zero writes after it | child 1's resolver, one `drop-plan` read: `404` → `ErrTenantNotFound` (with `lastDrop`, `droppedResult`'s outcome), another incarnation → `ErrTenantReplaced`, **`inc` itself → `ErrIncarnationConflict`**, **legacy → `*ErrDrainUnsupported{LegacyPlans: 1}`**, transport → that error |
| guarded `403 incarnation_unauthenticated` | none | **stop**, nothing more sent, no read (design:891-892) | `*ErrDrainUnsupported{LegacyPlans: 1}` |
| a reply without `guarded` (older worker), an ambiguous reply or transport error, a `5xx`, or another `403` | none (unsettled) | continue: an enable is idempotent and the rest may settle | non-nil |
| definitive `401` (the reload rule) | none | stop | the existing **`*TenantKeyLostError{KeyIDs}`** (`provisioner_handshake.go:32-41`; `errors.Is(err, ErrTenantKeyLost)`), not retried |

`Unproven` holds **only** entries answered with a guarded `501`. An entry left unsent by a stop is in no list. The error is nil only when every entry is `Enabled` or `Missing`. The non-nil error for unsettled entries is this child's choice (not a new exported sentinel), and it says how many entries were unsettled. **Child 6 decides from `len(Unproven)` and the error's identity** (the stop errors above are matched with `errors.Is`/`errors.As`), never by parsing text.

## Tests (child 2's fake and clock)

Each test is named with its label:
- **(o5).** A deleted saved entry → `Missing`, `nil` error (design:3765).
- **`inc <= 0`**, with and without saved entries.
- **`501` continue.** Two saved refs, both answered guarded `501` → **exactly 2** enables, `Unproven` holds both, error non-nil. This is the restore-level half of the S5e entry's (o9) *back-out, `501`* (design 3514–3518).
- **`501` then `200`.** `Unproven` has the first and `Enabled` the second.
- **`403` stop.** Two refs; the first answered guarded `403 incarnation_unauthenticated` → **exactly 1** enable, zero `drop-plan` reads, `*ErrDrainUnsupported{LegacyPlans: 1}`.
- **Conflict.** `409 incarnation_moved` while `drop-plan` still names `inc` → `ErrIncarnationConflict`, exactly one `drop-plan` read, zero writes after it.
- **Legacy.** `409 incarnation_moved` and a legacy `drop-plan` → `*ErrDrainUnsupported{LegacyPlans: 1}`, zero writes after it.
- **Key lost.** A definitive `401` → `*TenantKeyLostError` whose `KeyIDs` are the `KeyStore` record's.
- **Guarded `501`** alone → `Unproven`.
- **(o10)'s *published key* legs at this function's level** (design 3905–3917). Known-positive: a restore client built from `ks.Load` with no check, sending `/enable`, turns `I2`'s schedule enabled.
  - *Before pass 1:* the loaded key resolves to `I2` → `ErrTenantReplaced`, **zero** requests authenticated with `I2`'s key.
  - *Mid-pass:* after the first enable a `401`, and the reload yields `I2`'s key → same result, zero `I2` writes.
- **Held after authentication** (design 3918–3924). The first write resolves to `I1` and is held across a reuse → `409 incarnation_moved` with `guarded` → one `drop-plan` read → `ErrTenantReplaced`. No further schedule request; `I2` untouched.
- **Older worker** (design 3925–3927). Both guarded paths answer the unguarded `404` → unsettled, error non-nil, zero `/enable`, `/disable` or `PUT`.
- **Core with `lastDrop`.** `rsRestore` called with a non-nil `lastDrop` on an `incarnation_moved` whose read is `404` resends `LastDrop` once and returns `DropResult{AlreadyDropped}`. It makes one `drop-plan` read, not two.

In every leg, `I2`'s schedules stay disabled at every tick. *Between passes* needs `BackOutDrain`, so child 6 runs it.

## Mutations

| Mutation | Leg that goes red |
|---|---|
| Return a non-nil error for a `404` entry | (o5) |
| Skip the key check at a call's start | *before pass 1* |
| Skip the key check after a `401` reload | *mid-pass* |
| Send `/enable` | *held* |
| Fall back to the unguarded route on a tail miss | *older worker* |
| **Stop at the first `501`** | `501` continue: 1 enable, not 2 |
| **Continue after a `403 incarnation_unauthenticated`** | `403` stop: 2 enables, not 1 |
| **Resolve `inc` itself as `ErrTenantReplaced`** | conflict leg |
| Return a bare `ErrTenantKeyLost` without `KeyIDs` | key-lost leg |

## Files

- `cleat/backendkit/restore_schedules.go` (new; named in the PR, as the parent allows).
- Tests: `cleat/backendkit/a_restore_schedules_*_test.go` (new).
- Optional: `cleat/backendkit/drain_fake_rs_test.go`.
- `scripts/deadcode-baseline.txt`: remove only the child-1 lines the script reports stale at the rebased head, per the common rule.

`rsRestore` has a non-test caller (the exported wrapper), so it needs no baseline line. Unexported prefix: `rs`.

## Coupling

- cleat-3552-s5-1-drain-wire, cleat-3552-s5-2-drain-fake-worker: TIGHT (consumed; edges).
- cleat-3552-s5-3-drain-tenant, cleat-3552-s5-4-drop-drained: TIGHT (shared file, no edge). Same package, distinct prefixes, and each calls child 1's shared rules. The only shared file is `scripts/deadcode-baseline.txt`, where each removes different stale lines; a rebase conflict is resolved by keeping both deletions. Child 2's fake is also shared, under its bug-fix rule. **Why TIGHT with no edge:** the shared files carry only deletions of distinct lines (the baseline) or minimal fake bug-fixes; no type, table or behaviour passes between them, every shared rule lives in child 1, and a rebase conflict on the baseline is resolved mechanically by keeping both deletions, so an edge would only lengthen the critical path.
- cleat-3552-s5-6-back-out-drain: TIGHT. Child 6 consumes `RestoreSchedules` and `rsRestore`, the table above and `Unproven`'s meaning (edge).

## Common rules (every S5 child; same text in each contract)

- **Spec.** `docs/design/tenant-provisioning-api.md` as on `origin/develop` at `e229a0c24` (READ): Q5 640–3003 — step −1 774, step 0 807, step 1 895–2386 (the helper API block 1026–1140; rules 1–2 and authoritative listings inside it), phase A 2387, phase B 2416, step 5 2496, the stall rule 2558, `ErrDrainUnsupported` defined once at 2581, per-row rules 2621, back-out 2731–2930; the S5 entry 3662–4108 (every case and mutation named below is quoted from there); D-G/D-H/D-I/D-J 3143–3146. **The design's names are the contract.** Wire shapes (bodies, reply codes, details, the `guarded` flag, headers) come from the **merged server code** — `cmd/cleat-worker/routes_workflows.go:117` (`cancel-guarded`), `cmd/cleat-worker/routes_core.go:325` (core `set-enabled-guarded`), `:771-776` and `api_admin_suspend.go`/`api_admin_drop.go`/`wire_core.go` (drained routes), `plugins/scheduler/routes.go:30`, `:155`, `:455` (plugin guarded route and the listing header), `docs/operations/admin-api.md:813-930` (the drained-route refusal order and `cancel-guarded`) — not from design prose. Where the two disagree, follow the code and record it under Deviations in the PR.
- **Module.** `cleat/backendkit` is its own Go module (`cleat/backendkit/go.mod`); build, vet and test from that directory. Root `go build ./...` does not cover it (CLAUDE.md, "`go build ./...` and `go vet ./...` cover ONE MODULE"). Run `make wasmtime-archive` once per worktree (CLAUDE.md rule 8). No `go.mod` change.
- **No database.** Every test is in-process (`package backendkit`, `net/http/httptest`, the fake worker). No DSN, no container, no `scripts/skip-ledger.d/` fragment; a test that opens a database is outside this contract. The PR body says "containers created: none".
- **Never an unguarded write.** No helper sends `POST /api/workflows/{id}/cancel`, `/api/schedules/{name}/enable|disable`, any plugin non-guarded schedule write, plain `/suspend`, plain `/resume`, or the plain `DELETE`. Every case test asserts the fake's unguarded-write counter for helper-originated requests is **0** (TASK.md item 3).
- **One package, parallel siblings.** Children run in parallel in one Go package, so package-level names can collide. Each child names its new unexported identifiers and test files with its own prefix (below) and touches only the files in its `## Files`.
- **U1000 and `scripts/deadcode-baseline.txt` (corrected in review round 1).** `scripts/check-test-only-code.sh` runs staticcheck `-checks=U1000 -tests=false` over every module, `cleat/backendkit` included (`:135-145`, `:217-221`, READ). It fails in **both** directions: on a new unexported non-test symbol whose only callers are tests (`:508-519`), and, since cleat#1746, on any baseline line the scan no longer reports (`stale_entries` `:314-324`, the exit at `:523-540`; CI runs it on every PR, `.github/workflows/ci.yml:1427-1428`, READ). The header comment at `:32-34` ("Removing an entry ... never fails") is true only of removing the line; wiring the code up while leaving its line fails. Child 1 corrects that comment. The rule: child 1 adds one line per shared unexported helper that has no non-test caller in child 1. **Each of children 3, 4, 5 and 6, after rebasing on `origin/develop`, runs `bash scripts/check-test-only-code.sh` and deletes exactly the lines it prints as stale, by hand.** Do not use `--update`: it would also grant any new test-only symbol of the child's own, and from a stale base it puts back lines a sibling removed (the script's own message, `:536-539`). A line a sibling already removed is gone after the rebase. Two siblings deleting different lines of the file can conflict at rebase; resolve by keeping both deletions. No child 3–6 adds a line. Child 6 removes whatever child-1 lines remain. Which child is *expected* to make each line stale is listed in child 1's PR. The actual merge order decides, and the rule above covers any order.
- **The split is a deviation, restated on every PR.** TASK.md asks for one PR; the parent `cleat-3552-s5-drain-helpers` was split into six (this is one of them). Each PR's Deviations section says so in one sentence and names the other five children.
- **Availability on every exported symbol.** Each exported function, type or error a child adds carries in its doc comment the sentence "The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552)." A release cut between children then still ships the condition, before child 6's release note lands.
- **Verification**, each with its result line in the PR body: from `cleat/backendkit`, `go build ./... && go vet ./...`; `go test ./... -count=1 -json > $TMPDIR/t.json`, then the three checks of CLAUDE.md "Is this result real?" (test fails 0, package fails 0, skip NAMES printed — none dialect-gated); the child's own tests again with `-race -count=5`; `gofmt -l` on touched files (empty); `bash scripts/check-test-only-code.sh`; `bash scripts/check-doc-consistency.sh`; `python3 scripts/check-changelog-fragments.py` if it runs locally. `go test -list` the child's pattern and paste the test names it selects (a `-run` that matches nothing exits 0).
- **Mutations (CLAUDE.md rule 6).** Every mutation named in this contract, and one per new guard the author adds: apply, see the named test go red **for the stated reason** (not a compile error — read the unfiltered tail), restore, check the restore by content (`git diff` against the commit), rerun green. The PR body gives per mutation: what changed, which test went red, the failing line, why that test. A mutation no test turns red is reported as a finding, not a pass.
- **Labels.** Every claim in the PR body is MEASURED (ran it), READ (from code), or UNMEASURED (with what would measure it).
- **PR.** One PR, READY, branch `feature/<child id>` (for example `feature/cleat-3552-s5-1-drain-wire`); body sections Summary, Verification, Deviations (or "none"), Not done, Containers created (none); `Refs #3552` and `Refs #5143` on their own lines; `Closes nothing.`; children 1, 3, 4 and 5 carry `no-changelog: part of the S5 drain helpers (cleat#3552); child cleat-3552-s5-6-back-out-drain adds the one fragment, changelog.d/5143-s5-drain-helpers.md` on its own line; child 2 is test-only and needs neither (CLAUDE.md "Rules every PR follows" item 2). Public-repo wording. Every `file:line` cite exists at the pushed head. Commits signed off by hand (this clone has no hooks), trailers contiguous and last. Merge by the agent after `mergeStateStatus` reads `CLEAN` on two consecutive samples; never merge on red; never re-run a failing job without reading its log.
