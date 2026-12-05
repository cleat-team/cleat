package engine

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
)

// The grant table's default tenant: the row FKs to admin.tenants, which the
// schema seeds (migrations/{postgres,mysql,mssql}/002_defaults.sql), and a test
// cannot invent a tenant id.
const grantTestTenant = "00000000-0000-0000-0000-000000000000"

// grantStoreDialects is the per-dialect table name and engine Dialect, so the
// two spellings live in one place.
func grantStoreDialects() []struct {
	name    string
	td      testutil.Dialect
	dialect Dialect
	table   string
} {
	return []struct {
		name    string
		td      testutil.Dialect
		dialect Dialect
		table   string
	}{
		{"postgres", testutil.DialectPostgres, DialectPostgres, "admin.tenant_service_grants"},
		{"mysql", testutil.DialectMySQL, DialectMySQL, "tenant_service_grants"},
		{"mssql", testutil.DialectMSSQL, DialectMSSQL, "admin.tenant_service_grants"},
	}
}

// grantRow writes (or removes) one grant row directly, so a test can change the
// database underneath a store without going through cleatctl.
func grantRow(t *testing.T, db *sql.DB, dialect Dialect, table, service string, present bool) {
	t.Helper()
	q := `INSERT INTO ` + table + ` (tenant_id, service) VALUES (` +
		dialect.placeholder(1) + `, ` + dialect.placeholder(2) + `)`
	if !present {
		q = `DELETE FROM ` + table + ` WHERE tenant_id = ` + dialect.placeholder(1) +
			` AND service = ` + dialect.placeholder(2)
	}
	//nolint:gosec // the table name is a literal chosen by dialect in grantStoreDialects.
	if _, err := db.Exec(q, grantTestTenant, service); err != nil {
		t.Fatalf("PRECONDITION FAILED: writing the grant row: %v", err)
	}
}

// TestAServiceGrantRefusalIsNeverServedFromTheCache is the whole of design
// option (d): an allowed answer may be stale for one TTL, a refusal never is.
//
// cleat#4515 S4. Two store instances on one database and a frozen clock, so
// every step is about the cache and nothing about elapsed time.
func TestAServiceGrantRefusalIsNeverServedFromTheCache(t *testing.T) {
	for _, tc := range grantStoreDialects() {
		t.Run(tc.name, func(t *testing.T) {
			db := testutil.TestDB(t, tc.td)
			// Registered BEFORE the row cleanup below, so the LIFO order closes
			// the pool last (a t.Cleanup that runs after db.Close reports
			// "database is closed", which is not the failure it looks like).
			t.Cleanup(func() { _ = db.Close() })
			ctx := context.Background()
			const svc = "grantcache"
			grantRow(t, db, tc.dialect, tc.table, svc, false)
			t.Cleanup(func() { grantRow(t, db, tc.dialect, tc.table, svc, false) })

			now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
			clock := func() time.Time { return now }
			a := &ServiceGrantStore{DB: db, Dialect: tc.dialect, TTL: time.Minute, now: clock}
			b := &ServiceGrantStore{DB: db, Dialect: tc.dialect, TTL: time.Minute, now: clock}

			must := func(label string, got, want bool) {
				t.Helper()
				got, err := b.Granted(ctx, grantTestTenant, svc)
				if err != nil {
					t.Fatalf("%s: %v", label, err)
				}
				if got != want {
					t.Fatalf("%s: Granted = %v; want %v", label, got, want)
				}
			}

			// A refusal is a decision, and it is NOT cached: the grant is
			// inserted between two calls at the SAME frozen instant and the
			// second must see it.
			must("before the grant", false, false)
			grantRow(t, db, tc.dialect, tc.table, svc, true)
			must("a refusal re-read within the TTL", true, true)

			// An allowed answer IS served from the cache, which is what makes the
			// revoke window below observable: the row is gone and B still allows.
			must("cached allowed", true, true)
			grantRow(t, db, tc.dialect, tc.table, svc, false)
			must("revoke inside the TTL still succeeds", true, true)

			// Invalidate acts in the calling process only; B's cache is untouched.
			a.Invalidate(grantTestTenant)
			must("another process's Invalidate does not reach B", true, true)

			// Past the TTL the allowed answer is re-read, and the row is gone.
			now = now.Add(2 * time.Minute)
			must("past the TTL", false, false)

			// Invalidate in the CALLING process drops an allowed answer at once.
			grantRow(t, db, tc.dialect, tc.table, svc, true)
			must("granted again", true, true)
			grantRow(t, db, tc.dialect, tc.table, svc, false)
			b.Invalidate(grantTestTenant)
			must("Invalidate drops the allowed answer at the same instant", false, false)
		})
	}
}

// TestAMiscasedServiceNameIsNotTheSameGrant pins the authorization consequence
// of the column collation, which is why each migration states one.
//
// cleat#4515 S4, design row 4. The worker's declaration map is an exact Go map,
// so a folding grant column would admit 'Billing' to a tenant granted 'billing'
// on MySQL and SQL Server and not on PostgreSQL -- a grant wider than the
// operator wrote, differing by dialect. Locally only postgres runs; the other
// two subtests are the multi-db CI jobs' evidence.
func TestAMiscasedServiceNameIsNotTheSameGrant(t *testing.T) {
	for _, tc := range grantStoreDialects() {
		t.Run(tc.name, func(t *testing.T) {
			db := testutil.TestDB(t, tc.td)
			t.Cleanup(func() { _ = db.Close() })
			ctx := context.Background()
			const lower = "billing"
			grantRow(t, db, tc.dialect, tc.table, lower, false)
			t.Cleanup(func() { grantRow(t, db, tc.dialect, tc.table, lower, false) })

			store := &ServiceGrantStore{DB: db, Dialect: tc.dialect}
			grantRow(t, db, tc.dialect, tc.table, lower, true)

			got, err := store.Granted(ctx, grantTestTenant, lower)
			if err != nil {
				t.Fatalf("granted %q: %v", lower, err)
			}
			if !got {
				t.Fatalf("%q is not granted after the row was written", lower)
			}
			got, err = store.Granted(ctx, grantTestTenant, "Billing")
			if err != nil {
				t.Fatalf("granted %q: %v", "Billing", err)
			}
			if got {
				t.Fatalf("a grant for %q also admitted %q: the service column folds case on this dialect", lower, "Billing")
			}
		})
	}
}

// TestAServiceGrantReadErrorIsAnErrorNamingTheRead: an outage is not a grant
// decision. The caller wraps the error TRANSIENT, and the retry after the
// outage succeeds; returning an empty grant set here would make the call
// permanently refused instead.
func TestAServiceGrantReadErrorIsAnErrorNamingTheRead(t *testing.T) {
	db := sql.OpenDB(refusingConnector{})
	defer db.Close()
	for _, d := range []Dialect{DialectPostgres, DialectMySQL, DialectMSSQL} {
		store := &ServiceGrantStore{DB: db, Dialect: d}
		got, err := store.Granted(context.Background(), grantTestTenant, "billing")
		if err == nil {
			t.Fatalf("%s: a failing read was reported as a decision (%v)", d, got)
		}
		if got {
			t.Fatalf("%s: a failing read granted the service", d)
		}
		if !strings.Contains(err.Error(), "service grants") {
			t.Fatalf("%s: the error does not name the read: %v", d, err)
		}
	}
}

// TestAMissingTenantIsAnErrorNotAnEmptyGrantSet: the caller refuses a tenantless
// call before it reaches the store, but the store must not be the only guard.
func TestAMissingTenantIsAnErrorNotAnEmptyGrantSet(t *testing.T) {
	db := sql.OpenDB(refusingConnector{})
	defer db.Close()
	store := &ServiceGrantStore{DB: db, Dialect: DialectPostgres}
	got, err := store.Granted(context.Background(), "", "billing")
	if err == nil {
		t.Fatalf("a missing tenant was reported as a decision (%v)", got)
	}
	if got {
		t.Fatal("a missing tenant was granted the service")
	}
	if !strings.Contains(err.Error(), "no tenant") {
		t.Fatalf("the error does not say there is no tenant: %v", err)
	}
}

// TestTheGrantColumnsAreComparedExactlyInEveryDialect is the collation pin that
// is falsifiable on any dialect in this session: it reads the three migration
// texts for the column's own line.
//
// cleat#4515 S4. PostgreSQL's text equality is exact under its deterministic
// default; MySQL and SQL Server fold by default and therefore state a binary
// column collation. Removing either would make the standalone miscased test
// pass locally and fail only in a job that has that database -- this test says
// so everywhere.
func TestTheGrantColumnsAreComparedExactlyInEveryDialect(t *testing.T) {
	// Glob on the SUFFIX, never the number, so a renumber does not silently
	// unselect the file.
	columnLine := func(dialect, want string) {
		t.Helper()
		matches, err := filepath.Glob(filepath.Join("..", "migrations", dialect, "*_a_tenant_needs_a_grant_for_a_service.sql"))
		if err != nil {
			t.Fatalf("UNMEASURED: globbing migrations/%s: %v", dialect, err)
		}
		if len(matches) != 1 {
			t.Fatalf("UNMEASURED: migrations/%s matches %v; want exactly one file", dialect, matches)
		}
		src, err := os.ReadFile(matches[0])
		if err != nil {
			t.Fatalf("UNMEASURED: reading %s: %v", matches[0], err)
		}
		var line string
		for _, l := range strings.Split(string(src), "\n") {
			trimmed := strings.TrimSpace(l)
			if strings.HasPrefix(trimmed, "service ") && !strings.HasPrefix(trimmed, "--") {
				line = l
				break
			}
		}
		if line == "" {
			t.Fatalf("UNMEASURED: no 'service' column line in %s", matches[0])
		}
		if !strings.Contains(line, want) {
			t.Fatalf("%s: the service column is %q; it must carry %q", matches[0], strings.TrimSpace(line), want)
		}
	}

	columnLine("mysql", "utf8mb4_bin")
	columnLine("mssql", "Latin1_General_100_BIN2")

	// PostgreSQL states no collation, and saying so is the point: a COLLATE
	// added here would be a second source of truth for the same decision.
	matches, err := filepath.Glob(filepath.Join("..", "migrations", "postgres", "*_a_tenant_needs_a_grant_for_a_service.sql"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("UNMEASURED: globbing the PostgreSQL migration: %v %v", matches, err)
	}
	src, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatalf("UNMEASURED: reading %s: %v", matches[0], err)
	}
	for _, l := range strings.Split(string(src), "\n") {
		trimmed := strings.TrimSpace(l)
		if strings.HasPrefix(trimmed, "service ") && !strings.HasPrefix(trimmed, "--") {
			if strings.Contains(trimmed, "COLLATE") {
				t.Fatalf("the PostgreSQL service column carries a COLLATE, which its deterministic default does not need: %q", trimmed)
			}
			if !strings.HasPrefix(trimmed, "service text") {
				t.Fatalf("the PostgreSQL service column is %q; want plain text", trimmed)
			}
			return
		}
	}
	t.Fatal("UNMEASURED: no 'service' column line in the PostgreSQL migration")
}
