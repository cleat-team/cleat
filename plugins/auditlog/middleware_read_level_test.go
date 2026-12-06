package auditlog

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

func TestAWriteOnlyTenantIsStillRecordedAfterThisChange(t *testing.T) {
	f := newReadLevelFixture()
	tid := uuid.New()
	f.tenants[tid] = plugin.AuditReadWritesOnly
	p := f.newPlugin()
	p.buffer = make(chan queuedAuditEvent, 8)
	expectReadLevel(t, p, tid, plugin.AuditReadWritesOnly, f, 1)
	req := httptest.NewRequest(http.MethodGet, "/api/workflows", nil)
	req = req.WithContext(auth.WithTenantID(req.Context(), tid))
	rec := httptest.NewRecorder()
	p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || p.q.sent.Load() != 1 || len(p.buffer) != 1 {
		t.Fatalf("GET status=%d sent=%d queued=%d; want 200,1,1", rec.Code, p.q.sent.Load(), len(p.buffer))
	}
	ev := <-p.buffer
	if ev.method != http.MethodGet || ev.tenantID != tid {
		t.Fatalf("queued event method=%q tenant=%s, want GET tenant=%s", ev.method, ev.tenantID, tid)
	}
}
