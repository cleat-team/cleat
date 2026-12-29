package backendkit

// RestoreSchedules: the validation and the per-reply table (cleat#3552, child cleat-3552-s5-5-restore-schedules).
// Every test runs against child 2's fake worker, in process; each asserts that nothing unguarded was sent.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// rsGuarded is a scripted GUARDED reply with a detail.
func rsGuardedReply(status int, detail string) fwReply {
	return fwReply{Status: status, Guarded: true, Body: map[string]any{"error": "scripted", "detail": detail}}
}

func rsWantRefs(t *testing.T, what string, got, want []ScheduleRef) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s = %+v, want %+v", what, got, want)
	}
}

func TestRestoreSchedules_o5_DeletedScheduleIsMissing(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	a := e.core("sched-a")
	b := ScheduleRef{Kind: ScheduleKindCore, ID: "never-existed"}
	res, err := e.restore([]ScheduleRef{a, b})
	if err != nil {
		t.Fatalf("a deleted schedule is settled, so the error is nil: %v", err)
	}
	rsWantRefs(t, "Enabled", res.Enabled, []ScheduleRef{a})
	rsWantRefs(t, "Missing", res.Missing, []ScheduleRef{b})
	if len(res.Unproven) != 0 || !e.enabled(a) {
		t.Fatalf("Unproven %v, A enabled %v", res.Unproven, e.enabled(a))
	}
	rsNoUnguarded(t, e.fw)
}

func TestRestoreSchedules_IncNotPositive(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	ref := e.core("sched-a")
	for _, inc := range []int64{0, -3} {
		res, _, err := rsRestore(e.ctx, e.id, inc, e.ks, e.base, []ScheduleRef{ref}, nil)
		if !errors.Is(err, ErrInvalidDrainOptions) || len(res.Enabled) != 0 {
			t.Fatalf("inc %d: %+v %v", inc, res, err)
		}
	}
	res, _, err := rsRestore(e.ctx, e.id, 0, e.ks, e.base, nil, nil)
	if err != nil || len(res.Enabled)+len(res.Missing)+len(res.Unproven) != 0 {
		t.Fatalf("empty saved with inc 0 is an empty result and nil: %+v %v", res, err)
	}
	if n := len(e.fw.Log()); n != 0 {
		t.Fatalf("%d request(s) were sent", n)
	}
	rsNoUnguarded(t, e.fw)
}

func TestRestoreSchedules_InputsRefusedBeforeAnySend(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	saved := []ScheduleRef{e.core("sched-a")}
	for _, c := range []struct {
		name string
		call func() error
	}{
		{"nil key store", func() error { _, _, err := rsRestore(e.ctx, e.id, e.inc, nil, e.base, saved, nil); return err }},
		{"nil base client", func() error { _, _, err := rsRestore(e.ctx, e.id, e.inc, e.ks, nil, saved, nil); return err }},
		{"no deadline", func() error {
			_, _, err := rsRestore(context.Background(), e.id, e.inc, e.ks, e.base, saved, nil)
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := c.call(); !errors.Is(err, ErrInvalidDrainOptions) {
				t.Fatalf("err %v, want ErrInvalidDrainOptions", err)
			}
			if n := len(e.fw.Log()); n != 0 {
				t.Fatalf("%d request(s) were sent", n)
			}
		})
	}
}

// A reference the helper cannot write is unsettled and sent nowhere; the entries around it are still restored.
func TestRestoreSchedules_BadRefIsUnsettledAndTheRestAreRestored(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	a, c := e.core("sched-a"), e.core("sched-c")
	bad := []ScheduleRef{{Kind: "cron", ID: "x"}, {Kind: ScheduleKindCore, ID: ""}}
	res, err := e.restore([]ScheduleRef{a, bad[0], bad[1], c})
	if err == nil {
		t.Fatal("two entries are unsettled, so the error is non-nil")
	}
	rsWantRefs(t, "Enabled", res.Enabled, []ScheduleRef{a, c})
	if n := rsWrites(e.fw); n != 2 {
		t.Fatalf("%d schedule write(s) were sent, want 2 (the two valid refs)", n)
	}
	rsNoUnguarded(t, e.fw)
}

func TestRestoreSchedules_501Continue(t *testing.T) {
	e := rsNewEnv(t, fwOptions{LockUnavailable: true, PluginLockUnavailable: true})
	core, plug := e.core("sched-a"), e.plugin()
	res, err := e.restore([]ScheduleRef{core, plug})
	if n := rsWrites(e.fw); n != 2 {
		t.Fatalf("%d enable(s) were sent, want exactly 2: one per saved ref, none skipped after the first 501", n)
	}
	rsWantRefs(t, "Unproven", res.Unproven, []ScheduleRef{core, plug})
	var un *ErrDrainUnsupported
	if !errors.As(err, &un) || un.LockUnavailable != 2 || un.Incarnation != e.inc {
		t.Fatalf("err %v, want *ErrDrainUnsupported{LockUnavailable: 2, Incarnation: %d}", err, e.inc)
	}
	if len(res.Enabled)+len(res.Missing) != 0 {
		t.Fatalf("a 501 settles nothing: %+v", res)
	}
	rsNoUnguarded(t, e.fw)
}

func TestRestoreSchedules_501ThenEnabled(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	a, b := e.core("sched-a"), e.core("sched-b")
	e.fw.Script(fwMatch{Route: "core-set-enabled-guarded", Nth: 1}, rsGuardedReply(http.StatusNotImplemented, "incarnation_lock_unavailable"))
	res, err := e.restore([]ScheduleRef{a, b})
	rsWantRefs(t, "Unproven", res.Unproven, []ScheduleRef{a})
	rsWantRefs(t, "Enabled", res.Enabled, []ScheduleRef{b})
	if err == nil {
		t.Fatal("an Unproven entry is not settled, so the error is non-nil")
	}
	rsNoUnguarded(t, e.fw)
}

func TestRestoreSchedules_Guarded501Alone(t *testing.T) {
	e := rsNewEnv(t, fwOptions{LockUnavailable: true})
	a := e.core("sched-a")
	res, err := e.restore([]ScheduleRef{a})
	rsWantRefs(t, "Unproven", res.Unproven, []ScheduleRef{a})
	var un *ErrDrainUnsupported
	if !errors.As(err, &un) || un.LockUnavailable != 1 {
		t.Fatalf("err %v", err)
	}
	if e.enabled(a) {
		t.Fatal("a 501 wrote nothing")
	}
}

func TestRestoreSchedules_403Stop(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	a, b := e.core("sched-a"), e.core("sched-b")
	e.fw.Script(fwMatch{Route: "core-set-enabled-guarded", Nth: 1}, rsGuardedReply(http.StatusForbidden, "incarnation_unauthenticated"))
	res, err := e.restore([]ScheduleRef{a, b})
	if n := rsWrites(e.fw); n != 1 {
		t.Fatalf("%d enable(s) were sent, want exactly 1: the pass stops at the 403", n)
	}
	if n := e.fw.Count("drop-plan", fwOriginHelper); n != 0 {
		t.Fatalf("%d drop-plan read(s): a 403 stops with no read", n)
	}
	var un *ErrDrainUnsupported
	if !errors.As(err, &un) || un.LegacyPlans != 1 {
		t.Fatalf("err %v, want *ErrDrainUnsupported{LegacyPlans: 1}", err)
	}
	if len(res.Enabled)+len(res.Missing)+len(res.Unproven) != 0 || e.enabled(b) {
		t.Fatalf("nothing is settled and the second entry is not sent: %+v", res)
	}
	rsNoUnguarded(t, e.fw)
}

func TestRestoreSchedules_Conflict(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	a, b := e.core("sched-a"), e.core("sched-b")
	e.fw.Script(fwMatch{Route: "core-set-enabled-guarded", Nth: 1}, rsGuardedReply(http.StatusConflict, "incarnation_moved"))
	_, err := e.restore([]ScheduleRef{a, b})
	if !errors.Is(err, ErrIncarnationConflict) || errors.Is(err, ErrTenantReplaced) {
		t.Fatalf("err %v, want ErrIncarnationConflict: the read still names the incarnation", err)
	}
	if n := e.fw.Count("drop-plan", fwOriginHelper); n != 1 {
		t.Fatalf("%d drop-plan read(s), want exactly 1", n)
	}
	if n := rsWrites(e.fw); n != 1 {
		t.Fatalf("%d enable(s), want 1: nothing is written after the refusal", n)
	}
	rsNoUnguarded(t, e.fw)
}

func TestRestoreSchedules_LegacyPlan(t *testing.T) {
	e := rsNewEnv(t, fwOptions{LegacyDropPlan: true})
	a, b := e.core("sched-a"), e.core("sched-b")
	e.fw.Script(fwMatch{Route: "core-set-enabled-guarded", Nth: 1}, rsGuardedReply(http.StatusConflict, "incarnation_moved"))
	_, err := e.restore([]ScheduleRef{a, b})
	var un *ErrDrainUnsupported
	if !errors.As(err, &un) || un.LegacyPlans != 1 {
		t.Fatalf("err %v, want *ErrDrainUnsupported{LegacyPlans: 1}", err)
	}
	if n := rsWrites(e.fw); n != 1 {
		t.Fatalf("%d enable(s), want 1", n)
	}
	rsNoUnguarded(t, e.fw)
}

func TestRestoreSchedules_OlderWorker(t *testing.T) {
	e := rsNewEnv(t, fwOptions{OldWorkerSchedules: true})
	core, plug := e.core("sched-a"), e.plugin()
	res, err := e.restore([]ScheduleRef{core, plug})
	if err == nil {
		t.Fatal("two unsettled entries, so the error is non-nil")
	}
	var un *ErrDrainUnsupported
	if errors.As(err, &un) {
		t.Fatalf("an older worker's reply is unsettled, not an Unproven or a stop: %v", err)
	}
	if len(res.Enabled)+len(res.Missing)+len(res.Unproven) != 0 {
		t.Fatalf("an unguarded 404 settles nothing and is NOT Missing: %+v", res)
	}
	if n := rsWrites(e.fw); n != 2 {
		t.Fatalf("%d guarded write(s), want 2 (both are tried; neither is skipped)", n)
	}
	for _, route := range []string{"core-enable", "core-disable", "plugin-update", "plugin-delete", "plugin-trigger"} {
		if n := len(e.fw.Arrivals(fwMatch{Route: route})); n != 0 {
			t.Fatalf("%d %s request(s): the unguarded route is never the fallback", n, route)
		}
	}
	rsNoUnguarded(t, e.fw)
}

func TestRestoreSchedules_PluginAbsent404IsUnsettled(t *testing.T) {
	e := rsNewEnv(t, fwOptions{PluginAbsent: true})
	core, plug := e.core("sched-a"), e.plugin()
	res, err := e.restore([]ScheduleRef{core, plug})
	if err == nil {
		t.Fatal("the plugin entry is unsettled")
	}
	rsWantRefs(t, "Enabled", res.Enabled, []ScheduleRef{core})
	if len(res.Missing) != 0 {
		t.Fatalf("an absent scheduler plugin's 404 is not a deleted schedule: Missing %v", res.Missing)
	}
	rsNoUnguarded(t, e.fw)
}

// The core, called with a non-nil lastDrop: the one drop-plan read goes through droppedResult, which resends LastDrop.
func TestRestoreSchedules_CoreWithLastDrop(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	a := e.core("sched-a")
	last := rsDropAuth(e)
	// The drain's own drop-drained was applied and its reply lost (the operator's key stands in for the first send), and
	// the tenant is gone by the time the enable is sent: the probe, which ran first, saw the live tenant.
	e.hooks.after("/api/keys", 1, func() {
		if st, b := e.fw.OpSuspend(e.id); st != http.StatusOK {
			t.Errorf("suspend: %d %s", st, b)
		}
		st, _, b := e.fw.Do(e.fw.opAdmin.secret, http.MethodPost, fwTenantPath(e.id, "/drop-drained"),
			http.Header{"X-Confirm": {e.id}, "X-Audit-Loss": {"accepted"}}, drainedBody(*last))
		if st != http.StatusOK {
			t.Errorf("the first drop-drained: %d %s", st, b)
		}
	})
	e.fw.Script(fwMatch{Route: "core-set-enabled-guarded", Nth: 1}, rsGuardedReply(http.StatusConflict, "incarnation_moved"))
	res, dr, err := rsRestoreAt(e.ctx, newFakeClock(), e.id, e.inc, e.ks, e.base, []ScheduleRef{a}, last)
	if !errors.Is(err, ErrTenantNotFound) {
		t.Fatalf("err %v, want ErrTenantNotFound (the outcome is dropped; a nil would read as a clean pass)", err)
	}
	if !dr.AlreadyDropped || dr.Heads == nil {
		t.Fatalf("DropResult %+v, want AlreadyDropped with heads", dr)
	}
	if n := e.fw.Count("drop-plan", fwOriginHelper); n != 1 {
		t.Fatalf("%d drop-plan read(s), want 1", n)
	}
	if n := e.fw.Count("drop-drained", fwOriginHelper); n != 1 {
		t.Fatalf("%d drop-drained send(s), want 1: LastDrop resent once", n)
	}
	if len(res.Enabled) != 0 {
		t.Fatalf("Enabled %v", res.Enabled)
	}
	rsNoUnguarded(t, e.fw)
}

// A transport error and a guarded 5xx each leave their entry unsettled and the pass CONTINUES: the third entry is
// still enabled, and nothing is Missing or Unproven.
func TestRestoreSchedules_TransportErrorAndGuarded5xxAreUnsettledAndThePassContinues(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	a, b, c := e.core("sched-a"), e.core("sched-b"), e.core("sched-c")
	e.hooks.failTransport("/set-enabled-guarded", 1)
	// The transport error is request 1; the fake sees requests 1.. of the remaining two, so the guarded 5xx is its 1st.
	e.fw.Script(fwMatch{Route: "core-set-enabled-guarded", Nth: 1}, rsGuardedReply(http.StatusInternalServerError, "boom"))
	res, err := e.restore([]ScheduleRef{a, b, c})
	if err == nil {
		t.Fatal("two unsettled entries, so the error is non-nil")
	}
	var un *ErrDrainUnsupported
	if errors.As(err, &un) || errors.Is(err, ErrTenantKeyLost) {
		t.Fatalf("a transport error or a 5xx is unsettled, not a stop: %v", err)
	}
	if !strings.Contains(err.Error(), "2 schedule(s) not restored") {
		t.Fatalf("err %q does not name the two unsettled entries", err)
	}
	rsWantRefs(t, "Enabled", res.Enabled, []ScheduleRef{c})
	if len(res.Missing)+len(res.Unproven) != 0 {
		t.Fatalf("neither is Missing nor Unproven: %+v", res)
	}
	if e.enabled(a) || e.enabled(b) || !e.enabled(c) {
		t.Fatal("only the third schedule should be enabled")
	}
	rsNoUnguarded(t, e.fw)
}

// The contracted entry point, rsRestore (the one BackOutDrain calls), forwards lastDrop to the drop-plan read.
func TestRestoreSchedules_rsRestoreForwardsLastDrop(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	a := e.core("sched-a")
	last := rsDropAuth(e)
	e.hooks.after("/api/keys", 1, func() {
		if st, b := e.fw.OpSuspend(e.id); st != http.StatusOK {
			t.Errorf("suspend: %d %s", st, b)
		}
		st, _, b := e.fw.Do(e.fw.opAdmin.secret, http.MethodPost, fwTenantPath(e.id, "/drop-drained"),
			http.Header{"X-Confirm": {e.id}, "X-Audit-Loss": {"accepted"}}, drainedBody(*last))
		if st != http.StatusOK {
			t.Errorf("the first drop-drained: %d %s", st, b)
		}
	})
	e.fw.Script(fwMatch{Route: "core-set-enabled-guarded", Nth: 1}, rsGuardedReply(http.StatusConflict, "incarnation_moved"))
	res, dr, err := rsRestore(e.ctx, e.id, e.inc, e.ks, e.base, []ScheduleRef{a}, last)
	if !errors.Is(err, ErrTenantNotFound) {
		t.Fatalf("err %v, want ErrTenantNotFound", err)
	}
	if !dr.AlreadyDropped || dr.Heads == nil {
		t.Fatalf("DropResult %+v, want AlreadyDropped with heads: rsRestore did not forward lastDrop", dr)
	}
	if n := e.fw.Count("drop-plan", fwOriginHelper); n != 1 {
		t.Fatalf("%d drop-plan read(s), want 1", n)
	}
	if n := e.fw.Count("drop-drained", fwOriginHelper); n != 1 {
		t.Fatalf("%d drop-drained send(s), want 1: LastDrop resent once", n)
	}
	if len(res.Enabled) != 0 {
		t.Fatalf("Enabled %v", res.Enabled)
	}
	rsNoUnguarded(t, e.fw)
}
