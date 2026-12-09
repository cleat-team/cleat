package main

import (
	"context"
	"database/sql"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/google/uuid"
)

// cleat#4514 S3: where the allowlist is read, and how the check is proven. subjectTokenAllowHost is the
// pre-check the verifier runs before it starts a request for a host. It reads the SAME rows the dial guard
// reads (engine.TenantEgressStore over admin.tenant_egress_allow, written by `cleatctl egress-allow`), so this
// test seeds rows the way that command writes them and asks through the real store, on every dialect.

func seedEgressRow(t *testing.T, db *sql.DB, dialect engine.Dialect, tenant uuid.UUID, host string) {
	t.Helper()
	var stmt string
	switch dialect {
	case engine.DialectMySQL:
		stmt = `INSERT INTO tenant_egress_allow (tenant_id, host) VALUES (?, ?)`
	case engine.DialectMSSQL:
		stmt = `INSERT INTO admin.tenant_egress_allow (tenant_id, host) VALUES (@p1, @p2)`
	default:
		stmt = `INSERT INTO admin.tenant_egress_allow (tenant_id, host) VALUES ($1, $2)`
	}
	if _, err := db.Exec(stmt, tenant.String(), host); err != nil {
		t.Fatalf("seed egress row %q (%s): %v", host, dialect, err)
	}
}

func seedEgressTenant(t *testing.T, db *sql.DB, dialect engine.Dialect) uuid.UUID {
	t.Helper()
	if dialect == engine.DialectMySQL {
		return uuid.MustParse(engine.DefaultTenantUUID) // one tenant per database; it exists
	}
	id := uuid.New()
	stmt := `INSERT INTO admin.tenants (tenant_id, name) VALUES ($1, $2)`
	if dialect == engine.DialectMSSQL {
		stmt = `INSERT INTO admin.tenants (tenant_id, name) VALUES (@p1, @p2)`
	}
	if _, err := db.Exec(stmt, id.String(), "egress-"+id.String()); err != nil {
		t.Fatalf("seed tenant (%s): %v", dialect, err)
	}
	return id
}

func TestTheSubjectTokenEgressCheckReadsTheTenantsAllowlistOnEveryDialect(t *testing.T) {
	for _, d := range []engine.Dialect{engine.DialectPostgres, engine.DialectMySQL, engine.DialectMSSQL} {
		t.Run(string(d), func(t *testing.T) {
			db := testutil.TestDB(t, testutil.Dialect(string(d)))
			tenantA := seedEgressTenant(t, db, d)
			tenantB := uuid.New() // a tenant with no allow rows at all
			// The table may hold rows from an earlier test on a long-lived database; this test owns tenant A.
			for _, h := range []string{"idp.example", "keys.example", "10.0.0.1", "127.0.0.1"} {
				seedEgressRow(t, db, d, tenantA, h)
			}
			t.Cleanup(func() {
				stmt := `DELETE FROM admin.tenant_egress_allow WHERE tenant_id = $1`
				switch d {
				case engine.DialectMySQL:
					stmt = `DELETE FROM tenant_egress_allow WHERE tenant_id = ?`
				case engine.DialectMSSQL:
					stmt = `DELETE FROM admin.tenant_egress_allow WHERE tenant_id = @p1`
				}
				_, _ = db.Exec(stmt, tenantA.String())
			})

			store := &engine.TenantEgressStore{DB: db, Dialect: d}
			api := &apiServer{worker: &Worker{egressAllow: store}}
			ask := func(a *apiServer, tenant uuid.UUID, host string) (bool, error) {
				return a.subjectTokenAllowHost(tenant)(context.Background(), host)
			}

			for _, c := range []struct {
				name   string
				tenant uuid.UUID
				host   string
				want   bool
			}{
				{"tenant A's own host", tenantA, "idp.example", true},
				{"tenant A's second host", tenantA, "keys.example", true},
				{"a host tenant A did not list", tenantA, "other.example", false},
				{"a tenant with no rows asks for a host another tenant listed", tenantB, "idp.example", false},
				{"an IPv4 literal on tenant A's list is still refused", tenantA, "10.0.0.1", false},
				{"a loopback literal on tenant A's list is still refused", tenantA, "127.0.0.1", false},
				{"an IPv6 literal is refused", tenantA, "::1", false},
			} {
				got, err := ask(api, c.tenant, c.host)
				if err != nil || got != c.want {
					t.Errorf("%s: (%v, %v), want (%v, nil)", c.name, got, err, c.want)
				}
			}

			// The operator's list narrows the tenant's: a host it excludes is denied even for A, and a host it
			// includes is still subject to A's own list.
			api.worker.operatorEgress = engine.NewHostAllowlist("keys.example")
			if got, err := ask(api, tenantA, "idp.example"); err != nil || got {
				t.Errorf("a host the operator list excludes, for tenant A: (%v, %v), want (false, nil)", got, err)
			}
			if got, err := ask(api, tenantA, "keys.example"); err != nil || !got {
				t.Errorf("a host both lists permit: (%v, %v), want (true, nil)", got, err)
			}
			if got, err := ask(api, tenantB, "keys.example"); err != nil || got {
				t.Errorf("an operator-permitted host a tenant did not list: (%v, %v), want (false, nil)", got, err)
			}
			api.worker.operatorEgress = nil // unset means allow: the tenant's list alone decides
			if got, err := ask(api, tenantA, "idp.example"); err != nil || !got {
				t.Errorf("an unset operator list: (%v, %v), want (true, nil)", got, err)
			}

			// No store, or no worker, denies: the same default the guest guard has.
			if got, err := ask(&apiServer{worker: &Worker{}}, tenantA, "idp.example"); err != nil || got {
				t.Errorf("a nil egressAllow: (%v, %v), want (false, nil)", got, err)
			}
			if got, err := ask(&apiServer{}, tenantA, "idp.example"); err != nil || got {
				t.Errorf("a nil worker: (%v, %v), want (false, nil)", got, err)
			}

			// A read error is returned, not swallowed into a denial: the verifier answers it 503. A cancelled
			// context makes the read fail on a store with nothing cached for the tenant.
			cancelled, cancel := context.WithCancel(context.Background())
			cancel()
			fresh := &apiServer{worker: &Worker{egressAllow: &engine.TenantEgressStore{DB: db, Dialect: d}}}
			if ok, err := fresh.subjectTokenAllowHost(uuid.New())(cancelled, "idp.example"); err == nil || ok {
				t.Errorf("a store that cannot be read: (%v, %v), want (false, an error)", ok, err)
			}
		})
	}
}
