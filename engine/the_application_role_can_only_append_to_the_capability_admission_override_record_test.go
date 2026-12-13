package engine

import (
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4946 slice 3b: append-only is a privilege on PostgreSQL and SQL Server, read from the
// catalog rather than through the harness's stand-in role, which is granted by the harness and
// would only prove what it says. MySQL has no per-table privilege model here, so it is not a
// subtest: the migration's comment says so.
func TestTheApplicationRoleCanOnlyAppendToTheCapabilityAdmissionOverrideRecord(t *testing.T) {
	t.Run("postgres", func(t *testing.T) {
		db := testutil.TestDB(t, testutil.DialectPostgres)
		t.Cleanup(func() { db.Close() })
		testutil.SetupFullSchema(t, db, testutil.DialectPostgres)
		for priv, want := range map[string]bool{"SELECT": true, "INSERT": true, "UPDATE": false, "DELETE": false} {
			var has bool
			if err := db.QueryRow(`SELECT has_table_privilege('cleat_app', 'admin.capability_admission_overrides', $1)`, priv).Scan(&has); err != nil {
				t.Fatalf("has_table_privilege %s: %v", priv, err)
			}
			if has != want {
				t.Errorf("cleat_app %s on admin.capability_admission_overrides = %v, want %v", priv, has, want)
			}
		}
	})
	t.Run("mssql", func(t *testing.T) {
		db := testutil.TestDB(t, testutil.DialectMSSQL)
		t.Cleanup(func() { db.Close() })
		testutil.SetupFullSchema(t, db, testutil.DialectMSSQL)
		// Both DENYs, as 008 does for plugin_dep_overrides: cleat_app_role can otherwise UPDATE.
		for _, perm := range []string{"UPDATE", "DELETE"} {
			var state string
			err := db.QueryRow(`
				SELECT state_desc FROM sys.database_permissions
				WHERE class = 1 AND major_id = OBJECT_ID(N'admin.capability_admission_overrides')
				  AND grantee_principal_id = DATABASE_PRINCIPAL_ID(N'cleat_app_role') AND permission_name = @p1`, perm).Scan(&state)
			if err != nil || state != "DENY" {
				t.Errorf("cleat_app_role %s on admin.capability_admission_overrides: state %q err %v, want DENY", perm, state, err)
			}
		}
	})
}
