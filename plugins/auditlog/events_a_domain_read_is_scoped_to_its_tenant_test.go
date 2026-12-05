package auditlog

// S2 (cleat#4543): a domain read is scoped to its tenant, like every other read.
//
// This is the cross-tenant known-positive, and it copies the shape of
// audit_rows_are_scoped_to_their_tenant_test.go: a suite database of its own, the plugin's
// own migrations (so the policy under test is the one the runtime emits), and a connection
// as a role that cannot bypass row-level security. A tenant-isolation test on a superuser
// connection cannot fail whatever the code does.
//
// POSTGRESQL ONLY, because row-level security is the mechanism under test. So this test
// adds NO skip-ledger fragment: in the test-go/plugins job it runs (that job sets a
// PostgreSQL DSN) and in a MySQL/SQL Server job it is not built differently -- the RLS
// role is a PostgreSQL fixture, and `testutil.SuiteTestDB` is PostgreSQL's.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

// readAs calls a plugin route as tenant over the RLS-backed plugin, without a chainEnv.
func readAs(t *testing.T, p *Plugin, tenant uuid.UUID, target string) (int, []gotEvent, string) {
	t.Helper()
	mux := http.NewServeMux()
	if err := p.RegisterRoutes(mux); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", target, nil)
	req = req.WithContext(auth.WithTenantID(req.Context(), tenant))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return rec.Code, nil, strings.TrimSpace(rec.Body.String())
	}
	var evs []gotEvent
	if err := json.Unmarshal(rec.Body.Bytes(), &evs); err != nil {
		t.Fatalf("%s: the answer is not a JSON array of events: %v", target, err)
	}
	return rec.Code, evs, ""
}

// TestADomainReadIsScopedToItsTenant is TASK's test (g).
func TestADomainReadIsScopedToItsTenant(t *testing.T) {
	su := testutil.SuiteTestDB(t, "auditlog")
	t.Cleanup(func() { su.Close() })
	testutil.SetupFullSchema(t, su, testutil.DialectPostgres)

	ctx := context.Background()
	dialect := plugin.DialectPostgres
	p := &Plugin{
		dialect: dialect,
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		config:  Config{RetentionDays: 90, DomainRetentionDays: 90},
	}
	const schema = "public"
	if err := plugin.RunMigrations(ctx, su, dialect, nil,
		[]*plugin.LoadedPlugin{{Plugin: p, Healthy: true}},
		plugin.WithSchema(schema)); err != nil {
		t.Fatalf("auditlog migrations: %v", err)
	}

	rls := testutil.OpenPostgresRLSTestDB(t, su)
	t.Cleanup(func() { rls.Close() })
	for _, g := range []string{
		`GRANT USAGE ON SCHEMA ` + schema + ` TO ` + testutil.PostgresRLSTestRole,
		`GRANT SELECT, INSERT, DELETE ON ` + schema + `.audit_events TO ` + testutil.PostgresRLSTestRole,
		`GRANT SELECT, INSERT, UPDATE ON ` + schema + `.audit_chain_heads TO ` + testutil.PostgresRLSTestRole,
	} {
		if _, err := su.ExecContext(ctx, g); err != nil {
			t.Fatalf("granting the RLS role access: %v\n  %s", err, g)
		}
	}
	p.db = &engine.SQLDBAdapter{DB: rls, Dialect: dialect}

	// Precondition: the RLS connection can resolve the table. If it cannot, every arm
	// below fails inside the plugin with 42P01, which reads as a finding about scoping.
	var visible bool
	if err := rls.QueryRowContext(ctx,
		`SELECT to_regclass($1) IS NOT NULL`, schema+".audit_events").Scan(&visible); err != nil {
		t.Fatalf("asking the RLS connection whether it can see audit_events: %v", err)
	}
	if !visible {
		t.Fatal("UNMEASURED: the RLS-role connection cannot resolve audit_events, so this " +
			"test cannot observe the policy at all")
	}

	mine := uuid.MustParse("3f2b1c00-0000-4000-8000-00000000abcd")
	theirs := uuid.MustParse("7c8d9e00-0000-4000-8000-00000000dcba")
	empty := uuid.MustParse("1a2b3c00-0000-4000-8000-00000000ef01")

	// The other tenant's row is seeded FIRST: a table holding only `mine` passes against a
	// predicate that is wrong or absent, and a policy `USING` clause over an EMPTY table is
	// never evaluated at all (cleat#1285), which is the emptiest green.
	mineID := uuid.NewString()
	theirsID := uuid.NewString()
	for _, row := range []struct {
		id     string
		tenant uuid.UUID
		path   string
	}{
		{theirsID, theirs, "/theirs"},
		{mineID, mine, "/mine"},
	} {
		if _, err := su.ExecContext(ctx,
			`INSERT INTO `+schema+`.audit_events (id, tenant_id, timestamp, method, path, status_code, user_id, ip_address, user_agent, duration_ms, stream)
			 VALUES ($1, $2, now(), 'workflow:record_event', $3, 0, $4, '', '', 0, 'domain')`,
			row.id, row.tenant, row.path, row.tenant.String()); err != nil {
			t.Fatalf("seeding a domain row: %v", err)
		}
	}

	// A tenant with no rows must answer []. This is the precondition the empty-table trap
	// hides: it says nothing about the predicate, only that the read ran.
	if code, evs, body := readAs(t, p, empty, "/audit/events?stream=domain"); code != 200 || len(evs) != 0 {
		t.Fatalf("a tenant with no rows: %d, %d rows (want 200 and 0) %s", code, len(evs), body)
	}

	// Mine: my row, never theirs.
	code, got, body := readAs(t, p, mine, "/audit/events?stream=domain")
	if code != 200 {
		t.Fatalf("my domain read: %d %s", code, body)
	}
	if !checkExactlyOnce(t, "my domain read", []string{mineID}, got) {
		t.Errorf("my domain read returned %v", idsOf(got))
	}
	notIn(t, "my domain read", got, map[string]string{theirsID: "the other tenant's domain row"})

	// Theirs: their row, never mine.
	code, got, body = readAs(t, p, theirs, "/audit/events?stream=domain")
	if code != 200 {
		t.Fatalf("their domain read: %d %s", code, body)
	}
	checkExactlyOnce(t, "their domain read", []string{theirsID}, got)
	notIn(t, "their domain read", got, map[string]string{mineID: "my domain row"})
}
