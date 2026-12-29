package backendkit

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// ruleClock is child 1's own test clock for the drainClock seam. It is deliberately not the fake worker's clock: the
// two are written in parallel in one package, and only drainClock's two methods are shared between them.
type ruleClock struct {
	mu      sync.Mutex
	now     time.Time
	sleeps  []time.Duration
	onSleep func(n int) // called with the 1-based count, before Sleep returns
}

func newRuleClock() *ruleClock {
	return &ruleClock{now: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
}

func (c *ruleClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *ruleClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// Sleep advances the clock by d and returns at once, or returns ctx.Err() when the context has ended.
func (c *ruleClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.sleeps = append(c.sleeps, d)
	n := len(c.sleeps)
	hook := c.onSleep
	c.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	return ctx.Err()
}

func ruleBlocked() ErrDrainBlocked {
	return ErrDrainBlocked{Phase: "live", Unsettled: 3, Visible: 2, Internal: 1, NewRuns: 4,
		Runs: []RunRef{{ID: "r1", Status: "running", DefName: "wf"}}, Incarnation: 7}
}

func TestStallTracker_MinimumFallRestartsTimer(t *testing.T) {
	clk := newRuleClock()
	s := newDrainStall(clk, 10*time.Minute, false)
	if s.observe("live", 5) {
		t.Fatal("fired on the first read")
	}
	clk.advance(6 * time.Minute)
	if s.observe("live", 5) {
		t.Fatal("fired before StallAfter")
	}
	// the minimum falls at t=6m: the timer restarts there
	if s.observe("live", 4) {
		t.Fatal("fired on a fall")
	}
	clk.advance(10*time.Minute - time.Nanosecond)
	if s.observe("live", 4) {
		t.Fatal("fired one tick before StallAfter since the fall")
	}
	clk.advance(time.Nanosecond)
	if !s.observe("live", 4) {
		t.Fatal("did not fire at exactly StallAfter since the fall")
	}
	// a higher count is not a fall
	if !s.observe("live", 9) {
		t.Fatal("a higher read must not restart the timer")
	}
}

func TestStallTracker_PhaseChangeResets(t *testing.T) {
	clk := newRuleClock()
	s := newDrainStall(clk, 10*time.Minute, false)
	s.observe("live", 2)
	clk.advance(10 * time.Minute)
	if !s.observe("live", 2) {
		t.Fatal("live phase should have fired")
	}
	// the suspend moves to a new phase: a new minimum (higher than the last) and a new timer
	if s.observe("suspended", 6) {
		t.Fatal("a phase change must start a new timer")
	}
	clk.advance(10*time.Minute - time.Second)
	if s.observe("suspended", 6) {
		t.Fatal("fired before StallAfter in the new phase")
	}
	clk.advance(time.Second)
	if !s.observe("suspended", 6) {
		t.Fatal("did not fire in the new phase")
	}
}

// The tracker's only input is the count: there is no visible-list argument to give it, and a run that is visible and
// never settles ends the wait exactly as an invisible one does.
func TestStallTracker_d_ReadsCountOnly(t *testing.T) {
	clk := newRuleClock()
	s := newDrainStall(clk, time.Minute, false)
	base := ruleBlocked() // Visible 2, Runs non-empty
	s.observe("suspended", 3)
	clk.advance(time.Minute)
	if !s.observe("suspended", 3) {
		t.Fatal("a non-zero count with visible runs must still fire")
	}
	err := s.verdict(base)
	var blocked *ErrDrainBlocked
	if !errors.As(err, &blocked) || blocked.Phase != "live" || blocked.Visible != 2 || len(blocked.Runs) != 1 || blocked.Incarnation != 7 {
		t.Fatalf("verdict = %#v", err)
	}
}

func ruleIsBlocked(t *testing.T, err error) *ErrDrainBlocked {
	t.Helper()
	var u *ErrDrainUnsupported
	if errors.As(err, &u) {
		t.Fatalf("got ErrDrainUnsupported %+v, want ErrDrainBlocked", u)
	}
	var b *ErrDrainBlocked
	if !errors.As(err, &b) {
		t.Fatalf("got %T %v, want *ErrDrainBlocked", err, err)
	}
	return b
}

func TestStallTracker_CauseThenCleanRoundIsBlocked(t *testing.T) {
	s := newDrainStall(newRuleClock(), time.Minute, false)
	s.beginRound()
	s.count(causeLegacy)
	s.beginRound() // a clean round
	ruleIsBlocked(t, s.verdict(ruleBlocked()))

	// control: the same round WITHOUT the reset reports the cause
	s.count(causeLegacy)
	var u *ErrDrainUnsupported
	if !errors.As(s.verdict(ruleBlocked()), &u) || u.LegacyPlans != 1 {
		t.Fatal("a cause counted in the last round must be reported")
	}
}

func TestStallTracker_j_MixedRoundIsNotCause1(t *testing.T) {
	s := newDrainStall(newRuleClock(), time.Minute, false)
	s.beginRound()
	s.reply(false) // an older worker's 404
	s.reply(true)  // a newer worker's guarded reply
	ruleIsBlocked(t, s.verdict(ruleBlocked()))

	s.beginRound()
	s.reply(false)
	s.reply(false)
	var u *ErrDrainUnsupported
	if !errors.As(s.verdict(ruleBlocked()), &u) || u.Unguarded != 2 {
		t.Fatalf("two unguarded replies and no guarded one is cause 1 with Unguarded 2, got %v", u)
	}
}

func TestStallTracker_f_NoSendIsNotCause1(t *testing.T) {
	s := newDrainStall(newRuleClock(), time.Minute, false)
	s.beginRound() // no send at all
	ruleIsBlocked(t, s.verdict(ruleBlocked()))
}

// Cause 2 is "every drop-plan reply without a fence": a round that read one fenced and one fence-less plan is a stuck
// run, not an unsupported fleet.
func TestStallTracker_MixedFenceRoundIsNotCause2(t *testing.T) {
	s := newDrainStall(newRuleClock(), time.Minute, false)
	s.beginRound()
	s.plan(true)
	s.plan(false)
	ruleIsBlocked(t, s.verdict(ruleBlocked()))

	s.beginRound()
	s.plan(false)
	s.plan(false)
	var u *ErrDrainUnsupported
	if !errors.As(s.verdict(ruleBlocked()), &u) || u.NoFence != 2 {
		t.Fatalf("two fence-less plans and no fenced one is cause 2 with NoFence 2, got %v", u)
	}

	// ClockOnly: a fence-less plan is no cause at all
	co := newDrainStall(newRuleClock(), time.Minute, true)
	co.beginRound()
	co.plan(false)
	ruleIsBlocked(t, co.verdict(ruleBlocked()))
}

func TestStallTracker_EachCauseAlone(t *testing.T) {
	rows := []struct {
		name string
		feed func(*drainStall)
		want ErrDrainUnsupported
	}{
		{"1 unguarded", func(s *drainStall) { s.reply(false) }, ErrDrainUnsupported{Unguarded: 1}},
		{"2 no fence", func(s *drainStall) { s.plan(false) }, ErrDrainUnsupported{NoFence: 1}},
		{"3 legacy", func(s *drainStall) { s.count(causeLegacy) }, ErrDrainUnsupported{LegacyPlans: 1}},
		{"4 gate", func(s *drainStall) { s.count(causeGate) }, ErrDrainUnsupported{GateRefusals: 1}},
		{"5 lock", func(s *drainStall) { s.count(causeLock) }, ErrDrainUnsupported{LockUnavailable: 1}},
		{"6 listing", func(s *drainStall) { s.count(causeListing) }, ErrDrainUnsupported{UnguardedListings: 1}},
		// counted per reply, so a count can exceed 1
		{"4 gate twice", func(s *drainStall) { s.count(causeGate); s.count(causeGate) }, ErrDrainUnsupported{GateRefusals: 2}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			s := newDrainStall(newRuleClock(), time.Minute, false)
			s.beginRound()
			row.feed(s)
			var u *ErrDrainUnsupported
			if !errors.As(s.verdict(ruleBlocked()), &u) {
				t.Fatalf("want *ErrDrainUnsupported")
			}
			want := row.want
			want.ErrDrainBlocked = ruleBlocked() // the base is copied
			if u.Unguarded != want.Unguarded || u.NoFence != want.NoFence || u.LegacyPlans != want.LegacyPlans ||
				u.GateRefusals != want.GateRefusals || u.LockUnavailable != want.LockUnavailable || u.UnguardedListings != want.UnguardedListings {
				t.Fatalf("counters = %+v, want exactly %+v", *u, want)
			}
			if u.Phase != "live" || u.Visible != 2 || u.NewRuns != 4 || u.Incarnation != 7 || len(u.Runs) != 1 {
				t.Fatalf("the base fields were not copied: %+v", u.ErrDrainBlocked)
			}
		})
	}
}

func TestErrors_UnsupportedIsNotBlocked(t *testing.T) {
	var err error = &ErrDrainUnsupported{ErrDrainBlocked: ruleBlocked(), LegacyPlans: 1}
	var b *ErrDrainBlocked
	if errors.As(err, &b) {
		t.Fatal("ErrDrainUnsupported must not satisfy errors.As(**ErrDrainBlocked): a caller must tell the two apart")
	}
	if err.Error() == "" || (&ErrDrainBlocked{}).Error() == "" || (&ErrBackOutUnsupported{Phase: "wait"}).Error() == "" {
		t.Fatal("empty Error()")
	}
	lost := &DrainKeyLostError{Incarnation: 3, KeyIDs: []string{"k"}}
	if !errors.Is(lost, ErrTenantKeyLost) {
		t.Fatal("DrainKeyLostError must unwrap to ErrTenantKeyLost")
	}
}

func TestAuthorize_FenceAndClockOnly(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	fence := int64(9)
	plan := func(f *int64) drainPlan {
		return drainPlan{Status: 200, Current: true, Inc: 7, Plan: TenantDropPlan{Now: &now, Fence: f}}
	}
	opt := DrainOptions{SuspendDeadline: 2 * time.Minute, ClockStepBackBound: 10 * time.Second}

	for _, clockOnly := range []bool{false, true} {
		o := opt
		o.ClockOnly = clockOnly
		a, ok := drainAuthorize(plan(&fence), drainRouteSuspend, o)
		if !ok || a.Fence == nil || *a.Fence != 9 {
			t.Fatalf("clockOnly=%v: a reported fence must be sent: %+v ok=%v", clockOnly, a, ok)
		}
		if !a.NotAfter.Equal(now.Add(2*time.Minute)) || a.Wait != 2*time.Minute+20*time.Second || a.Incarnation != 7 || a.Route != drainRouteSuspend {
			t.Fatalf("clockOnly=%v: arithmetic: %+v", clockOnly, a)
		}
	}
	// a fence of 0 is a fence
	zero := int64(0)
	if a, ok := drainAuthorize(plan(&zero), drainRouteDrop, opt); !ok || a.Fence == nil || *a.Fence != 0 {
		t.Fatalf("a reported zero fence must be sent as 0: %+v ok=%v", a, ok)
	}
	// no fence, not ClockOnly: no authorization
	if a, ok := drainAuthorize(plan(nil), drainRouteDrop, opt); ok || a != (Authorization{}) {
		t.Fatalf("no fence and not ClockOnly must not authorize: %+v ok=%v", a, ok)
	}
	// no fence, ClockOnly: authorized, Fence nil
	co := opt
	co.ClockOnly = true
	if a, ok := drainAuthorize(plan(nil), drainRouteDrop, co); !ok || a.Fence != nil {
		t.Fatalf("ClockOnly with no fence must authorize with a nil fence: %+v ok=%v", a, ok)
	}
	// not current, or an unknown route: false, never a panic
	if _, ok := drainAuthorize(drainPlan{Status: 200}, drainRouteDrop, co); ok {
		t.Fatal("a legacy plan must not authorize")
	}
	if _, ok := drainAuthorize(plan(&fence), "drop", co); ok {
		t.Fatal("an unknown route must not authorize")
	}
	// zero options take their defaults
	if a, ok := drainAuthorize(plan(&fence), drainRouteSuspend, DrainOptions{}); !ok ||
		!a.NotAfter.Equal(now.Add(drainDefaultSuspendDeadline)) || a.Wait != drainDefaultSuspendDeadline+2*drainDefaultClockStepBack {
		t.Fatalf("defaults: %+v ok=%v", a, ok)
	}
}

func TestOptions_DefaultsAndValidate(t *testing.T) {
	d := DrainOptions{}.withDefaults()
	if d.StallAfter != 15*time.Minute || d.AttemptTimeout != 30*time.Minute || d.SuspendDeadline != 2*time.Minute || d.ClockStepBackBound != 30*time.Second {
		t.Fatalf("defaults = %+v", d)
	}
	set := DrainOptions{StallAfter: time.Second, AttemptTimeout: 2 * time.Second, SuspendDeadline: 3 * time.Second, ClockStepBackBound: 4 * time.Second}
	if got := set.withDefaults(); got.StallAfter != time.Second || got.AttemptTimeout != 2*time.Second || got.SuspendDeadline != 3*time.Second || got.ClockStepBackBound != 4*time.Second {
		t.Fatalf("a set value must survive: %+v", got)
	}
	if got := (BackOutOptions{}).withDefaults(); got.UnresolvedReports != 3 {
		t.Fatalf("UnresolvedReports default = %d", got.UnresolvedReports)
	}
	if got := (BackOutOptions{UnresolvedReports: 5}).withDefaults(); got.UnresolvedReports != 5 {
		t.Fatalf("UnresolvedReports set = %d", got.UnresolvedReports)
	}
	cp := func(context.Context, string, int64, []ScheduleRef, []ScheduleAck, *Authorization) (DrainRecord, error) {
		return DrainRecord{}, nil
	}
	if err := (DrainOptions{Checkpoint: cp}).validate(); !errors.Is(err, ErrInvalidDrainOptions) {
		t.Fatalf("empty DrainID: %v", err)
	}
	if err := (DrainOptions{DrainID: "d"}).validate(); !errors.Is(err, ErrInvalidDrainOptions) {
		t.Fatalf("nil Checkpoint: %v", err)
	}
	if err := (DrainOptions{DrainID: "d", Checkpoint: cp}).validate(); err != nil {
		t.Fatalf("valid options refused: %v", err)
	}
}

func TestRefusal_Classifier(t *testing.T) {
	rows := []struct {
		status  int
		detail  string
		guarded bool
		want    refusalKind
	}{
		{409, "incarnation_moved", true, refusalMoved},
		{403, "incarnation_unauthenticated", true, refusalUnauthenticated},
		{501, "incarnation_lock_unavailable", true, refusalLockUnavailable},
		// the same replies from a worker that has no such route are never a refusal
		{409, "incarnation_moved", false, refusalNone},
		{403, "incarnation_unauthenticated", false, refusalNone},
		{501, "incarnation_lock_unavailable", false, refusalNone},
		// other guarded replies
		{409, "request_expired", true, refusalNone},
		{404, "", true, refusalNone},
		{200, "", true, refusalNone},
		{501, "", true, refusalNone}, // the provisioner gate's 501: not cause 5
		{403, "incarnation_moved", true, refusalNone},
	}
	for _, r := range rows {
		got := guardedRefusal(GuardedReply{Status: r.status, Detail: r.detail, Guarded: r.guarded})
		if got != r.want {
			t.Errorf("status %d detail %q guarded %v: got %v, want %v", r.status, r.detail, r.guarded, got, r.want)
		}
	}
	var u *ErrDrainUnsupported
	if !errors.As(refusalStop(refusalUnauthenticated, 7), &u) || u.LegacyPlans != 1 || u.LockUnavailable != 0 || u.Incarnation != 7 {
		t.Fatalf("403 stop: %+v", u)
	}
	if !errors.As(refusalStop(refusalLockUnavailable, 7), &u) || u.LockUnavailable != 1 || u.LegacyPlans != 0 {
		t.Fatalf("501 stop: %+v", u)
	}
	if refusalStop(refusalMoved, 7) != nil || refusalStop(refusalNone, 7) != nil {
		t.Fatal("moved needs a read, none needs nothing: no stop error")
	}
	// the provisioner gate's 501, with and without `guarded`, is told from the lock refusal
	if !drainedGate501(GuardedReply{Status: 501, Guarded: true}) || !drainedGate501(GuardedReply{Status: 501}) {
		t.Fatal("a 501 without the lock detail is the provisioner gate")
	}
	if drainedGate501(GuardedReply{Status: 501, Guarded: true, Detail: "incarnation_lock_unavailable"}) || drainedGate501(GuardedReply{Status: 403}) {
		t.Fatal("the lock 501 and a 403 are not the gate's 501")
	}
}

// ruleWorker serves drop-plan and drop-drained for the resolver legs, counting every request.
type ruleWorker struct {
	mu       sync.Mutex
	plan     func(w http.ResponseWriter)
	reqs     []wireReq
	dropBody func(w http.ResponseWriter)
}

func (rw *ruleWorker) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw.mu.Lock()
		rw.reqs = append(rw.reqs, wireCapture(r))
		plan, drop := rw.plan, rw.dropBody
		rw.mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /api/admin/tenants/t-1/drop-plan":
			plan(w)
		case "POST /api/admin/tenants/t-1/drop-drained":
			if drop == nil {
				http.Error(w, "unexpected", 500)
				return
			}
			drop(w)
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, 500)
		}
	})
}

func (rw *ruleWorker) count(method string) int {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	n := 0
	for _, r := range rw.reqs {
		if r.Method == method {
			n++
		}
	}
	return n
}

func ruleLastDrop() *Authorization {
	fence := int64(4)
	return &Authorization{Route: drainRouteDrop, NotAfter: time.Date(2026, 12, 1, 10, 2, 0, 0, time.UTC), Fence: &fence, Incarnation: 7, Wait: time.Minute}
}

func rulePlanReply(inc string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tenant_id":"t-1","suspended":true,"now":"2026-12-01T10:00:00Z",` + inc + `"unsettled_runs":0}`))
	}
}

func TestRefusal_ResolverLegs(t *testing.T) {
	guardedDrop200 := func(w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"guarded":true,"tenant_id":"t-1","dropped":true,"already_dropped":true,"audit_chain":{"seq":5,"hash":"h"},"audit_domain_chain":null}`))
	}
	rows := []struct {
		name     string
		plan     func(w http.ResponseWriter)
		rec      DrainRecord
		wantErr  func(error) bool
		wantDrop func(DropResult) bool
		posts    int // drop-drained sends: droppedResult's resend of LastDrop, counted apart
	}{
		{"404 without LastDrop", func(w http.ResponseWriter) { http.Error(w, `{"error":"not found"}`, 404) },
			DrainRecord{Incarnation: 7}, func(e error) bool { return errors.Is(e, ErrTenantNotFound) }, nil, 0},
		{"404 with LastDrop resends it", func(w http.ResponseWriter) { http.Error(w, `{"error":"not found"}`, 404) },
			DrainRecord{Incarnation: 7, LastDrop: ruleLastDrop()}, func(e error) bool { return e == nil },
			func(d DropResult) bool {
				return d.AlreadyDropped && d.Heads != nil && d.Heads.Audit != nil && d.Heads.Domain == nil
			}, 1},
		{"another incarnation", rulePlanReply(`"incarnation":8,`), DrainRecord{Incarnation: 7},
			func(e error) bool { return errors.Is(e, ErrTenantReplaced) }, func(d DropResult) bool { return d.Heads == nil }, 0},
		{"another incarnation, LastDrop set: nothing sent", rulePlanReply(`"incarnation":8,`), DrainRecord{Incarnation: 7, LastDrop: ruleLastDrop()},
			func(e error) bool { return errors.Is(e, ErrTenantReplaced) }, func(d DropResult) bool { return d.Replaced && d.Heads == nil }, 0},
		{"the record's own incarnation", rulePlanReply(`"incarnation":7,`), DrainRecord{Incarnation: 7, LastDrop: ruleLastDrop()},
			func(e error) bool { return errors.Is(e, ErrIncarnationConflict) }, nil, 0},
		{"legacy", rulePlanReply(``), DrainRecord{Incarnation: 7}, func(e error) bool {
			var u *ErrDrainUnsupported
			return errors.As(e, &u) && u.LegacyPlans == 1 && u.Incarnation == 7
		}, nil, 0},
		{"gate 501", func(w http.ResponseWriter) { http.Error(w, `{"error":"x"}`, 501) }, DrainRecord{Incarnation: 7}, func(e error) bool {
			var u *ErrDrainUnsupported
			return errors.As(e, &u) && u.GateRefusals == 1
		}, nil, 0},
		{"403", func(w http.ResponseWriter) { http.Error(w, `{"error":"x"}`, 403) }, DrainRecord{Incarnation: 7},
			func(e error) bool { return errors.Is(e, ErrDrainForbidden) }, nil, 0},
		{"500 is an upstream error", func(w http.ResponseWriter) { http.Error(w, `{"error":"x"}`, 500) }, DrainRecord{Incarnation: 7}, func(e error) bool {
			var us *UpstreamStatusError
			return errors.As(e, &us) && us.Status == 500
		}, nil, 0},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			rw := &ruleWorker{plan: row.plan, dropBody: guardedDrop200}
			srv := httptest.NewServer(rw.handler())
			defer srv.Close()
			dr, err := resolveIncarnationMoved(context.Background(), newRuleClock(), New(srv.URL, WithAPIKey("op")), "t-1", row.rec)
			if !row.wantErr(err) {
				t.Fatalf("err = %v", err)
			}
			if row.wantDrop != nil && !row.wantDrop(dr) {
				t.Fatalf("DropResult = %+v", dr)
			}
			if n := rw.count("GET"); n != 1 {
				t.Fatalf("drop-plan reads = %d, want exactly 1", n)
			}
			if n := rw.count("POST"); n != row.posts {
				t.Fatalf("drop-drained sends = %d, want %d", n, row.posts)
			}
			for _, r := range rw.reqs {
				if r.Method != "GET" && r.Method != "POST" || r.Method == "POST" && r.Path != "/api/admin/tenants/t-1/drop-drained" {
					t.Fatalf("an unexpected write: %s %s", r.Method, r.Path)
				}
			}
		})
	}

	t.Run("transport error is returned after one read", func(t *testing.T) {
		rw := &ruleWorker{plan: func(w http.ResponseWriter) { wireCloseConn(w) }}
		srv := httptest.NewServer(rw.handler())
		defer srv.Close()
		_, err := resolveIncarnationMoved(context.Background(), newRuleClock(), New(srv.URL, WithAPIKey("op")), "t-1", DrainRecord{Incarnation: 7})
		if err == nil {
			t.Fatal("want a transport error")
		}
		var us *UpstreamStatusError
		if errors.As(err, &us) || errors.Is(err, ErrIncarnationConflict) || errors.Is(err, ErrTenantNotFound) {
			t.Fatalf("a transport error must not be read as an answer: %v", err)
		}
		if rw.count("GET") != 1 || rw.count("POST") != 0 {
			t.Fatalf("requests: %+v", rw.reqs)
		}
	})
}
