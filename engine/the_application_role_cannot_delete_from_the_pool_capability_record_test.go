package engine

import (
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4946 slice 3a: "nothing deletes from the pool capability record" is a PRIVILEGE, not
// only a promise in the migration's comment. Mirrors
// TestTheApplicationRoleCannotDeleteFromThePluginNameRegistry for the new table.
func TestTheApplicationRoleCannotDeleteFromThePoolCapabilityRecord(t *testing.T) {
	t.Run("postgres", func(t *testing.T) {
		db := testutil.TestDB(t, testutil.DialectPostgres)
		t.Cleanup(func() { db.Close() })
		testutil.SetupFullSchema(t, db, testutil.DialectPostgres)
		want := map[string]bool{"SELECT": true, "INSERT": true, "UPDATE": true, "DELETE": false}
		for priv, allowed := range want {
			var has bool
			if err := db.QueryRow(`SELECT has_table_privilege('cleat_app', 'admin.registered_capabilities', $1)`, priv).Scan(&has); err != nil {
				t.Fatalf("has_table_privilege %s: %v", priv, err)
			}
			if has != allowed {
				t.Errorf("cleat_app %s on admin.registered_capabilities = %v, want %v", priv, has, allowed)
			}
		}
	})
	t.Run("mssql", func(t *testing.T) {
		db := testutil.TestDB(t, testutil.DialectMSSQL)
		t.Cleanup(func() { db.Close() })
		testutil.SetupFullSchema(t, db, testutil.DialectMSSQL)
		var state string
		err := db.QueryRow(`
			SELECT state_desc FROM sys.database_permissions
			WHERE class = 1 AND major_id = OBJECT_ID(N'admin.registered_capabilities')
			  AND grantee_principal_id = DATABASE_PRINCIPAL_ID(N'cleat_app_role') AND permission_name = N'DELETE'`).Scan(&state)
		if err != nil {
			t.Fatalf("read the DELETE permission: %v (no row means DELETE is not denied)", err)
		}
		if state != "DENY" {
			t.Errorf("cleat_app_role DELETE on admin.registered_capabilities is %s, want DENY", state)
		}
	})
}
