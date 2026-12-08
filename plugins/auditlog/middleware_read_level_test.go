package auditlog

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

func readRequest(tid uuid.UUID, method string, authenticated bool) *http.Request {
	r := httptest.NewRequest(method, "/api/workflows", nil)
	r = r.WithContext(auth.WithTenantID(r.Context(), tid))
	if authenticated {
		r = r.WithContext(auth.WithSubject(r.Context(), "key:test"))
	}
	return r
}
func readPlugin() (*Plugin, *readLevelFixture, uuid.UUID) {
	f := newReadLevelFixture()
	tid := uuid.New()
	f.tenants[tid] = plugin.AuditReadWritesOnly
	p := f.newPlugin()
	p.buffer = make(chan queuedAuditEvent, 8)
	return p, f, tid
}
func checkRead(t *testing.T, p *Plugin, r *http.Request, status int, recorded bool) {
	t.Helper()
	before := p.q.sent.Load()
	queued := len(p.buffer)
	ran := false
	rec := httptest.NewRecorder()
	p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ran = true
		w.WriteHeader(status)
		_, _ = w.Write([]byte("response"))
	})).ServeHTTP(rec, r)
	if !ran || rec.Code != status || rec.Body.String() != "response" {
		t.Fatalf("handler pass-through: ran=%v status=%d body=%q", ran, rec.Code, rec.Body.String())
	}
	want := int64(0)
	if recorded {
		want = 1
	}
	if p.q.sent.Load()-before != want || len(p.buffer)-queued != int(want) {
		t.Fatalf("sent delta=%d queued delta=%d; want %d", p.q.sent.Load()-before, len(p.buffer)-queued, want)
	}
}
func TestAWriteOnlyTenantsSuccessfulReadIsSkipped(t *testing.T) {
	p, _, tid := readPlugin()
	checkRead(t, p, readRequest(tid, "GET", true), 200, false)
}
func TestATenantWithNoSettingStillHasItsReadsRecorded(t *testing.T) {
	p, f, tid := readPlugin()
	delete(f.tenants, tid)
	checkRead(t, p, readRequest(tid, "GET", true), 200, true)
	if ev := <-p.buffer; ev.tenantID != tid {
		t.Fatal("wrong tenant")
	}
}
func TestEachTenantFollowsItsOwnReadLevel(t *testing.T) {
	p, f, a := readPlugin()
	b := uuid.New()
	f.tenants[b] = plugin.AuditReadAll
	checkRead(t, p, readRequest(a, "GET", true), 200, false)
	checkRead(t, p, readRequest(b, "GET", true), 200, true)
	if ev := <-p.buffer; ev.tenantID != b {
		t.Fatal("wrong tenant")
	}
	checkRead(t, p, readRequest(a, "GET", true), 200, false)
}
func TestAnOperatorsReadOfAWriteOnlyTenantIsRecorded(t *testing.T) {
	p, _, target := readPlugin()
	r := readRequest(uuid.New(), "GET", true)
	r = r.WithContext(auth.WithSubject(auth.WithOperator(r.Context(), auth.Operator{KeyID: "test"}), "operator:test"))
	p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth.NoteAuditTarget(r.Context(), target)
		w.WriteHeader(200)
	})).ServeHTTP(httptest.NewRecorder(), r)
	if p.q.sent.Load() != 1 || len(p.buffer) != 1 {
		t.Fatal("operator read was skipped")
	}
	ev := <-p.buffer
	if ev.tenantID != target || ev.userID != "operator:test" {
		t.Fatalf("operator attribution: %+v", ev)
	}
}
func TestARefusedReadOfAWriteOnlyTenantIsRecorded(t *testing.T) {
	for _, status := range []int{403, 404} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			p, _, tid := readPlugin()
			checkRead(t, p, readRequest(tid, "GET", true), status, true)
		})
	}
	t.Run("unauthenticated", func(t *testing.T) {
		p, _, _ := readPlugin()
		checkRead(t, p, httptest.NewRequest("GET", "/api/workflows", nil), 200, true)
	})
}
func TestAReadThatOnlyNamesAWriteOnlyTenantIsRecorded(t *testing.T) {
	p, _, tid := readPlugin()
	checkRead(t, p, readRequest(tid, "GET", false), 200, true)
}
func TestTheOperatorsFloorIsNotInert(t *testing.T) {
	p, f, tid := readPlugin()
	checkRead(t, p, readRequest(tid, "GET", true), 200, false)
	f.floor = plugin.AuditReadAll
	f.at = f.at.Add(readLevelTTL)
	checkRead(t, p, readRequest(tid, "GET", true), 200, true)
}
func TestAReadLevelErrorRecordsTheRead(t *testing.T) {
	p, f, tid := readPlugin()
	f.err = errors.New("unreadable floor or tenant")
	checkRead(t, p, readRequest(tid, "GET", true), 200, true)
	checkRead(t, p, readRequest(tid, "GET", true), 200, true)
	if f.calls[tid] != 1 {
		t.Fatalf("reader calls=%d, want 1", f.calls[tid])
	}
}
func TestTheMethodAndStatusEdges(t *testing.T) {
	for _, tc := range []struct {
		method   string
		status   int
		recorded bool
	}{{"HEAD", 200, false}, {"POST", 200, true}, {"GET", 302, false}, {"GET", 500, true}, {"GET", 199, true}, {"GET", 400, true}} {
		t.Run(tc.method+http.StatusText(tc.status), func(t *testing.T) {
			p, _, tid := readPlugin()
			checkRead(t, p, readRequest(tid, tc.method, true), tc.status, tc.recorded)
		})
	}
}
func TestAFlushingHandlerStillStreamsWhenItsReadIsSkipped(t *testing.T) {
	p, _, tid := readPlugin()
	inner := &flushCounter{ResponseRecorder: httptest.NewRecorder()}
	p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		_, _ = w.Write([]byte("stream"))
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Fatal(err)
		}
	})).ServeHTTP(inner, readRequest(tid, "GET", true))
	if inner.flushes != 2 || inner.Body.String() != "stream" || p.q.sent.Load() != 0 || len(p.buffer) != 0 {
		t.Fatalf("flushes=%d body=%q sent=%d", inner.flushes, inner.Body.String(), p.q.sent.Load())
	}
}
func TestASkippedReadLeavesNoAuditRowOnEveryDialect(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		f := newReadLevelFixture()
		a, b := uuid.New(), uuid.New()
		f.tenants[a] = plugin.AuditReadWritesOnly
		f.tenants[b] = plugin.AuditReadAll
		p.readLevels = f.read
		serve := func(tid uuid.UUID, method string) {
			p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })).ServeHTTP(httptest.NewRecorder(), readRequest(tid, method, true))
		}
		serve(a, "GET")
		if n := e.rowCount(a); n != 0 {
			t.Fatalf("skipped tenant has %d rows, want 0", n)
		}
		serve(a, "POST")
		serve(b, "GET")
		if n := e.rowCount(a); n != 1 {
			t.Fatalf("writes_only POST control has %d rows, want 1", n)
		}
		if n := e.rowCount(b); n != 1 {
			t.Fatalf("all GET control has %d rows, want 1", n)
		}
	})
}
