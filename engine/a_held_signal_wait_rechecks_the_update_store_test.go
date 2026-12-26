//go:build cgo

package engine

// cleat#4750 at the session level: a HELD signal wait's recheck reads the update store only when its await is a slice of a RESUMABLE WaitForEvent, and the read is
// bounded in what it can do.
//
// These are the arms the real-guest harness (a_held_wait_for_event_meets_an_update_test.go) cannot build: a wait driven with no guest at all, a store that errors on
// demand, and a store that stops answering after a known number of reads, so a tight loop is bounded BY CONSTRUCTION rather than by -timeout. The end-to-end rows
// (arrival, late placement, expiry) are in that file; row d, the replay equivalence, is there too because it needs the guest.
//
// The fake resident clock is seeded from time.Now(), not from residentT: a fresh event row is stamped with time.Now() (recordEvent), and the await derives its
// deadline from the clock AFTER recording, so a clock near the epoch would put every wait's deadline in the past and nothing would ever be held.

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/monitoring/prometheus"
)

// parseUpdatePending reads the "D,K" text check F writes beside callErrorUpdatePending (packWaitInterrupt): the absolute durable deadline and the attempt the loop
// continues from.
func parseUpdatePending(buf []byte, packed int64) (deadlineMs, attempt int64, ok bool) {
	n := uint32(uint64(packed) >> 40)
	if int(n) > len(buf) {
		return 0, 0, false
	}
	parts := strings.SplitN(string(buf[:n]), ",", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	d, err1 := strconv.ParseInt(parts[0], 10, 64)
	k, err2 := strconv.ParseInt(parts[1], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return d, k, true
}

const heldWfID = "wf-held-recheck"

// heldUpdateSession builds the session these arms drive: a real resident set on the fake clock (so the hold is entered and ended without sleeping), the engine's
// clock the same fake clock (the await's own deadline check reads it), the signal store never delivering, and us as the update store.
func heldUpdateSession(t *testing.T, clock *fakeResidentClock, set *ResidentSet, us UpdateStore, more ...EngineOption) *execSession {
	t.Helper()
	opts := append([]EngineOption{
		WithClock(func() int64 { return clock.nowMs.Load() }),
		WithWorkflowID(heldWfID),
		WithUpdateStore(us),
		WithSignalStore(&awaitWorld{deliveries: map[string][]SignalDelivery{}}),
		WithResidency(set.ForRun(ResidentRunInfo{WorkflowID: heldWfID, Language: "go", ClaimCheck: claimStillHeld})),
	}, more...)
	return &execSession{
		engine: NewEngine(nil, nil, opts...), workflowID: heldWfID, nowMs: clock.nowMs.Load(),
		deferrals: map[string]string{}, queryState: map[string]string{},
	}
}

func heldRecheckSet(t *testing.T, clock *fakeResidentClock, m *prometheus.Metrics) *ResidentSet {
	t.Helper()
	return newTestResidentSet(t, residentTestConfig(clock, func(c *ResidencyConfig) {
		c.RecheckInterval = 500 * time.Millisecond // far below the 5 s waits below, so fireShorterThan(time.Second) fires the ticks and not the deadline
		c.Metrics = m
	}))
}

// heldReads counts the update store's GetPendingUpdateRequests calls the sequence log recorded.
func heldReads(log *heldLog) int {
	n := 0
	for _, e := range log.snapshot() {
		if e.what == "read" {
			n++
		}
	}
	return n
}

// heldWaitForNextTimer waits until the hold has armed another timer (it rechecked and found nothing) OR the wait returned (something ended the hold). A mutant that
// ends the hold is then reported as what it did, not as a wait that never armed its next tick.
func heldWaitForNextTimer(t *testing.T, clock *fakeResidentClock, done <-chan int64, n int, what string) {
	t.Helper()
	limit := time.After(10 * time.Second)
	for clock.timerCount() < n {
		select {
		case got := <-done:
			t.Fatalf("%s: the wait returned %#x, want it still held: something ended a hold that must not have been woken", what, got)
		case <-clock.armed:
		case <-time.After(2 * time.Millisecond):
		case <-limit:
			t.Fatalf("%s: the hold neither rechecked nor returned within 10 s (it has armed %d timer(s), want %d)", what, clock.timerCount(), n)
		}
	}
}

// heldEndOnDeadline advances the fake clock past the wait's deadline and fires it, and returns what the call answered.
func heldEndOnDeadline(t *testing.T, clock *fakeResidentClock, done <-chan int64, what string) int64 {
	t.Helper()
	clock.nowMs.Store(clock.nowMs.Load() + 60000) // well past every deadline these arms use
	clock.fireAll()
	select {
	case got := <-done:
		return got
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: the held wait never returned after its deadline fired", what)
		return 0
	}
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------------------
// (a) arm 1: a plain await_signals never reads the update store.

// TestAPlainHeldAwaitNeverReadsTheUpdateStore drives the guest-facing await with NO resumable marker. Its hold is woken by the signal store only, so a pending update
// must not be read, must not end the hold, and must not be counted. This is the gate the marker exists for (awaitSignalsStep.Fresh attaches RecheckUpdate iff i2 is
// set): a plain AwaitSignals is any SDK's signal wait, and making every one of them read workflow_update_requests per tick would be a cost the fix must not add.
//
// MUTANT: drop the `c.args.i2 == resumableMarker` gate at either parkRequest site in awaitSignalsStep.Fresh (so the recheck reads the update store for every signal
// wait) -> the read below becomes 1, the hold ends parkWokeUpdate, and the call returns before its deadline: red on three assertions.
func TestAPlainHeldAwaitNeverReadsTheUpdateStore(t *testing.T) {
	m := newReplayMetrics(t)
	clock := newFakeResidentClock(time.Now().UnixMilli())
	set := heldRecheckSet(t, clock, m)
	log := &heldLog{t0: time.Now()}
	us := &heldUpdateStore{inner: &fakeUpdateStore{}, log: log}
	s := heldUpdateSession(t, clock, set, us)

	done := make(chan int64, 1)
	go func() { done <- s.DurableAwaitSignals(context.Background(), nil, `["go"]`, 5000, 0, 0, 0, 0) }()
	waitTimers(t, clock, 2) // the hold's deadline and its first tick
	if n := set.Len(); n != 1 {
		t.Fatalf("PRECONDITION FAILED: %d run(s) held, want 1", n)
	}
	us.add(heldUpdateInfo())
	clock.fireShorterThan(time.Second) // a tick AFTER the update was added
	heldWaitForNextTimer(t, clock, done, 3, "the plain await")
	if n := heldReads(log); n != 0 {
		t.Errorf("the update store was read %d time(s) over a held PLAIN await_signals, want 0: only a resumable WaitForEvent's slice may read it", n)
	}
	if n := residentCounter(t, m, "cleat_resident_rechecks_total", `kind="update"`); n != 0 {
		t.Errorf("rechecks{kind=\"update\"}=%d over a plain await, want 0", n)
	}
	if n := residentCounter(t, m, "cleat_resident_parks_total", `outcome="update"`); n != 0 {
		t.Errorf("parks{outcome=\"update\"}=%d over a plain await, want 0", n)
	}
	if got := heldEndOnDeadline(t, clock, done, "the plain await"); got != packAwaitSignalsResult(0, 0, true, 0) {
		t.Errorf("the held await answered %#x at its deadline, want the timeout word", got)
	}
	if n := residentCounter(t, m, "cleat_resident_parks_total", `kind="signals"`, `outcome="deadline"`); n != 1 {
		t.Errorf("parks{deadline}=%d, want 1: the hold must have ended on its deadline", n)
	}
	if n := heldReads(log); n != 0 {
		t.Errorf("the update store was read %d time(s) by the end of the plain await, want 0", n)
	}
}

// TestANonResumableWaitForEventNeverReadsTheUpdateStore is (a) arm 2, at the loop-level gate: the OLD export, cleat_wait_for_event, runs waitForEventLoop with
// resumable=false, so its slice carries no marker and its hold reads no updates. This is the arm that would fail if waitForEventLoop passed resumable=true
// unconditionally: the hold would end on the placed update, and with no check I/F behind the old import nothing would be delivered.
//
// MUTANT: pass `true` instead of `resumable` at waitForEventLoop's await call -> the read below becomes >=1, the hold ends parkWokeUpdate, and the loop re-claims,
// which for the old import means no delivery existed to take: red.
func TestANonResumableWaitForEventNeverReadsTheUpdateStore(t *testing.T) {
	m := newReplayMetrics(t)
	clock := newFakeResidentClock(time.Now().UnixMilli())
	set := heldRecheckSet(t, clock, m)
	log := &heldLog{t0: time.Now()}
	us := &heldUpdateStore{inner: &fakeUpdateStore{}, log: log}
	pr := NewPluginRegistry()
	if err := pr.Register("claimplug", "claim", func(context.Context, string) (string, error) { return `{"found":false}`, nil }); err != nil {
		t.Fatalf("registering the claim function: %v", err)
	}
	s := heldUpdateSession(t, clock, set, us, WithPluginRegistry(pr))
	buf := make([]byte, 4096)
	ctx := contextWithRawMemBuf(context.Background(), buf)

	done := make(chan int64, 1)
	go func() {
		done <- s.WaitForEvent(ctx, nil, "claimplug", "claim", "{}", `["__evt:claim"]`, 60000, 0, 4096)
	}()
	waitTimers(t, clock, 2) // slice 0 is held
	if n := set.Len(); n != 1 {
		t.Fatalf("PRECONDITION FAILED: %d run(s) held, want 1", n)
	}
	us.add(heldUpdateInfo())
	clock.fireShorterThan(time.Second)
	heldWaitForNextTimer(t, clock, done, 3, "the non-resumable WaitForEvent")
	// Assert the arm here, while the run is HELD over an update it must not see. The hold is ended by draining the set rather than by its deadline: the await's
	// durable clock (s.nowMs) is real time while the resident clock is the fake one, so jumping the fake clock past the deadline would also put every LATER slice's
	// deadline in the past and the loop would spin through its schedule instead of reaching the window refusal. The window refusal is row-level behaviour and is
	// pinned by the real-guest rows; what this arm is about is the reads and the wake, and they are decided while held.
	if n := heldReads(log); n != 0 {
		t.Errorf("the update store was read %d time(s) by a HELD non-resumable WaitForEvent, want 0", n)
	}
	if n := residentCounter(t, m, "cleat_resident_parks_total", `outcome="update"`); n != 0 {
		t.Errorf("parks{outcome=\"update\"}=%d, want 0", n)
	}
	if n := residentCounter(t, m, "cleat_resident_rechecks_total", `kind="update"`); n != 0 {
		t.Errorf("rechecks{kind=\"update\"}=%d, want 0", n)
	}
	set.Drain()
	select {
	case got := <-done:
		if got != callSuspendSentinel {
			t.Errorf("the old import answered %#x when its hold was sent back, want the suspend sentinel", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the held call never returned after its hold was sent back")
	}
	if n := residentCounter(t, m, "cleat_resident_parks_total", `outcome="update"`); n != 0 {
		t.Errorf("parks{outcome=\"update\"}=%d after the run was sent back, want 0", n)
	}
	if n := heldReads(log); n != 0 {
		t.Errorf("the update store was read %d time(s) over the whole non-resumable hold, want 0", n)
	}
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------------------
// (b) an update read that cannot tell ends the hold as a refusal, never as "no update".

// errReadUpdateStore fails every GetPendingUpdateRequests, as a store that is down does.
type errReadUpdateStore struct {
	mu    sync.Mutex
	reads int
	err   error
}

func (s *errReadUpdateStore) GetPendingUpdateRequests(context.Context, string) ([]UpdateRequestInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	return nil, s.err
}
func (s *errReadUpdateStore) CompleteUpdateRequest(context.Context, string, string, string, string) error {
	return nil
}
func (s *errReadUpdateStore) ResolvePromise(context.Context, string, string) error { return nil }
func (s *errReadUpdateStore) RejectPromise(context.Context, string, string) error  { return nil }

// TestAnUpdateReadErrorEndsTheHeldWaitAsASignalRecheckErrorDoes: the recheck's update read fails, so the hold ends as a refusal and the run suspends — the same
// ending a failing SIGNAL recheck has (residentEndedRecheckErr, rechecks{result="error"}). It must not read as "no update" and sit out the whole slice against a
// down store, which is the failure mode pendingUpdatesForInterrupt's swallowing is safe only because it does not decide a hold.
//
// The "a later claim reads the store itself" half is the ordinary suspension path: a refused hold sets the suspension, the segment ends, and the next claim replays
// and reads the store — MEASURED by TestCheckFInterruptsAtTheFrontierBeforeTheAwaitIsRecorded, which is why this arm does not build a second session to see it.
//
// MUTANT: in updateRecheckFor, return (false, nil) on the store error (swallow it, as pendingUpdatesForInterrupt does) -> the hold never ends on the error, the call
// does not return, and both the sentinel and rechecks{result="error"} assertions are red.
func TestAnUpdateReadErrorEndsTheHeldWaitAsASignalRecheckErrorDoes(t *testing.T) {
	m := newReplayMetrics(t)
	clock := newFakeResidentClock(time.Now().UnixMilli())
	set := heldRecheckSet(t, clock, m)
	us := &errReadUpdateStore{err: errors.New("the update store is down")}
	s := heldUpdateSession(t, clock, set, us)

	done := make(chan int64, 1)
	go func() { done <- s.durableAwaitSignals(context.Background(), nil, `["go"]`, 5000, 0, 0, 0, 0, true, 0) }()
	var got int64
	select {
	case got = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the held await never returned: the update read's error did not end the hold")
	}
	if got != callSuspendSentinel {
		t.Errorf("the held await answered %#x, want the suspend sentinel: an unreadable update store refuses the hold", got)
	}
	if s.suspendErr == nil {
		t.Error("the refusal set no suspension, so the run would not replay and re-read the store")
	}
	if n := residentCounter(t, m, "cleat_resident_parks_total", `kind="signals"`, `outcome="recheck_failed"`); n != 1 {
		t.Errorf("parks{recheck_failed}=%d, want 1", n)
	}
	if n := residentCounter(t, m, "cleat_resident_rechecks_total", `kind="update"`, `result="error"`); n != 1 {
		t.Errorf("rechecks{kind=\"update\",result=\"error\"}=%d, want 1", n)
	}
	if n := residentCounter(t, m, "cleat_resident_parks_total", `outcome="update"`); n != 0 {
		t.Errorf("parks{outcome=\"update\"}=%d, want 0: an unreadable store is not an update", n)
	}
	if us.reads == 0 {
		t.Error("the update store was never read: this arm measured nothing")
	}
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------------------
// (c)(i) trap 1's filter: an update this execution already completed never wakes the hold again.

// TestAnUpdateThisExecutionAlreadyCompletedDoesNotWakeTheHeldWait calls the recheck's closure directly. It is the unit arm because the held harness has no live
// hold to re-offer into at the default window: once the update has completed, the loop's next slice is 12 s and is refused, so the run suspends rather than holding
// again. The closure is where the filter lives, so this is where it is pinned.
//
// MUTANT: drop `withoutCompletedHere` from updateRecheckFor -> the closure answers found for a request this execution completed: red.
func TestAnUpdateThisExecutionAlreadyCompletedDoesNotWakeTheHeldWait(t *testing.T) {
	req := heldUpdateInfo()
	key := updateRequestKey(req)

	clock := newFakeResidentClock(time.Now().UnixMilli())
	set := newTestResidentSet(t, residentTestConfig(clock, nil))
	store := &fakeUpdateStore{pending: []UpdateRequestInfo{req}}
	s := heldUpdateSession(t, clock, set, store)

	rc := updateRecheckFor(s, true)
	if rc == nil {
		t.Fatal("PRECONDITION FAILED: a resumable wait with an update store got no update recheck")
	}
	// Control first: before this execution has completed it, the SAME pending row DOES wake the hold. Without this the arm could pass on a recheck that can never
	// say found at all.
	if found, err := rc(context.Background()); err != nil || !found {
		t.Fatalf("PRECONDITION FAILED: a pending request this execution has NOT completed answered (%v, %v), want (true, nil)", found, err)
	}
	s.noteCompletedHere(key)
	found, err := rc(context.Background())
	if err != nil {
		t.Fatalf("the recheck answered an error: %v", err)
	}
	if found {
		t.Error("the recheck answered found for a request this execution already completed: the filter that stops a delivered update re-waking the hold is gone")
	}

	// And the gate itself: no marker, or no store, means no recheck at all.
	if rc := updateRecheckFor(s, false); rc != nil {
		t.Error("a wait without the resumable marker got an update recheck")
	}
	bare := heldUpdateSession(t, clock, set, nil)
	bare.engine.updateStore = nil
	if rc := updateRecheckFor(bare, true); rc != nil {
		t.Error("a run with no update store got an update recheck")
	}
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------------------
// (c)(ii) trap 1's bound: an update the guest never completes wakes the hold ONCE, and the rest of the run is the per-claim re-offering, not a re-admission.

// boundedErrUpdateStore serves a request that is never completed (nothing at this level completes it: that is the point — a delivery the guest cannot consume
// leaves the row pending) and then, from its Nth read on, FAILS. The bound is the argument: a mutant that lets the await re-park on the same pending row would
// re-admit the hold on every round, and the erroring store turns that loop into a refusal within N reads instead of letting it spin to -timeout.
type boundedErrUpdateStore struct {
	mu      sync.Mutex
	pending []UpdateRequestInfo
	limit   int
	reads   int
}

func (s *boundedErrUpdateStore) GetPendingUpdateRequests(context.Context, string) ([]UpdateRequestInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.reads > s.limit {
		return nil, errors.New("the fake store's read bound was reached")
	}
	return append([]UpdateRequestInfo(nil), s.pending...), nil
}
func (s *boundedErrUpdateStore) CompleteUpdateRequest(context.Context, string, string, string, string) error {
	return nil
}
func (s *boundedErrUpdateStore) ResolvePromise(context.Context, string, string) error { return nil }
func (s *boundedErrUpdateStore) RejectPromise(context.Context, string, string) error  { return nil }
func (s *boundedErrUpdateStore) setPending(p []UpdateRequestInfo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = p
}
func (s *boundedErrUpdateStore) readCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

// TestAPendingUpdateTheGuestCannotConsumeWakesTheHeldWaitExactlyOnce is trap 1's bound. An update is placed during the hold and is never completed (the poll that
// would deliver it is the SDK's, and here nothing completes the row), so it stays pending across every later claim. What must NOT happen is a second ADMISSION: the
// await must return its timeout word on the update wake and never re-park on the same pending row, or the hold re-admits and re-finds it in a tight loop.
//
// The correct run's read count is small and fixed: one check F read per call (1 for the hold's own call, then one per follow-up), plus the hold's two rechecks. The
// test makes a fixed number of follow-up calls — what the SDK does without a guest to complete the row — and then stops, so the store's read bound plays no part in
// the correct run: it is sized well above this construction's measured count and exists only to stop a MUTANT, which spins inside the first call, within a bounded
// number of reads instead of at -timeout. The peak memory of the mutant run is quoted in the PR body.
//
// MUTANT: delete `if out == parkWokeUpdate { return timedOut }` from awaitSuspendOrPark -> the await re-parks, the admission recheck finds the same row, and
// parks{outcome="update"} climbs past 1 before the store's bound trips: red on the first call's answer (it returns the suspend sentinel from the refusal, not code 9)
// and on the admission count.
func TestAPendingUpdateTheGuestCannotConsumeWakesTheHeldWaitExactlyOnce(t *testing.T) {
	const readLimit = 200
	m := newReplayMetrics(t)
	clock := newFakeResidentClock(time.Now().UnixMilli())
	set := heldRecheckSet(t, clock, m)
	store := &boundedErrUpdateStore{limit: readLimit}
	pr := NewPluginRegistry()
	if err := pr.Register("claimplug", "claim", func(context.Context, string) (string, error) { return `{"found":false}`, nil }); err != nil {
		t.Fatalf("registering the claim function: %v", err)
	}
	s := heldUpdateSession(t, clock, set, store, WithPluginRegistry(pr))
	buf := make([]byte, 4096)
	ctx := contextWithRawMemBuf(context.Background(), buf)

	done := make(chan int64, 1)
	go func() {
		done <- s.WaitForEventResumable(ctx, nil, "claimplug", "claim", "{}", `["__evt:claim"]`, 60000, 0, 0, 0, 4096)
	}()
	waitTimers(t, clock, 2) // slice 0 is held
	if n := set.Len(); n != 1 {
		t.Fatalf("PRECONDITION FAILED: %d run(s) held, want 1", n)
	}
	// The update arrives DURING the hold. Placed before the first claim it would be taken by check F with no hold at all, which is a different row.
	store.setPending([]UpdateRequestInfo{heldUpdateInfo()})
	clock.fireShorterThan(time.Second) // the hold's next recheck finds it and ends the hold
	var packed int64
	select {
	case packed = <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("the held call never returned after the update ended its hold (%d admission(s), %d store read(s))",
			residentCounter(t, m, "cleat_resident_parks_total"), store.readCount())
	}
	if byte(packed>>8) != callErrorUpdatePending {
		t.Fatalf("the first call answered call-error %d after %d admission(s) and %d store read(s), want %d: the update wake must hand the loop to its claim, where check F takes it",
			byte(packed>>8), residentCounter(t, m, "cleat_resident_parks_total"), store.readCount(), callErrorUpdatePending)
	}
	if n := residentCounter(t, m, "cleat_resident_parks_total", `outcome="update"`); n != 1 {
		t.Errorf("parks{outcome=\"update\"}=%d after the update wake, want exactly 1", n)
	}
	if n := residentCounter(t, m, "cleat_resident_parks_total"); n != 1 {
		t.Errorf("%d admissions over the update wake, want 1: the await must not re-park on the row it just ended on", n)
	}
	deadlineMs, attempt := int64(60000), int64(0)
	if d, k, ok := parseUpdatePending(buf, packed); ok {
		deadlineMs, attempt = d, k
	}
	// What the SDK does next, without a guest to complete the row: dispatch (skipped here — nothing completes it), then call again with the returned deadline and
	// attempt. Each call claims, check F finds the same pending row and answers code 9 again, and NO hold is admitted. A fixed number of rounds, so the correct run
	// never reaches the store's bound; a spinning mutant trips it inside the first call instead.
	const followUps = 5
	for i := 0; i < followUps; i++ {
		packed = s.WaitForEventResumable(ctx, nil, "claimplug", "claim", "{}", `["__evt:claim"]`, 60000, deadlineMs, attempt, 0, 4096)
		if byte(packed>>8) != callErrorUpdatePending {
			t.Fatalf("re-call %d answered call-error %d (sentinel=%v), want %d: the row is still pending, so check F must answer at every claim",
				i+1, byte(packed>>8), packed == callSuspendSentinel, callErrorUpdatePending)
		}
		if d, k, ok := parseUpdatePending(buf, packed); ok {
			deadlineMs, attempt = d, k
		}
	}
	t.Logf("the pending, never-completed update: 1 update admission, %d follow-up call(s), %d store read(s) (mutant bound %d), suspended=%v",
		followUps, store.readCount(), readLimit, s.suspendErr != nil)
	if s.suspendErr != nil {
		t.Errorf("the run suspended: the update is still pending and its wait budget still has time")
	}
	if n := residentCounter(t, m, "cleat_resident_parks_total", `outcome="update"`); n != 1 {
		t.Errorf("parks{outcome=\"update\"}=%d over the whole run, want exactly 1: a second admission is trap 1", n)
	}
	if n := residentCounter(t, m, "cleat_resident_parks_total"); n != 1 {
		t.Errorf("%d admissions over the whole run, want 1: the per-claim re-offering is today's behaviour, not a re-admission", n)
	}
	if got := store.readCount(); got > 10 {
		t.Errorf("the store was read %d time(s) over 1 hold and %d claims, want at most 10: something is re-reading outside a claim", got, followUps+1)
	}
}
