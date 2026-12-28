# CONTRACT: cleat-3552-s5-1-drain-wire: the S5 types, sentinels, guarded wire calls, and the shared drain rules

**Parent:** cleat-3552-s5-drain-helpers

## Scope

The foundation every other S5 child builds on. It holds the design's exported types and errors, the guarded wire calls and the reply classifiers. It also holds **the one implementation of each rule more than one helper applies**: the key check, `droppedResult`, the stall rule with its six counted causes, the `Authorization` builder, and the guarded-write refusal rule. It does **not** include `DrainTenant`, `DropTenantDrained`, `RestoreSchedules` or `BackOutDrain` (children 3–6). Children 3, 4, 5 and 6 **call** these rules and never write their own copy (review round 1). It also adds the test-only **in-memory drain record**, which implements `Checkpoint`, `Flip` and `Finish` atomically and which every case test uses.

## Deliverables

1. **Types and options** (`drain_record.go`), exactly as design 1026–1138: `DrainOptions` (`DrainID`, `Checkpoint`, `StallAfter`, `AttemptTimeout`, `SuspendDeadline`, `ClockStepBackBound`, `ClockOnly`), `Authorization`, `DrainRecord`, `ScheduleRef`, `ScheduleAck`, `ScheduleGen`, `RestoreResult`, `BackOutOptions`, `ResumeReport`, `BackOutResult`, `DropResult`, **`RunRef{ID, Status, DefName string}`** (design:2572-2573; `grep -n "type RunRef" cleat/backendkit/*.go` → nothing at `e229a0c24`, MEASURED), and **`AuditHeads{Audit, Domain *AuditChainHead}`**. The design names `AuditHeads` (`:1137`) but defines it nowhere, so this contract fixes its shape. `Audit` is decoded from the reply's `audit_chain` and `Domain` from `audit_domain_chain`, the existing `DropTenantReply` fields (`tenant_lifecycle.go:98-99`), reusing `AuditChainHead` (`:73`). Either may be nil when the worker sent `null`. `DropResult.Heads` is non-nil exactly when a `drop-drained` reply (a `200`, `already_dropped` included) was decoded. It is nil on every path that decoded none ("none could be read", design:1137): a replaced tenant, "not ours", or an error. Defaults are applied by one unexported function: `StallAfter` 15 min (design:2560, itself an UNMEASURED choice), `AttemptTimeout` 30 min (design:1057), `SuspendDeadline` 2 min (design:1058), `ClockStepBackBound` 30 s (design:1060), `UnresolvedReports` 3 (design:1123). `Authorization.Wait = SuspendDeadline + 2*ClockStepBackBound` (design:1072). An empty `DrainID` or a nil `Checkpoint` → `ErrInvalidDrainOptions` (design:1097-1098).
2. **Errors** (`drain_record.go`): `ErrDrainAbandoned`, `ErrTenantReplaced`, `ErrDrainUnbound`, `ErrIncarnationConflict`, `ErrDrainForbidden`, `ErrInvalidDrainOptions` (design 1087–1134; `ErrInvalidDrainOptions` is named at 1029 and 1098). `DrainKeyLostError{Incarnation, KeyIDs}` unwraps to the existing `ErrTenantKeyLost` (`provisioner_handshake.go:22`). Its `KeyIDs` are copied from the `*TenantKeyLostError` the key path returns (`provisioner_handshake.go:32-41`). `ErrDrainBlocked{Phase, Unsettled, Visible, Internal, NewRuns, Runs []RunRef, Incarnation}` (design:2570-2577) and `ErrDrainUnsupported{ErrDrainBlocked; Unguarded, NoFence, LegacyPlans, GateRefusals, LockUnavailable, UnguardedListings}` (design:2581-2583) each get `Error()` and `errors.As` support. Also `ErrBackOutUnsupported{Phase, Reports, Unproven}` (design:1132). Sentinels for the server's details use these names: `ErrTenantIDDropped` (`tenant_id_dropped`), `ErrNotSuspended` (`not_suspended`), `ErrUnsettledRuns` (`unsettled_runs`). Reuse the existing `ErrTenantNotFound` (`audit_expectation.go:24`) and `ErrRecoveryInProgress` (`provisioner_handshake.go:26`).
3. **Guarded wire calls** (`drain_routes.go`). Each returns the decoded reply with its `guarded` flag, status and detail, and none retries.
   - `(*Client).CancelGuarded(ctx, id, CancelGuardedOptions{Preemptive, Incarnation})` sends the body `{"preemptive":true,"incarnation":I}`. It sits beside `CancelWorkflow` and does not change it (`client.go:688`, `:702`). The design's own `client.go:684-701` cite at design:2397-2401 is stale.
   - `(*Provisioner).SuspendTenantDrained` is the fenced suspend. Its body is `{not_after, fence?, incarnation}`, with `fence` omitted when nil. It classifies the replies `fence_moved`, `request_expired`, `incarnation_moved` and `unsettled_runs`.
   - The unexported **`drop-drained` sender** uses the same body built from an `Authorization`. **Headers, every send, the resend included: `X-Confirm: <tenantID>` and `X-Audit-Loss: accepted`, and never `X-Tenant-Incarnation` or `X-Audit-Expect`.** The merged handler requires `X-Confirm` equal to the tenant id (`cmd/cleat-worker/api_admin_drop.go:301-304`). It answers `400` to any `X-Tenant-Incarnation` (`:305-308`). It answers `400 audit_disposition_required` unless exactly one disposition is present (`:310-312`, `readAuditDisposition` `:208-229`, READ). The design's `DropTenantDrained` signature (design:1104) has no disposition parameter, and `Authorization`/`LastDrop` has no field for an expectation. So `X-Audit-Loss: accepted` is the only disposition the helper can carry. It records that the sender accepts D-E's loss between the operator's export and the drop (design:2493-2495, :2204-2209). Children 4 and 6 state it under Deviations, and child 6's release note says it. The reply decodes `already_dropped` and the audit heads into `AuditHeads`, reusing `DropTenantReply` (`tenant_lifecycle.go:88`).
   - The core and plugin `set-enabled-guarded` calls are tenant-scoped and carry the incarnation the server requires.
   - The core (`GET /api/schedules`) and plugin (`GET /schedules`) enabled listings each return the refs plus an **authority** verdict:
     - authoritative only on a `200` carrying `X-Cleat-Schedules-Guarded` per the server's value rule;
     - a plugin JSON `404 {"error":"not found"}` (`apiAware404`) is not authoritative and is not an error;
     - a `200` with a non-JSON body is an error (case (i));
     - a `500` is not authoritative.
   - The run listing with paging reads all pages.
   - The key probe `GET /api/keys` returns `X-Cleat-Tenant-Incarnation`, or "absent".

   Exported names for the schedule and listing calls are child 1's choice, and its PR states them.
4. **Classifiers** (`drain_routes.go`):
   - One function decides, per reply, guarded vs unguarded. A reply without `"guarded": true` is unguarded, whatever its status (design:2401-2403).
   - The gate `403` (the old allow-list's body, design (f2) at 4066-4070, and `operator_scope.go`'s gate text) is told apart from any other `403`, which → `ErrDrainForbidden`.
   - Guarded `501 incarnation_lock_unavailable` (design:890).
   - The `drop-plan` **current vs legacy** decode: legacy when `incarnation` is absent, `0`, negative, or not an integer (case (s1)). `now`/`fence` are read as absent rather than zero (`tenant_lifecycle.go:44-47`).
5. **Shared reads** (`drain_record.go`):
   - Step −1's **key check** (design 774–806). `Recovery` `Current` → `ErrRecoveryInProgress` with zero requests. Then the probe. A `401` → reload; the same version → one `drop-plan` read → `DrainKeyLostError{Incarnation, KeyIDs}`. A new key → re-probe. A probe without the header → legacy. It returns `Ik`. It also applies the proven-key rule to each key a reload yields.
   - **`droppedResult`** (design step 5, 2496–2557):
     - a `drop-plan` `404` with `LastDrop` → resend `LastDrop` once, body and headers unchanged → `DropResult{AlreadyDropped, Heads}`;
     - a `404` without `LastDrop` → a "not ours" outcome that the caller maps (to `ErrTenantNotFound`);
     - another incarnation → `DropResult{Replaced: true}` / `ErrTenantReplaced`.
   - The helper clock seam, exactly `type drainClock interface { Now() time.Time; Sleep(ctx context.Context, d time.Duration) error }`, and its real implementation. Child 2's fake clock implements this method set verbatim.
6. **The shared drain rules** (`drain_rules.go`, new). Each is one unexported implementation, has its own tests here, and is called by children 3–6. Each child's PR states the exact signatures. The behaviour is fixed here:
   - **Stall tracker** (design 2558–2590).
     - Built from a `drainClock` and `StallAfter`.
     - `observe(phase, unsettled)` keeps the **lowest** `unsettled_runs` read in the current phase (`"live"` or `"suspended"`). A phase change starts a new minimum and a new timer. A fall in the minimum restarts the timer. The tracker reads only the count, never the visible list.
     - It *fires* when the minimum has not fallen for `StallAfter` on the `drainClock`.
     - It has per-round cause counters for the six causes. **A new round resets all six.** The counted inputs are:
       - each guarded-route send's reply (guarded or not), for cause 1;
       - a `drop-plan` without `fence` while not `ClockOnly` (2);
       - a legacy plan or a header-less probe (3);
       - a gate `403` or the provisioner gate's `501` (4);
       - a guarded `501 incarnation_lock_unavailable` (5);
       - a non-authoritative listing (6).
     - On firing it returns `*ErrDrainUnsupported` when the **last** round met any cause, and `*ErrDrainBlocked` otherwise, filled from a base the caller supplies.
     - Cause 1 counts only when the round had **at least one** guarded-route send, every reply to them lacked `guarded`, and **no** reply was guarded (a mixed round is not cause 1; a round with no send is not cause 1).
   - **`Authorization` builder**. Input: a current `drop-plan` (`N`, `F`, `I`), the route, and the defaulted options.
     - `NotAfter = N + SuspendDeadline`, `Incarnation = I`, `Wait = SuspendDeadline + 2*ClockStepBackBound`.
     - `Fence = F` whenever the plan reports one, **`ClockOnly` or not**.
     - With no `F`, it authorizes (`Fence` nil) **only** under `ClockOnly`. Otherwise it reports "no authorization" and the caller counts cause 2 and sends nothing (D-G, design:1062-1065).
   - **Guarded-write refusal rule** (design 881–895), in two parts.
     - (i) A pure classifier over a guarded reply: none / `409 incarnation_moved` / `403 incarnation_unauthenticated` / `501 incarnation_lock_unavailable`. A reply without `guarded` is never a refusal.
     - (ii) The resolver for `incarnation_moved`. Input: the record's incarnation and the record's `LastDrop` (nil where the caller has none). It makes **exactly one** `drop-plan` read:
       - a `404` or another current incarnation → `droppedResult`;
       - the record's own incarnation → `ErrIncarnationConflict`, nothing more sent;
       - legacy → `*ErrDrainUnsupported{LegacyPlans: 1}`;
       - a transport error → returned.

     It also has constructors for the two no-read stops: `403` → `*ErrDrainUnsupported{LegacyPlans: 1}`, and `501` → `*ErrDrainUnsupported{LockUnavailable: 1}`. **Whether a refusal stops the call is the caller's.** Children 3 and 4 stop on all three. Child 5 stops on `409`/`403` and continues past a `501` (design 2857–2861).
7. **In-memory drain record** (test-only, `drain_record_mem_test.go`).
   - `Checkpoint` per design 1029–1053, under one mutex:
     - refusal order `ErrInvalidDrainOptions`, `ErrDrainUnbound`, `ErrTenantReplaced`;
     - bind, then union;
     - every add increments `Gen` (rule 1);
     - settle only at the current `Gen`, and `SettledGen` only rises;
     - recording an auth sets `SuspendAuthorized`, `AuthorizedWait` (the max over **unfenced** `Wait`), `Fenced`/`Unfenced` and `LastDrop`;
     - `ErrDrainAbandoned` after the flip.
   - `Flip` and `Finish`.
   - A call log of each call's arguments and result.
   - A per-call hold gate, so a test can deliver one `Checkpoint` late (case (o2)).

## Tests (child 1's own)

- **Wire-request shape per call** (httptest): body fields, `fence` omitted when nil, `incarnation` always present. **The `drop-drained` sender carries `X-Confirm` equal to the tenant id and `X-Audit-Loss: accepted`, and no `X-Tenant-Incarnation`/`X-Audit-Expect`, on the first send and on `droppedResult`'s resend.**
- **Reply-classification table** per route, over every detail in items 3–4, with and without `guarded`.
- **`drop-plan` decode table** ((s1)): absent, `0`, `-1` and `"x"` → legacy; `now`/`fence` absent → nil.
- **Listing-authority table**: header present/absent, JSON `404`, HTML `200`, `500`.
- **Key-check legs** ((m) at helper level):
  - a same-version reload → `DrainKeyLostError` carrying the `drop-plan` incarnation and the record's `KeyIDs`, after exactly one probe and one `drop-plan` read;
  - no record;
  - `Recovery` → zero requests;
  - a probe without the header → legacy.
- **`droppedResult` legs**: it resends once and only once, with a body byte-identical to `LastDrop` and the same two headers; "not ours"; replaced. `Heads` is nil on the last two.
- **In-memory record legs**:
  - union;
  - `Gen` on every add, a pending ref included;
  - a stale ack is a no-op;
  - `AuthorizedWait` is the max over unfenced only;
  - the (o11) record leg: `add` or `auth` on an unbound record → `ErrDrainUnbound`, record unchanged;
  - the read form;
  - abandoned after the flip.
- **Stall-tracker table**:
  - the minimum falls and the timer restarts;
  - it fires at exactly `StallAfter` on the fake clock and not one tick before;
  - a phase change resets it;
  - a non-empty visible list does not stop it from firing (only the count is read);
  - one round with a cause, then a clean round, then firing → `ErrDrainBlocked`, not `ErrDrainUnsupported`;
  - a mixed guarded/unguarded round is not cause 1;
  - a round with no send is not cause 1;
  - each of the six causes alone → `ErrDrainUnsupported` with that one counter set.
- **Authorization-builder table**:
  - fence reported → `Fence` set, with `ClockOnly` false and true;
  - no fence, not `ClockOnly` → no authorization;
  - no fence, `ClockOnly` → `Fence` nil;
  - `NotAfter` and `Wait` arithmetic.
- **Refusal legs**:
  - the classifier over the three refusals, plus each one without `guarded` (not a refusal);
  - the resolver, one leg each for `404` with and without `LastDrop`, another incarnation, the record's own (→ `ErrIncarnationConflict`), legacy, and transport. Each asserts **exactly one** `drop-plan` read and zero writes.

**Mutations** (each red in the named test for the stated reason):
- decode an absent `incarnation` as 0 → the decode table;
- always send `fence` (as `0`) → the shape test;
- omit `X-Audit-Loss` on the `drop-drained` sender → the header assertion;
- treat a `403` with any body as the gate → the classifier table;
- resend `LastDrop` with a fresh `not_after` → the `droppedResult` byte-compare;
- record the last `Wait` instead of the max → the record leg;
- **do not reset the last round's causes at a new round** → the cause-then-clean-round leg (`ErrDrainUnsupported` where `ErrDrainBlocked` is wanted);
- count cause 1 on a mixed round → the mixed-round leg;
- **authorize without a fence when not `ClockOnly`** → the builder's no-fence row;
- drop a reported fence under `ClockOnly` → the builder's fence row;
- resolve the record's own incarnation through `droppedResult` → the `ErrIncarnationConflict` leg.

## Files

- `cleat/backendkit/drain_record.go` (new), `cleat/backendkit/drain_routes.go` (new), `cleat/backendkit/drain_rules.go` (new).
- `cleat/backendkit/client.go`, only if `CancelGuarded` must sit there to reuse an unexported request helper (named in the PR).
- `cleat/backendkit/tenant_lifecycle.go`, only to add (never alter) a shared reply type.
- Tests: `cleat/backendkit/drain_routes_test.go`, `drain_record_test.go`, `drain_rules_test.go` and `drain_record_mem_test.go`.
- `scripts/deadcode-baseline.txt`, add-only (see below).
- `scripts/check-test-only-code.sh`, **comment lines 32–34 only**. They say that removing an entry never fails. Add that wiring a symbol up while leaving its line fails (`stale_entries`, cleat#1746), so the line must go in the same change. Make no code change.

**`scripts/deadcode-baseline.txt`.** Each shared unexported helper with no non-test caller in this child gets one line, in the file's existing `<dir><TAB><kind> <name>` form. Examples are the key check, `droppedResult`, `drainClock`'s real implementation, the options-defaults function, the `drop-drained` sender, the plan decode, the stall tracker and its methods, the `Authorization` builder, the refusal classifier and resolver, and any other. The PR body lists every line added and, for each, the child **expected** to make it stale (3, 4, 5 or 6). Under the common rule, whichever of those merges first removes it.

Identifier prefixes for new unexported test helpers: `mem` (record), `wire` (wire tests) and `rule` (rules tests).

## Coupling

- cleat-3552-s5-2-drain-fake-worker: MEDIUM. The two run side by side in one package. The only shared surface is `drainClock`'s two-method set, fixed verbatim in both contracts. Child 2 uses no other child-1 symbol, and the two share no file.
- cleat-3552-s5-3-drain-tenant, -4-drop-drained, -5-restore-schedules, -6-back-out-drain: TIGHT. They consume these types, calls and rules (edges). They also later remove the baseline lines this child adds, an ordering the edges already give.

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
