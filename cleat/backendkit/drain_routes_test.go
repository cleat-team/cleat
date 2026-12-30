package backendkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// wireReq is one request an httptest worker received.
type wireReq struct {
	Method, Path, Query string
	Header              http.Header
	Body                []byte
}

func wireCapture(r *http.Request) wireReq {
	b, _ := io.ReadAll(r.Body)
	return wireReq{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Header: r.Header.Clone(), Body: b}
}

// wireCloseConn drops the connection without a reply: a transport error for the client.
func wireCloseConn(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		conn.Close()
	}
}

// wireServer records every request and answers through handle.
type wireServer struct {
	mu     sync.Mutex
	reqs   []wireReq
	handle func(w http.ResponseWriter, r wireReq, n int)
	srv    *httptest.Server
}

func newWireServer(t *testing.T, handle func(w http.ResponseWriter, r wireReq, n int)) (*wireServer, *Client) {
	t.Helper()
	ws := &wireServer{handle: handle}
	ws.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := wireCapture(r)
		ws.mu.Lock()
		ws.reqs = append(ws.reqs, req)
		n := len(ws.reqs)
		ws.mu.Unlock()
		ws.handle(w, req, n)
	}))
	t.Cleanup(ws.srv.Close)
	return ws, New(ws.srv.URL, WithAPIKey("op-key"))
}

func (ws *wireServer) requests() []wireReq {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return append([]wireReq(nil), ws.reqs...)
}

func wireHTTPServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func wireJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func wireAuth(fence *int64) Authorization {
	return Authorization{Route: drainRouteSuspend, NotAfter: time.Date(2026, 12, 1, 10, 2, 0, 0, time.UTC), Fence: fence, Incarnation: 3, Wait: time.Minute}
}

func TestDrainWire_CancelGuardedBodyAndPath(t *testing.T) {
	ws, c := newWireServer(t, func(w http.ResponseWriter, r wireReq, n int) {
		wireJSON(w, 200, `{"guarded":true,"status":"cancelled"}`)
	})
	reply, err := c.CancelGuarded(context.Background(), "wf-1", CancelGuardedOptions{Preemptive: true, Incarnation: 7})
	if err != nil || !reply.Guarded || reply.Status != 200 {
		t.Fatalf("reply = %+v err = %v", reply, err)
	}
	reqs := ws.requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d", len(reqs))
	}
	r := reqs[0]
	if r.Method != "POST" || r.Path != "/api/workflows/wf-1/cancel-guarded" {
		t.Fatalf("sent %s %s: never the unguarded /cancel", r.Method, r.Path)
	}
	if string(r.Body) != `{"preemptive":true,"incarnation":7}` {
		t.Fatalf("body = %s", r.Body)
	}
	if r.Header.Get("Authorization") != "Bearer op-key" {
		t.Fatalf("the API key did not ride the request: %q", r.Header.Get("Authorization"))
	}
	// a non-positive incarnation sends nothing
	if _, err := c.CancelGuarded(context.Background(), "wf-1", CancelGuardedOptions{Incarnation: 0}); !errors.Is(err, ErrInvalidDrainOptions) {
		t.Fatalf("incarnation 0: %v", err)
	}
	if len(ws.requests()) != 1 {
		t.Fatal("a refused call sent a request")
	}
}

func TestDrainWire_DrainedBodyOmitsNilFence(t *testing.T) {
	ws, c := newWireServer(t, func(w http.ResponseWriter, r wireReq, n int) {
		wireJSON(w, 200, `{"guarded":true,"tenant_id":"t-1","suspended":true,"fence":5,"incarnation":3}`)
	})
	p := NewProvisioner(c)

	reply, err := p.SuspendTenantDrained(context.Background(), "t-1", wireAuth(nil))
	if err != nil || !reply.Guarded || !reply.Suspended || reply.Fence == nil || *reply.Fence != 5 || reply.Incarnation == nil || *reply.Incarnation != 3 {
		t.Fatalf("reply = %+v err = %v", reply, err)
	}
	fence := int64(9)
	zero := int64(0)
	local := wireAuth(&fence)
	local.NotAfter = time.Date(2026, 12, 1, 5, 2, 3, 123456789, time.FixedZone("x", -5*3600))
	if _, err := p.SuspendTenantDrained(context.Background(), "t-1", local); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SuspendTenantDrained(context.Background(), "t-1", wireAuth(&zero)); err != nil {
		t.Fatal(err)
	}
	reqs := ws.requests()
	if reqs[0].Method != "POST" || reqs[0].Path != "/api/admin/tenants/t-1/suspend-drained" {
		t.Fatalf("sent %s %s", reqs[0].Method, reqs[0].Path)
	}
	want := []string{
		`{"not_after":"2026-12-01T10:02:00Z","incarnation":3}`,                     // fence omitted when nil
		`{"not_after":"2026-12-01T10:02:03.123456789Z","fence":9,"incarnation":3}`, // UTC, nanoseconds
		`{"not_after":"2026-12-01T10:02:00Z","fence":0,"incarnation":3}`,           // a zero fence is sent
	}
	for i, w := range want {
		if string(reqs[i].Body) != w {
			t.Errorf("body %d = %s, want %s", i, reqs[i].Body, w)
		}
	}
	var m map[string]any
	_ = json.Unmarshal(reqs[0].Body, &m)
	if _, has := m["fence"]; has {
		t.Fatal("fence must be absent when nil")
	}
}

func TestDrainWire_DropDrainedHeaders(t *testing.T) {
	ws, c := newWireServer(t, func(w http.ResponseWriter, r wireReq, n int) {
		body := `{"guarded":true,"tenant_id":"t-1","dropped":true,"already_dropped":false,"audit_chain":{"seq":5,"hash":"ha"},"audit_domain_chain":null}`
		if n == 2 {
			body = `{"guarded":true,"tenant_id":"t-1","dropped":true,"already_dropped":true,"audit_chain":null,"audit_domain_chain":{"seq":2,"hash":"hd"}}`
		}
		wireJSON(w, 200, body)
	})
	a := wireAuth(nil)
	a.Route = drainRouteDrop
	reply, err := sendDropDrained(context.Background(), c, "t-1", a)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Heads == nil || reply.Heads.Audit == nil || reply.Heads.Audit.Seq != 5 || reply.Heads.Domain != nil || reply.Reply.AlreadyDropped {
		t.Fatalf("heads = %+v reply = %+v", reply.Heads, reply.Reply)
	}
	reply, err = sendDropDrained(context.Background(), c, "t-1", a)
	if err != nil || reply.Heads == nil || reply.Heads.Audit != nil || reply.Heads.Domain == nil || reply.Heads.Domain.Hash != "hd" || !reply.Reply.AlreadyDropped {
		t.Fatalf("each head is independently nullable: %+v err %v", reply, err)
	}
	for i, r := range ws.requests() {
		if r.Method != "POST" || r.Path != "/api/admin/tenants/t-1/drop-drained" {
			t.Fatalf("send %d: %s %s (never the plain DELETE)", i, r.Method, r.Path)
		}
		if r.Header.Get("X-Confirm") != "t-1" || r.Header.Get("X-Audit-Loss") != "accepted" {
			t.Fatalf("send %d headers: %v", i, r.Header)
		}
		for _, h := range []string{"X-Tenant-Incarnation", "X-Audit-Expect"} {
			if _, has := r.Header[h]; has {
				t.Fatalf("send %d carries %s, which the handler answers 400 to or refuses beside X-Audit-Loss", i, h)
			}
		}
		if len(r.Header.Values("X-Audit-Loss")) != 1 || len(r.Header.Values("X-Confirm")) != 1 {
			t.Fatalf("send %d: each header exactly once: %v", i, r.Header)
		}
	}
	// a reply without `guarded` decodes no heads
	_, c2 := newWireServer(t, func(w http.ResponseWriter, r wireReq, n int) {
		wireJSON(w, 200, `{"tenant_id":"t-1","dropped":true}`)
	})
	if r, err := sendDropDrained(context.Background(), c2, "t-1", a); err != nil || r.Heads != nil || r.Guarded {
		t.Fatalf("an unguarded 200 must decode no heads: %+v err %v", r, err)
	}
}

func TestDrainWire_SetEnabledGuardedPaths(t *testing.T) {
	ws, c := newWireServer(t, func(w http.ResponseWriter, r wireReq, n int) {
		wireJSON(w, 200, `{"guarded":true,"status":"disabled"}`)
	})
	ctx := context.Background()
	if _, err := c.SetScheduleEnabledGuarded(ctx, ScheduleRef{Kind: ScheduleKindCore, ID: "nightly"}, false, 4); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SetScheduleEnabledGuarded(ctx, ScheduleRef{Kind: ScheduleKindPlugin, ID: "0b9c"}, true, 4); err != nil {
		t.Fatal(err)
	}
	reqs := ws.requests()
	if reqs[0].Method != "POST" || reqs[0].Path != "/api/schedules/nightly/set-enabled-guarded" || string(reqs[0].Body) != `{"enabled":false,"incarnation":4}` {
		t.Fatalf("core: %s %s %s", reqs[0].Method, reqs[0].Path, reqs[0].Body)
	}
	if reqs[1].Method != "POST" || reqs[1].Path != "/schedules/0b9c/set-enabled-guarded" || string(reqs[1].Body) != `{"enabled":true,"incarnation":4}` {
		t.Fatalf("plugin: %s %s %s", reqs[1].Method, reqs[1].Path, reqs[1].Body)
	}
	if _, err := c.SetScheduleEnabledGuarded(ctx, ScheduleRef{Kind: "other", ID: "x"}, false, 4); !errors.Is(err, ErrInvalidDrainOptions) {
		t.Fatalf("unknown kind: %v", err)
	}
	if _, err := c.SetScheduleEnabledGuarded(ctx, ScheduleRef{Kind: ScheduleKindCore, ID: "x"}, false, 0); !errors.Is(err, ErrInvalidDrainOptions) {
		t.Fatalf("incarnation 0: %v", err)
	}
	if len(ws.requests()) != 2 {
		t.Fatal("a refused call sent a request")
	}
}

func TestDrainWire_ReplyClassification(t *testing.T) {
	rows := []struct {
		name       string
		status     int
		body       string
		hdr        string
		wantGuard  bool
		wantDetail string
		wantErr    error
		wantKind   refusalKind
		wantKeyInc int64
	}{
		{"guarded 200", 200, `{"guarded":true,"status":"ok"}`, "", true, "", nil, refusalNone, 0},
		{"unguarded 200", 200, `{"status":"ok"}`, "", false, "", nil, refusalNone, 0},
		{"guarded moved", 409, `{"guarded":true,"detail":"incarnation_moved"}`, "5", true, "incarnation_moved", nil, refusalMoved, 5},
		{"unguarded moved", 409, `{"detail":"incarnation_moved"}`, "", false, "incarnation_moved", nil, refusalNone, 0},
		{"guarded unauthenticated", 403, `{"guarded":true,"detail":"incarnation_unauthenticated"}`, "", true, "incarnation_unauthenticated", nil, refusalUnauthenticated, 0},
		{"unguarded 403", 403, `{"error":"this operator key's scope does not allow this route"}`, "", false, "", nil, refusalNone, 0},
		{"guarded lock", 501, `{"guarded":true,"detail":"incarnation_lock_unavailable"}`, "", true, "incarnation_lock_unavailable", nil, refusalLockUnavailable, 0},
		{"unguarded lock-shaped", 501, `{"detail":"incarnation_lock_unavailable"}`, "", false, "incarnation_lock_unavailable", nil, refusalNone, 0},
		{"guarded unsettled", 409, `{"guarded":true,"detail":"unsettled_runs","unsettled":4}`, "", true, "unsettled_runs", ErrUnsettledRuns, refusalNone, 0},
		{"unguarded unsettled has no sentinel", 409, `{"detail":"unsettled_runs","unsettled":4}`, "", false, "unsettled_runs", nil, refusalNone, 0},
		{"guarded not_suspended", 409, `{"guarded":true,"detail":"not_suspended"}`, "", true, "not_suspended", ErrNotSuspended, refusalNone, 0},
		{"guarded fence_moved", 409, `{"guarded":true,"detail":"fence_moved"}`, "", true, "fence_moved", ErrFenceMoved, refusalNone, 0},
		{"guarded tenant_id_dropped", 409, `{"guarded":true,"detail":"tenant_id_dropped"}`, "", true, "tenant_id_dropped", ErrTenantIDDropped, refusalNone, 0},
		{"guarded request_expired has no sentinel", 409, `{"guarded":true,"detail":"request_expired"}`, "", true, "request_expired", nil, refusalNone, 0},
		{"guarded 404", 404, `{"guarded":true,"error":"not found"}`, "", true, "", nil, refusalNone, 0},
		{"string true is not guarded", 200, `{"guarded":"true"}`, "", false, "", nil, refusalNone, 0},
		{"number 1 is not guarded", 200, `{"guarded":1}`, "", false, "", nil, refusalNone, 0},
		{"html body", 500, `<html>boom</html>`, "", false, "", nil, refusalNone, 0},
		{"json array body", 200, `[{"guarded":true}]`, "", false, "", nil, refusalNone, 0},
		{"bad incarnation header", 200, `{"guarded":true}`, "x", true, "", nil, refusalNone, 0},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			_, c := newWireServer(t, func(w http.ResponseWriter, r wireReq, n int) {
				if row.hdr != "" {
					w.Header().Set("X-Cleat-Tenant-Incarnation", row.hdr)
				}
				wireJSON(w, row.status, row.body)
			})
			p := NewProvisioner(c)
			cancel, err1 := c.CancelGuarded(context.Background(), "wf", CancelGuardedOptions{Incarnation: 1})
			suspend, err2 := p.SuspendTenantDrained(context.Background(), "t-1", wireAuth(nil))
			sched, err3 := c.SetScheduleEnabledGuarded(context.Background(), ScheduleRef{Kind: ScheduleKindCore, ID: "n"}, false, 1)
			drop, err4 := sendDropDrained(context.Background(), c, "t-1", wireAuth(nil))
			for i, err := range []error{err1, err2, err3, err4} {
				if err != nil {
					t.Fatalf("call %d returned an error for a status: %v", i, err)
				}
			}
			for i, r := range []GuardedReply{cancel, suspend.GuardedReply, sched, drop.GuardedReply} {
				if r.Status != row.status || r.Guarded != row.wantGuard || r.Detail != row.wantDetail {
					t.Fatalf("call %d: %+v", i, r)
				}
				if r.DetailErr() != row.wantErr {
					t.Fatalf("call %d DetailErr = %v, want %v", i, r.DetailErr(), row.wantErr)
				}
				if got := guardedRefusal(r); got != row.wantKind {
					t.Fatalf("call %d refusal = %v, want %v", i, got, row.wantKind)
				}
				if (r.KeyIncarnation == nil) != (row.wantKeyInc == 0) || r.KeyIncarnation != nil && *r.KeyIncarnation != row.wantKeyInc {
					t.Fatalf("call %d KeyIncarnation = %v", i, r.KeyIncarnation)
				}
			}
			if row.wantErr == ErrUnsettledRuns && (suspend.Unsettled == nil || *suspend.Unsettled != 4) {
				t.Fatalf("unsettled count lost: %+v", suspend.Unsettled)
			}
		})
	}
}

func TestDrainWire_s1_DropPlanDecode(t *testing.T) {
	const now = `"now":"2026-12-01T10:00:00Z",`
	rows := []struct {
		name    string
		body    string
		current bool
		inc     int64
		fence   *int64
	}{
		{"incarnation absent", `{` + now + `"tenant_id":"t"}`, false, 0, nil},
		{"incarnation null", `{` + now + `"incarnation":null}`, false, 0, nil},
		{"incarnation 0", `{` + now + `"incarnation":0}`, false, 0, nil},
		{"incarnation -1", `{` + now + `"incarnation":-1}`, false, 0, nil},
		{"incarnation a string", `{` + now + `"incarnation":"x"}`, false, 0, nil},
		{"incarnation 1.0", `{` + now + `"incarnation":1.0}`, false, 0, nil},
		{"incarnation 1e3", `{` + now + `"incarnation":1e3}`, false, 0, nil},
		{"incarnation true", `{` + now + `"incarnation":true}`, false, 0, nil},
		{"no now", `{"incarnation":7}`, false, 0, nil},
		{"now null", `{"now":null,"incarnation":7}`, false, 0, nil},
		{"current", `{` + now + `"incarnation":7}`, true, 7, nil},
		{"current with fence", `{` + now + `"incarnation":7,"fence":3}`, true, 7, wirePtr64(3)},
		{"current with a zero fence", `{` + now + `"incarnation":7,"fence":0}`, true, 7, wirePtr64(0)},
		{"current with null fence", `{` + now + `"incarnation":7,"fence":null}`, true, 7, nil},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			_, c := newWireServer(t, func(w http.ResponseWriter, r wireReq, n int) { wireJSON(w, 200, row.body) })
			pl, err := readDrainPlan(context.Background(), c, "t-1")
			if err != nil {
				t.Fatal(err)
			}
			if pl.Status != 200 || pl.Current != row.current || pl.Inc != row.inc {
				t.Fatalf("plan = %+v", pl)
			}
			if (pl.Plan.Fence == nil) != (row.fence == nil) || pl.Plan.Fence != nil && *pl.Plan.Fence != *row.fence {
				t.Fatalf("fence = %v, want %v", pl.Plan.Fence, row.fence)
			}
			if row.name == "incarnation absent" && pl.Plan.Incarnation != nil {
				t.Fatal("an absent incarnation must stay nil, not zero")
			}
		})
	}
	statuses := []struct {
		status int
		want   int
		isErr  bool
	}{{404, 404, false}, {501, 501, false}, {403, 403, false}, {500, 0, true}, {409, 0, true}}
	for _, s := range statuses {
		_, c := newWireServer(t, func(w http.ResponseWriter, r wireReq, n int) { wireJSON(w, s.status, `{"error":"x"}`) })
		pl, err := readDrainPlan(context.Background(), c, "t-1")
		var us *UpstreamStatusError
		if s.isErr != errors.As(err, &us) || pl.Status != s.want {
			t.Fatalf("status %d: plan %+v err %v", s.status, pl, err)
		}
	}
	// a body that is not JSON is an error, not a legacy plan
	_, c := newWireServer(t, func(w http.ResponseWriter, r wireReq, n int) { wireJSON(w, 200, `<html>`) })
	if _, err := readDrainPlan(context.Background(), c, "t-1"); err == nil {
		t.Fatal("an HTML 200 must be an error")
	}
}

func wirePtr64(n int64) *int64 { return &n }

func TestDrainWire_i_ListingAuthority(t *testing.T) {
	coreBody := `[{"name":"a","disabled_at":null},{"name":"b","disabled_at":"2026-12-01T00:00:00Z"},{"name":"c"}]`
	pluginBody := `[{"id":"p1","enabled":true},{"id":"p2","enabled":false}]`
	rows := []struct {
		name          string
		kind          string
		status        int
		body          string
		hdr           string
		wantAuth      bool
		wantRefs      []ScheduleRef
		wantErr       error
		wantUpstream  int
		wantErrNotNil bool
	}{
		{"core authoritative", ScheduleKindCore, 200, coreBody, "true", true,
			[]ScheduleRef{{ScheduleKindCore, "a"}, {ScheduleKindCore, "c"}}, nil, 0, false},
		{"core header absent", ScheduleKindCore, 200, coreBody, "", false,
			[]ScheduleRef{{ScheduleKindCore, "a"}, {ScheduleKindCore, "c"}}, nil, 0, false},
		{"core header TRUE is not true", ScheduleKindCore, 200, coreBody, "TRUE", false,
			[]ScheduleRef{{ScheduleKindCore, "a"}, {ScheduleKindCore, "c"}}, nil, 0, false},
		{"core header false", ScheduleKindCore, 200, coreBody, "false", false,
			[]ScheduleRef{{ScheduleKindCore, "a"}, {ScheduleKindCore, "c"}}, nil, 0, false},
		{"core empty authoritative", ScheduleKindCore, 200, `[]`, "true", true, nil, nil, 0, false},
		{"plugin authoritative", ScheduleKindPlugin, 200, pluginBody, "true", true, []ScheduleRef{{ScheduleKindPlugin, "p1"}}, nil, 0, false},
		{"plugin json 404 is absent, not an error", ScheduleKindPlugin, 404, `{"error":"not found"}`, "", false, nil, nil, 0, false},
		{"plugin non-json 404 is an upstream error", ScheduleKindPlugin, 404, `<html>`, "", false, nil, nil, 404, true},
		{"plugin other json 404 is an upstream error", ScheduleKindPlugin, 404, `{"error":"tenant required"}`, "", false, nil, nil, 404, true},
		{"core 404 is an upstream error", ScheduleKindCore, 404, `{"error":"not found"}`, "", false, nil, nil, 404, true},
		{"html 200 is an error", ScheduleKindPlugin, 200, `<!doctype html><html></html>`, "true", false, nil, errListingNotJSON, 0, true},
		{"json object 200 is an error", ScheduleKindCore, 200, `{"error":"x"}`, "true", false, nil, errListingNotJSON, 0, true},
		{"500 is not authoritative", ScheduleKindCore, 500, `{"error":"x"}`, "true", false, nil, nil, 0, false},
		{"503 is not authoritative", ScheduleKindPlugin, 503, ``, "", false, nil, nil, 0, false},
		{"401 is an upstream error", ScheduleKindCore, 401, `{"error":"x"}`, "", false, nil, nil, 401, true},
		{"403 is an upstream error", ScheduleKindPlugin, 403, `{"error":"x"}`, "", false, nil, nil, 403, true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			ws, c := newWireServer(t, func(w http.ResponseWriter, r wireReq, n int) {
				if row.hdr != "" {
					w.Header().Set("X-Cleat-Schedules-Guarded", row.hdr)
				}
				wireJSON(w, row.status, row.body)
			})
			l, err := c.EnabledSchedules(context.Background(), row.kind)
			if (err != nil) != row.wantErrNotNil {
				t.Fatalf("err = %v", err)
			}
			if row.wantErr != nil && !errors.Is(err, row.wantErr) {
				t.Fatalf("err = %v, want %v", err, row.wantErr)
			}
			var us *UpstreamStatusError
			if row.wantUpstream != 0 && (!errors.As(err, &us) || us.Status != row.wantUpstream) {
				t.Fatalf("err = %v, want an upstream %d", err, row.wantUpstream)
			}
			if l.Authoritative != row.wantAuth || l.Status != row.status && err == nil {
				t.Fatalf("listing = %+v", l)
			}
			if len(l.Refs) != len(row.wantRefs) {
				t.Fatalf("refs = %+v, want %+v", l.Refs, row.wantRefs)
			}
			for i := range l.Refs {
				if l.Refs[i] != row.wantRefs[i] {
					t.Fatalf("refs = %+v, want %+v", l.Refs, row.wantRefs)
				}
			}
			r := ws.requests()[0]
			wantPath := map[string]string{ScheduleKindCore: "/api/schedules", ScheduleKindPlugin: "/schedules"}[row.kind]
			if r.Method != "GET" || r.Path != wantPath || r.Header.Get("Accept") != "application/json" {
				t.Fatalf("request = %s %s accept %q", r.Method, r.Path, r.Header.Get("Accept"))
			}
		})
	}
	c := New("http://127.0.0.1:1")
	if _, err := c.EnabledSchedules(context.Background(), "x"); !errors.Is(err, ErrInvalidDrainOptions) {
		t.Fatalf("unknown kind: %v", err)
	}
}

func TestDrainWire_l_RunPaging(t *testing.T) {
	const serverCap = 100
	serve := func(total int) func(w http.ResponseWriter, r wireReq, n int) {
		return func(w http.ResponseWriter, r wireReq, n int) {
			q := wireParseQuery(r.Query)
			off, _ := strconv.Atoi(q["offset"])
			lim, _ := strconv.Atoi(q["limit"])
			lim = min(lim, serverCap)
			var rows []string
			for i := off; i < total && len(rows) < lim; i++ {
				rows = append(rows, fmt.Sprintf(`{"id":"r%d","status":"running","def_name":"wf"}`, i))
			}
			w.Header().Set("X-Total-Count", strconv.Itoa(total))
			wireJSON(w, 200, "["+strings.Join(rows, ",")+"]")
		}
	}
	ws, c := newWireServer(t, serve(250))
	page, err := c.ListRunsByStatus(context.Background(), "running")
	if err != nil || len(page.Runs) != 250 || page.Total != 250 {
		t.Fatalf("page = %d runs total %d err %v", len(page.Runs), page.Total, err)
	}
	reqs := ws.requests()
	if len(reqs) != 3 {
		t.Fatalf("requests = %d, want 3", len(reqs))
	}
	for i, off := range []string{"0", "100", "200"} {
		q := wireParseQuery(reqs[i].Query)
		if q["offset"] != off || q["status"] != "running" || q["limit"] != "1000" || reqs[i].Path != "/api/workflows" {
			t.Fatalf("request %d: %s?%s", i, reqs[i].Path, reqs[i].Query)
		}
	}
	if page.Runs[249].ID != "r249" || page.Runs[0].DefName != "wf" || page.Runs[0].Status != "running" {
		t.Fatalf("rows: %+v ... %+v", page.Runs[0], page.Runs[249])
	}

	// a run settled mid-listing: the total says 10, the server has 5, the next page is empty and ends it
	_, c2 := newWireServer(t, func(w http.ResponseWriter, r wireReq, n int) {
		w.Header().Set("X-Total-Count", "10")
		if n == 1 {
			wireJSON(w, 200, `[{"id":"a","status":"running","def_name":"w"},{"id":"b","status":"running","def_name":"w"}]`)
			return
		}
		wireJSON(w, 200, `[]`)
	})
	if p, err := c2.ListRunsByStatus(context.Background(), "running"); err != nil || len(p.Runs) != 2 {
		t.Fatalf("an empty page must end the listing: %+v %v", p, err)
	}
	// no X-Total-Count, a non-integer one, and a non-200
	for _, hdr := range []string{"", "many"} {
		_, c3 := newWireServer(t, func(w http.ResponseWriter, r wireReq, n int) {
			if hdr != "" {
				w.Header().Set("X-Total-Count", hdr)
			}
			wireJSON(w, 200, `[]`)
		})
		if _, err := c3.ListRunsByStatus(context.Background(), "running"); err == nil {
			t.Fatalf("X-Total-Count %q must be an error", hdr)
		}
	}
	_, c4 := newWireServer(t, func(w http.ResponseWriter, r wireReq, n int) { wireJSON(w, 503, `{"error":"x"}`) })
	var us *UpstreamStatusError
	if _, err := c4.ListRunsByStatus(context.Background(), "running"); !errors.As(err, &us) || us.Status != 503 {
		t.Fatalf("a 503 must be an upstream error: %v", err)
	}
}

func wireParseQuery(raw string) map[string]string {
	out := map[string]string{}
	for _, kv := range strings.Split(raw, "&") {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = v
	}
	return out
}

func TestDrainWire_Gate403(t *testing.T) {
	gate := []byte(`{"error":"this operator key's scope does not allow this route"}` + "\n")
	rows := []struct {
		name     string
		r        GuardedReply
		planOK   bool
		wantGate bool
		wantErr  error
	}{
		{"the gate's exact body", GuardedReply{Status: 403, Body: gate}, true, true, nil},
		{"without the trailing newline", GuardedReply{Status: 403, Body: bytes.TrimSuffix(gate, []byte("\n"))}, true, true, nil},
		{"the plan did not answer 200", GuardedReply{Status: 403, Body: gate}, false, false, ErrDrainForbidden},
		{"guarded", GuardedReply{Status: 403, Body: gate, Guarded: true}, true, false, ErrDrainForbidden},
		{"another body", GuardedReply{Status: 403, Body: []byte(`{"error":"forbidden"}`)}, true, false, ErrDrainForbidden},
		{"a body that merely starts with it", GuardedReply{Status: 403, Body: append(gate, []byte("x")...)}, true, false, ErrDrainForbidden},
		{"empty body", GuardedReply{Status: 403}, true, false, ErrDrainForbidden},
		{"not a 403", GuardedReply{Status: 404, Body: gate}, true, false, nil},
	}
	for _, row := range rows {
		gotGate, err := drained403(row.r, row.planOK)
		if gotGate != row.wantGate || err != row.wantErr {
			t.Errorf("%s: gate=%v err=%v, want gate=%v err=%v", row.name, gotGate, err, row.wantGate, row.wantErr)
		}
	}
}

// sendSuspendDrained sends with the client it is given, not a Provisioner's: two clients with different keys, and the
// request must carry the key of the one passed (the same-key rule for a gate 403).
func TestDrainWire_SendSuspendDrainedUsesTheGivenClient(t *testing.T) {
	ws, provisionClient := newWireServer(t, func(w http.ResponseWriter, r wireReq, n int) {
		wireJSON(w, 200, `{"guarded":true,"tenant_id":"t-1","suspended":true,"incarnation":3}`)
	})
	other := New(ws.srv.URL, WithAPIKey("other-key"))
	if _, err := sendSuspendDrained(context.Background(), provisionClient, "t-1", wireAuth(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := sendSuspendDrained(context.Background(), other, "t-1", wireAuth(nil)); err != nil {
		t.Fatal(err)
	}
	reqs := ws.requests()
	if len(reqs) != 2 || reqs[0].Header.Get("Authorization") != "Bearer op-key" || reqs[1].Header.Get("Authorization") != "Bearer other-key" {
		t.Fatalf("keys sent: %+v", reqs)
	}
}
