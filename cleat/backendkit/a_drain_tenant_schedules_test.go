package backendkit

import (
	"context"
	"errors"
	"testing"
	"time"
)

func dtTestCoreRef(name string) ScheduleRef { return ScheduleRef{Kind: ScheduleKindCore, ID: name} }
func dtTestPluginRef(id string) ScheduleRef { return ScheduleRef{Kind: ScheduleKindPlugin, ID: id} }
func (e *dtTestEnv) record() DrainRecord    { return e.rec.mem(e.opt.DrainID).snapshot() }

func (e *dtTestEnv) scheduleEnabled(name string) bool {
	for _, s := range e.fw.Schedules() {
		if s.Name == name || s.ID == name {
			return s.Enabled
		}
	}
	e.t.Fatalf("no schedule %q", name)
	return false
}

// disables are the helper's guarded schedule writes, both kinds.
func (e *dtTestEnv) disables() []fwRequest {
	return append(e.arrivals("core-set-enabled-guarded"), e.arrivals("plugin-set-enabled-guarded")...)
}

// (i): a schedule that starts a run every round is passed to Checkpoint before it is disabled.
func TestDrainTenant_S5i_CoreScheduleStartingRuns(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	name := e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "every-minute", Enabled: true})
	if err := e.runDefault(); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	d := e.disables()
	if len(d) == 0 || e.scheduleEnabled(name) {
		t.Fatalf("disables %d, enabled %v", len(d), e.scheduleEnabled(name))
	}
	var add *dtTestCall
	for _, c := range e.rec.writes() {
		if len(c.Add) == 1 && c.Add[0] == dtTestCoreRef(name) {
			c := c
			add = &c
			break
		}
	}
	if add == nil || add.FwSeq >= d[0].Seq {
		t.Fatalf("add %+v, first disable Seq %d: the add must come first", add, d[0].Seq)
	}
	if got := e.record().Saved; len(got) != 1 || got[0] != dtTestCoreRef(name) {
		t.Fatalf("Saved = %v", got)
	}
	if !e.fw.Tenant(e.tid).Suspended {
		t.Fatal("not suspended")
	}
	e.noUnguarded()
}

func TestDrainTenant_S5i_PluginScheduleStartingRuns(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	id := e.fw.AddSchedule(e.tid, fwSchedSpec{Plugin: true, Enabled: true})
	if err := e.runDefault(); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if e.scheduleEnabled(id) || len(e.arrivals("plugin-set-enabled-guarded")) == 0 {
		t.Fatal("the plugin schedule was not disabled through the guarded route")
	}
	if got := e.record().Saved; len(got) != 1 || got[0] != dtTestPluginRef(id) {
		t.Fatalf("Saved = %v", got)
	}
	e.noUnguarded()
}

func TestDrainTenant_S5i_CheckpointErrorStopsBeforeDisable(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "s", Enabled: true})
	boom := errors.New("the app's store is down")
	e.rec.hook = func(n int, inc int64, add []ScheduleRef, _ []ScheduleAck, _ *Authorization) error {
		if len(add) > 0 {
			return boom
		}
		return nil
	}
	if err := e.runDefault(); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the Checkpoint's error", err)
	}
	if n := len(e.disables()); n != 0 {
		t.Fatalf("%d disables sent after a failed add", n)
	}
	e.noUnguarded()
}

// (i): a worker without the scheduler plugin answers a JSON 404: core schedules are handled, and no listing is
// authoritative, so the drain refuses to cancel (rule 2).
func TestDrainTenant_S5i_PluginAbsent404(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{PluginAbsent: true})
	name := e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "core-one", Enabled: true})
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.UnguardedListings < 1 {
		t.Fatalf("unsupported = %+v, want UnguardedListings > 0", u)
	}
	if e.scheduleEnabled(name) || len(e.record().Gens) != 1 || e.record().Gens[0].SettledGen != e.record().Gens[0].Gen {
		t.Fatalf("the core schedule was not disabled and settled: enabled %v, gens %v", e.scheduleEnabled(name), e.record().Gens)
	}
	if n := e.count("cancel-guarded"); n != 0 {
		t.Fatalf("%d cancels, want 0", n)
	}
	e.noUnguarded()
}

func TestDrainTenant_S5i_PluginHTML200Stops(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{PluginHTML200: true})
	e.fw.InsertRun(e.tid, fwRunSpec{})
	if err := e.runDefault(); !errors.Is(err, errListingNotJSON) {
		t.Fatalf("err = %v, want errListingNotJSON", err)
	}
	if e.count("cancel-guarded") != 0 {
		t.Fatal("a cancel was sent")
	}
	e.noUnguarded()
}

func TestDrainTenant_Sched_DisableIncarnationMoved(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "a", Enabled: true})
	e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "b", Enabled: true})
	e.scriptGuarded("core-set-enabled-guarded", 1, 409, "incarnation_moved")
	e.fw.Script(fwMatch{Route: "drop-plan", Nth: 2}, fwReply{Status: 200, Body: e.planBody(e.inc+1, 0)})
	err := e.runDefault()
	if !errors.Is(err, ErrTenantReplaced) {
		t.Fatalf("err = %v, want ErrTenantReplaced", err)
	}
	d := e.arrivals("core-set-enabled-guarded")
	if len(d) != 1 {
		t.Fatalf("%d disables, want 1: the batch stops at the refusal", len(d))
	}
	for _, c := range e.rec.writes() {
		if len(c.Settle) > 0 || c.Auth != nil || (len(c.Add) > 0 && c.FwSeq >= d[0].Seq) {
			t.Errorf("Checkpoint %+v after the refusal", c)
		}
	}
	if n := e.count("drop-plan"); n != 2 {
		t.Fatalf("%d drop-plan reads, want 2 (the preview and the one read)", n)
	}
	e.noUnguarded()
}

func TestDrainTenant_Sched_DisableUnauthenticated(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "a", Enabled: true})
	e.scriptGuarded("core-set-enabled-guarded", 1, 403, "incarnation_unauthenticated")
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.LegacyPlans != 1 {
		t.Fatalf("LegacyPlans = %d, want 1", u.LegacyPlans)
	}
	if n := e.count("drop-plan"); n != 1 {
		t.Fatalf("%d drop-plan reads, want only the preview", n)
	}
	e.noUnguarded()
}

func TestDrainTenant_Sched_CoreLockUnavailable(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{LockUnavailable: true})
	e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "a", Enabled: true})
	e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "b", Enabled: true})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.LockUnavailable != 1 {
		t.Fatalf("LockUnavailable = %d, want 1", u.LockUnavailable)
	}
	d := e.arrivals("core-set-enabled-guarded")
	if len(d) != 1 || e.fw.Log()[len(e.fw.Log())-1].Seq != d[0].Seq {
		t.Fatalf("disables %d; the refused disable must be the last request", len(d))
	}
	e.noUnguarded()
}

func TestDrainTenant_Sched_PluginLockUnavailable(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{PluginLockUnavailable: true})
	e.fw.AddSchedule(e.tid, fwSchedSpec{Plugin: true, Enabled: true})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.LockUnavailable != 1 {
		t.Fatalf("LockUnavailable = %d, want 1", u.LockUnavailable)
	}
	d := e.arrivals("plugin-set-enabled-guarded")
	if len(d) != 1 || e.fw.Log()[len(e.fw.Log())-1].Seq != d[0].Seq {
		t.Fatalf("disables %d; the refused disable must be the last request", len(d))
	}
	e.noUnguarded()
}

// Lost disable reply: the fake commits the disable and drops the reply.
func TestDrainTenant_Sched_LostDisableReply(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	name := e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "lost", Enabled: true})
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	e.fw.DropReply(fwMatch{Route: "core-set-enabled-guarded", Nth: 1})
	if err := e.runDefault(); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if n := len(e.disables()); n != 2 {
		t.Fatalf("%d disables, want 2 (the send and its re-send)", n)
	}
	adds := 0
	for _, c := range e.rec.writes() {
		if len(c.Add) > 0 {
			adds++
		}
	}
	if adds != 1 {
		t.Fatalf("%d adds, want 1 (the re-send has no add)", adds)
	}
	g := e.record().Gens
	if len(g) != 1 || g[0].Gen != 1 || g[0].SettledGen != 1 {
		t.Fatalf("Gens = %v, want Gen 1 settled at 1", g)
	}
	if got := e.record().Saved; len(got) != 1 || got[0] != dtTestCoreRef(name) {
		t.Fatalf("Saved = %v", got)
	}
	e.noUnguarded()
}

func (e *dtTestEnv) settleFwSeq() int {
	for _, c := range e.rec.writes() {
		if len(c.Settle) > 0 {
			return c.FwSeq
		}
	}
	return -1
}

func TestDrainTenant_Sched_LostDisableReply_TwiceDropped(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "lost", Enabled: true})
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	e.fw.DropReply(fwMatch{Route: "core-set-enabled-guarded", Nth: 1})
	e.fw.DropReply(fwMatch{Route: "core-set-enabled-guarded", Nth: 1})
	if err := e.runDefault(); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	settle := e.settleFwSeq()
	if settle < 0 {
		t.Fatal("never settled")
	}
	for _, c := range e.arrivals("cancel-guarded") {
		if c.Seq <= settle {
			t.Errorf("a cancel (Seq %d) before the settling call (made after request %d)", c.Seq, settle)
		}
	}
	if n := len(e.disables()); n != 3 {
		t.Fatalf("%d disables, want 3", n)
	}
	e.noUnguarded()
}

// Restart: a fresh helper reads the record (pending at Gen 1), the listing does not show it, so it re-sends without an
// add, settles Gen 1, then cancels.
func TestDrainTenant_Sched_LostDisableReply_Restart(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "lost", Enabled: true})
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	e.fw.DropReply(fwMatch{Route: "core-set-enabled-guarded", Nth: 1})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.onTick(func(n int) {
		if n == 2 { // the end of round 2: the disable committed and its reply was lost
			cancel()
		}
	})
	if err := dtDrain(ctx, e.fw.Clock, e.tid, e.ks, e.base, e.opt); !errors.Is(err, context.Canceled) {
		t.Fatalf("first attempt: %v, want the cancelled context", err)
	}
	if g := e.record().Gens; len(g) != 1 || g[0].Gen != 1 || g[0].SettledGen != 0 {
		t.Fatalf("Gens after the first attempt = %v, want Gen 1 pending", g)
	}
	before := len(e.rec.writes())
	if err := e.runDefault(); err != nil {
		t.Fatalf("restart: %v", err)
	}
	for _, c := range e.rec.writes()[before:] {
		if len(c.Add) > 0 {
			t.Errorf("the restart added %v: a pending, unlisted reference is re-sent without an add", c.Add)
		}
	}
	if g := e.record().Gens; g[0].Gen != 1 || g[0].SettledGen != 1 {
		t.Fatalf("Gens = %v, want settled at 1", g)
	}
	settle := e.settleFwSeq()
	for _, c := range e.arrivals("cancel-guarded") {
		if c.Seq <= settle {
			t.Errorf("a cancel before the settle")
		}
	}
	e.noUnguarded()
}

// Rediscovery before the earlier acknowledgment, restart variant: the record holds Gen 2, SettledGen 0, and a new
// enabled S is listed. The add makes Gen 3, and the disable's settle is for Gen 3.
func TestDrainTenant_Sched_RediscoveryBeforeEarlierAck_Restart(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	ctx := context.Background()
	m := e.rec.mem(e.opt.DrainID)
	ref := dtTestCoreRef("s")
	if _, err := m.Checkpoint(ctx, e.opt.DrainID, e.inc, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := m.Checkpoint(ctx, e.opt.DrainID, e.inc, []ScheduleRef{ref}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "s", Enabled: true})
	if err := e.runDefault(); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if g := e.record().Gens; len(g) != 1 || g[0].Gen != 3 || g[0].SettledGen != 3 {
		t.Fatalf("Gens = %v, want Gen 3 settled at 3", g)
	}
	if e.scheduleEnabled("s") {
		t.Fatal("s is still enabled")
	}
	d := e.arrivals("core-set-enabled-guarded")
	c := e.arrivals("cancel-guarded")
	if len(c) > 0 && c[0].Seq < d[0].Seq {
		t.Fatalf("a cancel before the disable")
	}
	e.noUnguarded()
}

// Rediscovery and a stale acknowledgment, on the record: a late Gen 1 acknowledgment leaves SettledGen at 1.
func TestDrainTenant_Sched_RediscoveryStaleAck(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	ctx := context.Background()
	m := e.rec.mem(e.opt.DrainID)
	ref := dtTestCoreRef("s")
	if _, err := m.Checkpoint(ctx, "d", e.inc, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	m.Checkpoint(ctx, "d", e.inc, []ScheduleRef{ref}, nil, nil)
	m.Checkpoint(ctx, "d", e.inc, nil, []ScheduleAck{{Ref: ref, Gen: 1}}, nil)
	m.Checkpoint(ctx, "d", e.inc, []ScheduleRef{ref}, nil, nil)
	rec, _ := m.Checkpoint(ctx, "d", e.inc, nil, []ScheduleAck{{Ref: ref, Gen: 1}}, nil)
	if g := rec.Gens[0]; g.Gen != 2 || g.SettledGen != 1 {
		t.Fatalf("Gens = %v, want Gen 2, SettledGen 1", rec.Gens)
	}
	// The pending form: S is added twice with no acknowledgment between (Gen 2, SettledGen 0), and the first add's
	// acknowledgment arrives late. It must not settle Gen 2.
	m2 := newMemDrainRecord()
	m2.Checkpoint(ctx, "d", e.inc, nil, nil, nil)
	m2.Checkpoint(ctx, "d", e.inc, []ScheduleRef{ref}, nil, nil)
	m2.Checkpoint(ctx, "d", e.inc, []ScheduleRef{ref}, nil, nil)
	rec, _ = m2.Checkpoint(ctx, "d", e.inc, nil, []ScheduleAck{{Ref: ref, Gen: 1}}, nil)
	if g := rec.Gens[0]; g.Gen != 2 || g.SettledGen != 0 {
		t.Fatalf("Gens = %v, want Gen 2 still pending (SettledGen 0)", rec.Gens)
	}
}

// Paused observer, plugin-less worker: no listing of the plugin leg is authoritative, a plugin schedule P is enabled
// elsewhere, and nothing is cancelled.
func TestDrainTenant_Sched_PausedObserverPluginless(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{PluginAbsent: true})
	p := e.fw.AddSchedule(e.tid, fwSchedSpec{Plugin: true, Enabled: true, DB: 2})
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.UnguardedListings < 1 {
		t.Fatalf("unsupported = %+v, want UnguardedListings > 0", u)
	}
	if n := e.count("cancel-guarded"); n != 0 || !e.scheduleEnabled(p) {
		t.Fatalf("%d cancels, P enabled %v: want 0 and enabled", n, e.scheduleEnabled(p))
	}
	e.noUnguarded()
}

func TestDrainTenant_Sched_PausedObserverPluginless_YResumes(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{PluginAbsent: true})
	p := e.fw.AddSchedule(e.tid, fwSchedSpec{Plugin: true, Enabled: true})
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	e.onTick(func(n int) {
		if n == 3 {
			e.fw.Set(func(o *fwOptions) { o.PluginAbsent = false })
		}
	})
	if err := e.runDefault(); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if e.scheduleEnabled(p) {
		t.Fatal("P is enabled")
	}
	d, c := e.disables(), e.arrivals("cancel-guarded")
	if len(d) == 0 || len(c) == 0 || c[0].Seq < d[0].Seq {
		t.Fatalf("P was not disabled before the first cancel (disables %d, cancels %d)", len(d), len(c))
	}
	e.noUnguarded()
}

// Unmarked core listing: the core listing is a 200 without the header, the plugin leg authoritative.
func TestDrainTenant_Sched_UnmarkedCoreListing(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{Script: fwScript{CoreGuarded: func(int) bool { return false }}})
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.UnguardedListings != 1 {
		t.Fatalf("unsupported = %+v, want UnguardedListings 1 (the core leg)", u)
	}
	if e.count("cancel-guarded") != 0 {
		t.Fatal("a cancel was sent")
	}
	e.noUnguarded()
}

// A listing without the header: both legs 200 with no header, the core listing empty and an enabled P in D2.
func dtTestNoHeader() fwOptions {
	no := func(int) bool { return false }
	return fwOptions{Script: fwScript{CoreGuarded: no, PluginGuarded: no}}
}

func dtTestNoCancelNoSuspend(t *testing.T, e *dtTestEnv) {
	t.Helper()
	for _, route := range []string{"cancel-guarded", "suspend-drained", "drop-drained"} {
		if n := e.count(route); n != 0 {
			t.Errorf("%d %s requests, want 0", n, route)
		}
	}
	e.noUnguarded()
}

func TestDrainTenant_Sched_ListingWithoutHeader(t *testing.T) {
	e := dtTestNewEnv(t, dtTestNoHeader())
	e.fw.AddSchedule(e.tid, fwSchedSpec{Plugin: true, Enabled: true, DB: 2})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.UnguardedListings < 1 {
		t.Fatalf("unsupported = %+v", u)
	}
	dtTestNoCancelNoSuspend(t, e)
}

func TestDrainTenant_Sched_ListingWithoutHeader_Plugin500(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{Plugin500: true})
	e.fw.AddSchedule(e.tid, fwSchedSpec{Plugin: true, Enabled: true, DB: 2})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.UnguardedListings < 1 {
		t.Fatalf("unsupported = %+v", u)
	}
	dtTestNoCancelNoSuspend(t, e)
}

// An inspected worker beside an unverified peer: W1 answers both listings 200 [] without the header while W2 holds an
// enabled P in D2 that no listing shows.
func TestDrainTenant_Sched_ListingWithoutHeader_InspectedWorker(t *testing.T) {
	e := dtTestNewEnv(t, dtTestNoHeader())
	e.fw.AddSchedule(e.tid, fwSchedSpec{Plugin: true, Enabled: true, DB: 2})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.UnguardedListings < 2 {
		t.Fatalf("unsupported = %+v, want both legs counted", u)
	}
	dtTestNoCancelNoSuspend(t, e)
}

func TestDrainTenant_Sched_ListingWithoutHeader_LegacyRestart(t *testing.T) {
	e := dtTestNewEnv(t, dtTestNoHeader())
	e.fw.AddSchedule(e.tid, fwSchedSpec{Plugin: true, Enabled: false, DB: 2})
	e.onTick(func(n int) {
		if n == 2 {
			e.fw.AddSchedule(e.tid, fwSchedSpec{Plugin: true, Enabled: true, DB: 2})
		}
	})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.UnguardedListings < 1 {
		t.Fatalf("unsupported = %+v", u)
	}
	dtTestNoCancelNoSuspend(t, e)
}

// The positive control: both listings carry the header and are empty, so a cancel is sent.
func TestDrainTenant_Sched_ListingWithoutHeader_PositiveControl(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	if err := e.runDefault(); err != nil {
		t.Fatalf("err = %v", err)
	}
	if e.count("cancel-guarded") == 0 {
		t.Fatal("no cancel: the leg cannot tell 'refused for the header' from 'never admits'")
	}
	e.noUnguarded()
}

// Add between the read and the listing, (i): the schedule was added and disabled before X lists: X may admit.
func TestDrainTenant_Sched_AddBetweenReadAndListing_i(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	e.rec.hook = func(n int, inc int64, add []ScheduleRef, _ []ScheduleAck, _ *Authorization) error {
		if n == 3 { // part 1's read of round 2
			e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "y", Enabled: false})
		}
		return nil
	}
	if err := e.runDefault(); err != nil {
		t.Fatalf("err = %v", err)
	}
	if e.scheduleEnabled("y") || len(e.disables()) != 0 {
		t.Fatalf("y enabled %v, %d disables: nothing needed disabling", e.scheduleEnabled("y"), len(e.disables()))
	}
	e.noUnguarded()
}

// (ii): the schedule is enabled when X lists: the listing shows it and that round sends no cancel.
func TestDrainTenant_Sched_AddBetweenReadAndListing_ii(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	e.rec.hook = func(n int, inc int64, add []ScheduleRef, _ []ScheduleAck, _ *Authorization) error {
		if n == 3 {
			e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "y", Enabled: true})
		}
		return nil
	}
	if err := e.runDefault(); err != nil {
		t.Fatalf("err = %v", err)
	}
	d, c := e.disables(), e.arrivals("cancel-guarded")
	if len(d) != 1 || len(c) == 0 || c[0].Seq < d[0].Seq {
		t.Fatalf("disables %d, cancels %d: y must be disabled before the first cancel", len(d), len(c))
	}
	e.noUnguarded()
}

// Flip before a re-send: S is pending because its reply was lost, and back-out's Flip commits.
func TestDrainTenant_Sched_FlipBeforeResend(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "s", Enabled: true})
	e.fw.DropReply(fwMatch{Route: "core-set-enabled-guarded", Nth: 1})
	flipSeq := 0
	e.onTick(func(n int) {
		if n == 2 {
			flipSeq = len(e.fw.Log())
			e.rec.mem(e.opt.DrainID).Flip(context.Background(), e.opt.DrainID)
		}
	})
	if err := e.runDefault(); !errors.Is(err, ErrDrainAbandoned) {
		t.Fatalf("err = %v, want ErrDrainAbandoned", err)
	}
	if n := e.after("core-set-enabled-guarded", flipSeq); n != 0 {
		t.Fatalf("%d disables after the flip", n)
	}
	e.noUnguarded()
}

// The flip lands between part 2 and part 4: part 4's authorizing Checkpoint returns ErrDrainAbandoned.
func TestDrainTenant_Sched_FlipBeforeResend_BetweenParts2And4(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "s", Enabled: true})
	e.fw.DropReply(fwMatch{Route: "core-set-enabled-guarded", Nth: 1})
	g := e.fw.Gate(fwMatch{Route: "core-schedules", Nth: 2}) // round 3's listing: part 1 has already returned pending
	wait := dtTestGo(t, func(ctx context.Context) error { return dtDrain(ctx, e.fw.Clock, e.tid, e.ks, e.base, e.opt) })
	e.fw.WaitArrived(g)
	flipSeq := len(e.fw.Log())
	e.rec.mem(e.opt.DrainID).Flip(context.Background(), e.opt.DrainID)
	g.Release()
	if err := wait(); !errors.Is(err, ErrDrainAbandoned) {
		t.Fatalf("err = %v, want ErrDrainAbandoned", err)
	}
	if n := e.after("core-set-enabled-guarded", flipSeq); n != 0 {
		t.Fatalf("%d disables after the flip", n)
	}
	e.noUnguarded()
}

// (o10) step 1 only: an older worker's schedule routes answer the unguarded 404 every round.
func TestDrainTenant_S5o10_Step1Only(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{OldWorkerSchedules: true})
	c := e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "core-s", Enabled: true})
	p := e.fw.AddSchedule(e.tid, fwSchedSpec{Plugin: true, Enabled: true})
	err := e.runDefault()
	u := dtTestAsUnsupported(t, err)
	if u.Unguarded != 2 || u.NoFence != 0 || u.LegacyPlans != 0 || u.GateRefusals != 0 || u.Phase != "live" || u.Incarnation != e.inc {
		t.Fatalf("unsupported = %+v, want exactly Unguarded 2, live, incarnation %d", u, e.inc)
	}
	if got := e.record().Saved; len(got) != 2 {
		t.Fatalf("Saved = %v, want both", got)
	}
	if !e.scheduleEnabled(c) || !e.scheduleEnabled(p) {
		t.Fatal("an old worker's reply changed a schedule")
	}
	if e.count("cancel-guarded") != 0 || e.count("suspend-drained") != 0 {
		t.Fatal("a cancel or suspend was sent")
	}
	for _, w := range e.rec.writes() {
		if w.Auth != nil {
			t.Fatalf("an authorizing Checkpoint %+v", w)
		}
	}
	e.noUnguarded()
}

// (o10) mixed round: one schedule answers guarded 200 and the other an unguarded 404: a guarded reply was seen.
func TestDrainTenant_S5o10_MixedRound(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "core-s", Enabled: true})
	e.fw.AddSchedule(e.tid, fwSchedSpec{Plugin: true, Enabled: true})
	e.fw.Script(fwMatch{Route: "core-set-enabled-guarded"}, fwReply{Status: 200, Guarded: true, Body: map[string]any{"status": "disabled"}, Times: -1})
	e.fw.Script(fwMatch{Route: "plugin-set-enabled-guarded"}, fwReply{Status: 404, Body: map[string]any{"error": "not found"}, Times: -1})
	err := e.runDefault()
	var u *ErrDrainUnsupported
	if errors.As(err, &u) {
		t.Fatalf("err = %v, want *ErrDrainBlocked: a guarded reply was seen", err)
	}
	dtTestAsBlocked(t, err)
	e.noUnguarded()
}

var _ = time.Second
