cleat#4750 (option 1): a held WaitForEvent takes an update at its arrival, not at its slice's end: the resident hold's recheck also asks for pending updates when the wait is resumable

**Only the part under "For this task" is yours.**

**HOLD CONDITIONS, 2026-12-04: all three are MET — verify and say so in your result rather than re-blocking. (1) cleat#4757 (the held-slots measurement) MERGED 2026-12-03 21:07Z; (2) cleat#4758 (the shared documents) MERGED 2026-12-03 22:19Z; (3) the owner answered cleat#4750 with option 1 (a held wait asks for pending updates at its recheck). If any of the three is not true at your head, stop and say which.**

**Serial hold, first line: this task edits `engine/resident.go`, `engine/signaller.go`, `engine/park.go`, `engine/wait_for_event.go`, `engine/wait_for_event_interrupt.go`, `engine/a_held_wait_for_event_meets_an_update_test.go` (and a new test file beside it), `docs/how-to/call-an-update.md`, `docs/reference/sdk-api.md`, `docs/benchmarks/held-runs-and-concurrency.md` (one sentence, if it names the limit), and `changelog.d/4539-*` / one new fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after cleat#4757 and cleat#4758 has merged: if that is not on your base, stop and say so: the task was started too early.**

## Background (READ at `develop` `a3a70265` on 2026-12-03; `develop` has moved several times since, so confirm each place at YOUR head and say in the PR what differs)

**cleat#4750, MEASURED by cleat#4749.** A `WaitForEvent` that the resident set HOLDS (Go, Python and C# runs; a slice due within the hold window, about 10 s by default) does not take the update wake a parked run takes: an update that arrives inside a held slice is handled **at that slice's own end**, by check F, unmarked, **up to one slice late (6 s for slice 0)**; check I never fires for a held run. The wait still ends at its original deadline and the update is applied exactly once. **Why (READ):**
- A held signal wait is woken by a **recheck** that reads only `PollSignal` per awaited name (`signalRecheckFor`, `engine/signaller.go`); `holdForSignal` (`engine/resident.go`, about lines 598-700) runs it once straight away and then every `RecheckInterval` (500 ms, set from `--poll`) **inside one hold**, and also when `ResidentSet.Nudge` fires (at least `NudgeMinInterval` = 50 ms apart). Nothing in the hold reads the update store.
- **Check I is Peek-only** (`engine/wait_for_event_interrupt.go`) and a held run does not replay, so it never runs; **check F** (`freshWaitInterrupt`) runs at the loop's next claim after the slice expires.
- `CreateUpdateRequest` wakes `next_wake_at` only `WHEN status IN ('ready','suspended')` (`engine/store_promises.go`), and a held run's lease is `running`; BUT it also calls `pgNotify(ctx, tx, s.notifyChannel)` (about lines 102 and 372), and the worker's NOTIFY listener calls `ResidentSet.Nudge()`, which today triggers only the signal-only recheck. **So on PostgreSQL an update's arrival already nudges every held wait (READ); with the recheck made update-aware, the update is found within `NudgeMinInterval` of arrival; on a dialect without NOTIFY, within one `--poll`.**

**The test that pins today's behaviour (READ, `engine/a_held_wait_for_event_meets_an_update_test.go`, 644 lines):** `TestKnownLimitCleat4747AnUpdateDuringAHeldWaitForEventSliceIsHandledOnlyAtTheSliceEnd` (row b: the update placed 1000 ms after the hold was observed; asserts it is handled at +6001, the slice's deadline, **unmarked**; its comment says a fix "**must INVERT assertion 4**"), `TestAnUpdatePendingWhenAHeldWaitForEventSliceExpiresIsHandledAtThatExpiry` (row c: placed 500 ms before the slice ends), `TestAParkedWaitForEventInTheHeldHarnessMatchesParts1And2` (row d, the PARKED control with residency off: handled at +2001, **marked**), `TestAHeldWaitForEventIsWokenInPlaceByItsEvent` (row a). The harness is real wasmtime, the real guest `testdata/updatewaitforevent`, a real `ResidentSet` wired as the worker wires it, **fake stores, no database**: `heldUpdateStore` wraps the update store with a log (`GetPendingUpdateRequests`, line 76), `heldSignalStore` wraps the signal store (`PollSignal`).

**The two traps in the mechanism (READ; they are why this needs a design check, in the issue's words):**
1. **`awaitSuspendOrPark` (`engine/signaller.go`) loops.** After EVERY return from the wake source it polls the signal store once, returns a timeout only if the real clock is past the deadline, and otherwise **goes round and parks again**. A recheck that returns "found" because an update is pending, with no signal behind it, would make the hold end, find no signal, and re-enter the hold, whose first recheck finds the SAME pending update: **a tight loop of re-admissions until the deadline.** The update has to be TAKEN in the wake, or the hold has to stop being a hold.
2. **A return from the source that is not a refusal restarts the run's limits segment** (`Wait`'s tail, `resume(true)`; `holdForSignal`'s own comment: that is why the ticks are rechecks and not returns): the wall-clock ceiling and the workflow deadline restart on every such wake.

## For this task

**ONE PR to `develop`, created READY, `Refs #4750` and `Refs #4747` each on a line of its own and "Closes nothing"** (never "does not close #4750"). **No ABI change, no SDK change, no new host import: the guest-visible behaviour is "the update is handled sooner"; `callErrorUpdatePending` (code 9) already exists.** Test-first, with a design check before the implementation.

**Step 1: the design check, in the plan AND confirmed by a test.** Say which mechanism you will use and why, answering both traps. The two candidates (you may propose a third; say why):
- **(A) Early expiry.** The recheck, for an `await_signals` that is a slice of a RESUMABLE `WaitForEvent`, also reads `GetPendingUpdateRequests` (through `pendingUpdatesForInterrupt`'s own filter `withoutCompletedHere`, so an update this execution already completed does not wake it again). When it finds one, the hold ends; the await returns the SAME answer a real expiry returns (`packAwaitSignalsResult(0, 0, true, 0)`), so `waitForEventLoop` goes round, claims, and **check F (unchanged) takes the update at that wake** (the update is then UNMARKED, as at an expiry). **Answer trap 1** (no re-hold: show the await does not park again for a pending update it has already ended on) and **trap 2** (the limits restart: is it per update, bounded by the number of updates, and what stops a stream of updates from extending a wait's ceiling? say, and test the claim or mark it UNMEASURED).
- **(B) Refusal.** The recheck finds a pending update and the hold **ends as a refusal** (`parkRefused`: the run suspends), so a later claim replays and **check I takes the update, marked**, exactly as for a parked run: the same path row d measures. No limits restart (a refusal does not restart them), no new await behaviour; the cost is the replay the hold saved (about 0.44 to 0.67 s per the issue: UNMEASURED here) **only for a run that actually receives an update**. **Answer: how the refusal is requested** (a recheck returns `(found bool, err error)`; an error already ends the hold as a refusal but ALSO counts as `residentRecheckError`: do not reuse an error for it; say what you add and its metric label).
The issue **recommends option 1 = the held call keeps the hold**; (A) keeps it, (B) does not. **State which you chose and the evidence from the test below.** If NEITHER can be made to pass the tests below without breaking one of the existing held-run tests, **STOP, push the failing test and the finding to a DRAFT PR, and say so**: the fallback (option 2) is NOT this task.

**Step 2: the test FIRST, red.** In `engine/a_held_wait_for_event_meets_an_update_test.go` (and a new file beside it for anything that does not fit), **flip row b**: the update placed 1000 ms into the hold is handled **at arrival** (within one `RecheckInterval` + a stated margin of its placement, not at +6001), the wait still ends at its ORIGINAL deadline, the update is applied exactly once, and the history it leaves is asserted as the chosen mechanism writes it (A: unmarked, check F's; B: marked, check I's). **Rename it** (`TestAnUpdateDuringAHeldWaitForEventSliceIsHandledAtArrival`) and **keep the old name's text in the PR body so the reviewers see the inversion**: "assertion 4 inverted". Run it on the unchanged code: **red, for the reason the old limit gives** (the update is handled at +6001): paste the failing line. **The harness's own rule holds: no assertion is a wall-clock window; decide on row order, the sequence log (add / poll / read / claim) and the exact clip of the last slice, and print the times as the measurement.**
Row c (placed 500 ms before the slice ends) is the SAME mechanism before the fix and now also arrives early: update its expectation, and **add row e: an update placed LESS THAN `NudgeMinInterval` before the slice's expiry** is handled at the expiry by check F (its mechanism is unchanged): this is what keeps check F's held case pinned.

**Step 3: the implementation**, the smallest change that turns Step 2 green: the recheck's update read for a resumable wait ONLY, the `parkRequest`/`signalRecheckFor` plumbing it needs, and a comment at each changed site saying what it covers and what it does not. **How the await knows its wait is resumable** is yours to design (READ `waitForEventLoop`: it passes `resumable`; the plain `await_signals` must NOT read the update store): say what you added and where.

**Step 4: the other tests (write, then FALSIFY each with its mutant; the red test name goes in the PR body):**
- (a) **a plain held `await_signals` (not a WaitForEvent) never reads the update store**: the logged `GetPendingUpdateRequests` count is 0 over the hold. *Mutant: the recheck reads the update store for every signal wait: red.*
- (b) **an error from the update read ends the hold as the signal recheck's error does** (a refusal, the run suspends, a later claim reads the store itself; the `residentRecheckError` label): a fake update store that fails once. *Mutant: swallow the error: red.*
- (c) **no tight loop (trap 1):** an update that is pending but ALREADY COMPLETED in this execution (`withoutCompletedHere` removes it) does not end the hold; and a pending update that the wake takes does not cause a second admission: count `cleat_resident_*` admissions/parks and the update-store reads over a bounded interval, with a hard timeout. *Mutant: drop the `withoutCompletedHere` filter, or let the await re-park on the same pending update: red* (run it with `-timeout 2m`).
- (d) **replay equivalence:** the history the held run wrote, replayed by the harness's tail (the existing `uwfeWorld.segment`), reaches the same result as the PARKED control (row d), and the update is delivered once. *Mutant: write the other mechanism's mark: red.*
- (e) **the cost, MEASURED in the fake world:** the number of `GetPendingUpdateRequests` calls per held slice with no update (the recheck at hold start plus one per `RecheckInterval`): state it as `calls = 1 + floor(slice / RecheckInterval)` for a 6 s slice at 500 ms IF your log shows it, and the nudged case. **The cost on a real store is UNMEASURED by this task**: say that the read is a read of `workflow_update_requests` by workflow id and that the production rate per held run is about `1 / --poll` (2 a second at the default) plus nudges (at most 1 / `NudgeMinInterval` = 20 a second during a burst of NOTIFYs): **DERIVED, not measured**. If cleat#4757's merged document `docs/benchmarks/held-runs-and-concurrency.md` carries a figure for the store statements per held run per second, quote it with its place and READ-status; if not, say "no figure".
- **Run the whole `engine` held/resident test set** (`TestResident*`, the held tests, the part-1 and part-2 `wait_for_event` tests, `TestAParkedWaitForEventInTheHeldHarness...`) before and after, and the guards that scan the engine (`stop_correspondence_guard_test.go` counts stop sites: **the layout rule of `wait_for_event_interrupt.go`'s header applies if you add a method**: read it).

**Step 5: docs and the changelog.** `docs/how-to/call-an-update.md` and `docs/reference/sdk-api.md`: the **held-run limit** that cleat#4758 wrote (a held `WaitForEvent` takes the update only at its slice's end, up to one slice late, cleat#4750) becomes what is true after the fix, with its status (MEASURED by the flipped test, in the fake-store harness; a real worker and store UNMEASURED), keeping what remains (a slice past the hold window is not held; Rust/Java/TypeScript runs are not held: READ). Find every place with `git grep -n -E '4750|4747' -- docs changelog.d cleat crates packages` and update each. **One `changelog.d/` fragment** (`section: Fixed`).

**What this task does NOT take (the issue's other options and anything near them), stated plainly in the PR body:** **option 2** (an update's arrival evicting the held run so the next claim replays: a new wake path to a `running` row and an eviction path); a **`wakeUpdate` wake source** (`Wait` refuses every kind but timer and signal, `engine/resident.go`: this task does not hold update waits); any change to `CreateUpdateRequest`'s wake SQL (`engine/store_promises.go`); the window rule (a slice longer than the hold window is refused for `window`: unchanged); a real worker or real store measurement (**UNMEASURED**: a separate measurement task); the held-run **thread** finding (cleat#4757's issue draft: not this task); ABI, SDK halves, `wasm/`.

**Time:** the implementation phase has a hard limit of 180 minutes. **Estimate in the plan and CUT in this order:** test (e)'s notes, the docs sentence in `design-an-application-on-cleat.md` (not named: do not touch it), test (d), then test (b). **Never cut the design check, the flipped row b, test (a) or test (c).** Mark what you cut UNMEASURED.

## Acceptance

- What the task below asks for is built, or the PR says which part is not, and why.
- Tests that fail without the change and pass with it. Show that they fail: revert the fix, or disable
  the new arm, and name the test that went red and why (a red for an unrelated reason proves nothing).
- The Go modules you touched build, vet and test; for `dashboard/`, its tests and build pass.
- The PR body says what you ran, with each command and its summary line, and labels each claim
  measured, derived or read from the code.
- **Nothing here is promoted or deployed.** Live checks are operator steps after a promotion; list them.

CONTRACT.md is binding and wins where this file and it disagree.

- **Changelog:** a change users or operators can see adds one fragment, `changelog.d/<task id>.md`, as `changelog.d/README.md` says. Never edit `CHANGELOG.md`: it changes only at a release.

## Every task

- **No task changes the settings of `cleat-team/clew`**, **and no task touches
  `cleat-team/clew-public-feedback`** at all.
- **The session's PAT can't push `.github/workflows/`.**
- **clew-service stores no sensitive content.** Don't add a stored field that holds content.
- **No node waits on a deploy or an agent release.** Live checks are operator steps after promotion,
  listed in the PR.
- Fetch git refs without `--depth` (#547).
- **This machine is shared.**
  - Never run `go clean -cache` or `-modcache` or any prune.
  - Never delete outside your worktree and your own temp directories.
  - Never stop or remove containers or VMs you didn't create.
  - **Never connect to `ws-cleat-*` containers** (cleat's own test databases).
  - **Don't run `deploy/staging.sh`.** If the change needs a staging proof, say what it is under
    "Operator steps" in the PR.
  - **Before heavy work** (a full build, a test run, starting containers), check that
    `/Users/Shared/localssd/rcownie/DISK-LOW` does not exist. An hourly job writes it below 30 GB free.
    If it exists, don't start the work: stop, and say in your result that the machine is low on disk.
  - Containers you start for tests publish to ephemeral host ports (`-p 127.0.0.1::5432`, or
    testcontainers' random ports), never a fixed one, and you remove them when you finish.
  - **Start at most one database container at a time, PostgreSQL only** (the disk and the Docker VM are shared).
  - **Remove every container you create with `docker rm -f -v`** (the `-v` removes its anonymous volumes,
    which otherwise stay behind and fill the disk), also after a failed run, and say in your PR body what you
    created (names, images) and that each is gone.
