package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4946 slice 3b: each use of the capability-admission override is a durable row, written
// through the real recorder on all three dialects, round-tripping every field. Nothing missing
// is an error rather than an empty row: the row exists to say what was bypassed.
func TestACapabilityAdmissionOverrideIsRecordedInADurableRow(t *testing.T) {
	for _, tc := range []struct {
		name     string
		tdialect testutil.Dialect
		edialect Dialect
	}{
		{"postgres", testutil.DialectPostgres, DialectPostgres},
		{"mysql", testutil.DialectMySQL, DialectMySQL},
		{"mssql", testutil.DialectMSSQL, DialectMSSQL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testutil.TestDB(t, tc.tdialect)
			t.Cleanup(func() { db.Close() })
			testutil.SetupFullSchema(t, db, tc.tdialect)
			ctx := context.Background()
			reg := &CapabilityRecord{DB: db, Dialect: tc.edialect}
			tbl := tc.edialect.capabilityAdmissionOverridesTable()

			def := fmt.Sprintf("cap-override-%d-%s", time.Now().UnixNano(), tc.name)
			t.Cleanup(func() {
				_, _ = db.Exec(`DELETE FROM `+tbl+` WHERE definition_name = `+tc.edialect.placeholder(1), def)
			})
			count := func() int {
				var n int
				if err := db.QueryRow(`SELECT count(*) FROM `+tbl+` WHERE definition_name = `+tc.edialect.placeholder(1), def).Scan(&n); err != nil {
					t.Fatalf("count the override rows: %v", err)
				}
				return n
			}
			if count() != 0 {
				t.Fatal("rows exist before anything was recorded, so the assertions below would prove nothing")
			}

			// Nothing missing is nothing to record, and is an error rather than an empty row.
			if err := reg.RecordCapabilityAdmissionOverride(ctx, CapabilityOverride{TenantID: "t", Definition: def, Version: 1, Via: "rest"}); err == nil {
				t.Error("an override with nothing missing recorded without error")
			}
			if count() != 0 {
				t.Fatalf("%d rows written for an override with nothing missing", count())
			}

			err := reg.RecordCapabilityAdmissionOverride(ctx, CapabilityOverride{
				TenantID: "tenant-uuid-1", Definition: def, Version: 4, Via: "rest", Actor: "operator-x",
				Missing: []MissingCapability{
					{ID: "call.cleat_fetch", Code: CapabilityCodeDisabledByDeployment, Detail: "disabled by --enable-workflow-fetch"},
					{ID: "call.cleat_sleep", Code: CapabilityCodeTierLacks, Detail: detailNoServedRow},
				},
			})
			if err != nil {
				t.Fatalf("RecordCapabilityAdmissionOverride: %v", err)
			}
			var tenant, via, actor, missing string
			var version int
			var at time.Time
			if err := db.QueryRow(`SELECT for_tenant_id, definition_version, via, actor, missing_capabilities, occurred_at FROM `+tbl+` WHERE definition_name = `+tc.edialect.placeholder(1), def).
				Scan(&tenant, &version, &via, &actor, &missing, &at); err != nil {
				t.Fatalf("read the row back: %v", err)
			}
			if tenant != "tenant-uuid-1" || version != 4 || via != "rest" || actor != "operator-x" {
				t.Errorf("row = tenant %q version %d via %q actor %q, lost something it was given", tenant, version, via, actor)
			}
			if time.Since(at) > time.Minute || time.Until(at) > time.Minute {
				t.Errorf("occurred_at = %v, not stamped now", at)
			}
			// The JSON is the declared wire shape: id, code and detail, never Go field names.
			var got []map[string]string
			if err := json.Unmarshal([]byte(missing), &got); err != nil || len(got) != 2 {
				t.Fatalf("missing_capabilities = %q (err %v), want a two-entry JSON array", missing, err)
			}
			if got[0]["id"] != "call.cleat_fetch" || got[0]["code"] != CapabilityCodeDisabledByDeployment ||
				got[1]["id"] != "call.cleat_sleep" || got[1]["code"] != CapabilityCodeTierLacks {
				t.Errorf("missing_capabilities = %q, want both ids with their codes under id/code", missing)
			}
		})
	}
}
