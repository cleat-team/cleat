package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

type policyRetentionProbe struct {
	*ownRetention
	policy               engine.TenantPolicy
	bounds               engine.TenantPolicyBounds
	policyErr, boundsErr error
}

func newPolicyProbe() *policyRetentionProbe {
	return &policyRetentionProbe{ownRetention: &ownRetention{retentionProbe: newRetentionProbe(), tenants: []string{tenantSelf, tenantOther}}}
}
func (p *policyRetentionProbe) GetTenantPolicy(context.Context) (engine.TenantPolicy, error) {
	return p.policy, p.policyErr
}
func (p *policyRetentionProbe) GetTenantPolicyBounds(context.Context) (engine.TenantPolicyBounds, error) {
	return p.bounds, p.boundsErr
}
func policyAll(n int) engine.TenantPolicy {
	return engine.TenantPolicy{RetentionEvents: engine.RetentionWindow{Days: n}, RetentionCompleted: engine.RetentionWindow{Days: n}, RetentionDeadLetter: engine.RetentionWindow{Days: n}}
}

func TestRetentionPolicyResolution(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		flag, floor, ceiling, tenant int
		forever                      bool
		days                         int
		source                       string
	}{
		{"flag default", 30, 0, 0, 0, false, 30, "flag"},
		{"tenant zero flag", 0, 0, 0, 60, false, 60, "tenant"},
		{"flag ceiling", 30, 0, 0, 60, false, 30, "flag"},
		{"tenant survives", 90, 0, 0, 60, false, 60, "tenant"},
		{"written ceiling", 30, 0, 1000, 365, false, 365, "tenant"},
		{"cap", 0, 0, 30, 60, false, 30, "ceiling"},
		{"floor", 0, 90, 0, 60, false, 90, "floor"},
		{"longer wins", 30, 90, 0, 60, false, 90, "floor"},
		{"flag raised", 30, 90, 0, 0, false, 90, "floor"},
		{"floor never enables", 0, 90, 0, 0, false, 0, "off"},
		{"forever", 0, 90, 0, 0, true, 0, "off"},
		{"forever capped", 30, 0, 0, 0, true, 30, "flag"},
		{"huge tenant", 0, 0, 0, 200000, false, 0, "max"},
		{"huge flag", 200000, 0, 0, 0, false, 0, "max"},
		{"huge floor", 0, 200000, 0, 60, false, 0, "max"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := resolveRetentionArm(tc.flag, tc.floor, tc.ceiling, engine.RetentionWindow{Days: tc.tenant, Forever: tc.forever}, "")
			if a.Days != tc.days || a.Source != tc.source || a.On != (tc.days > 0) || (a.On && a.Forever) {
				t.Fatalf("got %+v, want days=%d source=%s", a, tc.days, tc.source)
			}
		})
	}
}

func TestRetentionPolicyOwnAndOtherWindows(t *testing.T) {
	at := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	for _, flags := range []int{0, 30, 90} {
		own, other := newPolicyProbe(), newPolicyProbe()
		own.policy, other.policy = policyAll(60), policyAll(7)
		w := newRetentionWorker(own.ownRetention, &perTenantFactory{stores: map[string]engine.WorkflowStore{tenantOther: other}})
		w.store = own
		w.runRetentionSweepAt(at, flags, flags, flags)
		w.cancel()
		ownDays := 60
		if flags == 30 {
			ownDays = 30
		}
		for _, arm := range retentionArms {
			for _, tc := range []struct {
				p    *policyRetentionProbe
				days int
			}{{own, ownDays}, {other, 7}} {
				got := tc.p.asked(arm)
				if len(got) != 1 || !got[0].Equal(at.AddDate(0, 0, -tc.days)) {
					t.Fatalf("flags=%d arm=%s days=%d got=%v", flags, arm, tc.days, got)
				}
			}
		}
	}
}

func TestRetentionPolicyZeroFlagsKnownNegativeAndUpgrade(t *testing.T) {
	at := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	for _, flag := range []int{0, 17} {
		own, other := newPolicyProbe(), newPolicyProbe()
		w := newRetentionWorker(own.ownRetention, &perTenantFactory{stores: map[string]engine.WorkflowStore{tenantOther: other}})
		w.store = own
		w.runRetentionSweepAt(at, flag, flag, flag)
		w.cancel()
		for _, p := range []*policyRetentionProbe{own, other} {
			for _, arm := range retentionArms {
				got := p.asked(arm)
				if flag == 0 {
					if len(got) != 0 {
						t.Fatalf("unset flag-0 arm %s swept: %v", arm, got)
					}
				} else if len(got) != 1 || !got[0].Equal(at.AddDate(0, 0, -flag)) {
					t.Fatalf("upgrade arm %s got %v", arm, got)
				}
			}
		}
	}
}

func TestRetentionPolicyLoopWithZeroFlags(t *testing.T) {
	p := newPolicyProbe()
	p.policy = policyAll(7)
	w := newTestWorkerFromStore(p)
	w.retentionInterval = time.Hour
	done := make(chan struct{})
	w.wg.Add(1)
	go func() { w.retentionLoop(0, 0, 0); close(done) }()
	defer func() {
		w.cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("loop did not stop after cancellation")
		}
	}()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for len(p.asked("dead_lettered")) == 0 {
		select {
		case <-done:
			t.Fatal("loop returned without sweeping tenant policy")
		case <-deadline.C:
			t.Fatal("waiting for startup dead-letter arm on flag-0 tenant")
		case <-tick.C:
		}
	}
}

func TestRetentionPolicyReadFallbackAndReasons(t *testing.T) {
	for _, boundsFail := range []bool{false, true} {
		p := newPolicyProbe()
		p.policy = policyAll(60)
		p.bounds.EventsFloorDays = 90
		if boundsFail {
			p.boundsErr = errors.New("bounds unavailable")
		} else {
			p.policyErr = errors.New("policy unavailable")
		}
		w := newTestWorkerFromStore(p)
		var logs bytes.Buffer
		w.logger = slog.New(slog.NewTextHandler(&logs, nil))
		w.runRetentionSweepAt(time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC), 30, 0, 0)
		r := w.previewRetentionSweepWindow(30, 0, 0, 0)
		w.cancel()
		if r.Windows.Events.Days != 30 || !strings.Contains(logs.String(), "using flags") {
			t.Fatalf("fallback=%+v logs=%s", r.Windows, logs.String())
		}
		reason := "tenant's settings"
		if boundsFail {
			reason = "operator's bounds"
		}
		if !strings.Contains(strings.Join(r.Skipped, " "), reason) {
			t.Fatalf("missing unread reason: %v", r.Skipped)
		}
	}
}

func TestRetentionPolicyHugeInputsDoNotSweep(t *testing.T) {
	for _, mode := range []string{"tenant", "flag", "bound", "max-int-flag"} {
		p := newPolicyProbe()
		f := 0
		switch mode {
		case "tenant":
			p.policy = policyAll(200000)
		case "flag":
			f = 200000
		case "max-int-flag":
			f = int(^uint(0) >> 1)
		case "bound":
			p.policy = policyAll(7)
			p.bounds = engine.TenantPolicyBounds{EventsFloorDays: 200000, CompletedFloorDays: 200000, DeadLetterFloorDays: 200000}
		}
		w := newTestWorkerFromStore(p)
		w.runRetentionSweepAt(time.Now(), f, f, f)
		for _, arm := range retentionArms {
			if len(p.asked(arm)) != 0 {
				t.Fatalf("%s swept %s", mode, arm)
			}
		}
		p.policy = policyAll(7)
		p.bounds = engine.TenantPolicyBounds{}
		w.runRetentionSweepAt(time.Now(), 0, 0, 0)
		w.cancel()
		for _, arm := range retentionArms {
			if len(p.asked(arm)) != 1 {
				t.Fatalf("%s sane positive did not sweep %s", mode, arm)
			}
		}
	}
}

func TestRetentionPolicyAdminFloorAndPreview(t *testing.T) {
	on, zero := true, 0
	oldGate, oldE, oldC, oldD := enableAdminAPI, retentionDays, completedWorkflowRetentionDays, deadLetterRetentionDays
	enableAdminAPI, retentionDays, completedWorkflowRetentionDays, deadLetterRetentionDays = &on, &zero, &zero, &zero
	defer func() {
		enableAdminAPI, retentionDays, completedWorkflowRetentionDays, deadLetterRetentionDays = oldGate, oldE, oldC, oldD
	}()
	for _, tc := range []struct {
		name   string
		floor  int
		body   string
		status int
	}{
		{"below floor", 3, `{"older_than":"48h"}`, 400},
		{"duration overflow floor", 106752, `{"older_than":"48h"}`, 400},
		{"below huge floor", 2147483647, `{"older_than":"48h"}`, 400},
		{"operator override", 3, `{"older_than":"96h"}`, 200},
		{"preview", 3, `{"dry_run":true}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPolicyProbe()
			p.policy = policyAll(60)
			p.bounds.CompletedFloorDays = tc.floor
			w := newTestWorkerFromStore(p)
			defer w.cancel()
			w.Metrics.SetRetentionLastRunTimestamp(w.ctx, 123)
			rec := sweepReq(t, &apiServer{worker: w}, tc.body)
			var report retentionSweepResult
			if tc.status == 200 {
				if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
					t.Fatal(err)
				}
			}
			if rec.Code != tc.status {
				t.Fatalf("got %d %s want %d", rec.Code, rec.Body.String(), tc.status)
			}
			if tc.status == 400 && (!strings.Contains(rec.Body.String(), "completed") || !strings.Contains(rec.Body.String(), "floor")) {
				t.Fatal(rec.Body.String())
			}
			if tc.status == 400 || tc.name == "preview" {
				for _, arm := range retentionArms {
					if len(p.asked(arm)) != 0 {
						t.Fatalf("%s wrote %s", tc.name, arm)
					}
				}
			}
			if tc.name == "operator override" {
				a := report.Windows.Completed
				got := p.asked("completed")
				if a.Source != "override" || a.Days != 0 || a.Cutoff == nil || len(got) != 1 || !a.Cutoff.Equal(got[0]) {
					t.Fatalf("override report %+v does not match cutoff %v", a, got)
				}
			}
			if tc.name == "preview" {
				metrics := httptest.NewRecorder()
				w.Metrics.ServeHTTP().ServeHTTP(metrics, httptest.NewRequest("GET", "/metrics", nil))
				found := false
				for _, line := range strings.Split(metrics.Body.String(), "\n") {
					if strings.HasPrefix(line, "cleat_retention_last_run_timestamp{") {
						found = true
						if !strings.HasSuffix(line, " 123") {
							t.Fatalf("preview moved last-run clock: %s", line)
						}
					}
				}
				if !found {
					t.Fatal("last-run metric missing")
				}
			}
			if tc.name == "preview" && report.Windows.Completed.Cutoff == nil {
				t.Fatal("preview omitted effective cutoff")
			}
			if tc.name == "operator override" && len(p.asked("completed")) != 1 {
				t.Fatal("override below tenant value did not sweep")
			}
			if tc.name == "preview" && (!strings.Contains(rec.Body.String(), `"windows"`) || !strings.Contains(rec.Body.String(), `"source":"tenant"`) || !strings.Contains(rec.Body.String(), `"dry_run":true`)) {
				t.Fatal(rec.Body.String())
			}
		})
	}
}

func TestRetentionPolicyFloorWarnsOncePerSweep(t *testing.T) {
	own, other := newPolicyProbe(), newPolicyProbe()
	own.bounds.EventsFloorDays = 90
	w := newRetentionWorker(own.ownRetention, &perTenantFactory{stores: map[string]engine.WorkflowStore{tenantOther: other}})
	w.store = own
	defer w.cancel()
	var logs bytes.Buffer
	w.logger = slog.New(slog.NewTextHandler(&logs, nil))
	at := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	w.runRetentionSweepAt(at, 30, 0, 0)
	if strings.Count(logs.String(), "flag outside operator bounds") != 1 {
		t.Fatal(logs.String())
	}
	for _, p := range []*policyRetentionProbe{own, other} {
		got := p.asked("events")
		if len(got) != 1 || !got[0].Equal(at.AddDate(0, 0, -90)) {
			t.Fatalf("floor cutoff=%v", got)
		}
	}
}

func TestRetentionPolicyCutoffAcrossDST(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 2, 12, 0, 0, 0, zone)
	a := resolveRetentionArm(7, 0, 0, engine.RetentionWindow{}, "")
	if got := a.cutoff(at); !got.Equal(at.UTC().AddDate(0, 0, -7)) {
		t.Fatalf("DST changed day cutoff: %v", got)
	}
}

func TestRetentionPolicyZeroFlagEachArm(t *testing.T) {
	for _, arm := range []string{"events", "completed", "dead_lettered"} {
		for _, where := range []string{"own", "other"} {
			t.Run(arm+"/"+where, func(t *testing.T) {
				own, other := newPolicyProbe(), newPolicyProbe()
				p := own
				if where == "other" {
					p = other
				}
				switch arm {
				case "events":
					p.policy.RetentionEvents.Days = 7
				case "completed":
					p.policy.RetentionCompleted.Days = 7
				case "dead_lettered":
					p.policy.RetentionDeadLetter.Days = 7
				}
				w := newRetentionWorker(own.ownRetention, &perTenantFactory{stores: map[string]engine.WorkflowStore{tenantOther: other}})
				w.store = own
				defer w.cancel()
				w.runRetentionSweepAt(time.Now(), 0, 0, 0)
				for _, candidate := range []*policyRetentionProbe{own, other} {
					for _, a := range retentionArms {
						want := 0
						if candidate == p && (a == arm || (arm == "events" && a == "compaction")) {
							want = 1
						}
						if got := len(candidate.asked(a)); got != want {
							t.Fatalf("arm %s/%s got %d want %d", arm, a, got, want)
						}
					}
				}
			})
		}
	}
}

type policyFeedProbe struct {
	*policyRetentionProbe
	feed *feedSweepProbe
}

func (p *policyFeedProbe) SweepChangeFeed(ctx context.Context) (engine.ChangeFeedSweep, error) {
	return p.feed.sweep(ctx)
}

func TestRetentionPolicyFeedFaultDoesNotBlockOtherTenant(t *testing.T) {
	own := &policyFeedProbe{newPolicyProbe(), &feedSweepProbe{err: errors.New("feed unavailable")}}
	other := &policyFeedProbe{newPolicyProbe(), &feedSweepProbe{}}
	own.policy, other.policy = policyAll(7), policyAll(7)
	w := newRetentionWorker(own.ownRetention, &perTenantFactory{stores: map[string]engine.WorkflowStore{tenantOther: other}})
	w.store = own
	defer w.cancel()
	w.runRetentionSweepAt(time.Now(), 0, 0, 0)
	if own.feed.count() != 1 || other.feed.count() != 0 {
		t.Fatalf("feed calls own=%d other=%d", own.feed.count(), other.feed.count())
	}
	for _, a := range retentionArms {
		if len(other.asked(a)) != 1 {
			t.Fatalf("own feed fault blocked tenant policy arm %s", a)
		}
	}
}

func TestRetentionPolicyAdminUnreadBoundsRefusesOverride(t *testing.T) {
	on, days := true, 30
	oldGate, oldE := enableAdminAPI, retentionDays
	enableAdminAPI, retentionDays = &on, &days
	defer func() { enableAdminAPI, retentionDays = oldGate, oldE }()
	for _, missing := range []bool{false, true} {
		for _, dry := range []bool{false, true} {
			p := newPolicyProbe()
			p.boundsErr = errors.New("temporary bounds failure")
			var st engine.WorkflowStore = p
			if missing {
				st = p.ownRetention
			}
			w := newTestWorkerFromStore(st)
			body := `{"older_than":"1h","dry_run":false}`
			if dry {
				body = `{"older_than":"1h","dry_run":true}`
			}
			rec := sweepReq(t, &apiServer{worker: w}, body)
			w.cancel()
			if rec.Code != 503 || !strings.Contains(rec.Body.String(), "bounds") {
				t.Fatalf("missing=%v dry=%v: %d %s", missing, dry, rec.Code, rec.Body.String())
			}
			for _, arm := range retentionArms {
				if len(p.asked(arm)) != 0 {
					t.Fatalf("unread bounds deleted %s", arm)
				}
			}
		}
	}
}

func TestRetentionPolicyConflictWarnsWithZeroFlag(t *testing.T) {
	p := newPolicyProbe()
	p.bounds.CompletedFloorDays, p.bounds.CompletedCeilingDays = 90, 10
	p.policy.RetentionCompleted.Days = 50
	w := newTestWorkerFromStore(p)
	defer w.cancel()
	var logs bytes.Buffer
	w.logger = slog.New(slog.NewTextHandler(&logs, nil))
	r := w.runRetentionSweepWindow(0, 0, 0, 0)
	if r.Windows.Completed.Days != 90 || strings.Count(logs.String(), "longer floor wins") != 1 {
		t.Fatalf("windows=%+v logs=%s", r.Windows, logs.String())
	}
}
