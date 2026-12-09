package auth

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4514 S3: a grant set at mint is stored, listed, and loaded by the resolver, on every dialect; one
// that is refused inserts nothing; a key minted without one reads as having none.
func TestAKeyIsMintedWithAnOnBehalfGrantOnEveryDialect(t *testing.T) {
	for _, dialect := range []string{DialectPostgres, DialectMySQL, DialectMSSQL} {
		t.Run(dialect, func(t *testing.T) {
			db := testutil.TestDB(t, testutil.Dialect(dialect))
			ts, err := NewTenantStoreForDialect(db, dialect)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			tenantID := seedTenant(t, db, dialect, "mint-grant-"+dialect)

			grant := OnBehalfGrant{Issuer: "https://idp.example/tenant1", Audience: "client-app", MaxAge: 15 * time.Minute}
			with, withSecret, err := ts.MintKey(ctx, tenantID, "with grant", nil, &grant)
			if err != nil {
				t.Fatalf("mint with grant: %v", err)
			}
			if with.OnBehalf == nil || *with.OnBehalf != grant {
				t.Errorf("minted key's grant = %+v, want %+v", with.OnBehalf, grant)
			}
			without, withoutSecret, err := ts.MintKey(ctx, tenantID, "no grant", nil, nil)
			if err != nil {
				t.Fatalf("mint without grant: %v", err)
			}
			if without.OnBehalf != nil {
				t.Errorf("a key minted without a grant came back with %+v", without.OnBehalf)
			}

			// Listed.
			keys, err := ts.ListKeys(ctx, tenantID)
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			byID := map[string]TenantKey{}
			for _, k := range keys {
				byID[k.KeyID.String()] = k
			}
			if g := byID[with.KeyID.String()].OnBehalf; g == nil || *g != grant {
				t.Errorf("listed grant = %+v, want %+v", g, grant)
			}
			if g := byID[without.KeyID.String()].OnBehalf; g != nil {
				t.Errorf("a key with no grant listed with %+v", g)
			}

			// Resolved: through the one statement the middleware uses.
			_, key, on, iss, aud, age, err := ts.ResolveAPIKeyGrant(ctx, sha256Hash(withSecret))
			if err != nil || key != with.KeyID || !on || iss != grant.Issuer || aud != grant.Audience || age != 900 {
				t.Errorf("resolved grant = (%s, %v, %q, %q, %d, %v)", key, on, iss, aud, age, err)
			}
			if _, _, on, _, _, _, err := ts.ResolveAPIKeyGrant(ctx, sha256Hash(withoutSecret)); err != nil || on {
				t.Errorf("a key with no grant resolved with the flag %v (err %v)", on, err)
			}

			// A refused grant inserts nothing.
			count := func() int {
				var n int
				q := map[string]string{
					DialectPostgres: `SELECT count(*) FROM admin.tenant_api_keys WHERE tenant_id = $1`,
					DialectMySQL:    `SELECT count(*) FROM tenant_api_keys WHERE tenant_id = ?`,
					DialectMSSQL:    `SELECT COUNT(*) FROM admin.tenant_api_keys WHERE tenant_id = @p1`,
				}[dialect]
				if err := db.QueryRow(q, tenantID.String()).Scan(&n); err != nil && !errors.Is(err, sql.ErrNoRows) {
					t.Fatal(err)
				}
				return n
			}
			before := count()
			bad := OnBehalfGrant{Issuer: "http://idp.example", Audience: "x", MaxAge: time.Minute}
			if _, _, err := ts.MintKey(ctx, tenantID, "refused", nil, &bad); !errors.Is(err, ErrInvalidOnBehalfGrant) {
				t.Errorf("a refused grant: err = %v, want ErrInvalidOnBehalfGrant", err)
			}
			if after := count(); after != before {
				t.Errorf("a refused grant changed the key count %d -> %d", before, after)
			}
		})
	}
}
