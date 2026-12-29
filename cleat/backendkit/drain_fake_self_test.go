package backendkit

// Self-tests of the S5 fake worker (index in drain_fake_test.go). Each modelled behaviour has a
// known-positive (KP): a request whose correct answer differs from the wrong model's, so a fake that
// mis-models the route is red here and not green in every case that runs against it. Raw net/http only.
// `_` in the names below stands for TestFake_.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// A compile-time check that fakeClock has drainClock's method set (Now() time.Time and
// Sleep(ctx, d) error), without naming a symbol of child cleat-3552-s5-1-drain-wire.
var _ interface {
	Now() time.Time
	Sleep(context.Context, time.Duration) error
} = (*fakeClock)(nil)

// ---- helpers ----

type fwRes struct {
	Status int
	Header http.Header
	Raw    string
	Obj    map[string]any
}

func (r fwRes) has(k string) bool { _, ok := r.Obj[k]; return ok }
func (r fwRes) str(k string) string {
	if v, ok := r.Obj[k]; ok {
		return fmt.Sprint(v)
	}
	return ""
}
func (r fwRes) num(k string) int64 {
	f, _ := r.Obj[k].(float64)
	return int64(f)
}
func (r fwRes) guarded() bool { g, _ := r.Obj["guarded"].(bool); return g }

func (fw *fakeWorker) call(key, method, path string, hdr http.Header, body any) fwRes {
	st, h, b := fw.Do(key, method, path, hdr, body)
	return fwDecode(st, h, b)
}

func (fw *fakeWorker) call2(key, method, path string, hdr http.Header, body any) fwRes {
	st, h, b := fw.Do2(key, method, path, hdr, body)
	return fwDecode(st, h, b)
}

// fwMintedSecret is the secret of a POST /api/keys reply, which nests the key under "key".
func fwMintedSecret(r fwRes) string {
	k, _ := r.Obj["key"].(map[string]any)
	s, _ := k["secret"].(string)
	return s
}

func fwDecode(st int, h http.Header, b []byte) fwRes {
	r := fwRes{Status: st, Header: h, Raw: string(b)}
	_ = json.Unmarshal(b, &r.Obj)
	return r
}

func fwAsync(f func() fwRes) <-chan fwRes {
	ch := make(chan fwRes, 1)
	go func() { ch <- f() }()
	return ch
}

func fwAwait(t *testing.T, fw *fakeWorker, ch <-chan fwRes) fwRes {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-fw.waitCtx.Done():
		t.Fatal("a gated request never answered")
		return fwRes{}
	}
}

func fwWant(t *testing.T, what string, r fwRes, status int) {
	t.Helper()
	if r.Status != status {
		t.Fatalf("%s: status %d, want %d (body %q)", what, r.Status, status, r.Raw)
	}
}

func fwWantDetail(t *testing.T, what string, r fwRes, status int, detail string) {
	t.Helper()
	fwWant(t, what, r, status)
	if r.str("detail") != detail {
		t.Fatalf("%s: detail %q, want %q (body %q)", what, r.str("detail"), detail, r.Raw)
	}
}

func (fw *fakeWorker) admin() string { return fw.HelperAdminKey() }

func (fw *fakeWorker) plan(tid string) fwRes {
	return fw.call(fw.admin(), http.MethodGet, fwTenantPath(tid, "/drop-plan"), nil, nil)
}

func (fw *fakeWorker) drainedBody(d time.Duration, fence, inc int64) map[string]any {
	return map[string]any{"not_after": fw.DB.Now().Add(d).UTC().Format(time.RFC3339Nano), "fence": fence, "incarnation": inc}
}

func fwDropHdr(tid string) http.Header {
	return http.Header{"X-Confirm": {tid}, "X-Audit-Loss": {"accepted"}}
}

func (fw *fakeWorker) suspendDrained(key, tid string, body any) fwRes {
	return fw.call(key, http.MethodPost, fwTenantPath(tid, "/suspend-drained"), nil, body)
}

func (fw *fakeWorker) dropDrained(key, tid string, body any) fwRes {
	return fw.call(key, http.MethodPost, fwTenantPath(tid, "/drop-drained"), fwDropHdr(tid), body)
}

func (fw *fakeWorker) cancelGuarded(key, run string, body any) fwRes {
	return fw.call(key, http.MethodPost, "/api/workflows/"+run+"/cancel-guarded", nil, body)
}

// tenantWithKey is a tenant, a helper-origin tenant key and the tenant's incarnation.
func (fw *fakeWorker) tenantWithKey(name string) (tid, key string, inc int64) {
	tid = fw.NewTenant(name)
	_, key = fw.MintTenantKey(tid, nil)
	return tid, key, fw.Tenant(tid).Incarnation
}

func fwSleep(t *testing.T, c *fakeClock, d time.Duration) {
	t.Helper()
	if err := c.Sleep(context.Background(), d); err != nil {
		t.Fatalf("fake clock Sleep(%v): %v", d, err)
	}
}

// ---- the clock ----

func TestFakeClock_SleepAdvancesAndBoundFires(t *testing.T) {
	c := newFakeClock()
	var ticks []time.Time
	c.OnTick(func(now time.Time) { ticks = append(ticks, now) })
	start := c.Now()
	fwSleep(t, c, time.Minute)
	if got := c.Now().Sub(start); got != time.Minute {
		t.Fatalf("Now moved %v, want 1m", got)
	}
	if len(ticks) != 1 || !ticks[0].Equal(start.Add(time.Minute)) {
		t.Fatalf("hooks ran %v, want once with the new time", ticks)
	}

	// A cancelled context returns ctx.Err() and does not advance (KP: a Sleep that ignores ctx would move).
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	before := c.Now()
	if err := c.Sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) || !c.Now().Equal(before) {
		t.Fatalf("cancelled Sleep: err=%v moved=%v", err, c.Now().Sub(before))
	}

	// KP: past the bound it is errFakeClockBound, which is not context.DeadlineExceeded, and it stays so.
	c.SetBound(10 * time.Minute)
	fwSleep(t, c, 5*time.Minute) // 6m elapsed so far, then 11m would pass 10m
	err := c.Sleep(context.Background(), 5*time.Minute)
	if !errors.Is(err, errFakeClockBound) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("past the bound: err=%v, want errFakeClockBound", err)
	}
	if !errors.Is(c.Sleep(context.Background(), time.Second), errFakeClockBound) {
		t.Fatal("after the bound every Sleep must return errFakeClockBound")
	}
	// Advance skips the bound, with one tick.
	n := len(ticks)
	c.Advance(48 * time.Hour)
	if len(ticks) != n+1 {
		t.Fatalf("Advance ran the hooks %d times, want once", len(ticks)-n)
	}
	// KP: a Sleep after an Advance past the bound returns the bound error and does NOT move the clock back
	// to the bound (the fake clock never moves back).
	past := c.Now()
	if err := c.Sleep(context.Background(), time.Second); !errors.Is(err, errFakeClockBound) || c.Now().Before(past) {
		t.Fatalf("Sleep past an Advance: err=%v, clock moved %v, want errFakeClockBound and no step back", err, c.Now().Sub(past))
	}
}

func TestFakeClock_DBClockFreezeStepBack(t *testing.T) {
	c := newFakeClock()
	db := &fakeDBClock{clock: c}
	t0 := db.Now()
	db.Step(-time.Minute)
	if got := db.Now(); !got.Equal(t0.Add(-time.Minute)) || !c.Now().Equal(t0) {
		t.Fatalf("after Step(-1m): db %v (want %v), clock %v (want %v)", got, t0.Add(-time.Minute), c.Now(), t0)
	}
	db.Freeze()
	frozen := db.Now()
	fwSleep(t, c, time.Hour)
	if !db.Now().Equal(frozen) {
		t.Fatalf("a frozen database clock moved: %v -> %v", frozen, db.Now())
	}
	db.Step(30 * time.Second)
	if !db.Now().Equal(frozen.Add(30 * time.Second)) {
		t.Fatalf("Step while frozen: %v, want %v", db.Now(), frozen.Add(30*time.Second))
	}
	db.Unfreeze()
	after := db.Now()
	fwSleep(t, c, time.Minute)
	if got := db.Now().Sub(after); got != time.Minute {
		t.Fatalf("an unfrozen database clock advanced %v, want 1m", got)
	}
}

// ---- runs, the marker and the guard ----

func TestFake_CancelClearsMarker_CancelGuardedKeepsIt(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, key, inc := fw.tenantWithKey("a")
	terminating := fw.InsertRun(tid, fwRunSpec{OwesDefers: true})
	claimed := fw.InsertRun(tid, fwRunSpec{OwesDefers: true})
	fw.OpEnterDeferPhase(terminating)
	fw.OpClaimDeferSegment(claimed)

	// The marker is set BEFORE the cancels (a vacuous known-positive would start with none).
	for id, status := range map[string]string{terminating: "terminating", claimed: "running"} {
		s, _ := fw.Run(id)
		if s.PendingTerminal == "" || s.Status != status {
			t.Fatalf("run %s before: status %q marker %q, want %q with a marker", id, s.Status, s.PendingTerminal, status)
		}
	}

	// cancel-guarded refuses on the MARKER: a claimed defer segment reads `running` and is refused too.
	for _, id := range []string{terminating, claimed} {
		before, _ := fw.Run(id)
		r := fw.cancelGuarded(key, id, map[string]any{"incarnation": inc})
		fwWantDetail(t, "cancel-guarded "+id, r, 409, "defer_phase_in_progress")
		after, _ := fw.Run(id)
		if after.PendingTerminal == "" || after.Status != before.Status || after.PollsSinceMark != before.PollsSinceMark {
			t.Fatalf("cancel-guarded changed run %s: %+v -> %+v", id, before, after)
		}
	}

	// The cooperative /cancel (no `preemptive`) touches neither status nor marker, on either run.
	for _, id := range []string{terminating, claimed} {
		before, _ := fw.Run(id)
		fwWant(t, "cooperative /cancel "+id, fw.call(key, http.MethodPost, "/api/workflows/"+id+"/cancel", nil, map[string]any{}), 200)
		after, _ := fw.Run(id)
		before.CancelRequested = true
		if after != before {
			t.Fatalf("a cooperative /cancel moved run %s: %+v -> %+v, want only the cancellation flag", id, before, after)
		}
	}

	// KP: the PRE-EMPTIVE unguarded /cancel clears the marker of a terminating run, cutting its defers short.
	pre := map[string]any{"preemptive": true}
	r := fw.call(key, http.MethodPost, "/api/workflows/"+terminating+"/cancel", nil, pre)
	fwWant(t, "/cancel terminating", r, 200)
	s, _ := fw.Run(terminating)
	if s.PendingTerminal != "" || s.Status != "cancelled" || s.DefersRan {
		t.Fatalf("/cancel of a terminating run: %+v, want cancelled, marker cleared, defers not run", s)
	}
	// And it re-marks a claimed defer segment: a new deadline, the worker fenced out (lease cleared).
	fwWant(t, "/cancel claimed", fw.call(key, http.MethodPost, "/api/workflows/"+claimed+"/cancel", nil, pre), 200)
	s, _ = fw.Run(claimed)
	if s.PendingTerminal == "" || s.Status != "terminating" || s.AssignedTo != "" {
		t.Fatalf("/cancel of a claimed defer segment: %+v, want re-marked, terminating, lease cleared", s)
	}
	if got := fw.UnguardedWrites(fwOriginHelper); got != 4 {
		t.Fatalf("unguarded writes by the helper's key = %d, want 4", got)
	}
}

func TestFake_CancelGuardedRefusalOrder(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, key, inc := fw.tenantWithKey("a")
	otherTid, _, _ := fw.tenantWithKey("b")
	run := fw.InsertRun(tid, fwRunSpec{})
	internal := fw.InsertRun(tid, fwRunSpec{Internal: true})
	foreign := fw.InsertRun(otherTid, fwRunSpec{})
	settled := fw.InsertRun(tid, fwRunSpec{Status: "done"})
	body := map[string]any{"incarnation": inc}

	// An operator key never reaches a tenant route: the confinement 403, no `guarded`.
	r := fw.cancelGuarded(fw.admin(), run, body)
	fwWant(t, "operator key", r, 403)
	if r.has("guarded") || !strings.Contains(r.Raw, "/api/admin/") {
		t.Fatalf("confinement reply %q", r.Raw)
	}

	fw.Set(func(o *fwOptions) { o.LockUnavailable = true })
	r = fw.cancelGuarded(key, run, body)
	fwWantDetail(t, "lock unavailable", r, 501, "incarnation_lock_unavailable")
	if !r.guarded() || r.Header.Get(fwIncarnationHeader) == "" {
		t.Fatalf("501 reply: guarded=%v header=%q", r.guarded(), r.Header.Get(fwIncarnationHeader))
	}
	fw.Set(func(o *fwOptions) { o.LockUnavailable = false })

	for name, b := range map[string]any{
		"no incarnation":      map[string]any{"reason": "x"},
		"null incarnation":    `{"incarnation":null}`,
		"unknown field":       map[string]any{"incarnation": inc, "force": true},
		"incarnation below 1": map[string]any{"incarnation": 0},
		"not an object":       `[1]`,
	} {
		r = fw.cancelGuarded(key, run, b)
		fwWant(t, name, r, 400)
		if !r.guarded() {
			t.Fatalf("%s: a 400 of the guarded route must carry guarded", name)
		}
	}

	// No incarnation on the key (an older resolver, or no auth): 403, no header.
	fw.Set(func(o *fwOptions) { o.KeysLegacyNoHeader = true })
	r = fw.cancelGuarded(key, run, body)
	fwWantDetail(t, "unauthenticated incarnation", r, 403, "incarnation_unauthenticated")
	if r.Header.Get(fwIncarnationHeader) != "" {
		t.Fatal("a key with no incarnation must get no X-Cleat-Tenant-Incarnation")
	}
	fw.Set(func(o *fwOptions) { o.KeysLegacyNoHeader = false })

	// The body names another incarnation than the key: refused before any run is read, so even an
	// internal run's 404 does not come first (two faults -> the earlier).
	fwWantDetail(t, "body != key", fw.cancelGuarded(key, internal, map[string]any{"incarnation": inc + 7}), 409, "incarnation_moved")

	// A foreign, an internal and an absent run are one 404, byte for byte.
	a := fw.cancelGuarded(key, foreign, body)
	b := fw.cancelGuarded(key, internal, body)
	c := fw.cancelGuarded(key, "run-nope", body)
	fwWant(t, "foreign", a, 404)
	if a.Raw != b.Raw || b.Raw != c.Raw || !a.guarded() {
		t.Fatalf("404 bodies differ: foreign %q internal %q absent %q", a.Raw, b.Raw, c.Raw)
	}

	// The tenant row is read under the lock before the run: a suspended tenant wins over a settled run.
	fwWant(t, "suspend", fwResOf(fw.OpSuspend(tid)), 200)
	fwWantDetail(t, "suspended", fw.cancelGuarded(key, run, body), 409, "tenant_suspended")
	fwWantDetail(t, "suspended beats settled", fw.cancelGuarded(key, settled, body), 409, "tenant_suspended")
	fw.OpResumeDrained(tid, inc)

	fwWantDetail(t, "settled", fw.cancelGuarded(key, settled, body), 409, "state_conflict")

	// 200, the COOPERATIVE form (no `preemptive`): guarded, the header, `cancellation_requested`, and the
	// store only sets the lease's flag. The run stays `running` with no marker, so a second cancel is a 200
	// again and not defer_phase_in_progress (engine/store_signals.go RequestCancellationGuardedReceipt).
	r = fw.cancelGuarded(key, run, body)
	fwWant(t, "200", r, 200)
	if !r.guarded() || r.str("status") != "cancellation_requested" || r.Header.Get(fwIncarnationHeader) != fmt.Sprint(inc) {
		t.Fatalf("200 reply %q header %q", r.Raw, r.Header.Get(fwIncarnationHeader))
	}
	if s, _ := fw.Run(run); s.Status != "running" || s.PendingTerminal != "" || !s.CancelRequested {
		t.Fatalf("a cooperative cancel: %+v, want running, no marker, the flag set", s)
	}
	fwWant(t, "second cooperative cancel", fw.cancelGuarded(key, run, body), 200)

	// The PRE-EMPTIVE form (`preemptive: true`) on a run that owes no defer phase settles it in one write:
	// reply status `cancelled`, no marker, nothing to guard a second cancel against, so the second is a
	// state_conflict (preemptivelySettleTo: deferPhaseOwed is false without defers).
	pre := map[string]any{"incarnation": inc, "preemptive": true}
	plain := fw.InsertRun(tid, fwRunSpec{})
	r = fw.cancelGuarded(key, plain, pre)
	fwWant(t, "preemptive, no defers", r, 200)
	if r.str("status") != "cancelled" {
		t.Fatalf("preemptive reply status %q, want cancelled", r.str("status"))
	}
	if s, _ := fw.Run(plain); s.Status != "cancelled" || s.PendingTerminal != "" {
		t.Fatalf("a pre-emptive cancel of a run with no defers: %+v, want cancelled at once, no marker", s)
	}
	fwWantDetail(t, "second preemptive, no defers", fw.cancelGuarded(key, plain, pre), 409, "state_conflict")

	// On a run that owes defers it marks the run `terminating`, and THEN a second cancel is the one the
	// guard exists for.
	owes := fw.InsertRun(tid, fwRunSpec{OwesDefers: true})
	fwWant(t, "preemptive, owes defers", fw.cancelGuarded(key, owes, pre), 200)
	if s, _ := fw.Run(owes); s.Status != "terminating" || s.PendingTerminal == "" {
		t.Fatalf("a pre-emptive cancel of a run that owes defers: %+v, want terminating with a marker", s)
	}
	fwWantDetail(t, "second cancel", fw.cancelGuarded(key, owes, pre), 409, "defer_phase_in_progress")
	fwWantDetail(t, "second cancel, cooperative", fw.cancelGuarded(key, owes, body), 409, "defer_phase_in_progress")

	// `suspended` is a claimable, UNSETTLED status (the drop plan counts it): a run in it that owes defers
	// is marked like a running one, and one that does not is cancelled at once.
	susp := fw.InsertRun(tid, fwRunSpec{Status: "suspended", OwesDefers: true})
	fwWant(t, "suspended run", fw.cancelGuarded(key, susp, pre), 200)
	if s, _ := fw.Run(susp); s.Status != "terminating" {
		t.Fatalf("a suspended run that owes defers: %+v, want terminating", s)
	}
	if got := fw.UnguardedWrites(fwOriginHelper); got != 0 {
		t.Fatalf("unguarded writes = %d, want 0", got)
	}
}

func TestFake_OldWorkerCancelGuardedChangesNothing(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{OldWorker: true})
	tid, key, inc := fw.tenantWithKey("a")
	run := fw.InsertRun(tid, fwRunSpec{})
	before, _ := fw.Run(run)
	r := fw.cancelGuarded(key, run, map[string]any{"incarnation": inc})
	fwWant(t, "old worker", r, 404)
	if r.has("guarded") || r.str("error") != "not found" {
		t.Fatalf("old-worker reply %q: want {\"error\":\"not found\"} and no guarded", r.Raw)
	}
	if after, _ := fw.Run(run); after != before {
		t.Fatalf("an old worker changed the run: %+v -> %+v", before, after)
	}
	if fw.UnguardedWrites(fwOriginHelper) != 0 || fw.Count("cancel-guarded", fwOriginHelper) != 1 {
		t.Fatalf("counts: unguarded %d, cancel-guarded %d", fw.UnguardedWrites(fwOriginHelper), fw.Count("cancel-guarded", fwOriginHelper))
	}

	// Mixed alternates old, new, old (and MixedStartNew flips it): a fresh worker for each start.
	for _, startNew := range []bool{false, true} {
		mw := newFakeWorker(t, fwOptions{Mixed: true, MixedStartNew: startNew})
		mt, mk, mi := mw.tenantWithKey("m")
		var got []int
		for range 3 {
			p := mw.InsertRun(mt, fwRunSpec{})
			got = append(got, mw.cancelGuarded(mk, p, map[string]any{"incarnation": mi}).Status)
		}
		want := []int{404, 200, 404}
		if startNew {
			want = []int{200, 404, 200}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("mixed (startNew=%v): %v, want %v", startNew, got, want)
		}
	}
}

// ---- settling and the reaper ----

func TestFake_SuspendedTerminatingNeverSettles_LiveSettlesAfterN(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	// KP: a suspended tenant's terminating run is unchanged after 10 polls and 6 minutes.
	sTid, _, sInc := fw.tenantWithKey("suspended")
	stuck := fw.InsertRun(sTid, fwRunSpec{OwesDefers: true})
	fw.OpEnterDeferPhase(stuck)
	fwWant(t, "suspend", fw.call(fw.admin(), http.MethodPost, fwTenantPath(sTid, "/suspend"), nil, nil), 200)
	for range 10 {
		if r := fw.plan(sTid); r.num("unsettled_runs") != 1 {
			t.Fatalf("a suspended tenant's terminating run left the plan: %q", r.Raw)
		}
	}
	fw.Clock.Advance(6 * time.Minute)
	if s, _ := fw.Run(stuck); s.Status != "terminating" || s.PendingTerminal == "" || s.DefersRan {
		t.Fatalf("suspended tenant's run moved: %+v", s)
	}
	_ = sInc

	// The live twin settles at exactly SettleAfterPolls (default 2), with its defers when it owed them.
	lTid, lKey, lInc := fw.tenantWithKey("live")
	run := fw.InsertRun(lTid, fwRunSpec{OwesDefers: true})
	five := fw.InsertRun(lTid, fwRunSpec{SettleAfter: 5, OwesDefers: true})
	never := fw.InsertRun(lTid, fwRunSpec{SettleAfter: fwNever, OwesDefers: true})
	for _, id := range []string{run, five, never} {
		// Pre-emptive: only that form marks a run that owes defers.
		fwWant(t, "cancel "+id, fw.cancelGuarded(lKey, id, map[string]any{"incarnation": lInc, "preemptive": true}), 200)
	}
	polls := func() { fw.plan(lTid) }
	polls()
	if s, _ := fw.Run(run); s.Status != "terminating" {
		t.Fatalf("after 1 poll: %+v, want still terminating", s)
	}
	polls()
	if s, _ := fw.Run(run); s.Status != "cancelled" || !s.DefersRan || s.PendingTerminal != "" {
		t.Fatalf("after 2 polls: %+v, want cancelled with its defers run", s)
	}
	for i := 3; i <= 4; i++ {
		polls()
	}
	if s, _ := fw.Run(five); s.Status != "terminating" {
		t.Fatalf("SettleAfter 5 settled at poll 4: %+v", s)
	}
	polls()
	if s, _ := fw.Run(five); s.Status != "cancelled" {
		t.Fatalf("SettleAfter 5 at poll 5: %+v", s)
	}
	for range 5 {
		polls()
	}
	fw.Clock.Advance(6 * time.Minute)
	if s, _ := fw.Run(never); s.Status != "terminating" {
		t.Fatalf("fwNever settled: %+v", s)
	}

	// The 5-minute expiry fires on a default run (polls cannot reach it here), and only at 5 minutes.
	fw2 := newFakeWorker(t, fwOptions{SettleAfterPolls: 1000})
	tid, key, inc := fw2.tenantWithKey("expiry")
	r := fw2.InsertRun(tid, fwRunSpec{OwesDefers: true})
	fwWant(t, "cancel", fw2.cancelGuarded(key, r, map[string]any{"incarnation": inc, "preemptive": true}), 200)
	fw2.Clock.Advance(5*time.Minute - time.Second)
	if s, _ := fw2.Run(r); s.Status != "terminating" {
		t.Fatalf("expired 1s early: %+v", s)
	}
	fw2.Clock.Advance(time.Second)
	if s, _ := fw2.Run(r); s.Status != "cancelled" {
		t.Fatalf("not expired at 5m: %+v", s)
	}
}

func TestFake_ReaperOwnTenantRule(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	lease := func(tid string) string {
		return fw.InsertRun(tid, fwRunSpec{AssignedTo: "w-dead", HeartbeatAt: fw.Clock.Now()})
	}
	tick := func(n int) {
		for range n {
			fwSleep(t, fw.Clock, 30*time.Second)
		}
	}
	tid, _, inc := fw.tenantWithKey("a")
	run := lease(tid)
	fwWant(t, "suspend", fw.call(fw.admin(), http.MethodPost, fwTenantPath(tid, "/suspend"), nil, nil), 200)

	// KP: without an own-tenant worker a suspended tenant's stale lease is not reaped (20 ticks, 10 min).
	tick(20)
	if s, _ := fw.Run(run); s.AssignedTo != "w-dead" || s.Status != "running" {
		t.Fatalf("a suspended tenant's lease was reaped with no own-tenant worker: %+v", s)
	}
	// ... and with one it is, on the next tick.
	fw.OpStartOwnTenantWorker(tid)
	tick(1)
	if s, _ := fw.Run(run); s.AssignedTo != "" || s.Status != "ready" {
		t.Fatalf("with an own-tenant worker: %+v, want reclaimed and ready", s)
	}

	// A suspended tenant resumed is a live tenant: the ordinary reaper reaches its lease.
	tid2, _, inc2 := fw.tenantWithKey("b")
	run2 := lease(tid2)
	fw.call(fw.admin(), http.MethodPost, fwTenantPath(tid2, "/suspend"), nil, nil)
	tick(20)
	if s, _ := fw.Run(run2); s.AssignedTo == "" {
		t.Fatalf("reaped while suspended: %+v", s)
	}
	fwWant(t, "resume", fwResOf(fw.OpResumeDrained(tid2, inc2)), 200)
	tick(1)
	if s, _ := fw.Run(run2); s.AssignedTo != "" || s.Status != "ready" {
		t.Fatalf("after resume-drained: %+v, want ready", s)
	}
	_ = inc

	// A live tenant's lease is reaped once past the window (2m) on a 30s tick.
	tid3, _, _ := fw.tenantWithKey("c")
	run3 := lease(tid3)
	tick(3)
	if s, _ := fw.Run(run3); s.AssignedTo == "" {
		t.Fatalf("reaped before the window: %+v", s)
	}
	tick(2)
	if s, _ := fw.Run(run3); s.AssignedTo != "" {
		t.Fatalf("not reaped after the window: %+v", s)
	}

	// NoEligibleWorker: held past 3x(window+interval), reaped after OpStartEligibleWorker.
	fw2 := newFakeWorker(t, fwOptions{NoEligibleWorker: true})
	tid4 := fw2.NewTenant("d")
	run4 := fw2.InsertRun(tid4, fwRunSpec{AssignedTo: "w-dead", HeartbeatAt: fw2.Clock.Now()})
	for range 16 { // 8 minutes > 3 x (2m + 30s)
		fwSleep(t, fw2.Clock, 30*time.Second)
	}
	if s, _ := fw2.Run(run4); s.AssignedTo != "w-dead" {
		t.Fatalf("reaped with no eligible worker: %+v", s)
	}
	fw2.OpStartEligibleWorker()
	fwSleep(t, fw2.Clock, 30*time.Second)
	if s, _ := fw2.Run(run4); s.AssignedTo != "" {
		t.Fatalf("not reaped after an eligible worker started: %+v", s)
	}
}

func fwResOf(st int, b []byte) fwRes { return fwDecode(st, nil, b) }

// ---- the drained routes ----

func TestFake_SuspendDrainedExpiredThenFenceMoved(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, _, inc := fw.tenantWithKey("a")
	fence := fw.plan(tid).num("fence")
	send := func(g *fwGate, notAfter time.Duration, f int64) <-chan fwRes {
		body := fw.drainedBody(notAfter, f, inc)
		ch := fwAsync(func() fwRes { return fw.suspendDrained(fw.admin(), tid, body) })
		fw.WaitArrived(g)
		return ch
	}
	gate := func() *fwGate { return fw.Gate(fwMatch{Route: "suspend-drained", Tenant: tid}) }

	// Released past not_after: request_expired, judged at RELEASE by the database clock.
	g := gate()
	ch := send(g, time.Minute, fence)
	fw.Clock.Advance(2 * time.Minute)
	g.Release()
	fwWantDetail(t, "expired", fwAwait(t, fw, ch), 409, "request_expired")
	if fw.Tenant(tid).Suspended {
		t.Fatal("an expired request suspended the tenant")
	}

	// Inside not_after, but the fence moved while it was held.
	g = gate()
	ch = send(g, 10*time.Minute, fence)
	fwWant(t, "resume", fwResOf(fw.OpResumeDrained(tid, inc)), 200)
	g.Release()
	fwWantDetail(t, "fence moved", fwAwait(t, fw, ch), 409, "fence_moved")

	// KP: with the fence compare switched off the same request commits.
	fence = fw.plan(tid).num("fence")
	fw.Set(func(o *fwOptions) { o.FenceCompareOff = true })
	g = gate()
	ch = send(g, 10*time.Minute, fence)
	fw.OpResumeDrained(tid, inc)
	g.Release()
	r := fwAwait(t, fw, ch)
	fwWant(t, "fence compare off", r, 200)
	if !fw.Tenant(tid).Suspended {
		t.Fatal("the request that skipped the fence compare did not suspend the tenant")
	}
	fw.Set(func(o *fwOptions) { o.FenceCompareOff = false })

	// The offset row: the database clock 1 minute BEHIND the fake clock. not_after = Now-30s is still
	// ahead of the database, so it is not expired; a model that reads the fake clock says request_expired.
	tid2, _, inc2 := fw.tenantWithKey("b")
	fence2 := fw.plan(tid2).num("fence")
	fw.DB.SetOffset(-time.Minute)
	r = fw.suspendDrained(fw.admin(), tid2, map[string]any{
		"not_after": fw.Clock.Now().Add(-30 * time.Second).UTC().Format(time.RFC3339Nano), "fence": fence2, "incarnation": inc2})
	fwWant(t, "offset row", r, 200)
	// And it is expired once the database clock passes it.
	fw.DB.SetOffset(0)
	fw.OpResumeDrained(tid2, inc2)
	fence2 = fw.plan(tid2).num("fence")
	r = fw.suspendDrained(fw.admin(), tid2, map[string]any{
		"not_after": fw.Clock.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), "fence": fence2, "incarnation": inc2})
	fwWantDetail(t, "past not_after", r, 409, "request_expired")
}

func TestFake_DrainedRoutesIncarnationAndUnsettled(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, _, inc := fw.tenantWithKey("a")
	fence := fw.plan(tid).num("fence")
	run := fw.InsertRun(tid, fwRunSpec{})

	// unsettled_runs, with the count; no drained reply carries the incarnation header.
	r := fw.suspendDrained(fw.admin(), tid, fw.drainedBody(time.Hour, fence, inc))
	fwWantDetail(t, "unsettled", r, 409, "unsettled_runs")
	if r.num("unsettled") != 1 || !r.guarded() {
		t.Fatalf("unsettled reply %q", r.Raw)
	}
	fw.OpForceFail(run)
	r = fw.suspendDrained(fw.admin(), tid, fw.drainedBody(time.Hour, fence, inc))
	fwWant(t, "suspend-drained", r, 200)
	if !r.guarded() || r.num("fence") != fence || r.num("incarnation") != inc || r.Header.Get(fwIncarnationHeader) != "" {
		t.Fatalf("200 reply %q header %q", r.Raw, r.Header.Get(fwIncarnationHeader))
	}

	// Another incarnation in the body (the fence is current): incarnation_moved.
	fwWantDetail(t, "incarnation_moved", fw.dropDrained(fw.admin(), tid, fw.drainedBody(time.Hour, fence, inc+9)), 409, "incarnation_moved")

	// The live drop: not_suspended when the tenant is not.
	tid2, _, inc2 := fw.tenantWithKey("b")
	fence2 := fw.plan(tid2).num("fence")
	fwWantDetail(t, "not_suspended", fw.dropDrained(fw.admin(), tid2, fw.drainedBody(time.Hour, fence2, inc2)), 409, "not_suspended")

	// A drop commits; the repeat is already_dropped EVEN PAST not_after, for the same fence only.
	body := fw.drainedBody(time.Minute, fence, inc)
	r = fw.dropDrained(fw.admin(), tid, body)
	fwWant(t, "drop-drained", r, 200)
	if r.str("already_dropped") != "false" || r.str("dropped") != "true" || !r.guarded() {
		t.Fatalf("drop reply %q", r.Raw)
	}
	if ti, tf, ok := fw.Tombstone(tid); !ok || ti != inc || tf != fence {
		t.Fatalf("the tombstone: incarnation %d fence %d present=%v, want %d and %d (the fence that made it)", ti, tf, ok, inc, fence)
	}
	fw.Clock.Advance(time.Hour)
	r = fw.dropDrained(fw.admin(), tid, body)
	fwWant(t, "repeat past not_after", r, 200)
	if r.str("already_dropped") != "true" {
		t.Fatalf("repeat reply %q", r.Raw)
	}
	fwWantDetail(t, "repeat, another fence", fw.dropDrained(fw.admin(), tid, fw.drainedBody(time.Hour, fence+1, inc)), 409, "fence_moved")
	fwWantDetail(t, "repeat, no fence", fw.dropDrained(fw.admin(), tid, map[string]any{
		"not_after": body["not_after"], "incarnation": inc}), 409, "fence_required")
	fwWantDetail(t, "repeat, another incarnation", fw.dropDrained(fw.admin(), tid, fw.drainedBody(time.Hour, fence, inc+1)), 409, "incarnation_moved")

	// KP: a dropped tenant's suspend-drained and resume-drained are the guarded 404 with NO reason,
	// tombstone or not (lockForDrained finds no row).
	check404 := func(what string) {
		t.Helper()
		for _, r := range []fwRes{
			fw.suspendDrained(fw.admin(), tid, fw.drainedBody(time.Hour, fence, inc)),
			fw.call(fw.admin(), http.MethodPost, fwTenantPath(tid, "/resume-drained"), nil, map[string]any{"incarnation": inc}),
		} {
			fwWant(t, what, r, 404)
			if !r.guarded() || r.has("reason") || r.str("error") != "not found" {
				t.Fatalf("%s: reply %q, want the guarded {\"error\":\"not found\"} with no reason", what, r.Raw)
			}
		}
	}
	check404("with a tombstone")

	// Create of the tombstoned id: 409 reason=tenant_id_dropped.
	r = fw.call(fw.HelperProvisionKey(), http.MethodPost, "/api/admin/tenants", nil,
		map[string]any{"tenant_id": tid, "name": "again", "org_name": "o"})
	fwWant(t, "create tombstoned", r, 409)
	if r.str("reason") != "tenant_id_dropped" {
		t.Fatalf("create reply %q", r.Raw)
	}

	fwWant(t, "delete tombstone", fwResOf(fw.OpDeleteTombstone(tid)), 200)
	check404("without a tombstone")
	r = fw.dropDrained(fw.admin(), tid, body)
	fwWant(t, "untombstoned drop-drained", r, 404)
	if r.str("reason") != "tenant_not_found" || !r.guarded() {
		t.Fatalf("untombstoned drop-drained reply %q", r.Raw)
	}

	// Recreated: the id is a live tenant at I2, and I1's request is incarnation_moved against that row.
	i2 := fw.OpRecreate(tid)
	if i2 == inc {
		t.Fatalf("recreated at the same incarnation %d", i2)
	}
	fence3 := fw.plan(tid).num("fence")
	fwWantDetail(t, "I1 against I2", fw.suspendDrained(fw.admin(), tid, fw.drainedBody(time.Hour, fence3, inc)), 409, "incarnation_moved")
}

func TestFake_InternalRunCountsInBoth(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, key, inc := fw.tenantWithKey("a")
	internal := fw.InsertRun(tid, fwRunSpec{Internal: true})
	p := fw.plan(tid)
	if p.num("unsettled_runs") != 1 || p.num("unsettled_internal_runs") != 1 {
		t.Fatalf("plan counts: %q, want unsettled_runs 1 and unsettled_internal_runs 1", p.Raw)
	}
	l := fw.call(key, http.MethodGet, "/api/workflows", nil, nil)
	fwWant(t, "listing", l, 200)
	if l.Header.Get("X-Total-Count") != "0" || strings.TrimSpace(l.Raw) != "[]" {
		t.Fatalf("an internal run is listed: total %q body %q", l.Header.Get("X-Total-Count"), l.Raw)
	}
	fwWant(t, "cancel-guarded internal", fw.cancelGuarded(key, internal, map[string]any{"incarnation": inc}), 404)
	r := fw.suspendDrained(fw.admin(), tid, fw.drainedBody(time.Hour, p.num("fence"), inc))
	fwWantDetail(t, "suspend-drained", r, 409, "unsettled_runs")
	if r.num("unsettled") != 1 {
		t.Fatalf("unsettled %q, want 1", r.Raw)
	}
	st, body := fw.OpSuspendAndDrop(tid)
	if st != 409 || !strings.Contains(string(body), "unsettled_runs") {
		t.Fatalf("OpSuspendAndDrop with an internal run: %d %s", st, body)
	}
	if s := fw.Tenant(tid); !s.Exists || !s.Suspended || s.Tombstoned {
		t.Fatalf("the tenant after the refused drop: %+v, want existing, suspended, untombstoned", s)
	}
	fw.OpForceFail(internal)
	st, body = fw.OpSuspendAndDrop(tid)
	if st != 200 {
		t.Fatalf("OpSuspendAndDrop once settled: %d %s", st, body)
	}
}

func TestFake_DrainedRoutesPermissionsAnd501(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, _, inc := fw.tenantWithKey("a")
	fence := fw.plan(tid).num("fence")
	prov := fw.HelperProvisionKey()
	other := fw.MintProvisionKey("someone-else")

	// KP: a non-creator provision key is the 404 of a tenant that does not exist, and nothing is written.
	for what, r := range map[string]fwRes{
		"suspend-drained": fw.suspendDrained(other, tid, fw.drainedBody(time.Hour, fence, inc)),
		"drop-drained":    fw.dropDrained(other, tid, fw.drainedBody(time.Hour, fence, inc)),
	} {
		fwWant(t, what+" by a non-creator", r, 404)
		if !r.guarded() {
			t.Fatalf("%s: the 404 must carry guarded: %q", what, r.Raw)
		}
	}
	if fw.Tenant(tid).Suspended {
		t.Fatal("a non-creator suspended the tenant")
	}
	// ... and the creator's own key commits.
	fwWant(t, "suspend-drained by the creator", fw.suspendDrained(prov, tid, fw.drainedBody(time.Hour, fence, inc)), 200)

	// KP: resume-drained and recovery-key are off a provision key's allow-list: the scope gate's 403,
	// verbatim, text/plain, no guarded, before any handler.
	r := fw.call(prov, http.MethodPost, fwTenantPath(tid, "/resume-drained"), nil, map[string]any{"incarnation": inc})
	fwWant(t, "resume-drained by a provision key", r, 403)
	if r.Raw != fwScopeGateBody+"\n" || !strings.HasPrefix(r.Header.Get("Content-Type"), "text/plain") || strings.Contains(r.Raw, "guarded") {
		t.Fatalf("gate reply %q (%s)", r.Raw, r.Header.Get("Content-Type"))
	}
	if !fw.Tenant(tid).Suspended {
		t.Fatal("a provision key resumed the tenant")
	}
	tid2 := fw.NewTenant("b")
	r = fw.call(prov, http.MethodPost, fwTenantPath(tid2, "/recovery-key"), http.Header{"X-Confirm": {tid2}}, map[string]any{"reason": "x"})
	fwWant(t, "recovery-key by a provision key", r, 403)
	// Nothing was minted: the operator's own call finds no live key.
	ks := &memoryKeyStore{}
	if st, b := fw.OpRecoveryKey(tid2, 0, ks); st != http.StatusCreated {
		t.Fatalf("recovery-key after the refused provision attempt: %d %s (a key was minted)", st, b)
	}

	// NoProvisioner: 501 with guarded on all three (a MySQL or sharded worker).
	fw.Set(func(o *fwOptions) { o.NoProvisioner = true })
	tid3 := fw.NewTenant("c")
	for what, r := range map[string]fwRes{
		"suspend-drained": fw.suspendDrained(fw.admin(), tid3, fw.drainedBody(time.Hour, 1, 1)),
		"drop-drained":    fw.dropDrained(fw.admin(), tid3, fw.drainedBody(time.Hour, 1, 1)),
		"resume-drained":  fw.call(fw.admin(), http.MethodPost, fwTenantPath(tid3, "/resume-drained"), nil, map[string]any{"incarnation": 1}),
	} {
		fwWant(t, what+" without a provisioner", r, 501)
		if !r.guarded() {
			t.Fatalf("%s: the 501 must carry guarded: %q", what, r.Raw)
		}
	}
	// The three unguarded provisionActor routes refuse the same way, before their admin check: create,
	// the tombstone delete and recovery-key (KP: a provision key would otherwise get recovery-key's 403).
	for what, r := range map[string]fwRes{
		"create":           fw.call(fw.HelperProvisionKey(), http.MethodPost, "/api/admin/tenants", nil, map[string]any{"name": "x", "org_name": "o"}),
		"delete-tombstone": fw.call(fw.admin(), http.MethodDelete, fwTenantPath(tid3, "/tombstone"), http.Header{"X-Confirm": {tid3}}, nil),
		"recovery-key":     fw.call(fw.admin(), http.MethodPost, fwTenantPath(tid3, "/recovery-key"), http.Header{"X-Confirm": {tid3}}, map[string]any{"reason": "x"}),
	} {
		fwWant(t, what+" without a provisioner", r, 501)
		if r.has("guarded") {
			t.Fatalf("%s: an unguarded route's 501 must not carry guarded: %q", what, r.Raw)
		}
	}
}

// create answers 201 when it created the tenant and 200 when it already existed, the key (created only)
// carries `provisional` and `confirm`, and neither reply is cached (api_admin_provision.go).
func TestFake_CreateStatusAndKeyShape(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	prov := fw.HelperProvisionKey()
	body := map[string]any{"tenant_id": "00000000-0000-4000-8000-0000000000aa", "name": "n", "org_name": "o"}
	r := fw.call(prov, http.MethodPost, "/api/admin/tenants", nil, body)
	fwWant(t, "create", r, 201)
	key, _ := r.Obj["key"].(map[string]any)
	if r.str("outcome") != "created" || key["provisional"] != true || !strings.Contains(fmt.Sprint(key["confirm"]), "/confirm") || key["secret"] == "" || r.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("create reply %q (Cache-Control %q), want outcome created and a provisional key with a confirm line", r.Raw, r.Header.Get("Cache-Control"))
	}
	r = fw.call(prov, http.MethodPost, "/api/admin/tenants", nil, body)
	fwWant(t, "create again", r, 200)
	if r.str("outcome") != "exists" || r.has("key") {
		t.Fatalf("create replay %q, want outcome exists and no key", r.Raw)
	}
}

func TestFake_DropDrainedHeaderChecks(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, _, inc := fw.tenantWithKey("a")
	fence := fw.plan(tid).num("fence")
	fwWant(t, "suspend", fw.suspendDrained(fw.admin(), tid, fw.drainedBody(time.Hour, fence, inc)), 200)
	body := func() map[string]any { return fw.drainedBody(time.Hour, fence, inc) }
	do := func(h http.Header, b any) fwRes {
		return fw.call(fw.admin(), http.MethodPost, fwTenantPath(tid, "/drop-drained"), h, b)
	}
	audit := http.Header{"X-Audit-Loss": {"accepted"}}
	with := func(base http.Header, kv ...string) http.Header {
		h := base.Clone()
		for i := 0; i+1 < len(kv); i += 2 {
			h[kv[i]] = append(h[kv[i]], kv[i+1])
		}
		return h
	}

	// X-Confirm: none, another id, or two values -> 400, and the 400 carries guarded.
	for what, h := range map[string]http.Header{
		"no X-Confirm":  audit,
		"another id":    with(audit, "X-Confirm", "00000000-0000-4000-8000-0000000000ff"),
		"two X-Confirm": with(audit, "X-Confirm", tid, "X-Confirm", tid),
		"suffixed":      with(audit, "X-Confirm", tid+"x"),
	} {
		r := do(h, body())
		fwWant(t, what, r, 400)
		if !r.guarded() || !strings.Contains(r.str("error"), "X-Confirm") {
			t.Fatalf("%s: reply %q, want guarded and the X-Confirm message", what, r.Raw)
		}
	}
	// X-Tenant-Incarnation of any value -> 400, and it is checked AFTER X-Confirm and BEFORE the disposition.
	r := do(with(http.Header{}, "X-Confirm", tid, "X-Tenant-Incarnation", "1"), body())
	if r.Status != 400 || !strings.Contains(r.str("error"), "X-Tenant-Incarnation") || r.has("reason") {
		t.Fatalf("X-Tenant-Incarnation without a disposition: %q, want its own 400", r.Raw)
	}
	r = do(with(audit, "X-Confirm", "nope", "X-Tenant-Incarnation", "1"), body())
	if !strings.Contains(r.str("error"), "X-Confirm") {
		t.Fatalf("X-Confirm must be checked before X-Tenant-Incarnation: %q", r.Raw)
	}
	// No disposition: reason=audit_disposition_required. KP: a model with no disposition check would proceed.
	r = do(http.Header{"X-Confirm": {tid}}, body())
	fwWant(t, "no disposition", r, 400)
	if r.str("reason") != "audit_disposition_required" || !r.guarded() {
		t.Fatalf("no disposition: %q", r.Raw)
	}
	r = do(http.Header{"X-Confirm": {tid}, "X-Audit-Loss": {"rejected"}}, body())
	if r.Status != 400 || r.str("reason") != "audit_disposition_required" {
		t.Fatalf("X-Audit-Loss: rejected: %q", r.Raw)
	}
	// Both, or one twice: a plain 400 with no reason.
	for what, h := range map[string]http.Header{
		"both":       {"X-Confirm": {tid}, "X-Audit-Loss": {"accepted"}, "X-Audit-Expect": {"e30"}},
		"loss twice": {"X-Confirm": {tid}, "X-Audit-Loss": {"accepted", "accepted"}},
	} {
		r = do(h, body())
		if r.Status != 400 || r.has("reason") || !strings.Contains(r.str("error"), "exactly one") {
			t.Fatalf("%s: %q", what, r.Raw)
		}
	}
	// A malformed X-Audit-Expect is 400; a well-formed one is decoded and then accepted (not modelled).
	r = do(http.Header{"X-Confirm": {tid}, "X-Audit-Expect": {"!!not-base64!!"}}, body())
	if r.Status != 400 || !strings.Contains(r.str("error"), "invalid X-Audit-Expect") {
		t.Fatalf("malformed X-Audit-Expect: %q", r.Raw)
	}
	// X-Confirm plus X-Audit-Loss: accepted reaches the BODY checks: an empty body is the body's 400.
	r = do(fwDropHdr(tid), map[string]any{})
	if r.Status != 400 || !strings.Contains(r.str("error"), "incarnation is required") || r.has("reason") {
		t.Fatalf("empty body past the headers: %q", r.Raw)
	}
	// Every refusal above changed nothing; the headers of every attempt are in the request log.
	if !fw.Tenant(tid).Exists {
		t.Fatal("a refused drop-drained dropped the tenant")
	}
	logged := fw.Arrivals(fwMatch{Route: "drop-drained"})
	var noConfirm, accepted int
	for _, e := range logged {
		if len(e.Header.Values("X-Confirm")) == 0 {
			noConfirm++
		}
		if e.Header.Get("X-Confirm") == tid && e.Header.Get("X-Audit-Loss") == "accepted" {
			accepted++
		}
	}
	if len(logged) < 8 || noConfirm == 0 || accepted == 0 {
		t.Fatalf("the request log does not record the headers: %d entries, %d without X-Confirm, %d with both", len(logged), noConfirm, accepted)
	}
	// A well-formed X-Audit-Expect proceeds (the comparison is not modelled) and the drop commits.
	expect := base64.RawURLEncoding.EncodeToString([]byte(`{"schemas":[]}`))
	r = do(http.Header{"X-Confirm": {tid}, "X-Audit-Expect": {expect}}, body())
	fwWant(t, "well-formed X-Audit-Expect", r, 200)
	if r.str("audit_expectation") != "matched" {
		t.Fatalf("expected drop reply: %q", r.Raw)
	}
}

func TestFake_PreS5dAndGate403AndOlderResume(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{PreS5d: true})
	tid, _, inc := fw.tenantWithKey("a")
	if r := fw.plan(tid); r.has("fence") || !r.has("incarnation") {
		t.Fatalf("a pre-S5d plan: %q, want incarnation and no fence", r.Raw)
	}
	// A fenced send is a strict-decode 400; an unfenced one executes with no fence check.
	r := fw.suspendDrained(fw.admin(), tid, fw.drainedBody(time.Hour, 12345, inc))
	fwWant(t, "pre-S5d, fenced", r, 400)
	if !r.guarded() || fw.Tenant(tid).Suspended {
		t.Fatalf("pre-S5d fenced send: %q suspended=%v", r.Raw, fw.Tenant(tid).Suspended)
	}
	r = fw.suspendDrained(fw.admin(), tid, map[string]any{"not_after": fw.DB.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano), "incarnation": inc})
	fwWant(t, "pre-S5d, unfenced", r, 200)
	fw.Set(func(o *fwOptions) { o.PreS5d = false })

	// Gate403: the old allow-list's 403, text/plain, no guarded; nothing applied.
	tid2, _, inc2 := fw.tenantWithKey("b")
	fw.Set(func(o *fwOptions) { o.Gate403 = true })
	r = fw.suspendDrained(fw.HelperProvisionKey(), tid2, fw.drainedBody(time.Hour, fw.plan(tid2).num("fence"), inc2))
	fwWant(t, "Gate403", r, 403)
	if r.Raw != fwScopeGateBody+"\n" || r.has("guarded") || fw.Tenant(tid2).Suspended {
		t.Fatalf("Gate403 reply %q suspended=%v", r.Raw, fw.Tenant(tid2).Suspended)
	}
	// KP: an ADMIN key passes the old gate and meets the tenant tail's unguarded 404, not the gate's 403.
	r = fw.suspendDrained(fw.admin(), tid2, fw.drainedBody(time.Hour, fw.plan(tid2).num("fence"), inc2))
	fwWant(t, "Gate403, admin key", r, 404)
	if r.has("guarded") || r.Raw == fwScopeGateBody+"\n" || fw.Tenant(tid2).Suspended {
		t.Fatalf("Gate403 with an admin key: %q suspended=%v, want the unguarded 404 and nothing written", r.Raw, fw.Tenant(tid2).Suspended)
	}
	fw.Set(func(o *fwOptions) { o.Gate403 = false })

	// OlderResume: the unguarded 404, nothing written, no guarded.
	fw.Set(func(o *fwOptions) { o.OlderResume = true })
	resume := func() fwRes {
		return fw.call(fw.admin(), http.MethodPost, fwTenantPath(tid, "/resume-drained"), nil, map[string]any{"incarnation": inc})
	}
	r = resume()
	fwWant(t, "OlderResume", r, 404)
	if r.has("guarded") || !fw.Tenant(tid).Suspended {
		t.Fatalf("OlderResume reply %q suspended=%v", r.Raw, fw.Tenant(tid).Suspended)
	}
	if fw.UnguardedWrites(fwOriginHelper) != 0 {
		t.Fatal("OlderResume counted an unguarded write")
	}
	// KP switch: it executes a plain resume, counted under the REQUESTING key's origin (the helper's).
	fw.Set(func(o *fwOptions) { o.OlderResumeExecutesPlain = true })
	r = resume()
	fwWant(t, "OlderResumeExecutesPlain", r, 200)
	if fw.Tenant(tid).Suspended || r.has("guarded") {
		t.Fatalf("the switch did not execute a plain resume: %q", r.Raw)
	}
	if fw.UnguardedWrites(fwOriginHelper) != 1 || fw.UnguardedWrites(fwOriginOperator) != 0 {
		t.Fatalf("unguarded writes: helper %d operator %d, want 1 and 0", fw.UnguardedWrites(fwOriginHelper), fw.UnguardedWrites(fwOriginOperator))
	}
}

func TestFake_DropPlanShapes(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, _, inc := fw.tenantWithKey("a")
	fw.DB.SetOffset(-time.Minute) // KP: a plan that reads the fake clock instead of the database's differs
	r := fw.plan(tid)
	fwWant(t, "plan", r, 200)
	now, err := time.Parse(time.RFC3339Nano, r.str("now"))
	if err != nil || !now.Equal(fw.DB.Now()) || now.Equal(fw.Clock.Now()) {
		t.Fatalf("plan now %q (err %v): want the database clock %v, not the fake clock %v", r.str("now"), err, fw.DB.Now(), fw.Clock.Now())
	}
	if r.num("incarnation") != inc || !r.has("fence") || r.str("retained") != "[]" || r.str("name") != "a" {
		t.Fatalf("plan %q", r.Raw)
	}
	fw.Set(func(o *fwOptions) { o.LegacyDropPlan = true })
	r = fw.plan(tid)
	for _, k := range []string{"incarnation", "fence", "now"} {
		if r.has(k) {
			t.Fatalf("a legacy plan has %q: %q", k, r.Raw)
		}
	}
	if !r.has("unsettled_runs") {
		t.Fatalf("a legacy plan: %q", r.Raw)
	}
	fw.Set(func(o *fwOptions) { o.LegacyDropPlan, o.NoInternalCount = false, true })
	if r = fw.plan(tid); r.has("unsettled_internal_runs") || !r.has("fence") {
		t.Fatalf("NoInternalCount plan: %q", r.Raw)
	}
	fw.Set(func(o *fwOptions) { o.NoInternalCount, o.DropPlan403 = false, true })
	if r = fw.plan(tid); r.Status != 403 || r.Raw != fwScopeGateBody+"\n" {
		t.Fatalf("DropPlan403: %d %q", r.Status, r.Raw)
	}
	fw.Set(func(o *fwOptions) { o.DropPlan403 = false })
	// A tenant this provision key did not create, and an absent one, are the same 404.
	other := fw.MintProvisionKey("someone-else")
	for what, key := range map[string]string{"foreign provision key": other} {
		if r := fw.call(key, http.MethodGet, fwTenantPath(tid, "/drop-plan"), nil, nil); r.Status != 404 {
			t.Fatalf("%s: %d", what, r.Status)
		}
	}
	if r := fw.call(fw.admin(), http.MethodGet, fwTenantPath("00000000-0000-4000-8000-0000000000ee", "/drop-plan"), nil, nil); r.Status != 404 {
		t.Fatalf("absent tenant: %d", r.Status)
	}
	if r := fw.call(fw.HelperProvisionKey(), http.MethodGet, fwTenantPath(tid, "/drop-plan"), nil, nil); r.Status != 200 {
		t.Fatalf("the creator's provision key: %d", r.Status)
	}
}

// ---- schedules ----

func TestFake_ScheduleListingHeaderFollowsScript(t *testing.T) {
	odd := func(n int) bool { return n%2 == 1 }
	fw := newFakeWorker(t, fwOptions{Script: fwScript{CoreGuarded: odd, PluginGuarded: odd}})
	tid, key, _ := fw.tenantWithKey("a")
	fw.AddSchedule(tid, fwSchedSpec{Name: "on", Enabled: true})
	fw.AddSchedule(tid, fwSchedSpec{Name: "off"})
	fw.AddSchedule(tid, fwSchedSpec{Name: "p-on", Plugin: true, Enabled: true})
	hdr := http.Header{"Accept": {"application/json"}}

	// KP, both ways, core and plugin: the header is exactly what the script says for the n-th listing.
	for _, path := range []string{"/api/schedules", "/schedules"} {
		for n := 1; n <= 4; n++ {
			r := fw.call(key, http.MethodGet, path, hdr, nil)
			fwWant(t, path, r, 200)
			got := r.Header.Get(fwSchedulesGuardedHeader)
			if want := map[bool]string{true: "true", false: ""}[odd(n)]; got != want {
				t.Fatalf("%s listing %d: header %q, want %q", path, n, got, want)
			}
		}
	}
	// The core listing shows enabled and disabled; the plugin one its own kind.
	fw2 := newFakeWorker(t, fwOptions{})
	tid2, key2, _ := fw2.tenantWithKey("b")
	fw2.AddSchedule(tid2, fwSchedSpec{Name: "on", Enabled: true})
	fw2.AddSchedule(tid2, fwSchedSpec{Name: "off"})
	fw2.AddSchedule(tid2, fwSchedSpec{Name: "p", Plugin: true, Enabled: true})
	r := fw2.call(key2, http.MethodGet, "/api/schedules", hdr, nil)
	if r.Header.Get(fwSchedulesGuardedHeader) != "" || strings.Count(r.Raw, `"name"`) != 2 || strings.Count(r.Raw, "disabled_at") != 1 {
		t.Fatalf("core listing with no script: header %q body %q", r.Header.Get(fwSchedulesGuardedHeader), r.Raw)
	}
	r = fw2.call(key2, http.MethodGet, "/schedules", hdr, nil)
	if strings.Count(r.Raw, `"id"`) != 1 {
		t.Fatalf("plugin listing: %q", r.Raw)
	}

	// Plugin modes.
	fw2.Set(func(o *fwOptions) { o.PluginAbsent = true })
	r = fw2.call(key2, http.MethodGet, "/schedules", hdr, nil)
	if r.Status != 404 || r.str("error") != "not found" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("PluginAbsent: %d %q", r.Status, r.Raw)
	}
	fw2.Set(func(o *fwOptions) { o.PluginAbsent, o.PluginHTML200 = false, true })
	r = fw2.call(key2, http.MethodGet, "/schedules", hdr, nil)
	if r.Status != 200 || !strings.HasPrefix(r.Header.Get("Content-Type"), "text/html") || r.Obj != nil {
		t.Fatalf("PluginHTML200: %d %q (%s)", r.Status, r.Raw, r.Header.Get("Content-Type"))
	}
	fw2.Set(func(o *fwOptions) { o.PluginHTML200, o.Plugin500 = false, true })
	if r = fw2.call(key2, http.MethodGet, "/schedules", hdr, nil); r.Status != 500 {
		t.Fatalf("Plugin500: %d", r.Status)
	}
}

func TestFake_GuardedScheduleWrites(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, key, inc := fw.tenantWithKey("a")
	core := fw.AddSchedule(tid, fwSchedSpec{Name: "s1", Enabled: true})
	plug := fw.AddSchedule(tid, fwSchedSpec{Plugin: true, Enabled: true})
	paths := map[string]string{"core": "/api/schedules/" + core + "/set-enabled-guarded", "plugin": "/schedules/" + plug + "/set-enabled-guarded"}
	enabled := func(id string) bool {
		for _, s := range fw.Schedules() {
			if s.ID == id || s.Name == id {
				return s.Enabled
			}
		}
		t.Fatalf("no schedule %s", id)
		return false
	}
	body := func(en bool, i int64) map[string]any { return map[string]any{"enabled": en, "incarnation": i} }

	for kind, path := range paths {
		r := fw.call(key, http.MethodPost, path, nil, body(false, inc))
		fwWant(t, kind+" disable", r, 200)
		if !r.guarded() || r.str("status") != "disabled" || r.Header.Get(fwIncarnationHeader) != fmt.Sprint(inc) {
			t.Fatalf("%s 200 reply %q header %q", kind, r.Raw, r.Header.Get(fwIncarnationHeader))
		}
		fwWantDetail(t, kind+" incarnation_moved", fw.call(key, http.MethodPost, path, nil, body(true, inc+3)), 409, "incarnation_moved")
		for what, b := range map[string]any{"missing enabled": map[string]any{"incarnation": inc}, "unknown field": map[string]any{"enabled": true, "incarnation": inc, "x": 1}} {
			if r := fw.call(key, http.MethodPost, path, nil, b); r.Status != 400 || !r.guarded() {
				t.Fatalf("%s %s: %d %q", kind, what, r.Status, r.Raw)
			}
		}
	}
	if enabled(core) || enabled(plug) {
		t.Fatal("the disables did not apply")
	}
	fw.Set(func(o *fwOptions) { o.KeysLegacyNoHeader = true })
	for kind, path := range paths {
		fwWantDetail(t, kind+" unauthenticated", fw.call(key, http.MethodPost, path, nil, body(true, inc)), 403, "incarnation_unauthenticated")
	}
	fw.Set(func(o *fwOptions) { o.KeysLegacyNoHeader = false; o.LockUnavailable = true })
	fwWantDetail(t, "core lock unavailable", fw.call(key, http.MethodPost, paths["core"], nil, body(true, inc)), 501, "incarnation_lock_unavailable")
	fwWant(t, "plugin is unaffected by the core's switch", fw.call(key, http.MethodPost, paths["plugin"], nil, body(true, inc)), 200)
	fw.Set(func(o *fwOptions) { o.LockUnavailable = false; o.PluginLockUnavailable = true })
	fwWantDetail(t, "plugin lock unavailable", fw.call(key, http.MethodPost, paths["plugin"], nil, body(true, inc)), 501, "incarnation_lock_unavailable")
	fw.Set(func(o *fwOptions) { o.PluginLockUnavailable = false })

	r := fw.call(key, http.MethodPost, "/api/schedules/nope/set-enabled-guarded", nil, body(true, inc))
	fwWantDetail(t, "unknown core schedule", r, 404, "schedule_not_found")
	if !r.guarded() {
		t.Fatalf("schedule_not_found must be guarded: %q", r.Raw)
	}
	// The plugin route's 404 carries no `detail` (plugins/scheduler/routes.go): a case keyed on `detail` would
	// pass on the core route and fail on the plugin one.
	pr := fw.call(key, http.MethodPost, "/schedules/00000000-0000-4000-9000-999999999999/set-enabled-guarded", nil, body(true, inc))
	fwWant(t, "unknown plugin schedule", pr, 404)
	if pr.has("detail") || !pr.guarded() || pr.str("error") != "schedule not found" {
		t.Fatalf("unknown plugin schedule reply %q, want {\"error\":\"schedule not found\",\"guarded\":true}", pr.Raw)
	}
	fwWant(t, "plugin id not a UUID", fw.call(key, http.MethodPost, "/schedules/not-a-uuid/set-enabled-guarded", nil, body(true, inc)), 400)

	// An old worker: the unguarded 404, nothing written.
	fw.Set(func(o *fwOptions) { o.OldWorkerSchedules = true })
	before := enabled(core)
	r = fw.call(key, http.MethodPost, paths["core"], nil, body(!before, inc))
	if r.Status != 404 || r.has("guarded") || enabled(core) != before {
		t.Fatalf("old worker: %d %q", r.Status, r.Raw)
	}
	fw.Set(func(o *fwOptions) { o.OldWorkerSchedules = false })

	// D2: a schedule on a second database that no listing on W1 shows fires every round until the peer
	// disables it. A listing is the worker's own database's, as the write is: W2's listing shows it.
	d2 := fw.AddSchedule(tid, fwSchedSpec{Name: "hidden", Enabled: true, DB: 2})
	if l := fw.call(key, http.MethodGet, "/api/schedules", nil, nil); strings.Contains(l.Raw, "hidden") {
		t.Fatalf("a D2 schedule is listed on W1: %q", l.Raw)
	}
	if l := fw.call2(key, http.MethodGet, "/api/schedules", nil, nil); !strings.Contains(l.Raw, "hidden") || strings.Contains(l.Raw, `"s1"`) {
		t.Fatalf("W2's listing: %q, want the D2 schedule and none of D1's", l.Raw)
	}
	runs := func() int { return len(fw.Runs(tid)) }
	n := runs()
	fw.Round(tid)
	// Core "s1" is still disabled, the plugin schedule was re-enabled above, and "hidden" fires too.
	if got := runs() - n; got != 2 {
		t.Fatalf("one round started %d runs, want 2 (the plugin one and hidden)", got)
	}
	d2path := "/api/schedules/" + d2 + "/set-enabled-guarded"
	fwWantDetail(t, "D2 write on W1", fw.call(key, http.MethodPost, d2path, nil, body(false, inc)), 404, "schedule_not_found")
	fwWant(t, "D2 write on W2", fw.call2(key, http.MethodPost, d2path, nil, body(false, inc)), 200)
	n = runs()
	fw.Round(tid)
	if got := runs() - n; got != 1 {
		t.Fatalf("after the peer disabled it, a round started %d runs, want 1", got)
	}
	if got := fw.UnguardedWrites(fwOriginHelper); got != 0 {
		t.Fatalf("unguarded writes = %d, want 0", got)
	}
}

func TestFake_RunsListingPages(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, key, _ := fw.tenantWithKey("a")
	for range 250 {
		fw.InsertRun(tid, fwRunSpec{})
	}
	fw.InsertRun(tid, fwRunSpec{Internal: true})
	seen := map[string]bool{}
	var sizes []int
	for _, off := range []int{0, 100, 200} {
		r := fw.call(key, http.MethodGet, fmt.Sprintf("/api/workflows?limit=100&offset=%d", off), nil, nil)
		fwWant(t, "page", r, 200)
		var rows []struct{ ID string }
		if err := json.Unmarshal([]byte(r.Raw), &rows); err != nil {
			t.Fatalf("page %d: %v", off, err)
		}
		sizes = append(sizes, len(rows))
		for _, row := range rows {
			seen[row.ID] = true
		}
		if r.Header.Get("X-Total-Count") != "250" {
			t.Fatalf("X-Total-Count %q, want 250 (the internal run is not counted)", r.Header.Get("X-Total-Count"))
		}
	}
	if !slices.Equal(sizes, []int{100, 100, 50}) || len(seen) != 250 {
		t.Fatalf("pages %v, %d distinct runs, want 100/100/50 and 250", sizes, len(seen))
	}
	// A row carries def_name and def_version, as the engine's WorkflowInstance does.
	if r := fw.call(key, http.MethodGet, "/api/workflows?limit=1", nil, nil); !strings.Contains(r.Raw, `"def_name":"wf"`) || !strings.Contains(r.Raw, `"def_version":1`) {
		t.Fatalf("a listing row: %q, want def_name and def_version", r.Raw)
	}
	// KP: a limit above the cap is cut to the cap, and the default limit is 100.
	for _, q := range []string{"?limit=250", "?limit=1000", ""} {
		var rows []any
		r := fw.call(key, http.MethodGet, "/api/workflows"+q, nil, nil)
		_ = json.Unmarshal([]byte(r.Raw), &rows)
		if len(rows) != 100 {
			t.Fatalf("listing %q returned %d rows, want 100", q, len(rows))
		}
	}
	if r := fw.call(key, http.MethodGet, "/api/workflows?status=completed", nil, nil); strings.TrimSpace(r.Raw) != "[]" {
		t.Fatalf("status filter: %q", r.Raw)
	}
}

// ---- keys and recovery ----

func TestFake_KeysIncarnationHeaderAndDroppedKey401(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, key, inc := fw.tenantWithKey("a")
	r := fw.call(key, http.MethodGet, "/api/keys", nil, nil)
	fwWant(t, "keys", r, 200)
	if r.Header.Get(fwIncarnationHeader) != fmt.Sprint(inc) || strings.Count(r.Raw, "key_id") != 1 {
		t.Fatalf("keys reply %q header %q", r.Raw, r.Header.Get(fwIncarnationHeader))
	}
	// KP: a legacy worker names no incarnation.
	fw.Set(func(o *fwOptions) { o.KeysLegacyNoHeader = true })
	if r = fw.call(key, http.MethodGet, "/api/keys", nil, nil); r.Status != 200 || r.Header.Get(fwIncarnationHeader) != "" {
		t.Fatalf("legacy keys reply: %d header %q", r.Status, r.Header.Get(fwIncarnationHeader))
	}
	fw.Set(func(o *fwOptions) { o.KeysLegacyNoHeader = false })
	// POST /api/keys mints a working, helper-origin key.
	m := fw.call(key, http.MethodPost, "/api/keys", nil, map[string]any{})
	fwWant(t, "mint", m, 201)
	// {"key": {..., "secret"}}: the secret is inside `key`, and the reply is never cached.
	if m.has("secret") || m.Header.Get("Cache-Control") != "no-store" || fwMintedSecret(m) == "" {
		t.Fatalf("mint reply %q (Cache-Control %q), want 201 {\"key\": {..., \"secret\"}} and no-store", m.Raw, m.Header.Get("Cache-Control"))
	}
	if r = fw.call(fwMintedSecret(m), http.MethodGet, "/api/keys", nil, nil); r.Status != 200 || strings.Count(r.Raw, "key_id") != 2 {
		t.Fatalf("the minted key: %d %q", r.Status, r.Raw)
	}

	// After the drop both keys are 401, and after a recreate the I1 key is STILL 401 while an I2 key works.
	fwWant(t, "drop", fwResOf(fw.OpSuspendAndDrop(tid)), 200)
	if r = fw.call(key, http.MethodGet, "/api/keys", nil, nil); r.Status != 401 {
		t.Fatalf("a dropped tenant's key: %d, want 401", r.Status)
	}
	fw.OpDeleteTombstone(tid)
	i2 := fw.OpRecreate(tid)
	if r = fw.call(key, http.MethodGet, "/api/keys", nil, nil); r.Status != 401 {
		t.Fatalf("an I1 key against I2: %d, want 401", r.Status)
	}
	_, key2 := fw.MintTenantKey(tid, nil)
	if r = fw.call(key2, http.MethodGet, "/api/keys", nil, nil); r.Status != 200 || r.Header.Get(fwIncarnationHeader) != fmt.Sprint(i2) {
		t.Fatalf("an I2 key: %d header %q, want %d", r.Status, r.Header.Get(fwIncarnationHeader), i2)
	}
	if r = fw.call("no-such-key", http.MethodGet, "/api/keys", nil, nil); r.Status != 401 {
		t.Fatalf("an unknown key: %d", r.Status)
	}
}

func TestFake_RecoveryKeyRefusalsAndMint(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	ks := &memoryKeyStore{}
	tid := fw.NewTenant("a")
	inc := fw.Tenant(tid).Incarnation
	// untouched is the "mints nothing" half of each refusal, read two ways: the caller's key store (loaded
	// under the REAL tenant id: this once loaded a literal key no test writes and could not fail) and the
	// number of keys the worker holds for the tenant, which a refusal that minted before replying would raise.
	keysHeld := func() int {
		fw.mu.Lock()
		defer fw.mu.Unlock()
		n := 0
		for _, k := range fw.keys {
			if k.tenant == tid {
				n++
			}
		}
		return n
	}
	held := -1
	untouched := func(what string) {
		t.Helper()
		if rec, _ := ks.Load(context.Background(), tid); rec.Version != 0 || rec.Current != nil {
			t.Fatalf("%s: the key store changed: %+v", what, rec)
		}
		if held >= 0 && keysHeld() != held {
			t.Fatalf("%s: the tenant holds %d keys, want the %d it held before the refused mint", what, keysHeld(), held)
		}
	}

	// X-Confirm is checked before the body.
	r := fw.call(fw.admin(), http.MethodPost, fwTenantPath(tid, "/recovery-key"), nil, "not json")
	if r.Status != 400 || !strings.Contains(r.str("error"), "X-Confirm") {
		t.Fatalf("no X-Confirm: %d %q", r.Status, r.Raw)
	}
	// A live key refuses, naming it.
	keyID, _ := fw.MintTenantKey(tid, nil)
	held = keysHeld()
	st, b := fw.OpRecoveryKey(tid, 0, ks)
	r = fwResOf(st, b)
	fwWant(t, "live key", r, 409)
	if r.str("reason") != "tenant_has_live_keys" || !strings.Contains(r.Raw, keyID) {
		t.Fatalf("live-key refusal %q", r.Raw)
	}
	untouched("live key")
	// A suspended tenant refuses first.
	fw.OpSuspend(tid)
	r = fwResOf(fw.OpRecoveryKey(tid, 0, ks))
	if r.Status != 409 || r.str("reason") != "tenant_suspended" {
		t.Fatalf("suspended: %d %q", r.Status, r.Raw)
	}
	untouched("suspended")
	fwWant(t, "drop", fwResOf(fw.OpSuspendAndDrop(tid)), 200)
	fw.OpDeleteTombstone(tid)
	i2 := fw.OpRecreate(tid)

	held = keysHeld()
	// KP: naming I1 after the recreate is 409 detail=incarnation_moved (not `reason`, no guarded) and mints nothing.
	r = fwResOf(fw.OpRecoveryKey(tid, inc, ks))
	fwWant(t, "I1 after recreate", r, 409)
	if r.str("detail") != "incarnation_moved" || r.has("guarded") || r.has("reason") {
		t.Fatalf("incarnation_moved reply %q", r.Raw)
	}
	untouched("incarnation_moved")
	// Naming the current incarnation mints a key into the caller's KeyStore, and the key works.
	r = fwResOf(fw.OpRecoveryKey(tid, i2, ks))
	fwWant(t, "I2", r, 201)
	if !r.has("secret") || r.str("provisional") != "true" {
		t.Fatalf("recovery-key reply %q", r.Raw)
	}
	rec, _ := ks.Load(context.Background(), tid)
	if rec.Current == nil || !rec.Current.Recovery || rec.Current.Secret != r.str("secret") {
		t.Fatalf("the key store after the mint: %+v", rec)
	}
	g := fw.call(rec.Current.Secret, http.MethodGet, "/api/keys", nil, nil)
	if g.Status != 200 || g.Header.Get(fwIncarnationHeader) != fmt.Sprint(i2) {
		t.Fatalf("the minted key: %d header %q", g.Status, g.Header.Get(fwIncarnationHeader))
	}
	// The wire reply is 201 and never cached (the header is read off a direct call).
	tidC := fw.NewTenant("c")
	r = fw.call(fw.admin(), http.MethodPost, fwTenantPath(tidC, "/recovery-key"), http.Header{"X-Confirm": {tidC}}, map[string]any{"reason": "lost the key"})
	fwWant(t, "recovery-key wire", r, 201)
	if r.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("recovery-key Cache-Control %q, want no-store", r.Header.Get("Cache-Control"))
	}
	// validateRecoveryReason: an empty or blank reason, control characters, an API-key-shaped reason and a 64-hex run are 400.
	for name, reason := range map[string]string{"empty": "", "blank": " \t ", "control": "a\x07b", "key": "see cleat_op_abc", "hex64": strings.Repeat("ab", 32), "long": strings.Repeat("x", 501)} {
		fwWant(t, "reason "+name, fw.call(fw.admin(), http.MethodPost, fwTenantPath(tid, "/recovery-key"), http.Header{"X-Confirm": {tid}}, map[string]any{"reason": reason}), 400)
	}
	// A second mint finds the first one live.
	if r = fwResOf(fw.OpRecoveryKey(tid, i2, ks)); r.Status != 409 || r.str("reason") != "tenant_has_live_keys" {
		t.Fatalf("second mint: %d %q", r.Status, r.Raw)
	}
}

// ---- controls ----

func TestFake_GateAppliesAtRelease(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, key, inc := fw.tenantWithKey("a")
	gated := func(run string) (*fwGate, <-chan fwRes) {
		g := fw.Gate(fwMatch{Route: "cancel-guarded", Tenant: tid})
		ch := fwAsync(func() fwRes { return fw.cancelGuarded(key, run, map[string]any{"incarnation": inc}) })
		fw.WaitArrived(g)
		return g, ch
	}

	// KP: suspended before release -> tenant_suspended, not the 200 a request decided at arrival would get.
	run := fw.InsertRun(tid, fwRunSpec{})
	g, ch := gated(run)
	if s, _ := fw.Run(run); s.PendingTerminal != "" {
		t.Fatal("a gated request wrote before its release")
	}
	fwWant(t, "suspend", fwResOf(fw.OpSuspend(tid)), 200)
	g.Release()
	fwWantDetail(t, "suspended while held", fwAwait(t, fw, ch), 409, "tenant_suspended")
	if s, _ := fw.Run(run); s.PendingTerminal != "" || s.Status != "running" {
		t.Fatalf("the run after a refused cancel: %+v", s)
	}
	fw.OpResumeDrained(tid, inc)
	fw.OpForceFail(run)

	// KP: force-failed while held -> state_conflict at release.
	run = fw.InsertRun(tid, fwRunSpec{})
	g, ch = gated(run)
	fw.OpForceFail(run)
	g.Release()
	fwWantDetail(t, "settled while held", fwAwait(t, fw, ch), 409, "state_conflict")

	// KP: dropped and recreated while held -> the guarded 409 incarnation_moved, not 401 (the key was
	// resolved at ARRIVAL), and nothing is written to I2.
	run = fw.InsertRun(tid, fwRunSpec{})
	g, ch = gated(run)
	fw.OpForceFail(run)
	fwWant(t, "drop", fwResOf(fw.OpSuspendAndDrop(tid)), 200)
	fw.OpDeleteTombstone(tid)
	i2 := fw.OpRecreate(tid)
	run2 := fw.InsertRun(tid, fwRunSpec{})
	g.Release()
	r := fwAwait(t, fw, ch)
	fwWantDetail(t, "dropped and recreated while held", r, 409, "incarnation_moved")
	if !r.guarded() {
		t.Fatalf("the reply must carry guarded: %q", r.Raw)
	}
	if s, _ := fw.Run(run2); s.PendingTerminal != "" || s.Status != "running" || s.Incarnation != i2 {
		t.Fatalf("I2's run was written: %+v", s)
	}
}

// fwRecorder records errorf and fatalf calls without failing the test.
type fwRecorder struct {
	mu            sync.Mutex
	errors, fatal []string
}

func (r *fwRecorder) errorf(f string, a ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(f, a...))
}

func (r *fwRecorder) fatalf(f string, a ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fatal = append(r.fatal, fmt.Sprintf(f, a...))
}

func TestFake_GateNeverReleasedFails(t *testing.T) {
	rec := &fwRecorder{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled: no wall clock is read
	fw := newFakeWorker(t, fwOptions{errorf: rec.errorf, fatalf: rec.fatalf, waitCtx: ctx})
	tid, key, inc := fw.tenantWithKey("a")
	run := fw.InsertRun(tid, fwRunSpec{})
	fw.Gate(fwMatch{Route: "cancel-guarded", Tenant: tid})

	// KP: the held request gets a 503 at once (not a test timeout), and errorf names the gate.
	r := fw.cancelGuarded(key, run, map[string]any{"incarnation": inc})
	fwWant(t, "never released", r, 503)
	if r.has("guarded") {
		t.Fatalf("the bound's 503 must carry no guarded: %q", r.Raw)
	}
	rec.mu.Lock()
	errs := slices.Clone(rec.errors)
	rec.mu.Unlock()
	if len(errs) != 1 || !strings.Contains(errs[0], "never released") || !strings.Contains(errs[0], `route="cancel-guarded"`) {
		t.Fatalf("errorf calls %q, want one naming the gate's match", errs)
	}
	if s, _ := fw.Run(run); s.PendingTerminal != "" {
		t.Fatal("a request that hit the bound applied anyway")
	}

	// WaitArrived on a gate nothing reaches calls fatalf, naming it.
	g := fw.Gate(fwMatch{Route: "drop-plan", Tenant: tid})
	fw.WaitArrived(g)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.fatal) != 1 || !strings.Contains(rec.fatal[0], "never reached") || !strings.Contains(rec.fatal[0], `route="drop-plan"`) {
		t.Fatalf("fatalf calls %q, want one naming the gate", rec.fatal)
	}
}

func TestFake_DropReplyCommits(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, key, inc := fw.tenantWithKey("a")
	fence := fw.plan(tid).num("fence")

	// A POST: the client sees a transport error, the write is committed, and it arrived once.
	fw.DropReply(fwMatch{Route: "suspend-drained", Tenant: tid})
	st, _, b := fw.Do(fw.admin(), http.MethodPost, fwTenantPath(tid, "/suspend-drained"), nil, fw.drainedBody(time.Hour, fence, inc))
	if st != 0 {
		t.Fatalf("a dropped reply reached the client: %d %s", st, b)
	}
	if !fw.Tenant(tid).Suspended {
		t.Fatal("the dropped reply was not applied first")
	}
	if n := len(fw.Arrivals(fwMatch{Route: "suspend-drained"})); n != 1 {
		t.Fatalf("arrivals %d, want 1", n)
	}

	// A GET: net/http replays an idempotent request only on a REUSED connection, and keep-alives are off at
	// both ends (mutation M13 turns them on and sees the replay), so nothing replays it and exactly one round
	// ran. The successful request just before is NOT what prevents the replay: with keep-alives off it
	// pools nothing, and it stays only as the one the replay would have ridden on had they been on.
	fw.StartRunEveryRound(tid)
	fw.OpResumeDrained(tid, inc)
	fwWant(t, "warm-up", fw.call(key, http.MethodGet, "/api/keys", nil, nil), 200)
	before := len(fw.Runs(tid))
	planArrivals := len(fw.Arrivals(fwMatch{Route: "drop-plan", Tenant: tid}))
	fw.DropReply(fwMatch{Route: "drop-plan", Tenant: tid})
	st, _, _ = fw.Do(fw.admin(), http.MethodGet, fwTenantPath(tid, "/drop-plan"), nil, nil)
	if st != 0 {
		t.Fatalf("a dropped GET reply reached the client: %d", st)
	}
	if n := len(fw.Arrivals(fwMatch{Route: "drop-plan", Tenant: tid})) - planArrivals; n != 1 {
		t.Fatalf("the dropped GET arrived %d times, want 1 (no replay)", n)
	}
	if got := len(fw.Runs(tid)) - before; got != 1 {
		t.Fatalf("the dropped GET ran %d rounds, want exactly 1", got)
	}
	// Only the first match is dropped.
	fwWant(t, "next plan", fw.plan(tid), 200)
}

func TestFake_FailNthAndScript(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, key, inc := fw.tenantWithKey("a")
	name := fw.AddSchedule(tid, fwSchedSpec{Name: "s", Enabled: true})
	path := "/api/schedules/" + name + "/set-enabled-guarded"
	state := func() bool { return fw.Schedules()[0].Enabled }
	fw.FailNth(fwMatch{Route: "core-set-enabled-guarded", Tenant: tid, Nth: 4}, 503, `{"error":"try again"}`)
	want := []struct {
		enable bool
		status int
	}{{false, 200}, {true, 200}, {false, 200}, {true, 503}, {true, 200}}
	for i, w := range want {
		r := fw.call(key, http.MethodPost, path, nil, map[string]any{"enabled": w.enable, "incarnation": inc})
		if r.Status != w.status {
			t.Fatalf("request %d: %d, want %d", i+1, r.Status, w.status)
		}
		if i == 3 && (state() != false || r.has("guarded")) {
			t.Fatalf("the failed 4th request applied or carried guarded: enabled=%v %q", state(), r.Raw)
		}
	}
	if !state() {
		t.Fatal("the 5th request did not apply")
	}

	// A scripted answer that applies first: the reply is the script's, the write happened.
	fw.Script(fwMatch{Route: "core-set-enabled-guarded", Tenant: tid}, fwReply{Status: 500, Body: map[string]any{"error": "scripted"}, Apply: true})
	r := fw.call(key, http.MethodPost, path, nil, map[string]any{"enabled": false, "incarnation": inc})
	if r.Status != 500 || r.str("error") != "scripted" || state() {
		t.Fatalf("scripted apply-then-reply: %d %q enabled=%v", r.Status, r.Raw, state())
	}
	// KP: without Apply nothing is written.
	fw.Script(fwMatch{Route: "core-set-enabled-guarded", Tenant: tid}, fwReply{Status: 502, Body: `{"error":"canned"}`})
	r = fw.call(key, http.MethodPost, path, nil, map[string]any{"enabled": true, "incarnation": inc})
	if r.Status != 502 || state() {
		t.Fatalf("scripted canned reply: %d %q enabled=%v, want 502 and nothing applied", r.Status, r.Raw, state())
	}
}

func TestFake_RoundSources(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, _, inc := fw.tenantWithKey("a")
	fw.StartRunEveryRound(tid)
	fw.AddSchedule(tid, fwSchedSpec{Name: "d1", Enabled: true})
	fw.AddSchedule(tid, fwSchedSpec{Name: "d2", Enabled: true, DB: 2})
	fw.AddSchedule(tid, fwSchedSpec{Name: "off"})
	fw.AddSchedule(tid, fwSchedSpec{Plugin: true}) // disabled
	grew := func(what string, by int) {
		t.Helper()
		n := len(fw.Runs(tid))
		fwWant(t, what, fw.plan(tid), 200)
		if got := len(fw.Runs(tid)) - n; got != by {
			t.Fatalf("%s: a round started %d runs, want %d", what, got, by)
		}
	}
	grew("one drop-plan read", 3) // the every-round source, d1 and d2; the disabled ones fire nothing
	grew("a second read", 3)
	// KP: a suspended tenant starts nothing, however many rounds.
	fw.OpSuspend(tid)
	for i := range 3 {
		grew(fmt.Sprintf("suspended round %d", i+1), 0)
	}
	// ... and the next round after a resume starts one run per source again.
	fw.OpResumeDrained(tid, inc)
	grew("after resume-drained", 3)
	// Round is a read without HTTP.
	n := len(fw.Runs(tid))
	fw.Round(tid)
	if len(fw.Runs(tid))-n != 3 {
		t.Fatal("fw.Round did not run a round")
	}
}

// A run a source starts has the status a started run has (`ready`: the lease row's default, no `pending`,
// which is a promise's status), so a listing by status finds it where the helper looks, and one
// pre-emptive cancel settles it (it owes no defer phase). KP: a source run that read `pending` would be
// in no listing the helper makes.
func TestFake_SourceRunsAreListedAndSettleOnAPreemptiveCancel(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, key, inc := fw.tenantWithKey("a")
	fw.StartRunEveryRound(tid)
	fw.Round(tid)
	fw.Round(tid)
	listed := func(status string) int {
		r := fw.call(key, http.MethodGet, "/api/workflows?status="+status, nil, nil)
		var rows []map[string]any
		if r.Status != 200 || json.Unmarshal([]byte(r.Raw), &rows) != nil {
			t.Fatalf("listing status=%s: %d %s", status, r.Status, r.Raw)
		}
		return len(rows)
	}
	if n := listed("ready"); n != 2 {
		t.Fatalf("status=ready lists %d runs, want 2", n)
	}
	for _, status := range []string{"pending", "running", "terminating"} {
		if n := listed(status); n != 0 {
			t.Fatalf("status=%s lists %d source runs, want 0", status, n)
		}
	}
	runs := fw.Runs(tid)
	for _, s := range runs {
		fwWant(t, "cancel "+s.ID, fw.cancelGuarded(key, s.ID, map[string]any{"incarnation": inc, "preemptive": true}), 200)
	}
	for _, s := range runs {
		if got, _ := fw.Run(s.ID); got.Status != "cancelled" {
			t.Fatalf("source run %s after a pre-emptive cancel: %+v, want cancelled", s.ID, got)
		}
	}
}

// The drop plan and the drained routes count every status NOT in the settled five. KP: `suspended` (a real,
// claimable status) is unsettled and `done` is not; and a status this fake has never heard of is unsettled,
// where an allow-list of the unsettled ones would call it settled.
func TestFake_UnsettledIsTheServersDenyList(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, _, _ := fw.tenantWithKey("a")
	for _, st := range []string{"done", "failed", "dead_lettered", "terminated", "cancelled"} {
		fw.InsertRun(tid, fwRunSpec{Status: st})
	}
	if r := fw.plan(tid); r.num("unsettled_runs") != 0 {
		t.Fatalf("five settled runs: %s, want unsettled_runs 0", r.Raw)
	}
	for i, st := range []string{"ready", "running", "terminating", "suspended", "something-new"} {
		fw.InsertRun(tid, fwRunSpec{Status: st, SettleAfter: fwNever}) // a `terminating` run must not settle on the polls
		if r := fw.plan(tid); r.num("unsettled_runs") != int64(i+1) {
			t.Fatalf("after a %q run: %s, want unsettled_runs %d", st, r.Raw, i+1)
		}
	}
}

func TestFake_UnguardedCounterSplitsOrigin(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, key, _ := fw.tenantWithKey("a")
	run := fw.InsertRun(tid, fwRunSpec{})
	core := fw.AddSchedule(tid, fwSchedSpec{Name: "s", Enabled: true})
	plug := fw.AddSchedule(tid, fwSchedSpec{Plugin: true, Enabled: true})
	ghost := "00000000-0000-4000-8000-0000000000aa"
	h, o := fwOriginHelper, fwOriginOperator
	sent := map[fwOrigin]int{}
	check := func(what string, origin fwOrigin) {
		t.Helper()
		sent[origin]++
		if fw.UnguardedWrites(h) != sent[h] || fw.UnguardedWrites(o) != sent[o] {
			t.Fatalf("%s: unguarded writes helper %d operator %d, want %d and %d", what, fw.UnguardedWrites(h), fw.UnguardedWrites(o), sent[h], sent[o])
		}
	}

	// A tenant key (always helper origin) on each tenant-side unguarded write.
	for what, req := range map[string][2]string{
		"/cancel":        {"POST", "/api/workflows/" + run + "/cancel"},
		"core enable":    {"POST", "/api/schedules/" + core + "/enable"},
		"core disable":   {"POST", "/api/schedules/" + core + "/disable"},
		"plugin PUT":     {"PUT", "/schedules/" + plug},
		"plugin trigger": {"POST", "/schedules/" + plug + "/trigger"},
		"plugin DELETE":  {"DELETE", "/schedules/" + plug},
	} {
		fw.call(key, req[0], req[1], nil, map[string]any{})
		check(what, h)
	}
	// The admin-side ones, by each origin: helper key -> helper +1 only, operator key -> operator +1 only.
	for what, req := range map[string][2]string{
		"suspend":      {"POST", fwTenantPath(ghost, "/suspend")},
		"resume":       {"POST", fwTenantPath(ghost, "/resume")},
		"DELETE":       {"DELETE", fwTenantPath(ghost, "")},
		"drop-checked": {"POST", fwTenantPath(ghost, "/drop-checked")},
	} {
		fw.call(fw.admin(), req[0], req[1], nil, nil)
		check(what+" by the helper", h)
		fw.call(fw.opAdmin.secret, req[0], req[1], nil, nil)
		check(what+" by the operator", o)
	}
	// KP: a key an operator act produced (recovery-key, POST /api/keys) is HELD by the helper, so it is
	// helper origin; a model that inherits the minting request's origin counts it as the operator's.
	fw.OpSuspendAndDrop(ghost)
	check("OpSuspendAndDrop on a ghost (its suspend is a 404, so no DELETE follows)", o)
	tid2 := fw.NewTenant("b")
	ks := &memoryKeyStore{}
	if st, b := fw.OpRecoveryKey(tid2, 0, ks); st != http.StatusCreated {
		t.Fatalf("recovery-key: %d %s", st, b)
	}
	rec, _ := ks.Load(context.Background(), tid2)
	run2 := fw.InsertRun(tid2, fwRunSpec{})
	fw.call(rec.Current.Secret, http.MethodPost, "/api/workflows/"+run2+"/cancel", nil, map[string]any{})
	check("/cancel with a recovery-minted key", h)
	m := fw.call(rec.Current.Secret, http.MethodPost, "/api/keys", nil, map[string]any{})
	run3 := fw.InsertRun(tid2, fwRunSpec{})
	fw.call(fwMintedSecret(m), http.MethodPost, "/api/workflows/"+run3+"/cancel", nil, map[string]any{})
	check("/cancel with a POST /api/keys key", h)
	// Guarded routes count for neither.
	fw.cancelGuarded(key, run, map[string]any{"incarnation": 1})
	if fw.UnguardedWrites(h) != sent[h] {
		t.Fatal("cancel-guarded was counted as an unguarded write")
	}
}

func TestFake_OperatorActs(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, key, inc := fw.tenantWithKey("a")
	run := fw.InsertRun(tid, fwRunSpec{OwesDefers: true})
	fw.OpClaimDeferSegment(run)
	if s, _ := fw.Run(run); s.Status != "running" || s.PendingTerminal == "" || s.AssignedTo == "" {
		t.Fatalf("OpClaimDeferSegment: %+v", s)
	}
	fw.OpForceFail(run)
	if s, _ := fw.Run(run); s.Status != "failed" || s.AssignedTo != "" || s.PendingTerminal != "" {
		t.Fatalf("OpForceFail: %+v, want failed with the lease and marker cleared", s)
	}
	// The real routes: suspend, then drop; settled, so it commits. The tenant's keys stop resolving.
	st, body := fw.OpSuspendAndDrop(tid)
	if st != 200 {
		t.Fatalf("OpSuspendAndDrop: %d %s", st, body)
	}
	if s := fw.Tenant(tid); s.Exists || !s.Tombstoned {
		t.Fatalf("after the drop: %+v, want tombstoned", s)
	}
	if r := fw.call(key, http.MethodGet, "/api/keys", nil, nil); r.Status != 401 {
		t.Fatalf("a dropped tenant's key: %d, want 401", r.Status)
	}
	if st, _ := fw.OpDeleteTombstone(tid); st != 200 {
		t.Fatalf("OpDeleteTombstone: %d", st)
	}
	if st, _ := fw.OpDeleteTombstone(tid); st != 404 {
		t.Fatalf("a second OpDeleteTombstone: %d, want 404", st)
	}
	if i2 := fw.OpRecreate(tid); i2 <= inc {
		t.Fatalf("OpRecreate returned %d, want an incarnation after %d", i2, inc)
	}
	// Operator acts are operator origin: the helper's unguarded count is untouched.
	if fw.UnguardedWrites(fwOriginHelper) != 0 || fw.UnguardedWrites(fwOriginOperator) != 2 {
		t.Fatalf("unguarded writes helper %d operator %d, want 0 and 2 (suspend and DELETE)", fw.UnguardedWrites(fwOriginHelper), fw.UnguardedWrites(fwOriginOperator))
	}
}

func TestFake_TwoServersOneStore(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid := fw.NewTenant("a")
	if fw.URL() == fw.URL2() {
		t.Fatal("W1 and W2 are one server")
	}
	// KP: a request to either server sees the same tenant, and each logs which server it reached.
	for i, base := range []string{fw.URL(), fw.URL2()} {
		req, err := http.NewRequest(http.MethodGet, base+fwTenantPath(tid, "/drop-plan"), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+fw.admin())
		resp, err := fw.HTTPClient().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("server %d: %d", i+1, resp.StatusCode)
		}
		if n := len(fw.Arrivals(fwMatch{Route: "drop-plan", Server: i + 1})); n != 1 {
			t.Fatalf("server %d logged %d drop-plan arrivals, want 1", i+1, n)
		}
	}
	// An unmatched path is the JSON 404 with no guarded, on both.
	for _, call := range []func(string, string, string, http.Header, any) fwRes{fw.call, fw.call2} {
		if r := call(fw.admin(), http.MethodGet, "/api/admin/nothing", nil, nil); r.Status != 404 || r.has("guarded") {
			t.Fatalf("unmatched: %d %q", r.Status, r.Raw)
		}
	}
}

// The tenant segment is parsed as uuid.Parse parses it, and the nil tenant is a 404 on suspend-drained and
// resume-drained (the store has no such tenant; those handlers have no nil check) but a 400 on drop-drained,
// which has one. KP: a lower-case-only parse answers an upper-case id with a 400 the real route never gives.
func TestFake_TenantSegmentParsingAndNilTenant(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, _, inc := fw.tenantWithKey("a")
	nilID := "00000000-0000-0000-0000-000000000000"
	body := fw.drainedBody(time.Hour, fw.plan(tid).num("fence"), inc)
	r := fw.suspendDrained(fw.admin(), nilID, body)
	fwWant(t, "suspend-drained, nil tenant", r, 404)
	if !r.guarded() {
		t.Fatalf("nil tenant 404 %q must be guarded", r.Raw)
	}
	fwWant(t, "resume-drained, nil tenant", fw.call(fw.admin(), http.MethodPost, fwTenantPath(nilID, "/resume-drained"), nil, map[string]any{"incarnation": 1}), 404)
	fwWant(t, "drop-drained, nil tenant", fw.dropDrained(fw.admin(), nilID, body), 400)
	fwWant(t, "not a UUID", fw.suspendDrained(fw.admin(), "not-a-uuid", body), 400)

	// The forms are tried on a tenant whose id carries hex LETTERS: the sequential ids NewTenant mints are all
	// digits, so ToUpper of one is the same text and the "upper case" form would pass a lower-case-only parse.
	fw.mu.Lock()
	tid = "0000000a-0000-4000-8000-00000000abcd"
	fw.createTenantLocked(tid, "letters", fwHelperPrincipal)
	fw.mu.Unlock()
	inc = fw.Tenant(tid).Incarnation
	if strings.ToUpper(tid) == tid {
		t.Fatalf("the form tenant %s has no lower-case letter, so its upper-case form is the same text", tid)
	}
	for name, form := range map[string]string{
		"upper case": strings.ToUpper(tid),
		"braced":     "{" + tid + "}",
		"urn":        "urn:uuid:" + tid,
		"no dashes":  strings.ReplaceAll(tid, "-", ""),
	} {
		fw.OpResumeDrained(tid, inc)
		fwWant(t, "plan, "+name, fw.call(fw.admin(), http.MethodGet, fwTenantPath(form, "/drop-plan"), nil, nil), 200)
		fwWant(t, "suspend-drained, "+name, fw.suspendDrained(fw.admin(), form, fw.drainedBody(time.Hour, fw.plan(tid).num("fence"), inc)), 200)
		if !fw.Tenant(tid).Suspended {
			t.Fatalf("%s: the tenant was not suspended", name)
		}
	}
}

// KP: the other 501 of the guarded routes, a dialect with no tenant row to lock, has no `detail`, so a reader
// that keys on incarnation_lock_unavailable does not mistake it for the lock one; nothing is written.
func TestFake_NoTenantTable501HasNoDetail(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{NoTenantTable: true})
	tid, key, inc := fw.tenantWithKey("a")
	run := fw.InsertRun(tid, fwRunSpec{OwesDefers: true})
	name := fw.AddSchedule(tid, fwSchedSpec{Name: "s", Enabled: true})
	r := fw.cancelGuarded(key, run, map[string]any{"incarnation": inc, "preemptive": true})
	fwWant(t, "cancel-guarded", r, 501)
	if r.has("detail") || !r.guarded() {
		t.Fatalf("cancel-guarded 501 %q, want guarded and no detail", r.Raw)
	}
	r = fw.call(key, http.MethodPost, "/api/schedules/"+name+"/set-enabled-guarded", nil, map[string]any{"enabled": false, "incarnation": inc})
	fwWant(t, "core set-enabled-guarded", r, 501)
	if r.has("detail") || !r.guarded() {
		t.Fatalf("set-enabled-guarded 501 %q, want guarded and no detail", r.Raw)
	}
	if s, _ := fw.Run(run); s.Status != "running" || s.PendingTerminal != "" {
		t.Fatalf("a refused cancel wrote: %+v", s)
	}
	for _, sc := range fw.Schedules() {
		if sc.Name == "s" && !sc.Enabled {
			t.Fatal("a refused set-enabled-guarded wrote")
		}
	}
}
