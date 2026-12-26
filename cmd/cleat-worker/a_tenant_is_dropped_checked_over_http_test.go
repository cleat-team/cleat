package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/cleat/backendkit"
	"github.com/cleat-team/cleat/internal/auditexpect"
	"github.com/cleat-team/cleat/internal/tenantdrop"
)

func checkedDropRequest(f chainFixture, method, tail string, headers http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/admin/tenants/"+dropTenantID+tail, nil)
	req.Header = headers.Clone()
	req.Header.Set("Authorization", "Bearer "+f.adminKey)
	req.Header.Set("X-Confirm", dropTenantID)
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, req)
	return w
}

func TestCheckedDropHeadersAreValidatedBeforeTheStore(t *testing.T) {
	f, fp := buildProvisionHTTP(t, nil)
	empty, err := auditexpect.EncodeHeader(auditexpect.Expectation{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, method, tail string
		inc, expect, loss  []string
		reason             string
	}{
		{"DELETE missing loss", "DELETE", "", nil, nil, nil, "audit_disposition_required"},
		{"DELETE wrong loss", "DELETE", "", nil, nil, []string{"yes"}, "audit_disposition_required"},
		{"DELETE repeated loss", "DELETE", "", nil, nil, []string{"accepted", "accepted"}, "exactly one"},
		{"DELETE incarnation", "DELETE", "", []string{"4"}, nil, []string{"accepted"}, "drop-checked"},
		{"DELETE empty incarnation", "DELETE", "", []string{""}, nil, []string{"accepted"}, "drop-checked"},
		{"DELETE empty expectation", "DELETE", "", nil, []string{""}, []string{"accepted"}, "drop-checked"},
		{"POST missing incarnation goes first", "POST", "/drop-checked", nil, nil, nil, "incarnation_required"},
		{"POST empty incarnation", "POST", "/drop-checked", []string{""}, nil, []string{"accepted"}, "positive decimal"},
		{"POST zero incarnation", "POST", "/drop-checked", []string{"0"}, nil, []string{"accepted"}, "positive decimal"},
		{"POST signed incarnation", "POST", "/drop-checked", []string{"+4"}, nil, []string{"accepted"}, "positive decimal"},
		{"POST overflowing incarnation", "POST", "/drop-checked", []string{"9223372036854775808"}, nil, []string{"accepted"}, "positive decimal"},
		{"POST repeated incarnation", "POST", "/drop-checked", []string{"4", "4"}, nil, []string{"accepted"}, "positive decimal"},
		{"POST neither disposition", "POST", "/drop-checked", []string{"4"}, nil, nil, "audit_disposition_required"},
		{"POST wrong loss", "POST", "/drop-checked", []string{"4"}, nil, []string{"Accepted"}, "audit_disposition_required"},
		{"POST repeated loss", "POST", "/drop-checked", []string{"4"}, nil, []string{"accepted", "accepted"}, "exactly one"},
		{"POST both dispositions", "POST", "/drop-checked", []string{"4"}, []string{empty}, []string{"accepted"}, "exactly one"},
		{"POST repeated expectation", "POST", "/drop-checked", []string{"4"}, []string{empty, empty}, nil, "exactly one"},
		{"POST malformed expectation", "POST", "/drop-checked", []string{"4"}, []string{"==="}, nil, "invalid X-Audit-Expect"},
		{"POST oversized expectation", "POST", "/drop-checked", []string{"4"}, []string{strings.Repeat("a", 16385)}, nil, "invalid X-Audit-Expect"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := fp.dropCalls
			w := checkedDropRequest(f.chainFixture, tc.method, tc.tail, http.Header{
				"X-Tenant-Incarnation": tc.inc, "X-Audit-Expect": tc.expect, "X-Audit-Loss": tc.loss,
			})
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tc.reason) || fp.dropCalls != calls {
				t.Fatalf("response %d %s, store calls %d", w.Code, w.Body.String(), fp.dropCalls-calls)
			}
		})
	}

	calls := fp.dropCalls
	fp.dropRes = droppedResult()
	w := checkedDropRequest(f.chainFixture, "POST", "/drop-checked", http.Header{
		"X-Tenant-Incarnation": {"4"}, "X-Audit-Expect": {empty},
	})
	if w.Code != http.StatusOK || fp.dropCalls != calls+1 || fp.gotDrop.Incarnation == nil ||
		*fp.gotDrop.Incarnation != 4 || fp.gotDrop.AuditExpectation == nil || len(fp.gotDrop.AuditExpectation.Schemas) != 0 {
		t.Fatalf("valid empty expectation = %d %s, store calls %d, request %+v", w.Code, w.Body.String(), fp.dropCalls, fp.gotDrop)
	}
}

func TestCheckedDropWireAndAcceptanceLogs(t *testing.T) {
	f, fp := buildProvisionHTTP(t, nil)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	inc := int64(4)
	fp.dropRes = droppedResult()
	fp.dropRes.Tombstone.Incarnation = &inc
	fp.dropRes.AuditExpectation = "none"
	loss := http.Header{"X-Audit-Loss": {"accepted"}}
	for _, mode := range []struct{ method, tail string }{{"DELETE", ""}, {"POST", "/drop-checked"}} {
		headers := loss.Clone()
		if mode.method == "POST" {
			headers.Set("X-Tenant-Incarnation", strconv.FormatInt(inc, 10))
		}
		w := checkedDropRequest(f.chainFixture, mode.method, mode.tail, headers)
		var reply backendkit.DropTenantReply
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || w.Code != http.StatusOK ||
			reply.Incarnation == nil || *reply.Incarnation != inc || reply.AuditExpectation != "none" {
			t.Fatalf("%s = %d %s, decode error %v", mode.method, w.Code, w.Body.String(), err)
		}
		if (fp.gotDrop.Incarnation != nil) != (mode.method == "POST") || fp.gotDrop.AuditExpectation != nil {
			t.Fatalf("%s sent unexpected store request: %+v", mode.method, fp.gotDrop)
		}
	}
	fp.dropRes.AlreadyDropped = true
	fp.dropRes.AuditExpectation = ""
	w := checkedDropRequest(f.chainFixture, "DELETE", "", loss)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "audit_expectation") ||
		strings.Count(logs.String(), `"msg":"admin: dropped tenant with audit loss accepted"`) != 2 {
		t.Fatalf("replay = %d %s, logs %s", w.Code, w.Body.String(), logs.String())
	}

	fp.dropRes.AlreadyDropped = false
	fp.dropRes.AuditExpectation = "matched"
	fp.dropRes.AuditUnchainedLoss = 2
	fp.dropRes.AuditCoverage = auditexpect.Expectation{Schemas: []auditexpect.Schema{{
		Schema: "s1", Streams: []auditexpect.Stream{{Stream: "access", Seq: 41, Hash: chainHash, Events: 43, Unchained: 2}},
	}}}
	expect, err := auditexpect.EncodeHeader(fp.dropRes.AuditCoverage.AcceptUnchainedLoss())
	if err != nil {
		t.Fatal(err)
	}
	w = checkedDropRequest(f.chainFixture, "POST", "/drop-checked", http.Header{
		"X-Tenant-Incarnation": {"4"}, "X-Audit-Expect": {expect},
	})
	var reply backendkit.DropTenantReply
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &reply) != nil ||
		reply.AuditExpectation != "matched" || reply.AuditUnchainedLoss != 2 || len(reply.AuditChains) != 1 ||
		reply.AuditChains[0].Schema != "s1" || reply.AuditChains[0].Stream != "access" ||
		reply.AuditChains[0].Seq != 41 || reply.AuditChains[0].Hash != chainHash || reply.AuditChains[0].Events != 43 {
		t.Fatalf("checked result = %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(logs.String(), "admin: dropped tenant with unchained audit rows' loss accepted") ||
		!strings.Contains(logs.String(), `"count":2`) || !strings.Contains(logs.String(), `"incarnation":4`) {
		t.Fatalf("incorrect acceptance telemetry: %s", logs.String())
	}
	logs.Reset()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	w = checkedDropRequest(f.chainFixture, "POST", "/drop-checked", http.Header{
		"X-Tenant-Incarnation": {"4"}, "X-Audit-Expect": {expect},
	})
	if w.Code != http.StatusOK || !strings.Contains(logs.String(), "incarnation=4") {
		t.Fatalf("text handler did not log the numeric incarnation: %d %s", w.Code, logs.String())
	}

}

func TestCheckedDropNotFoundUsesOneReason(t *testing.T) {
	f, fp := buildProvisionHTTP(t, nil)
	fp.dropErr = auth.ErrTenantNotFound
	w := checkedDropRequest(f.chainFixture, "POST", "/drop-checked", http.Header{
		"X-Tenant-Incarnation": {"4"}, "X-Audit-Loss": {"accepted"},
	})
	if w.Code != http.StatusNotFound || strings.TrimSpace(w.Body.String()) != `{"error":"not found","reason":"tenant_not_found"}` {
		t.Fatalf("not found = %d %s", w.Code, w.Body.String())
	}
	server := httptest.NewServer(f.handler)
	defer server.Close()
	client := backendkit.New(server.URL, backendkit.WithAPIKey(f.adminKey))
	inc := int64(4)
	_, err := backendkit.NewProvisioner(client).DropTenant(t.Context(), dropTenantID,
		backendkit.AcceptAuditLoss().ForPlan(backendkit.TenantDropPlan{Incarnation: &inc}))
	if !errors.Is(err, backendkit.ErrTenantNotFound) {
		t.Fatalf("SDK error = %v", err)
	}
	for _, tc := range []struct {
		name, body string
		status     int
		want       error
	}{
		{"old admin route", `{"error":"not found"}`, http.StatusNotFound, backendkit.ErrCheckedDropUnavailable},
		{"unknown not-found reason", `{"error":"not found","reason":"other"}`, http.StatusNotFound, backendkit.ErrUnexpectedNotFound},
		{"old provision scope gate", `{"error":"forbidden"}`, http.StatusForbidden, backendkit.ErrCheckedDropForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			methods := make(chan string, 4)
			old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				methods <- r.Method
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer old.Close()
			sdk := backendkit.NewProvisioner(backendkit.New(old.URL, backendkit.WithAPIKey(f.provisionKey)))
			_, err := sdk.DropTenant(t.Context(), dropTenantID, backendkit.AcceptAuditLoss().ForPlan(backendkit.TenantDropPlan{Incarnation: &inc}))
			if !errors.Is(err, tc.want) || len(methods) != 1 || <-methods != http.MethodPost {
				t.Fatalf("got %v, want %v from one checked POST", err, tc.want)
			}
		})
	}

}

func checkDropMixedFleet(t *testing.T, fx *dropFixture) {
	f := buildChain(t, false)
	f.api.provisioner = fx.ts
	f.api.schema = fx.schema
	id := uuid.New()
	provision := func(id uuid.UUID) int64 {
		t.Helper()
		if _, err := fx.ts.ProvisionTenant(t.Context(), auth.ProvisionRequest{TenantID: id,
			OrgName: "mixed-fleet-fixture", Creator: "mixed-fleet-fixture"}); err != nil {
			t.Fatal(err)
		}
		if err := fx.ts.SetTenantSuspended(t.Context(), id, true); err != nil {
			t.Fatal(err)
		}
		h, err := fx.ts.DropPlanHeader(t.Context(), id)
		if err != nil || h.Incarnation <= 0 {
			t.Fatalf("live drop plan header: %+v, %v", h, err)
		}
		return h.Incarnation
	}
	first := provision(id)
	if _, err := fx.ts.DropTenant(t.Context(), auth.DropRequest{TenantID: id, Schema: fx.schema, DroppedBy: "mixed-fleet-fixture"}); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.ts.DeleteTombstone(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	second := provision(id)
	if second <= first {
		t.Fatalf("incarnation after reuse %d, want greater than %d", second, first)
	}
	fx.deploy(id)
	assertLive := func() {
		t.Helper()
		if fx.tenantRows(t, id) != 1 || fx.tombstones(t, id) != 0 ||
			fx.countRows("workflow_defs", id) != 1 ||
			fx.scalar(t, fx.q("SELECT count(*) FROM admin.tenant_api_keys WHERE tenant_id = $1", "SELECT count(*) FROM admin.tenant_api_keys WHERE tenant_id = @p1"), id.String()) != 1 {
			t.Fatal("a delayed drop changed the reused tenant, key, workflow definition or tombstone")
		}
	}
	saved := backendkit.TenantDropPlan{Incarnation: &first}
	loss := backendkit.AcceptAuditLoss().ForPlan(saved)
	expect := backendkit.ExpectAudit(backendkit.AuditExpectation{}, saved)
	var mu sync.Mutex
	var methods []string
	takeMethods := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := methods
		methods = nil
		return out
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		methods = append(methods, r.Method)
		mu.Unlock()
		f.handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	sdk := backendkit.NewProvisioner(backendkit.New(server.URL, backendkit.WithAPIKey(f.adminKey)))
	request := func(srv *httptest.Server, method, path string, includeInc, acceptLoss bool) (int, string) {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), method, srv.URL+"/api/admin/tenants/"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		tenant, _, _ := strings.Cut(path, "/")
		r.Header.Set("Authorization", "Bearer "+f.adminKey)
		r.Header.Set("X-Confirm", tenant)
		if acceptLoss {
			r.Header.Set("X-Audit-Loss", "accepted")
		}
		if includeInc {
			r.Header.Set("X-Tenant-Incarnation", strconv.FormatInt(first, 10))
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body struct{ Error, Reason string }
		_ = json.NewDecoder(resp.Body).Decode(&body)
		return resp.StatusCode, body.Error + " " + body.Reason
	}
	// Recreate the historical route inventory and its id-bound DELETE. The
	// underlying store receives no incarnation or audit expectation.
	current := adminTenantsSubtreeRoute.ops
	old := slices.DeleteFunc(slices.Clone(current), func(op *apiOperation) bool {
		return strings.HasSuffix(op.template, "/drop-checked")
	})
	for i, op := range old {
		if op.method != http.MethodDelete || op.template != "/api/admin/tenants/{tenant}" {
			continue
		}
		legacy := *op
		legacy.serve = func(s *apiServer, c *routeCall) {
			tid := uuid.MustParse(c.args[0])
			actor, ok := s.provisionActor(c.w, c.r)
			if !ok {
				return
			}
			if c.r.Header.Get("X-Confirm") != tid.String() {
				s.writeError(c.w, http.StatusBadRequest, "confirmation required")
				return
			}
			if _, err := s.provisioner.DropTenant(c.r.Context(), auth.DropRequest{TenantID: tid, Schema: s.schema, DroppedBy: actor}); err != nil {
				s.writeError(c.w, http.StatusInternalServerError, err.Error())
				return
			}
			s.writeJSON(c.w, http.StatusOK, map[string]bool{"dropped": true})
		}
		old[i] = &legacy
	}
	adminTenantsSubtreeRoute.ops = old
	defer func() { adminTenantsSubtreeRoute.ops = current }()

	for _, disposition := range []backendkit.AuditDisposition{loss, expect} {
		_, err := sdk.DropTenant(t.Context(), id.String(), disposition)
		methods := takeMethods()
		if !errors.Is(err, backendkit.ErrCheckedDropUnavailable) || !slices.Equal(methods, []string{"POST"}) {
			t.Fatalf("old route table returned %v, methods %v, live rows %d", err, methods, fx.tenantRows(t, id))
		}
		assertLive()
	}
	control := uuid.New()
	provision(control)
	fx.deploy(control)
	status, body := request(server, "DELETE", control.String(), true, true)
	if status != http.StatusOK || fx.tenantRows(t, control) != 0 || fx.tombstones(t, control) != 1 ||
		fx.countRows("workflow_defs", control) != 0 {
		t.Fatalf("old DELETE stand-in did not drop its control despite the stale header: %d %s", status, body)
	}
	assertLive()
	takeMethods()
	if _, err := sdk.DropTenant(t.Context(), id.String(), backendkit.AuditDisposition{}); !errors.Is(err, backendkit.ErrNoAuditDisposition) || len(takeMethods()) != 0 {
		t.Fatalf("SDK zero disposition should make no requests: %v", err)
	}
	adminTenantsSubtreeRoute.ops = current

	for _, disposition := range []backendkit.AuditDisposition{loss, expect} {
		_, err := sdk.DropTenant(t.Context(), id.String(), disposition)
		methods := takeMethods()
		if !errors.Is(err, backendkit.ErrIncarnationMoved) || !slices.Equal(methods, []string{"POST"}) {
			t.Fatalf("current worker returned %v, methods %v, live rows %d", err, methods, fx.tenantRows(t, id))
		}
		assertLive()
	}
	if status, body := request(server, "DELETE", id.String(), false, false); status != 400 || !strings.Contains(body, "audit_disposition_required") {
		t.Fatalf("plain DELETE without audit loss disposition = %d %s, live rows %d", status, body, fx.tenantRows(t, id))
	}
	assertLive()

	if status, body := request(server, "DELETE", id.String(), true, true); status != 400 || !strings.Contains(body, "drop-checked") {
		t.Fatalf("plain DELETE with incarnation = %d %s", status, body)
	}
	assertLive()
	if status, body := request(server, "POST", id.String()+"/drop-checked", false, true); status != 400 || !strings.Contains(body, "incarnation_required") {
		t.Fatalf("checked POST without incarnation = %d %s", status, body)
	}
	assertLive()

	provisionSDK := backendkit.NewProvisioner(backendkit.New(server.URL, backendkit.WithAPIKey(f.provisionKey)))
	for _, hiddenID := range []uuid.UUID{id, control, uuid.New()} {
		_, err := provisionSDK.DropTenant(t.Context(), hiddenID.String(), loss)
		if !errors.Is(err, backendkit.ErrTenantNotFound) {
			t.Fatalf("concealed or absent %s returned %v", hiddenID, err)
		}
	}
	assertLive()

	plain := uuid.New()
	plainInc := provision(plain)
	out, err := sdk.DropTenant(t.Context(), plain.String(), backendkit.AcceptAuditLoss())
	if err != nil || out.AuditExpectation != "none" || out.Incarnation == nil || *out.Incarnation != plainInc ||
		fx.tenantRows(t, plain) != 0 || fx.tombstones(t, plain) != 1 {
		t.Fatalf("first plain DELETE response or tombstone: %+v, %v", out, err)
	}
	out, err = sdk.DropTenant(t.Context(), plain.String(), backendkit.AcceptAuditLoss())
	if err != nil || !out.AlreadyDropped || out.AuditExpectation != "" || out.Incarnation == nil || *out.Incarnation != plainInc {
		t.Fatalf("plain DELETE replay response: %+v, %v", out, err)
	}

}

func TestCheckedDropRefusalWire(t *testing.T) {
	f, fp := buildProvisionHTTP(t, nil)
	for _, tc := range []struct {
		name, reason, field string
		err                 error
	}{
		{"coverage moved", "audit_moved", "observed", &auth.DropAuditCoverageError{Observed: auditexpect.Expectation{Schemas: []auditexpect.Schema{{
			Schema: "s2", Streams: []auditexpect.Stream{{Stream: "domain", Seq: 4, Hash: chainHash, Events: 6}},
		}}}}},
		{"unchained refusal", "audit_unchained", "unchained", &auth.DropUnchainedError{Counts: []auth.DropUnchainedCount{{
			Schema: "s2", Stream: "access", Unchained: 2,
		}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fp.dropErr = tc.err
			rec := checkedDropRequest(f.chainFixture, "POST", "/drop-checked", http.Header{
				"X-Tenant-Incarnation": {"7"}, "X-Audit-Expect": {"eyJzY2hlbWFzIjpbXX0"},
			})
			var body map[string]json.RawMessage
			if rec.Code != http.StatusConflict || json.Unmarshal(rec.Body.Bytes(), &body) != nil ||
				string(body["reason"]) != strconv.Quote(tc.reason) || len(body[tc.field]) == 0 || len(body) != 3 {
				t.Fatalf("checked refusal = %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestCheckedDropAuditMovedWire(t *testing.T) {
	f, fp := buildProvisionHTTP(t, nil)
	expected := tenantdrop.AuditRelation{Schema: "s2", Table: "audit_events", ID: 42}
	added := tenantdrop.AuditRelation{Schema: "s3", Table: "audit_events", ID: 7}
	for _, tc := range []struct {
		name  string
		moved *tenantdrop.ErrAuditMoved
		want  map[string]string
	}{
		{
			name:  "comparison identity with nothing added",
			moved: &tenantdrop.ErrAuditMoved{Phase: "comparison_identity", Expected: expected, Mode: "RowShareLock"},
			want: map[string]string{
				"reason": strconv.Quote("audit_moved"),
				"phase":  strconv.Quote("comparison_identity"),
				"mode":   strconv.Quote("RowShareLock"),
				"locks":  `[]`,
			},
		},
		{
			name:  "post delete inventory with added relations",
			moved: &tenantdrop.ErrAuditMoved{Phase: "post_delete_inventory", Added: []tenantdrop.AuditRelation{added}},
			want: map[string]string{
				"reason": strconv.Quote("audit_moved"),
				"phase":  strconv.Quote("post_delete_inventory"),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fp.dropErr = tc.moved
			rec := checkedDropRequest(f.chainFixture, "POST", "/drop-checked", http.Header{
				"X-Tenant-Incarnation": {"7"}, "X-Audit-Expect": {"eyJzY2hlbWFzIjpbXX0"},
			})
			var body map[string]json.RawMessage
			if rec.Code != http.StatusConflict || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
				t.Fatalf("checked refusal = %d %s", rec.Code, rec.Body.String())
			}
			for field, want := range tc.want {
				if string(body[field]) != want {
					t.Errorf("%s = %s, want %s (body %s)", field, body[field], want, rec.Body.String())
				}
			}
			if tc.moved.Phase == "post_delete_inventory" && len(body["added"]) == 0 {
				t.Errorf("added missing from %s", rec.Body.String())
			}
			if tc.moved.Phase == "comparison_identity" && len(body["expected"]) == 0 {
				t.Errorf("expected missing from %s", rec.Body.String())
			}
		})
	}
}
