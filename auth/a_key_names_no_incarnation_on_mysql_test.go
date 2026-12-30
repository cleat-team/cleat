package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#3552 S5e-1, D41. MySQL has no admin.tenants, so TenantStore there authenticates exactly as it did and
// reports NO incarnation: not zero, none. The statement is the shipped one, byte for byte
// (TestTheKeyStatementJoinsTheTenantRow). The engine's MySQLStore is not an IncarnationResolver either.
func TestTheKeyNamesNoIncarnationOnMySQL(t *testing.T) {
	db := testutil.TestDB(t, testutil.DialectMySQL)
	ts, err := NewTenantStoreForDialect(db, DialectMySQL)
	if err != nil {
		t.Fatal(err)
	}
	tenantID := seedTenant(t, db, DialectMySQL, "incarnation")
	raw := GenerateAPIKey()
	hash := seedAPIKey(t, db, DialectMySQL, tenantID, raw, apiKeyFixture{})
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM tenant_api_keys WHERE key_hash = ?`, hash) })

	rk, err := ts.ResolveAPIKeyIncarnation(context.Background(), hash)
	if err != nil {
		t.Fatalf("the key does not authenticate: %v", err)
	}
	if rk.TenantID != tenantID || rk.KeyID.String() == "00000000-0000-0000-0000-000000000000" {
		t.Errorf("resolved %+v, want tenant %s and a key id", rk, tenantID)
	}
	if rk.HasIncarnation || rk.Incarnation != 0 {
		t.Errorf("MySQL reported an incarnation: %+v", rk)
	}

	var have bool
	h := MiddlewareWithMux(ts, true, nil)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, have = TenantIncarnationFromContext(r.Context())
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/anything", nil)
	req.Header.Set("Authorization", "Bearer "+raw)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || have {
		t.Errorf("status %d, incarnation on the context %v, want 200 and none", rec.Code, have)
	}

	if _, ok := any(engine.NewMySQLStore(db)).(IncarnationResolver); ok {
		t.Error("engine.MySQLStore satisfies IncarnationResolver")
	}
}
