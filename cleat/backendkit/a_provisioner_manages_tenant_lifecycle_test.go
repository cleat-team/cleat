package backendkit

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var _ func(*Provisioner, context.Context, string, AuditDisposition) (DropTenantReply, error) = (*Provisioner).DropTenant

const lifecycleTenantID = "641e0503-37a5-442d-8717-d3762311512c"

func lifecycleWorker(t *testing.T, method, suffix string, status int, body string) (*Provisioner, *atomic.Int32) {
	t.Helper()
	const key = "test-operator"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != method {
			t.Errorf("method = %q, want %q", r.Method, method)
		}
		if want := "/api/admin/tenants/" + lifecycleTenantID + suffix; r.RequestURI != want {
			t.Errorf("request URI = %q, want %q", r.RequestURI, want)
		}
		headers := map[string][]string{"Authorization": {"Bearer " + key}}
		if method == http.MethodDelete {
			headers["X-Confirm"] = []string{lifecycleTenantID}
			headers["X-Audit-Loss"] = []string{"accepted"}
		}
		for name, want := range headers {
			if got := r.Header.Values(name); !reflect.DeepEqual(got, want) {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
		for name := range r.Header {
			if (strings.HasPrefix(name, "X-") || name == "Force") && headers[name] == nil {
				t.Errorf("unexpected operation header %s", name)
			}
		}
		if requestBody, err := io.ReadAll(r.Body); err != nil || len(requestBody) != 0 {
			t.Errorf("request body = %q, error = %v, want empty body", requestBody, err)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return NewProvisioner(New(server.URL, WithAPIKey(key))), &requests
}

func TestProvisionerTenantLifecycle(t *testing.T) {
	t.Run("suspend", func(t *testing.T) {
		p, _ := lifecycleWorker(t, http.MethodPost, "/suspend", http.StatusOK,
			`{"tenant_id":"641e0503-37a5-442d-8717-d3762311512c","suspended":true}`)
		got, err := p.SuspendTenant(t.Context(), lifecycleTenantID)
		if want := (SuspendTenantReply{TenantID: lifecycleTenantID, Suspended: true}); err != nil || got != want {
			t.Fatalf("suspend = %+v, %v, want %+v", got, err, want)
		}
	})
	t.Run("plan", func(t *testing.T) {
		p, _ := lifecycleWorker(t, http.MethodGet, "/drop-plan", http.StatusOK, `{
			"tenant_id":"641e0503-37a5-442d-8717-d3762311512c","name":"tenant","suspended":true,
			"unsettled_runs":2,"total_rows":7,
			"tables":[{"table":"runs","rows":2},{"table":"events","rows":0}],
			"plugin_tables":[{"table":"plugin.data","rows":5}],
			"uncounted_plugin_tables":["plugin.private"],"skipped_plugin_tables":["plugin.missing"],
			"retained":[{"table":"tombstones","reason":"audit record"}]
		}`)
		want := TenantDropPlan{
			TenantID: lifecycleTenantID, Name: "tenant", Suspended: true, UnsettledRuns: 2, TotalRows: 7,
			Tables:                []TenantDropRowCount{{Table: "runs", Rows: 2}, {Table: "events", Rows: 0}},
			PluginTables:          []TenantDropRowCount{{Table: "plugin.data", Rows: 5}},
			UncountedPluginTables: []string{"plugin.private"}, SkippedPluginTables: []string{"plugin.missing"},
			Retained: []TenantDropRetainedTable{{Table: "tombstones", Reason: "audit record"}},
		}
		got, err := p.DropPlan(t.Context(), lifecycleTenantID)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("plan = %+v, %v, want %+v", got, err, want)
		}
	})
	t.Run("plan-fence-and-clock", func(t *testing.T) {
		p, _ := lifecycleWorker(t, http.MethodGet, "/drop-plan", http.StatusOK, `{"fence":7,"now":"2026-12-27T10:00:00.123456Z"}`)
		plan, err := p.DropPlan(t.Context(), lifecycleTenantID)
		if err != nil {
			t.Fatal(err)
		}
		if plan.Fence == nil || *plan.Fence != 7 || plan.Now == nil || !plan.Now.Equal(time.Date(2026, 12, 27, 10, 0, 0, 123456000, time.UTC)) {
			t.Fatalf("plan fence/now = %v / %v, want 7 and 2026-12-27T10:00:00.123456Z", plan.Fence, plan.Now)
		}
	})
	for _, tc := range []struct {
		name, body string
		present    bool
		want       int64
	}{
		{"internal-positive", `{"unsettled_internal_runs":1}`, true, 1},
		{"internal-zero", `{"unsettled_internal_runs":0}`, true, 0},
		{"legacy-plan", `{"unsettled_runs":2}`, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := lifecycleWorker(t, http.MethodGet, "/drop-plan", http.StatusOK, tc.body)
			plan, err := p.DropPlan(t.Context(), lifecycleTenantID)
			if err != nil {
				t.Fatal(err)
			}
			got := plan.UnsettledInternalRuns
			if (got != nil) != tc.present {
				t.Fatalf("unsettled_internal_runs present = %v; want %v", got != nil, tc.present)
			}
			if got != nil && *got != tc.want {
				t.Errorf("unsettled_internal_runs = %d; want %d", *got, tc.want)
			}
		})
	}
	t.Run("plan-unavailable", func(t *testing.T) {
		const body = `{"error":"cannot plan a drop"}`
		p, _ := lifecycleWorker(t, http.MethodGet, "/drop-plan", http.StatusNotImplemented, body)
		_, err := p.DropPlan(t.Context(), lifecycleTenantID)
		if errors.Is(err, ErrProvisioningUnavailable) {
			t.Fatalf("drop-plan was classified as tenant creation: %v", err)
		}
		assertLifecycleStatus(t, err, http.StatusNotImplemented, body)
	})
	t.Run("conflict", func(t *testing.T) {
		const body = `{"reason":"unsettled_runs"}`
		p, requests := lifecycleWorker(t, http.MethodDelete, "", http.StatusConflict, body)
		_, err := p.DropTenant(t.Context(), lifecycleTenantID, AcceptAuditLoss())
		if got := requests.Load(); got != 1 {
			t.Errorf("conflict requests = %d, want 1", got)
		}
		assertLifecycleStatus(t, err, http.StatusConflict, body)
	})
	t.Run("zero-disposition", func(t *testing.T) {
		p, requests := lifecycleWorker(t, http.MethodDelete, "", http.StatusOK, "{}")
		_, err := p.DropTenant(t.Context(), lifecycleTenantID, AuditDisposition{})
		if !errors.Is(err, ErrNoAuditDisposition) {
			t.Errorf("zero-disposition error = %v, want ErrNoAuditDisposition", err)
		}
		if got := requests.Load(); got != 0 {
			t.Errorf("zero-disposition requests = %d, want 0", got)
		}
	})
}

func assertLifecycleStatus(t *testing.T, err error, status int, body string) {
	t.Helper()
	var upstream *UpstreamStatusError
	if !errors.As(err, &upstream) {
		t.Fatalf("error = %v, want UpstreamStatusError", err)
	}
	if upstream.Status != status || string(upstream.Body) != body {
		t.Errorf("upstream status/body = %d/%q, want %d/%q", upstream.Status, upstream.Body, status, body)
	}
}

func TestDropTenantReturnsAuditHeads(t *testing.T) {
	const audit = `"audit_chain":{"seq":9007199254740993,"hash":"Audit+Head="}`
	const domain = `"audit_domain_chain":{"seq":17,"hash":"Domain/Head="}`
	wantAudit := &AuditChainHead{Seq: 9007199254740993, Hash: "Audit+Head="}
	wantDomain := &AuditChainHead{Seq: 17, Hash: "Domain/Head="}
	for _, tc := range []struct {
		name, fields   string
		audit, domain  *AuditChainHead
		alreadyDropped bool
	}{
		{"both", audit + "," + domain, wantAudit, wantDomain, false},
		{"absent-audit", domain, nil, wantDomain, false},
		{"null-audit", `"audit_chain":null,` + domain, nil, wantDomain, false},
		{"absent-domain", audit, wantAudit, nil, false},
		{"null-domain", audit + `,"audit_domain_chain":null`, wantAudit, nil, false},
		{"already-dropped", `"audit_chain":null,"audit_domain_chain":null`, nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const metadata = `{"tenant_id":"641e0503-37a5-442d-8717-d3762311512c",` +
				`"dropped":true,"dropped_at":"2026-12-15T19:25:30.123456Z","dropped_by":"operator",`
			outcome := `"already_dropped":false,`
			if tc.alreadyDropped {
				outcome = `"already_dropped":true,`
			}
			p, _ := lifecycleWorker(t, http.MethodDelete, "", http.StatusOK, metadata+outcome+tc.fields+"}")
			got, err := p.DropTenant(t.Context(), lifecycleTenantID, AcceptAuditLoss())
			if err != nil {
				t.Fatal(err)
			}
			if got.TenantID != lifecycleTenantID || !got.Dropped ||
				got.AlreadyDropped != tc.alreadyDropped || got.DroppedAt != "2026-12-15T19:25:30.123456Z" ||
				got.DroppedBy != "operator" {
				t.Errorf("unexpected drop metadata: %+v", got)
			}
			if !reflect.DeepEqual(got.AuditChain, tc.audit) {
				t.Errorf("audit_chain = %+v, want %+v", got.AuditChain, tc.audit)
			}
			if !reflect.DeepEqual(got.AuditDomainChain, tc.domain) {
				t.Errorf("audit_domain_chain = %+v, want %+v", got.AuditDomainChain, tc.domain)
			}
		})
	}
}

func TestDropTenantDocumentsOperatorPreconditions(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "tenant_lifecycle.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		method, ok := decl.(*ast.FuncDecl)
		if !ok || method.Name.Name != "DropTenant" || method.Recv == nil || len(method.Recv.List) != 1 {
			continue
		}
		receiver, ok := method.Recv.List[0].Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		name, ok := receiver.X.(*ast.Ident)
		if !ok || name.Name != "Provisioner" {
			continue
		}
		doc := strings.Join(strings.Fields(method.Doc.Text()), " ")
		for _, sentence := range []string{
			"The operator must establish co-location using evidence covering current and past workers, plugin databases, and other shards listed alongside this database in current and past shards files, confirming that none of those other databases holds the tenant's rows, and missing history means co-location is unestablished.",
			"The operator must export the audit trail before dropping the tenant, and this helper can verify neither the export nor co-location.",
			"Calling AcceptAuditLoss records the owner's acceptance of possible audit loss for this drop, including records appended after the sampled head.",
			"Workers without S5k ignore the audit-loss header.",
		} {
			if !strings.Contains(doc, sentence) {
				t.Errorf("DropTenant doc is missing %q", sentence)
			}
		}
		return
	}
	t.Fatal("missing (*Provisioner).DropTenant method")
}
