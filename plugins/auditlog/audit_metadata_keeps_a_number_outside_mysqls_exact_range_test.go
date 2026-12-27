package auditlog

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/plugin"
)

// TestAuditMetadataKeepsANumberOutsideMySQLsExactRange is cleat#3884 on every dialect.
//
// A 30-digit integer and a 23-digit fraction are both outside what MySQL's JSON type keeps exactly,
// and it stored them respelled (1.2345678901234566e29) until audit_events.metadata became LONGTEXT.
// The record then said a different number than the caller wrote. PostgreSQL's JSONB and SQL Server's
// NVARCHAR(MAX) never did, so those two are the control: the same assertion holds on all three, and a
// dialect that fails it is a regression there, not a difference.
//
// Asserted on three readings of one row, because they are three code paths: the stored text, the
// verify pass (which hashes the stored text) and the export (whose canonical metadata a consumer
// re-hashes without a database). The insert-time hash is the one chain_store.go computes from the
// stored text; verify passing is what says the export's reading agrees with it.
func TestAuditMetadataKeepsANumberOutsideMySQLsExactRange(t *testing.T) {
	const meta = `{"x":123456789012345678901234567890,"d":0.12345678901234567890123}`
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		ctx := context.Background()
		p := e.plugin()
		tenant := uuid.New()
		if err := p.appendChained(plugin.ForTenant(ctx, tenant), chainEvent{
			tenantID: tenant, method: "POST", path: "/exact-number", statusCode: 200, metadata: meta,
		}); err != nil {
			t.Fatalf("appendChained: %v", err)
		}

		var stored string
		e.scan(tenant, `SELECT metadata FROM audit_events WHERE tenant_id = $1`, []any{tenant.String()}, &stored)
		if !hasNumber(t, stored, "x", "123456789012345678901234567890") ||
			!hasNumber(t, stored, "d", "0.12345678901234567890123") {
			t.Errorf("the stored metadata is %s, want both numbers exactly as written", stored)
		}

		if rep := e.verify(tenant); !rep.OK() || rep.Checked != 1 {
			t.Fatalf("verify: %+v (break %+v), want 1 row checked and no break", rep, rep.Break)
		}

		var exported *exportEvent
		if err := ExportTenant(ctx, e.admin(), e.d.dialect, tenant, ExportOptions{}, func(l []byte) error {
			var ev exportEvent
			if err := json.Unmarshal(l, &ev); err != nil {
				return err
			}
			if ev.Type == "event" {
				exported = &ev
			}
			return nil
		}); err != nil {
			t.Fatalf("ExportTenant: %v", err)
		}
		if exported == nil {
			t.Fatal("the export carried no event")
		}
		want, err := canonicalJSON(stored)
		if err != nil {
			t.Fatal(err)
		}
		if string(exported.Metadata) != want {
			t.Errorf("exported metadata %s, want canonicalJSON of the stored text %s", exported.Metadata, want)
		}
		if !strings.Contains(string(exported.Metadata), "123456789012345678901234567890") {
			t.Errorf("the export lost the 30 digits: %s", exported.Metadata)
		}
	})
}

// hasNumber reports whether the JSON object text holds key with exactly the number token want,
// read with UseNumber so a float64 cannot make a respelled number look equal.
func hasNumber(t *testing.T, text, key, want string) bool {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("stored metadata %q is not JSON: %v", text, err)
	}
	n, ok := m[key].(json.Number)
	return ok && n.String() == want
}
