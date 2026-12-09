package auth

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4514 S3. GrantResolver is an optional interface, like KeyResolver, so no compiler finds a store
// that lacks it, and a store that LOADS NO GRANT would compile, pass every unit test, and make a key's
// grant read as absent on that deployment: a request carrying the header would answer 403 forever.
//
// The compile-time block proves the method is reachable. It cannot prove it loads anything, so the test
// below seeds real rows (one with a full grant, one with the flag on and no issuer, one with no grant)
// and reads each expected value back from the table, not from the code under test. Its mutant is a store
// whose ResolveAPIKeyGrant returns no grant: it must go red on the value assertion.
var (
	_ GrantResolver = (*TenantStore)(nil)
	_ GrantResolver = (*engine.PostgresStore)(nil)
	_ GrantResolver = (*engine.MySQLStore)(nil)
	_ GrantResolver = (*engine.MSSQLStore)(nil)
	_ GrantResolver = (*engine.ShardedStore)(nil)
)

// setGrantColumns writes the four columns directly, the way a SQL-written grant would be.
func setGrantColumns(t *testing.T, db *sql.DB, dialect string, hash []byte, flag any, issuer, audience any, maxAge any) {
	t.Helper()
	var stmt string
	switch dialect {
	case DialectMySQL:
		stmt = `UPDATE tenant_api_keys SET act_on_behalf = ?, on_behalf_issuer = ?, on_behalf_audience = ?, on_behalf_max_age_seconds = ? WHERE key_hash = ?`
	case DialectMSSQL:
		stmt = `UPDATE admin.tenant_api_keys SET act_on_behalf = @p1, on_behalf_issuer = @p2, on_behalf_audience = @p3, on_behalf_max_age_seconds = @p4 WHERE key_hash = @p5`
	default:
		stmt = `UPDATE admin.tenant_api_keys SET act_on_behalf = $1, on_behalf_issuer = $2, on_behalf_audience = $3, on_behalf_max_age_seconds = $4 WHERE key_hash = $5`
	}
	if _, err := db.Exec(stmt, flag, issuer, audience, maxAge, hash); err != nil {
		t.Fatalf("write grant columns (%s): %v", dialect, err)
	}
}

// storedGrant reads the four columns back, so the expectation comes from the table.
func storedGrant(t *testing.T, db *sql.DB, dialect string, hash []byte) (flag sql.NullBool, issuer, audience sql.NullString, maxAge sql.NullInt64) {
	t.Helper()
	var stmt string
	switch dialect {
	case DialectMySQL:
		stmt = `SELECT act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds FROM tenant_api_keys WHERE key_hash = ?`
	case DialectMSSQL:
		stmt = `SELECT act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds FROM admin.tenant_api_keys WHERE key_hash = @p1`
	default:
		stmt = `SELECT act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds FROM admin.tenant_api_keys WHERE key_hash = $1`
	}
	if err := db.QueryRow(stmt, hash).Scan(&flag, &issuer, &audience, &maxAge); err != nil {
		t.Fatalf("read grant columns back (%s): %v", dialect, err)
	}
	return
}

func TestEveryRealStoreLoadsAnOnBehalfGrant(t *testing.T) {
	for _, dialect := range []string{DialectPostgres, DialectMySQL, DialectMSSQL} {
		t.Run(dialect, func(t *testing.T) {
			db := testutil.TestDB(t, testutil.Dialect(dialect))
			ts, err := NewTenantStoreForDialect(db, dialect)
			if err != nil {
				t.Fatalf("NewTenantStoreForDialect(%q): %v", dialect, err)
			}
			tenantID := seedTenant(t, db, dialect, "grant-"+dialect)

			rawFull, rawNoIssuer, rawNone := GenerateAPIKey(), GenerateAPIKey(), GenerateAPIKey()
			hFull := seedAPIKey(t, db, dialect, tenantID, rawFull, apiKeyFixture{})
			hNoIssuer := seedAPIKey(t, db, dialect, tenantID, rawNoIssuer, apiKeyFixture{})
			hNone := seedAPIKey(t, db, dialect, tenantID, rawNone, apiKeyFixture{})
			// A key with the flag on and NO issuer is what a SQL-written grant can be: the verifier must be
			// able to see it, and refuse it.
			setGrantColumns(t, db, dialect, hFull, true, "https://idp.example/tenant", "client-app-1", 900)
			setGrantColumns(t, db, dialect, hNoIssuer, true, nil, "client-app-2", 60)

			type want struct {
				on               bool
				issuer, audience string
				maxAgeSeconds    int64
				expectGrantOnCtx bool
				raw              string
				hash             []byte
				label            string
			}
			var wants []want
			for _, w := range []want{
				{label: "full grant", raw: rawFull, hash: hFull},
				{label: "flag on, no issuer", raw: rawNoIssuer, hash: hNoIssuer},
				{label: "no grant", raw: rawNone, hash: hNone},
			} {
				flag, iss, aud, age := storedGrant(t, db, dialect, w.hash)
				w.on = flag.Valid && flag.Bool
				w.issuer, w.audience, w.maxAgeSeconds = iss.String, aud.String, age.Int64
				w.expectGrantOnCtx = w.on
				wants = append(wants, w)
			}
			// The fixture must have the shape the assertions below depend on, or they measure nothing.
			if !wants[0].on || wants[0].issuer == "" || wants[0].maxAgeSeconds != 900 {
				t.Fatalf("fixture: full grant row = %+v", wants[0])
			}
			if !wants[1].on || wants[1].issuer != "" {
				t.Fatalf("fixture: no-issuer row = %+v", wants[1])
			}
			if wants[2].on || wants[2].issuer != "" {
				t.Fatalf("fixture: no-grant row = %+v", wants[2])
			}

			var engineStore GrantResolver
			switch dialect {
			case DialectMySQL:
				engineStore = engine.NewMySQLStore(db)
			case DialectMSSQL:
				engineStore = engine.NewMSSQLStore(db)
			default:
				engineStore = engine.NewPostgresStore(db)
			}
			resolvers := map[string]TenantResolver{"auth.TenantStore": ts, "engine store": engineStore}
			if dialect == DialectPostgres {
				pg := engine.NewPostgresStore(db)
				sharded, err := engine.NewShardedStore([]engine.ShardConfig{{Name: "s0"}}, []engine.WorkflowStore{pg}, []func() error{func() error { return nil }})
				if err != nil {
					t.Fatalf("NewShardedStore: %v", err)
				}
				resolvers["engine.ShardedStore"] = sharded
			}

			for name, r := range resolvers {
				t.Run(name, func(t *testing.T) {
					gr, ok := r.(GrantResolver)
					if !ok {
						t.Fatalf("%T does not implement GrantResolver: its keys' grants would read as absent", r)
					}
					for _, w := range wants {
						gotTenant, _, on, iss, aud, age, err := gr.ResolveAPIKeyGrant(context.Background(), w.hash)
						if err != nil {
							t.Fatalf("%s: ResolveAPIKeyGrant: %v", w.label, err)
						}
						if gotTenant != tenantID {
							t.Errorf("%s: tenant = %s, want %s", w.label, gotTenant, tenantID)
						}
						if on != w.on || iss != w.issuer || aud != w.audience || age != w.maxAgeSeconds {
							t.Errorf("%s: grant = (%v, %q, %q, %d), want (%v, %q, %q, %d)",
								w.label, on, iss, aud, age, w.on, w.issuer, w.audience, w.maxAgeSeconds)
						}
						// ResolveAPIKey, which drops the grant, still resolves the same key.
						if _, _, err := gr.ResolveAPIKey(context.Background(), w.hash); err != nil {
							t.Errorf("%s: ResolveAPIKey: %v", w.label, err)
						}
					}

					// Through the middleware: the grant is on the context for the key that has one, and only then.
					var gotGrant OnBehalfGrant
					var haveGrant bool
					h := MiddlewareWithMux(r, true, nil)(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
						gotGrant, haveGrant = OnBehalfGrantFromContext(req.Context())
					}))
					for _, w := range wants {
						gotGrant, haveGrant = OnBehalfGrant{}, false
						req := httptest.NewRequest(http.MethodGet, "/api/anything", nil)
						req.Header.Set("Authorization", "Bearer "+w.raw)
						h.ServeHTTP(httptest.NewRecorder(), req)
						if haveGrant != w.expectGrantOnCtx {
							t.Errorf("%s: grant on the request context = %v, want %v", w.label, haveGrant, w.expectGrantOnCtx)
						}
						if haveGrant && (gotGrant.Issuer != w.issuer || gotGrant.Audience != w.audience ||
							gotGrant.MaxAge != time.Duration(w.maxAgeSeconds)*time.Second) {
							t.Errorf("%s: context grant = %+v", w.label, gotGrant)
						}
					}
				})
			}

			// The disabled and expired clauses live in the SAME statement as the grant (cleat#3623): a revoked
			// grant-holding key must not resolve through the grant method either.
			rawRevoked := GenerateAPIKey()
			hRevoked := seedAPIKey(t, db, dialect, tenantID, rawRevoked, apiKeyFixture{disabledAt: sql.NullTime{Time: time.Now(), Valid: true}})
			setGrantColumns(t, db, dialect, hRevoked, true, "https://idp.example/tenant", "client-app-1", 900)
			if _, _, _, _, _, _, err := ts.ResolveAPIKeyGrant(context.Background(), hRevoked); err == nil {
				t.Error("a revoked key with a grant resolved through ResolveAPIKeyGrant")
			}
		})
	}
}
