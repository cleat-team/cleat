package auth

import (
	"strings"
	"testing"
)

// cleat#3552 S5e-1. The statement text, with no database: the incarnation comes from a LEFT JOIN (so the set
// of keys that authenticate is today's), SQL Server holds the key row with REPEATABLEREAD, and MySQL's text is
// the one that shipped, byte for byte. A database test (TestTheKeyNamesItsIncarnation) measures what the
// statements DO; this pins what they SAY, so a hint dropped on a dialect with no database in a job is seen.
func TestTheKeyStatementJoinsTheTenantRow(t *testing.T) {
	for _, d := range []string{DialectPostgres, DialectMSSQL} {
		s := resolveAPIKeyStmt(d)
		if !strings.Contains(s, "LEFT JOIN admin.tenants t ON t.tenant_id = k.tenant_id") {
			t.Errorf("%s: not a LEFT JOIN of admin.tenants on the key's tenant: %s", d, s)
		}
		if strings.Contains(s, "INNER JOIN") {
			t.Errorf("%s: an inner join would change which keys authenticate: %s", d, s)
		}
		if !strings.Contains(s, "t.incarnation") {
			t.Errorf("%s: the statement does not return the incarnation: %s", d, s)
		}
	}
	if s := resolveAPIKeyStmt(DialectMSSQL); !strings.Contains(s, "admin.tenant_api_keys k WITH (REPEATABLEREAD)") {
		t.Errorf("SQL Server: the key table is not read WITH (REPEATABLEREAD): %s", s)
	}
	if s := resolveAPIKeyStmt(DialectPostgres); strings.Contains(s, "REPEATABLEREAD") {
		t.Errorf("PostgreSQL carries a SQL Server hint: %s", s)
	}
	const shipped = `SELECT tenant_id, key_id, act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds FROM tenant_api_keys WHERE key_hash = ? AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at > NOW(6))`
	if s := resolveAPIKeyStmt(DialectMySQL); s != shipped {
		t.Errorf("MySQL's statement changed (D41): %s", s)
	}
}
