package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/internal/tenantctx"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/plugins/tenantquota"
)

type quotaOperators map[string]auth.Operator

func (ops quotaOperators) ResolveOperatorFromAPIKey(_ context.Context, hash []byte) (auth.Operator, error) {
	for raw, op := range ops {
		if string(auth.HashAPIKey(raw)) == string(hash) {
			return op, nil
		}
	}
	return auth.Operator{}, errors.New("unknown operator key")
}

const (
	quotaAdmin = "cleat_op_quota_admin"
	quotaOwner = "cleat_op_quota_owner"
	quotaPeer  = "cleat_op_quota_peer"
	quotaOther = "cleat_op_quota_other"
	quotaBody  = `{"limit_count":17,"window_seconds":60,"enforce":true}`
	quotaEdit  = `{"limit_count":23,"window_seconds":90,"enforce":false}`
)

func quotaHTTP(s *apiServer) http.Handler {
	ops := quotaOperators{
		quotaAdmin: {KeyID: "00000000-0000-4000-8000-000000003551", Scopes: auth.ScopeAdmin},
		quotaOwner: {KeyID: "00000000-0000-4000-8000-000000003552", Scopes: auth.ScopeProvision, Principal: "quota-owner"},
		quotaPeer:  {KeyID: "00000000-0000-4000-8000-000000003553", Scopes: auth.ScopeProvision, Principal: "quota-owner"},
		quotaOther: {KeyID: "00000000-0000-4000-8000-000000003554", Scopes: auth.ScopeProvision, Principal: "Quota-owner"},
	}
	mux := http.NewServeMux()
	mux.HandleFunc(adminTenantsSubtreeRoute.pattern, s.handleAdminRoutesForTenant)
	return auth.OperatorMiddleware(ops, mux)(mux)
}

func quotaRequest(handler http.Handler, method, path, key, body string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	for i := 0; i < len(headers); i += 2 {
		req.Header.Add(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func assertQuota(t *testing.T, rec *httptest.ResponseRecorder, wantCode int, wantBody string) string {
	t.Helper()
	tag := rec.Header().Get("ETag")
	if rec.Code != wantCode || (wantBody != "" && strings.TrimSpace(rec.Body.String()) != wantBody) {
		t.Fatalf("quota got %d %s, want %d %s", rec.Code, rec.Body, wantCode, wantBody)
	}
	if wantCode == 200 && rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("quota success has Cache-Control %q", rec.Header().Get("Cache-Control"))
	}
	if (wantCode == 200) != strongQuotaTag(tag) || (wantCode != 200 && tag != "") {
		t.Fatalf("quota response %d has ETag %q", rec.Code, tag)
	}
	return tag
}

func TestATenantQuotaIsConditionallyManaged(t *testing.T) {
	for _, dialect := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		t.Run(string(dialect), func(t *testing.T) {
			if dialect == testutil.DialectPostgres && os.Getenv("CLEAT_TEST_POSTGRES") == "" && os.Getenv("CLEAT_TEST_DB") == "" {
				t.Skip("CLEAT_TEST_POSTGRES or CLEAT_TEST_DB required")
			}
			if dialect == testutil.DialectPostgres {
				runQuotaCases(t, testutil.SuiteTestDB(t, "quota_3552"), plugin.DialectPostgres)
				return
			}
			db := testutil.TestDB(t, dialect)
			defer db.Close()
			runQuotaCases(t, db, plugin.Dialect(dialect))
		})
	}
}

func runQuotaCases(t *testing.T, db *sql.DB, dialect plugin.Dialect) {
	ctx := context.Background()
	p := &plugin.LoadedPlugin{Plugin: tenantquota.New(), Healthy: true}
	if err := plugin.RunMigrations(ctx, db, dialect, nil, []*plugin.LoadedPlugin{p}); err != nil {
		t.Fatal(err)
	}

	id, key := uuid.Nil, quotaAdmin
	metadata := db
	if dialect != plugin.DialectMySQL {
		id, key = uuid.MustParse("00000000-0000-4000-8000-000000003552"), quotaOwner
		ts, err := auth.NewTenantStoreForDialect(db, string(dialect))
		if err != nil {
			t.Fatal(err)
		}
		for _, seed := range []struct {
			id      uuid.UUID
			creator string
		}{
			{id, "quota-owner"},
			{uuid.MustParse("00000000-0000-4000-8000-000000003556"), "other-principal"},
		} {
			if _, err := ts.ProvisionTenant(ctx, auth.ProvisionRequest{TenantID: seed.id, OrgName: "quota-test-3552", Creator: seed.creator}); err != nil {
				t.Fatal(err)
			}
		}
		if dialect == plugin.DialectPostgres {
			metadata = testutil.OpenPostgresRLSTestDB(t, db)
			defer metadata.Close()
			if _, err := db.Exec("GRANT UPDATE ON admin.tenants TO " + testutil.PostgresRLSTestRole); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("GRANT SELECT, INSERT, UPDATE ON tenant_quota TO " + testutil.PostgresRLSTestRole); err != nil {
				t.Fatal(err)
			}
		}
	}
	metadata.SetMaxOpenConns(1)
	store := getPluginDB(metadata, nil, dialect)
	s := &apiServer{adminQuota: adminQuotaStore{metadata: store, quota: store}, maxBodySize: 512}
	handler := quotaHTTP(s)

	const resource = "s6-quota-test"
	path := "/api/admin/tenants/" + id.String() + "/quotas/" + resource
	missing := "/api/admin/tenants/00000000-0000-4000-8000-000000003555/quotas/" + resource
	adminStore := getPluginDB(db, nil, dialect)
	scoped := tenantctx.With(ctx, id)
	clear := func() {
		if _, err := adminStore.Exec(scoped, "DELETE FROM tenant_quota WHERE tenant_id = $1 AND resource = $2", id.String(), resource); err != nil {
			t.Error(err)
		}
	}
	clear()
	defer clear()
	const notFound = `{"error":"not found"}`
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		assertQuota(t, quotaRequest(handler, method, missing, quotaAdmin, "bad"), 404, notFound)
		assertQuota(t, quotaRequest(handler, method, path, quotaOther, "bad"), 404, notFound)
		assertQuota(t, quotaRequest(handler, method, path, "cleat_tenant", "bad"), 403, "")
		if dialect == plugin.DialectMySQL {
			assertQuota(t, quotaRequest(handler, method, path, quotaOwner, "bad"), 404, notFound)
		}
	}
	if dialect != plugin.DialectMySQL {
		otherID := "00000000-0000-4000-8000-000000003556"
		otherPath := "/api/admin/tenants/" + otherID + "/quotas/" + resource
		for _, method := range []string{http.MethodGet, http.MethodPut} {
			assertQuota(t, quotaRequest(handler, method, otherPath, key, "bad"), 404, notFound)
		}
		otherCtx := tenantctx.With(ctx, uuid.MustParse(otherID))
		defer func() {
			if _, err := adminStore.Exec(otherCtx, "DELETE FROM tenant_quota WHERE tenant_id = $1 AND resource = $2", otherID, resource); err != nil {
				t.Error(err)
			}
		}()
		assertQuota(t, quotaRequest(handler, "PUT", otherPath, quotaAdmin, quotaBody, "If-None-Match", "*"), 200, quotaBody)
		assertQuota(t, quotaRequest(handler, "GET", otherPath, quotaAdmin, ""), 200, quotaBody)
		assertQuota(t, quotaRequest(handler, "GET", otherPath, key, ""), 404, notFound)
		if _, err := adminStore.Exec(ctx, "UPDATE admin.tenants SET created_by = NULL WHERE tenant_id = $1", otherID); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := adminStore.Exec(ctx, "UPDATE admin.tenants SET created_by = $1 WHERE tenant_id = $2", "other-principal", otherID); err != nil {
				t.Error(err)
			}
		}()
		assertQuota(t, quotaRequest(handler, "GET", otherPath, key, ""), 404, notFound)
		assertQuota(t, quotaRequest(handler, "PUT", otherPath, key, "bad"), 404, notFound)
		assertQuota(t, quotaRequest(handler, "GET", otherPath, quotaAdmin, ""), 200, quotaBody)

		// An adapter transaction for the first tenant cannot see the second
		// tenant's quota even when the query names it explicitly.
		tx, err := store.Begin(scoped)
		if err != nil {
			t.Fatal(err)
		}
		_, readErr := readAdminQuota(scoped, tx, otherID, resource)
		_ = tx.Rollback()
		if !errors.Is(readErr, sql.ErrNoRows) {
			t.Fatalf("RLS cross-tenant read: %v", readErr)
		}
	}
	assertQuota(t, quotaRequest(handler, "GET", path, key, ""), 404, notFound)
	assertQuota(t, quotaRequest(handler, "PUT", path, key, quotaBody, "If-Match", `"missing"`), 412, "")
	tag := assertQuota(t, quotaRequest(handler, "PUT", path, key, quotaBody, "If-None-Match", "*"), 200, quotaBody)
	if dialect != plugin.DialectMySQL {
		if got := assertQuota(t, quotaRequest(handler, "GET", path, quotaPeer, ""), 200, quotaBody); got != tag {
			t.Fatalf("second key for principal saw %q, want %q", got, tag)
		}
	}
	assertQuota(t, quotaRequest(handler, "PUT", path, key, quotaBody, "If-None-Match", "*"), 412, "")
	next := assertQuota(t, quotaRequest(handler, "PUT", path, quotaAdmin, quotaEdit, "If-Match", tag), 200, quotaEdit)
	if next == tag {
		t.Fatal("update reused the old ETag")
	}
	assertQuota(t, quotaRequest(handler, "PUT", path, key, quotaBody, "If-Match", tag), 412, "")
	assertQuota(t, quotaRequest(handler, "PUT", path, key, quotaBody, "If-Match", `"opaque,tag"`), 412, "")

	for _, headers := range [][]string{
		nil, {"If-None-Match", ""}, {"If-None-Match", `"other"`},
		{"If-Match", tag, "If-None-Match", "*"}, {"If-Match", tag, "If-Match", tag},
		{"If-Match", "*"}, {"If-Match", "W/" + tag}, {"If-Match", tag + "," + tag}, {"If-Match", `"unterminated`},
	} {
		assertQuota(t, quotaRequest(handler, "PUT", path, key, quotaBody, headers...), 428, "")
	}
	for _, body := range []string{
		`{}`, `null`, `{"limit_count":17,"window_seconds":60}`,
		`{"limit_count":null,"window_seconds":60,"enforce":true}`,
		`{"limit_count":1.5,"window_seconds":60,"enforce":true}`,
		`{"limit_count":9223372036854775808,"window_seconds":60,"enforce":true}`,
		`{"limit_count":17,"window_seconds":2147483648,"enforce":true}`,
		`{"limit_count":17,"window_seconds":0,"enforce":true}`,
		`{"limit_count":0,"window_seconds":60,"enforce":true}`,
		`{"limit_count":17,"window_seconds":60,"enforce":"false"}`,
		`{"limit_count":17,"window_seconds":60,"enforce":false,"extra":1}`, quotaBody + " {}",
	} {
		assertQuota(t, quotaRequest(handler, "PUT", path, key, body, "If-Match", next), 400, "")
	}
	tooBig := quotaRequest(handler, "PUT", path, key, strings.Repeat(" ", 513), "If-Match", next)
	assertQuota(t, tooBig, 413, "")
	if !strings.Contains(tooBig.Body.String(), "--max-body-size") {
		t.Errorf("413 does not name the body limit flag: %s", tooBig.Body)
	}
	if got := assertQuota(t, quotaRequest(handler, "GET", path, key, ""), 200, quotaEdit); got != next {
		t.Fatalf("refusals moved tag from %q to %q", next, got)
	}

	s.adminQuota.quota = nil
	assertQuota(t, quotaRequest(handler, "GET", path, quotaAdmin, ""), 501, "")
	assertQuota(t, quotaRequest(handler, "GET", missing, quotaAdmin, ""), 404, notFound)
	s.adminQuota.quota = store

	// Give the two writers independent connections so the database coordinates them.
	metadata.SetMaxOpenConns(2)
	quotaRace(t, handler, path, key, "If-Match", next)
	clear()
	quotaRace(t, handler, path, key, "If-None-Match", "*")

	checkQuotaStoreFence(t, adminStore, scoped, id.String(), resource)
	if dialect == plugin.DialectPostgres {
		checkPostgresQuotaPools(t, s, db, handler, id, resource)
	}

	if dialect == plugin.DialectMSSQL || dialect == plugin.DialectMySQL {
		clear()
		tx, err := adminStore.Begin(scoped)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		alias := strings.ToUpper(resource)
		if _, err := setAdminQuota(scoped, tx, id.String(), alias, "*", TenantQuotaWire{17, 60, true}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := adminStore.Exec(scoped, "DELETE FROM tenant_quota WHERE tenant_id = $1 AND resource = $2", id.String(), alias); err != nil {
				t.Error(err)
			}
		}()
		probe, err := adminStore.Begin(scoped)
		if err != nil {
			t.Fatal(err)
		}
		var matches int
		err = probe.QueryRow(scoped, "SELECT COUNT(*) FROM tenant_quota WHERE tenant_id = $1 AND resource = $2", id.String(), resource).Scan(&matches)
		_ = probe.Rollback()
		if err != nil {
			t.Fatal(err)
		}
		assertQuota(t, quotaRequest(handler, "GET", path, key, ""), 404, notFound)
		assertQuota(t, quotaRequest(handler, "PUT", path, key, quotaEdit, "If-Match", next), 412, "")
		if matches == 1 {
			assertQuota(t, quotaRequest(handler, "PUT", path, key, quotaEdit, "If-None-Match", "*"), 412, "")
		} else {
			assertQuota(t, quotaRequest(handler, "PUT", path, key, quotaEdit, "If-None-Match", "*"), 200, quotaEdit)
		}
	}
}

// Exercise the SQL fence with a revision saved before an independent write.
// The metadata lock and the handler's ETag comparison are absent here.
func checkQuotaStoreFence(t *testing.T, store *engine.SQLDBAdapter, ctx context.Context, tenant, resource string) {
	t.Helper()
	legacy := time.Date(2025, 1, 2, 3, 4, 5, 123456000, time.UTC)
	if store.Dialect == plugin.DialectMSSQL {
		legacy = legacy.Add(700)
	}
	if _, err := store.Exec(ctx, "UPDATE tenant_quota SET updated_at = $1 WHERE tenant_id = $2 AND resource = $3", legacy, tenant, resource); err != nil {
		t.Fatal(err)
	}
	first, err := store.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback()
	current, err := readAdminQuota(ctx, first, tenant, resource)
	if err != nil || !current.updatedAt.Equal(legacy) {
		t.Fatalf("legacy quota revision = %v, error %v, want %v", current.updatedAt, err, legacy)
	}
	// A no-op body advances the exact legacy revision.
	if err := updateAdminQuota(ctx, first, tenant, resource, current.updatedAt, current.body); err != nil {
		t.Fatal(err)
	}
	if err := first.Commit(); err != nil {
		t.Fatal(err)
	}
	stale, err := store.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stale.Rollback()
	if err := updateAdminQuota(ctx, stale, tenant, resource, current.updatedAt, current.body); !errors.Is(err, errQuotaConflict) {
		t.Fatalf("using stale SQL fence returned %v, want quota conflict", err)
	}
}

func checkPostgresQuotaPools(t *testing.T, s *apiServer, db *sql.DB, handler http.Handler, id uuid.UUID, resource string) {
	t.Helper()
	ctx := context.Background()
	original := s.adminQuota.quota
	defer func() { s.adminQuota.quota = original }()
	path := "/api/admin/tenants/" + id.String() + "/quotas/" + resource

	// A second runtime pool on the same database must work with both pool caps at one.
	separate := testutil.OpenPostgresRLSTestDB(t, db)
	defer separate.Close()
	separate.SetMaxOpenConns(1)
	s.adminQuota.metadata.DB.SetMaxOpenConns(1)
	s.adminQuota.quota = getPluginDB(separate, nil, plugin.DialectPostgres)
	tag := assertQuota(t, quotaRequest(handler, "GET", path, quotaOwner, ""), 200, "")
	assertQuota(t, quotaRequest(handler, "PUT", path, quotaOwner, quotaBody, "If-Match", tag), 200, quotaBody)

	// The metadata row is in the first database. Only the selected plugin DB
	// gets a row for this resource.
	split := testutil.SuiteTestDB(t, "quota_3552_plugin")
	p := &plugin.LoadedPlugin{Plugin: tenantquota.New(), Healthy: true}
	if err := plugin.RunMigrations(ctx, split, plugin.DialectPostgres, nil, []*plugin.LoadedPlugin{p}); err != nil {
		t.Fatal(err)
	}
	s.adminQuota.quota = getPluginDB(split, nil, plugin.DialectPostgres)
	splitPath := path + "-split"
	assertQuota(t, quotaRequest(handler, "PUT", splitPath, quotaOwner, quotaBody, "If-None-Match", "*"), 200, quotaBody)
	assertQuota(t, quotaRequest(handler, "GET", splitPath, quotaOwner, ""), 200, quotaBody)
	s.adminQuota.quota = original
	assertQuota(t, quotaRequest(handler, "GET", splitPath, quotaOwner, ""), 404, `{"error":"not found"}`)

	// The quota transaction's lock blocks a competing lifecycle row lock
	// even while it is using a different pool for the quota table.
	s.adminQuota.quota = getPluginDB(separate, nil, plugin.DialectPostgres)
	locked := false
	err := s.adminQuota.withTenant(ctx, id, nil, true, func() bool { return true }, func(context.Context, plugin.PluginTx) error {
		var ignored string
		err := db.QueryRow("SELECT tenant_id FROM admin.tenants WHERE tenant_id = $1 FOR UPDATE NOWAIT", id.String()).Scan(&ignored)
		var pg *pq.Error
		locked = errors.As(err, &pg) && pg.Code == "55P03"
		return nil
	})
	if err != nil || !locked {
		t.Fatalf("competing lifecycle lock was not blocked: locked=%t err=%v", locked, err)
	}

	// Observe an actual visibility failure under lock contention. Pin the
	// timeout to the only metadata connection so the request fails promptly.
	if _, err := s.adminQuota.metadata.DB.Exec("SET lock_timeout = '100ms'"); err != nil {
		t.Fatal(err)
	}
	blocker, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err := blocker.Exec("SELECT tenant_id FROM admin.tenants WHERE tenant_id = $1 FOR UPDATE", id.String()); err != nil {
		t.Fatal(err)
	}
	rec := quotaRequest(handler, "GET", path, quotaOwner, "")
	assertQuota(t, rec, 503, "")
	if got := rec.Header().Get("Retry-After"); got != "1" {
		t.Errorf("contended visibility check Retry-After = %q", got)
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.adminQuota.metadata.DB.Exec("RESET lock_timeout"); err != nil {
		t.Fatal(err)
	}

	// A permission error from visibility is a generic 500, even when the
	// separate quota pool could still serve the row.
	if _, err := db.Exec("REVOKE SELECT ON admin.tenants FROM " + testutil.PostgresRLSTestRole); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Exec("GRANT SELECT ON admin.tenants TO " + testutil.PostgresRLSTestRole); err != nil {
			t.Error(err)
		}
	}()
	rec = quotaRequest(handler, "GET", path, quotaOwner, "")
	assertQuota(t, rec, 500, "")
	if strings.Contains(rec.Body.String(), "permission denied") || rec.Header().Get("Retry-After") != "" {
		t.Errorf("unexpected visibility failure reply: %s", rec.Body)
	}

}

func quotaRace(t *testing.T, handler http.Handler, path, key, header, precondition string) {
	t.Helper()
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for _, body := range []string{quotaBody, quotaEdit} {
		go func(body string) {
			<-start
			results <- quotaRequest(handler, "PUT", path, key, body, header, precondition)
		}(body)
	}
	close(start)
	winner, loser := <-results, <-results
	if loser.Code == 200 {
		winner, loser = loser, winner
	}
	tag := assertQuota(t, winner, 200, "")
	assertQuota(t, loser, 412, "")
	if got := assertQuota(t, quotaRequest(handler, "GET", path, key, ""), 200, strings.TrimSpace(winner.Body.String())); got != tag {
		t.Fatalf("committed tag %q differs from winner's %q", got, tag)
	}
}

func TestQuotaOpenAPIAndPathBoundaries(t *testing.T) {
	s := &apiServer{}
	handler := quotaHTTP(s)
	path := "/api/admin/tenants/00000000-0000-4000-8000-00000000355a/quotas/workflow_starts"
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"GET", path, 501}, {"PUT", path, 501},
		{"GET", strings.Replace(path, "355a", "355A", 1), 404},
		{"GET", strings.Replace(path, "355a", "%3355a", 1), 404},
		{"GET", strings.Replace(path, "355a", "355x", 1), 400},
		{"GET", path + "/", 404}, {"POST", path, 404},
	} {
		assertQuota(t, quotaRequest(handler, tc.method, tc.path, quotaAdmin, ""), tc.status, "")
	}

	doc := buildOpenAPIDocument(nil)
	paths := doc["paths"].(map[string]any)
	pathItem, ok := paths["/api/admin/tenants/{tenant}/quotas/{resource}"].(map[string]any)
	if !ok {
		t.Fatal("quota path is missing from OpenAPI")
	}
	for _, method := range []string{"get", "put"} {
		op, ok := pathItem[method].(map[string]any)
		if !ok {
			t.Fatalf("quota OpenAPI is missing %s", method)
		}
		responses := op["responses"].(map[string]any)
		raw, err := json.Marshal(responses["2XX"])
		if err != nil {
			t.Fatal(err)
		}
		for _, fragment := range []string{
			`"ETag":`, `"required":["limit_count","window_seconds","enforce"]`,
			`"maximum":9223372036854775807`, `"maximum":2147483647`, `"enforce":{"type":"boolean"}`,
		} {
			if !strings.Contains(string(raw), fragment) {
				t.Errorf("quota %s response OpenAPI lacks %s: %s", method, fragment, raw)
			}
		}
		refusals := []string{"400", "403", "404", "500", "501", "503"}
		if method == "put" {
			refusals = append(refusals, "412", "413", "428")
		}
		for _, code := range refusals {
			body, err := json.Marshal(responses[code])
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(body), `"$ref":"#/components/schemas/Error"`) || strings.Contains(string(body), "StatusReplyWire") {
				t.Errorf("quota %s refusal %s does not document the Error body: %s", method, code, body)
			}
		}
		if method == "put" {
			params, ok := op["parameters"].([]map[string]any)
			if !ok || len(params) != 2 {
				t.Fatalf("quota PUT has unexpected request parameters %v", op["parameters"])
			}
			for i, name := range []string{"If-None-Match", "If-Match"} {
				if params[i]["name"] != name || params[i]["in"] != "header" || params[i]["required"] != false {
					t.Errorf("quota PUT header %s is incorrectly documented: %v", name, params[i])
				}
			}
		}
	}
}

func TestQuotaVersionKeepsLegacyPrecision(t *testing.T) {
	q := quotaRevision{updatedAt: time.Date(2025, 1, 2, 3, 4, 5, 123456700, time.UTC)}
	if got := q.etag(); got != `"2025-01-02T03:04:05.1234567Z"` {
		t.Fatalf("legacy revision ETag = %s", got)
	}
}
