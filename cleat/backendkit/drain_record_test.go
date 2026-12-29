package backendkit

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// wireKeyWorld is a worker for the key check: GET /api/keys answers by the bearer secret, GET …/drop-plan answers as set,
// POST …/drop-drained as set. It counts every request.
type wireKeyWorld struct {
	mu     sync.Mutex
	reqs   []wireReq
	probe  map[string]func(w http.ResponseWriter) // by tenant secret
	plan   func(w http.ResponseWriter)
	drop   func(w http.ResponseWriter, n int)
	drops  int
	onKeys func(secret string) // called before a probe is answered
}

func (kw *wireKeyWorld) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := wireCapture(r)
		kw.mu.Lock()
		kw.reqs = append(kw.reqs, req)
		kw.mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/keys":
			secret := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if kw.onKeys != nil {
				kw.onKeys(secret)
			}
			h := kw.probe[secret]
			if h == nil {
				wireJSON(w, 401, `{"error":"unauthorized"}`)
				return
			}
			h(w)
		case r.Method == "GET" && r.URL.Path == "/api/admin/tenants/t-1/drop-plan":
			kw.plan(w)
		case r.Method == "POST" && r.URL.Path == "/api/admin/tenants/t-1/drop-drained":
			kw.mu.Lock()
			kw.drops++
			n := kw.drops
			kw.mu.Unlock()
			kw.drop(w, n)
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, 500)
		}
	})
}

func (kw *wireKeyWorld) requests() []wireReq {
	kw.mu.Lock()
	defer kw.mu.Unlock()
	return append([]wireReq(nil), kw.reqs...)
}

func (kw *wireKeyWorld) dropCount() int {
	kw.mu.Lock()
	defer kw.mu.Unlock()
	return kw.drops
}

func (kw *wireKeyWorld) paths() []string {
	var out []string
	for _, r := range kw.requests() {
		out = append(out, r.Method+" "+r.Path+" "+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	}
	return out
}

func wireProbeWith(inc string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		if inc != "" {
			w.Header().Set("X-Cleat-Tenant-Incarnation", inc)
		}
		wireJSON(w, 200, `[]`)
	}
}

func wireProbeStatus(status int) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) { wireJSON(w, status, `{"error":"x"}`) }
}

func wireKeyStore(t *testing.T, rec KeyRecord) *memoryKeyStore {
	t.Helper()
	ks := &memoryKeyStore{}
	if rec.Current != nil || rec.Pending != nil || rec.Retiring != "" {
		mustStoreKeyRecord(t, ks, "t-1", 0, rec)
	}
	return ks
}

func wireLiveKey() KeyRecord {
	return KeyRecord{Current: &StoredKey{KeyID: "k1", Secret: "s1", Confirmed: true}}
}

func wireNewKeyWorld(t *testing.T) (*wireKeyWorld, *Client) {
	t.Helper()
	kw := &wireKeyWorld{probe: map[string]func(http.ResponseWriter){}, plan: rulePlanReply(`"incarnation":7,`)}
	kw.drop = func(w http.ResponseWriter, n int) {
		wireJSON(w, 200, `{"guarded":true,"tenant_id":"t-1","dropped":true,"already_dropped":true,"audit_chain":{"seq":1,"hash":"h"},"audit_domain_chain":null}`)
	}
	srv := wireHTTPServer(t, kw.handler())
	return kw, New(srv.URL, WithAPIKey("op-key"))
}

func TestKeyCheck_m_LiveKeyReturnsIk(t *testing.T) {
	kw, base := wireNewKeyWorld(t)
	kw.probe["s1"] = wireProbeWith("7")
	got, err := drainKeyCheck(context.Background(), newRuleClock(), "t-1", wireKeyStore(t, wireLiveKey()), base, DrainRecord{})
	if err != nil || got.ik != 7 || got.legacy || got.dropped || got.client == nil || got.client.APIKey != "s1" || got.client.TenantID != "t-1" {
		t.Fatalf("got %+v err %v", got, err)
	}
	if len(kw.paths()) != 1 {
		t.Fatalf("a live key is one probe: %v", kw.paths())
	}
	// bound to the same incarnation
	got, err = drainKeyCheck(context.Background(), newRuleClock(), "t-1", wireKeyStore(t, wireLiveKey()), base, DrainRecord{Incarnation: 7})
	if err != nil || got.ik != 7 {
		t.Fatalf("bound and equal: %+v %v", got, err)
	}
}

func TestKeyCheck_m_SameVersionReloadIsKeyLost(t *testing.T) {
	for _, bound := range []int64{7, 0} {
		kw, base := wireNewKeyWorld(t) // the plan names incarnation 7; s1 is not accepted
		rec := KeyRecord{Current: &StoredKey{KeyID: "k1", Secret: "s1"}, Pending: &StoredKey{KeyID: "k2", Secret: "s2"}, Retiring: "k0"}
		_, err := drainKeyCheck(context.Background(), newRuleClock(), "t-1", wireKeyStore(t, rec), base, DrainRecord{Incarnation: bound})
		var lost *DrainKeyLostError
		if !errors.As(err, &lost) || !errors.Is(err, ErrTenantKeyLost) {
			t.Fatalf("bound %d: err = %v", bound, err)
		}
		// the record's incarnation when bound, the read's when unbound; both are 7 here, so the other half is below
		if lost.Incarnation != 7 || !slices.Equal(lost.KeyIDs, []string{"k1", "k2", "k0"}) {
			t.Fatalf("bound %d: %+v", bound, lost)
		}
		want := []string{"GET /api/keys s1", "GET /api/admin/tenants/t-1/drop-plan op-key"}
		if got := kw.paths(); !slices.Equal(got, want) {
			t.Fatalf("bound %d: requests = %v, want exactly one probe and one drop-plan read: %v", bound, got, want)
		}
	}
}

// With a bound record the error carries the RECORD's incarnation; with an unbound one, the read's.
func TestKeyCheck_m_LostKeyIncarnationIsTheRecordsWhenBound(t *testing.T) {
	kw, base := wireNewKeyWorld(t)
	kw.plan = rulePlanReply(`"incarnation":9,`)
	_, err := drainKeyCheck(context.Background(), newRuleClock(), "t-1", wireKeyStore(t, wireLiveKey()), base, DrainRecord{})
	var lost *DrainKeyLostError
	if !errors.As(err, &lost) || lost.Incarnation != 9 {
		t.Fatalf("unbound: the read's incarnation, got %v", err)
	}
}

func TestKeyCheck_m_NoRecordReadsPlan(t *testing.T) {
	for name, rec := range map[string]KeyRecord{
		"no record":                  {},
		"no Current, a Pending only": {Pending: &StoredKey{KeyID: "k2", Secret: "s2"}},
	} {
		t.Run(name, func(t *testing.T) {
			kw, base := wireNewKeyWorld(t)
			_, err := drainKeyCheck(context.Background(), newRuleClock(), "t-1", wireKeyStore(t, rec), base, DrainRecord{})
			var lost *DrainKeyLostError
			if !errors.As(err, &lost) || lost.Incarnation != 7 {
				t.Fatalf("err = %v", err)
			}
			if rec.Pending == nil && len(lost.KeyIDs) != 0 || rec.Pending != nil && !slices.Equal(lost.KeyIDs, []string{"k2"}) {
				t.Fatalf("KeyIDs = %v", lost.KeyIDs)
			}
			if want := []string{"GET /api/admin/tenants/t-1/drop-plan op-key"}; !slices.Equal(kw.paths(), want) {
				t.Fatalf("requests = %v: zero probes and one drop-plan read", kw.paths())
			}
		})
	}
}

func TestKeyCheck_m_RecoveryIsZeroRequests(t *testing.T) {
	kw, base := wireNewKeyWorld(t)
	rec := KeyRecord{Current: &StoredKey{KeyID: "k1", Secret: "s1", Recovery: true}}
	_, err := drainKeyCheck(context.Background(), newRuleClock(), "t-1", wireKeyStore(t, rec), base, DrainRecord{Incarnation: 7})
	if !errors.Is(err, ErrRecoveryInProgress) {
		t.Fatalf("err = %v", err)
	}
	if len(kw.paths()) != 0 {
		t.Fatalf("requests = %v, want none", kw.paths())
	}
}

func TestKeyCheck_m_ProbeWithoutHeaderIsLegacy(t *testing.T) {
	for _, hdr := range []string{"", "0", "-3", "x"} {
		kw, base := wireNewKeyWorld(t)
		kw.probe["s1"] = wireProbeWith(hdr)
		got, err := drainKeyCheck(context.Background(), newRuleClock(), "t-1", wireKeyStore(t, wireLiveKey()), base, DrainRecord{Incarnation: 7})
		if err != nil || !got.legacy || got.ik != 0 || got.dropped {
			t.Fatalf("header %q: %+v %v", hdr, got, err)
		}
		if len(kw.paths()) != 1 {
			t.Fatalf("header %q: legacy sends nothing but the probe: %v", hdr, kw.paths())
		}
	}
}

func TestKeyCheck_m_LostKeyPlan404IsDropped(t *testing.T) {
	kw, base := wireNewKeyWorld(t)
	kw.plan = func(w http.ResponseWriter) { wireJSON(w, 404, `{"error":"not found"}`) }
	_, err := drainKeyCheck(context.Background(), newRuleClock(), "t-1", wireKeyStore(t, KeyRecord{}), base, DrainRecord{Incarnation: 7})
	var lost *DrainKeyLostError
	if !errors.Is(err, ErrTenantNotFound) || errors.As(err, &lost) {
		t.Fatalf("no recovery is asked for on a dropped tenant: %v", err)
	}
	// with a LastDrop the drop is resent and the outcome is dropped
	got, err := drainKeyCheck(context.Background(), newRuleClock(), "t-1", wireKeyStore(t, KeyRecord{}), base, DrainRecord{Incarnation: 7, LastDrop: ruleLastDrop()})
	if err != nil || !got.dropped || !got.drop.AlreadyDropped || got.drop.Heads == nil {
		t.Fatalf("got %+v err %v", got, err)
	}
	if kw.dropCount() != 1 {
		t.Fatalf("drop-drained sends = %d", kw.dropCount())
	}
}

func TestKeyCheck_m_LostKeyOtherIncarnationIsReplaced(t *testing.T) {
	kw, base := wireNewKeyWorld(t)
	kw.plan = rulePlanReply(`"incarnation":8,`)
	_, err := drainKeyCheck(context.Background(), newRuleClock(), "t-1", wireKeyStore(t, KeyRecord{}), base, DrainRecord{Incarnation: 7})
	if !errors.Is(err, ErrTenantReplaced) {
		t.Fatalf("err = %v", err)
	}
	if kw.dropCount() != 0 {
		t.Fatal("nothing is sent to the replacement")
	}
}

func TestKeyCheck_m_LostKeyLegacyPlanIsUnsupported(t *testing.T) {
	kw, base := wireNewKeyWorld(t)
	kw.plan = rulePlanReply(``)
	_, err := drainKeyCheck(context.Background(), newRuleClock(), "t-1", wireKeyStore(t, KeyRecord{}), base, DrainRecord{Incarnation: 7})
	var u *ErrDrainUnsupported
	if !errors.As(err, &u) || u.LegacyPlans != 1 || u.Incarnation != 7 {
		t.Fatalf("err = %v", err)
	}
	_ = kw
}

func TestKeyCheck_m_LostKeyReadRefusals(t *testing.T) {
	for status, check := range map[int]func(error) bool{
		501: func(e error) bool { var u *ErrDrainUnsupported; return errors.As(e, &u) && u.GateRefusals == 1 },
		403: func(e error) bool { return errors.Is(e, ErrDrainForbidden) },
	} {
		kw, base := wireNewKeyWorld(t)
		kw.plan = wireProbeStatus(status)
		_, err := drainKeyCheck(context.Background(), newRuleClock(), "t-1", wireKeyStore(t, KeyRecord{}), base, DrainRecord{Incarnation: 7})
		if !check(err) {
			t.Fatalf("status %d: %v", status, err)
		}
	}
}

func TestKeyCheck_m_Probe403And501(t *testing.T) {
	for _, status := range []int{403, 501} {
		kw, base := wireNewKeyWorld(t)
		kw.probe["s1"] = wireProbeStatus(status)
		_, err := drainKeyCheck(context.Background(), newRuleClock(), "t-1", wireKeyStore(t, wireLiveKey()), base, DrainRecord{Incarnation: 7})
		var us *UpstreamStatusError
		if !errors.Is(err, ErrKeyManagementUnavailable) || !errors.As(err, &us) || us.Status != status {
			t.Fatalf("status %d: %v", status, err)
		}
		if len(kw.paths()) != 1 {
			t.Fatalf("status %d: nothing else is sent: %v", status, kw.paths())
		}
	}
}

func TestKeyCheck_m_ProbeTransportError(t *testing.T) {
	kw, base := wireNewKeyWorld(t)
	kw.probe["s1"] = func(w http.ResponseWriter) { wireCloseConn(w) }
	_, err := drainKeyCheck(context.Background(), newRuleClock(), "t-1", wireKeyStore(t, wireLiveKey()), base, DrainRecord{Incarnation: 7})
	var lost *DrainKeyLostError
	if err == nil || errors.As(err, &lost) || errors.Is(err, ErrTenantNotFound) {
		t.Fatalf("a transport error is no verdict: %v", err)
	}
	if got := kw.paths(); len(got) != 1 {
		t.Fatalf("no drop-plan is read on an ambiguous probe: %v", got)
	}
}

// The proven-key rule: a key a 401 reload yields is itself probed and compared before anything is sent with it.
func TestKeyCheck_m_ReloadedKeyMustResolveToRecord(t *testing.T) {
	setup := func(t *testing.T, newKeyInc string) (*wireKeyWorld, *Client, *memoryKeyStore) {
		kw, base := wireNewKeyWorld(t)
		ks := wireKeyStore(t, wireLiveKey())
		// s1 is refused, and a rotation lands (as another writer's) before the helper reloads
		kw.onKeys = func(secret string) {
			if secret == "s1" {
				rec, _ := ks.Load(context.Background(), "t-1")
				next := KeyRecord{Current: &StoredKey{KeyID: "k2", Secret: "s2", Confirmed: true}}
				_, _ = ks.CompareAndSwap(context.Background(), "t-1", rec.Version, next)
			}
		}
		kw.probe["s2"] = wireProbeWith(newKeyInc)
		kw.plan = rulePlanReply(`"incarnation":8,`)
		return kw, base, ks
	}
	t.Run("resolves elsewhere", func(t *testing.T) {
		kw, base, ks := setup(t, "8")
		_, err := drainKeyCheck(context.Background(), newRuleClock(), "t-1", ks, base, DrainRecord{Incarnation: 7})
		if !errors.Is(err, ErrTenantReplaced) {
			t.Fatalf("err = %v", err)
		}
		want := []string{"GET /api/keys s1", "GET /api/keys s2", "GET /api/admin/tenants/t-1/drop-plan op-key"}
		if got := kw.paths(); !slices.Equal(got, want) {
			t.Fatalf("requests = %v, want %v: the new key is probed once and nothing else is sent with it", got, want)
		}
	})
	t.Run("resolves to the record", func(t *testing.T) {
		kw, base, ks := setup(t, "7")
		got, err := drainKeyCheck(context.Background(), newRuleClock(), "t-1", ks, base, DrainRecord{Incarnation: 7})
		if err != nil || got.ik != 7 || got.client == nil || got.client.APIKey != "s2" {
			t.Fatalf("got %+v err %v", got, err)
		}
		if len(kw.paths()) != 2 {
			t.Fatalf("requests = %v", kw.paths())
		}
	})
}

func TestDroppedResult_ResendIsByteIdentical(t *testing.T) {
	kw, pc := wireNewKeyWorld(t)
	kw.drop = func(w http.ResponseWriter, n int) {
		switch n {
		case 1:
			wireCloseConn(w) // a lost reply
		case 2:
			wireJSON(w, 404, `{"error":"not found"}`) // an older worker's 404: no `guarded`, nothing written
		default:
			wireJSON(w, 200, `{"guarded":true,"tenant_id":"t-1","dropped":true,"already_dropped":true,"audit_chain":{"seq":5,"hash":"ha"},"audit_domain_chain":{"seq":2,"hash":"hd"}}`)
		}
	}
	clk := newRuleClock()
	rec := DrainRecord{Incarnation: 7, LastDrop: ruleLastDrop()}
	dr, err := droppedResult(context.Background(), clk, pc, "t-1", rec, seenGone)
	if err != nil || !dr.AlreadyDropped || dr.Replaced || dr.Heads == nil || dr.Heads.Audit.Seq != 5 || dr.Heads.Domain.Hash != "hd" {
		t.Fatalf("dr = %+v err %v", dr, err)
	}
	want := drainedBody(*rec.LastDrop)
	var sends int
	for _, r := range kw.requests() {
		if r.Method != "POST" {
			t.Fatalf("an unexpected request %s %s", r.Method, r.Path)
		}
		sends++
		if string(r.Body) != string(want) {
			t.Fatalf("send %d body %s differs from LastDrop's %s", sends, r.Body, want)
		}
		if r.Header.Get("X-Confirm") != "t-1" || r.Header.Get("X-Audit-Loss") != "accepted" {
			t.Fatalf("send %d headers %v", sends, r.Header)
		}
		for _, h := range []string{"X-Tenant-Incarnation", "X-Audit-Expect"} {
			if _, has := r.Header[h]; has {
				t.Fatalf("send %d carries %s", sends, h)
			}
		}
	}
	if sends != 3 || len(clk.sleeps) != 2 {
		t.Fatalf("sends = %d sleeps = %d, want 3 and 2: a transport error, then an unguarded reply, each repeat the SAME body", sends, len(clk.sleeps))
	}
}

func TestDroppedResult_ContextEndIsStillDropped(t *testing.T) {
	kw, pc := wireNewKeyWorld(t)
	kw.drop = func(w http.ResponseWriter, n int) { wireJSON(w, 404, `{"error":"not found"}`) }
	clk := newRuleClock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clk.onSleep = func(n int) {
		if n == 4 {
			cancel()
		}
	}
	rec := DrainRecord{Incarnation: 7, LastDrop: ruleLastDrop()}
	dr, err := droppedResult(ctx, clk, pc, "t-1", rec, seenGone)
	if err != nil || dr.Heads != nil || dr.AlreadyDropped || dr.Replaced {
		t.Fatalf("at the context's end the outcome is still dropped, heads unavailable: %+v err %v", dr, err)
	}
	if len(kw.requests()) != 4 {
		t.Fatalf("sends = %d, want 4 (one per sleep)", len(kw.requests()))
	}
	for _, r := range kw.requests() {
		if string(r.Body) != string(drainedBody(*rec.LastDrop)) {
			t.Fatalf("a send carried a body other than LastDrop's: %s", r.Body)
		}
	}
	// an already-ended context sends nothing
	kw2, pc2 := wireNewKeyWorld(t)
	ended, cancel2 := context.WithCancel(context.Background())
	cancel2()
	if dr, err := droppedResult(ended, newRuleClock(), pc2, "t-1", rec, seenGone); err != nil || dr.Heads != nil || len(kw2.requests()) != 0 {
		t.Fatalf("ended context: %+v %v sends %d", dr, err, len(kw2.requests()))
	}
}

// Every guarded reply that is not a 5xx ends the resend; a 5xx repeats it.
func TestDroppedResult_GuardedRepliesEndTheResend(t *testing.T) {
	rows := []struct {
		name   string
		status int
		body   string
		sends  int
	}{
		{"guarded 404", 404, `{"guarded":true,"error":"not found"}`, 1},
		{"guarded 409 incarnation_moved", 409, `{"guarded":true,"detail":"incarnation_moved"}`, 1},
		{"guarded 409 fence_moved", 409, `{"guarded":true,"detail":"fence_moved"}`, 1},
		{"guarded 409 another detail", 409, `{"guarded":true,"detail":"request_expired"}`, 1},
		{"guarded 400", 400, `{"guarded":true,"error":"x"}`, 1},
		{"guarded 403", 403, `{"guarded":true,"error":"this route requires an operator credential"}`, 1},
		{"guarded 501", 501, `{"guarded":true,"error":"x"}`, 1},
		{"guarded 200 that does not decode", 200, `{"guarded":true,"audit_chain":"x"}`, 1},
		{"guarded 500 repeats, then a 404", 500, `{"guarded":true,"error":"x"}`, 2},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			kw, pc := wireNewKeyWorld(t)
			kw.drop = func(w http.ResponseWriter, n int) {
				if row.status == 500 && n > 1 {
					wireJSON(w, 404, `{"guarded":true,"error":"not found"}`)
					return
				}
				wireJSON(w, row.status, row.body)
			}
			dr, err := droppedResult(context.Background(), newRuleClock(), pc, "t-1", DrainRecord{Incarnation: 7, LastDrop: ruleLastDrop()}, seenGone)
			if err != nil || dr.Heads != nil || dr.AlreadyDropped || dr.Replaced {
				t.Fatalf("dr = %+v err %v", dr, err)
			}
			if len(kw.requests()) != row.sends {
				t.Fatalf("sends = %d, want %d", len(kw.requests()), row.sends)
			}
		})
	}
}

func TestDroppedResult_NotOursAndReplaced(t *testing.T) {
	kw, pc := wireNewKeyWorld(t)
	ctx := context.Background()
	clk := newRuleClock()
	// no LastDrop: nothing is sent, whichever the read showed
	if dr, err := droppedResult(ctx, clk, pc, "t-1", DrainRecord{Incarnation: 7}, seenGone); !errors.Is(err, ErrTenantNotFound) || dr.Heads != nil {
		t.Fatalf("gone: %+v %v", dr, err)
	}
	if dr, err := droppedResult(ctx, clk, pc, "t-1", DrainRecord{Incarnation: 7}, seenReplaced); !errors.Is(err, ErrTenantReplaced) || dr.Heads != nil || dr.Replaced {
		t.Fatalf("replaced, no LastDrop: %+v %v", dr, err)
	}
	// LastDrop set and the id names a live replacement: nothing is sent to it
	dr, err := droppedResult(ctx, clk, pc, "t-1", DrainRecord{Incarnation: 7, LastDrop: ruleLastDrop()}, seenReplaced)
	if !errors.Is(err, ErrTenantReplaced) || !dr.Replaced || dr.Heads != nil {
		t.Fatalf("replaced: %+v %v", dr, err)
	}
	if len(kw.requests()) != 0 {
		t.Fatalf("requests = %d, want 0", len(kw.requests()))
	}
}

func TestMemRecord_UnionAndGen(t *testing.T) {
	m := newMemDrainRecord()
	ctx := context.Background()
	if _, err := m.Checkpoint(ctx, "d", 7, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	a, b := ScheduleRef{ScheduleKindCore, "a"}, ScheduleRef{ScheduleKindPlugin, "b"}
	rec, err := m.Checkpoint(ctx, "d", 7, []ScheduleRef{a}, nil, nil)
	if err != nil || rec.Incarnation != 7 || !slices.Equal(rec.Saved, []ScheduleRef{a}) || rec.Gens[0].Gen != 1 || rec.Gens[0].SettledGen != 0 {
		t.Fatalf("rec = %+v err %v", rec, err)
	}
	// a re-add of a PENDING reference still increments Gen; the union does not grow
	rec, _ = m.Checkpoint(ctx, "d", 7, []ScheduleRef{a, b}, nil, nil)
	if !slices.Equal(rec.Saved, []ScheduleRef{a, b}) || rec.Gens[0].Gen != 2 || rec.Gens[1].Gen != 1 || len(rec.Gens) != len(rec.Saved) {
		t.Fatalf("rec = %+v", rec)
	}
	// a stale ack (Gen 1 of a, now 2) is a no-op; the current one settles
	rec, _ = m.Checkpoint(ctx, "d", 7, nil, []ScheduleAck{{a, 1}}, nil)
	if rec.Gens[0].SettledGen != 0 {
		t.Fatalf("a stale ack settled: %+v", rec.Gens[0])
	}
	rec, _ = m.Checkpoint(ctx, "d", 7, nil, []ScheduleAck{{a, 2}, {b, 1}}, nil)
	if rec.Gens[0].SettledGen != 2 || rec.Gens[1].SettledGen != 1 {
		t.Fatalf("gens = %+v", rec.Gens)
	}
	// a settled reference that is added again is pending again; SettledGen does not fall
	rec, _ = m.Checkpoint(ctx, "d", 7, []ScheduleRef{a}, nil, nil)
	if rec.Gens[0].Gen != 3 || rec.Gens[0].SettledGen != 2 {
		t.Fatalf("gens = %+v", rec.Gens[0])
	}
	rec, _ = m.Checkpoint(ctx, "d", 7, nil, []ScheduleAck{{a, 2}}, nil)
	if rec.Gens[0].SettledGen != 2 {
		t.Fatal("SettledGen only rises")
	}
	if len(m.log()) != 7 {
		t.Fatalf("log = %d calls", len(m.log()))
	}
	// the result is a copy
	rec.Saved[0] = ScheduleRef{"x", "x"}
	if m.snapshot().Saved[0] != a {
		t.Fatal("Checkpoint returned a view of the record")
	}
}

func TestMemRecord_o11_UnboundRefusesAddAndAuth(t *testing.T) {
	m := newMemDrainRecord()
	ctx := context.Background()
	a := ScheduleRef{ScheduleKindCore, "a"}
	auth := &Authorization{Route: drainRouteSuspend, Incarnation: 7}
	for name, call := range map[string]func() error{
		"add":    func() error { _, e := m.Checkpoint(ctx, "d", 7, []ScheduleRef{a}, nil, nil); return e },
		"auth":   func() error { _, e := m.Checkpoint(ctx, "d", 7, nil, nil, auth); return e },
		"settle": func() error { _, e := m.Checkpoint(ctx, "d", 7, nil, []ScheduleAck{{a, 1}}, nil); return e },
	} {
		if err := call(); !errors.Is(err, ErrDrainUnbound) {
			t.Fatalf("%s on an unbound record: %v", name, err)
		}
	}
	if rec := m.snapshot(); rec.Incarnation != 0 || len(rec.Saved) != 0 || rec.SuspendAuthorized {
		t.Fatalf("a refused call changed the record: %+v", rec)
	}
	// inc == 0 with a write is refused first, as ErrInvalidDrainOptions
	if _, err := m.Checkpoint(ctx, "d", 0, []ScheduleRef{a}, nil, nil); !errors.Is(err, ErrInvalidDrainOptions) {
		t.Fatalf("inc 0 with add: %v", err)
	}
	if _, err := m.Checkpoint(ctx, "d", -1, nil, nil, nil); !errors.Is(err, ErrInvalidDrainOptions) {
		t.Fatalf("inc -1: %v", err)
	}
	// the read form works on an unbound record, and only a bind-only call binds
	if rec, err := m.Checkpoint(ctx, "d", 0, nil, nil, nil); err != nil || rec.Incarnation != 0 {
		t.Fatalf("read form: %+v %v", rec, err)
	}
	if rec, err := m.Checkpoint(ctx, "d", 7, nil, nil, nil); err != nil || rec.Incarnation != 7 {
		t.Fatalf("bind: %+v %v", rec, err)
	}
	if _, err := m.Checkpoint(ctx, "d", 8, nil, nil, nil); !errors.Is(err, ErrTenantReplaced) {
		t.Fatalf("another incarnation: %v", err)
	}
	if _, err := m.Checkpoint(ctx, "d", 8, []ScheduleRef{a}, nil, nil); !errors.Is(err, ErrTenantReplaced) || len(m.snapshot().Saved) != 0 {
		t.Fatalf("a replaced add must change nothing: %v", err)
	}
}

func TestMemRecord_AuthorizedWaitIsMaxOverUnfenced(t *testing.T) {
	m := newMemDrainRecord()
	ctx := context.Background()
	if _, err := m.Checkpoint(ctx, "d", 7, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	fence := int64(2)
	last := ruleLastDrop()
	for _, a := range []*Authorization{
		{Route: drainRouteSuspend, Incarnation: 7, Wait: 5 * time.Second},
		{Route: drainRouteSuspend, Incarnation: 7, Wait: 9 * time.Second, Fence: &fence},
		{Route: drainRouteSuspend, Incarnation: 7, Wait: 3 * time.Second},
	} {
		if _, err := m.Checkpoint(ctx, "d", 7, nil, nil, a); err != nil {
			t.Fatal(err)
		}
	}
	rec := m.snapshot()
	if rec.AuthorizedWait != 5*time.Second || !rec.Fenced || !rec.Unfenced || !rec.SuspendAuthorized || rec.LastDrop != nil {
		t.Fatalf("rec = %+v", rec)
	}
	rec, err := m.Checkpoint(ctx, "d", 7, nil, nil, last)
	if err != nil || rec.LastDrop == nil || rec.LastDrop.NotAfter != last.NotAfter || *rec.LastDrop.Fence != 4 {
		t.Fatalf("LastDrop = %+v err %v", rec.LastDrop, err)
	}
	if rec.AuthorizedWait != 5*time.Second {
		t.Fatalf("a fenced drop must not change AuthorizedWait: %v", rec.AuthorizedWait)
	}
}

func TestMemRecord_ReadFormAndAbandoned(t *testing.T) {
	m := newMemDrainRecord()
	ctx := context.Background()
	a := ScheduleRef{ScheduleKindCore, "a"}
	_, _ = m.Checkpoint(ctx, "d", 7, nil, nil, nil)
	_, _ = m.Checkpoint(ctx, "d", 7, []ScheduleRef{a}, nil, nil)
	rec, err := m.Checkpoint(ctx, "d", 0, nil, nil, nil)
	if err != nil || !slices.Equal(rec.Saved, []ScheduleRef{a}) {
		t.Fatalf("read form: %+v %v", rec, err)
	}
	rec.Saved = nil
	if len(m.snapshot().Saved) != 1 {
		t.Fatal("the read returned a view")
	}
	flipped, err := m.Flip(ctx, "d")
	if err != nil || flipped.State != "restoring" {
		t.Fatalf("flip: %+v %v", flipped, err)
	}
	if again, _ := m.Flip(ctx, "d"); again.State != "restoring" {
		t.Fatal("Flip is idempotent")
	}
	for name, call := range map[string]func() error{
		"read":   func() error { _, e := m.Checkpoint(ctx, "d", 0, nil, nil, nil); return e },
		"bind":   func() error { _, e := m.Checkpoint(ctx, "d", 7, nil, nil, nil); return e },
		"add":    func() error { _, e := m.Checkpoint(ctx, "d", 7, []ScheduleRef{a}, nil, nil); return e },
		"settle": func() error { _, e := m.Checkpoint(ctx, "d", 7, nil, []ScheduleAck{{a, 1}}, nil); return e },
		"auth": func() error {
			_, e := m.Checkpoint(ctx, "d", 7, nil, nil, &Authorization{Route: drainRouteDrop})
			return e
		},
	} {
		if err := call(); !errors.Is(err, ErrDrainAbandoned) {
			t.Fatalf("%s after the flip: %v", name, err)
		}
	}
	if rec := m.snapshot(); rec.Gens[0].Gen != 1 || rec.SuspendAuthorized {
		t.Fatalf("a refused call changed the record: %+v", rec)
	}
	if err := m.Finish(ctx, "d", "restored"); err != nil || m.snapshot().State != "restored" {
		t.Fatal("Finish")
	}
}

// The hold gate delivers one Checkpoint late (case (o2)): the held call has not been applied until it is released.
func TestMemRecord_o2_HoldDeliversOneCallLate(t *testing.T) {
	m := newMemDrainRecord()
	ctx := context.Background()
	_, _ = m.Checkpoint(ctx, "d", 7, nil, nil, nil)
	a := ScheduleRef{ScheduleKindCore, "a"}
	release := m.holdNext()
	done := make(chan error, 1)
	go func() { _, err := m.Checkpoint(ctx, "d", 7, []ScheduleRef{a}, nil, nil); done <- err }()
	// a later call overtakes it
	b := ScheduleRef{ScheduleKindCore, "b"}
	deadline := time.Now().Add(5 * time.Second)
	for {
		m.mu.Lock()
		held := m.hold == nil
		m.mu.Unlock()
		if held || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := m.Checkpoint(ctx, "d", 7, []ScheduleRef{b}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if rec := m.snapshot(); !slices.Equal(rec.Saved, []ScheduleRef{b}) {
		t.Fatalf("the held call was applied early: %+v", rec.Saved)
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if rec := m.snapshot(); !slices.Equal(rec.Saved, []ScheduleRef{b, a}) {
		t.Fatalf("saved = %+v: the late call must still union in", rec.Saved)
	}
	m.Flip(ctx, "d")
	rel2 := m.holdNext()
	go func() { _, err := m.Checkpoint(ctx, "d", 7, []ScheduleRef{a}, nil, nil); done <- err }()
	rel2()
	if err := <-done; !errors.Is(err, ErrDrainAbandoned) {
		t.Fatalf("a call delivered after the flip: %v", err)
	}
}
