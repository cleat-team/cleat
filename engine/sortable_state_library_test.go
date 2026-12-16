package engine

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestLibraryInstallPreservesSortableStateDeclarations(t *testing.T) {
	t.Run("postgres", func(t *testing.T) {
		testLibraryInstallSortableState(t, newPostgresLibRig(t), "CAST(? AS text[])", "{rank}")
	})
	t.Run("mssql", func(t *testing.T) {
		rig := newMSSQLLibRig(t)
		// This fixture column represents a later SQL Server schema. The SQL
		// that installs a library must preserve the column through a refresh.
		rig.exec(t, "", `ALTER TABLE dbo.workflow_defs ADD sortable_state_keys nvarchar(600) NULL`)
		t.Cleanup(func() { rig.exec(t, "", `ALTER TABLE dbo.workflow_defs DROP COLUMN sortable_state_keys`) })
		testLibraryInstallSortableState(t, rig, "?", `["rank"]`)
	})
}

func testLibraryInstallSortableState(t *testing.T, rig *libInstallRig, declarationParam, declaration string) {
	t.Helper()
	tenant := uuid.NewString()
	library := "state-sort-lib-" + uuid.NewString()
	t.Cleanup(func() { rig.cleanup([]string{tenant}, library) })
	rig.registerPlugins(t, "slack-notify")
	bundles := []string{"1.0.0", "2.0.0"}
	for i, version := range bundles {
		rig.exec(t, "", `INSERT INTO library.bundles (library, bundle_version, published_by) VALUES (?, ?, 'tester')`, library, version)
		member := libMember{name: library + "/member", version: i + 1, exposure: "internal", variant: i + 1}
		rig.seedMember(t, library, member)
		rig.exec(t, "", `INSERT INTO library.bundle_members (library, bundle_version, name, version)
			VALUES (?, ?, ?, ?)`, library, version, member.name, member.version)
	}
	rig.exec(t, tenant, `INSERT INTO workflow_defs (tenant_id, name, version, library, sortable_state_keys)
		VALUES (?, ?, 1, ?, `+declarationParam+`)`, tenant, library+"/member", library, declaration)
	for _, version := range bundles {
		if _, err := rig.store(tenant).InstallLibraryBundle(context.Background(), InstallLibraryRequest{
			Library: library, BundleVersion: version,
		}); err != nil {
			t.Fatal(err)
		}
	}
	rows := rig.query(t, tenant, `SELECT version, `+rig.text("sortable_state_keys")+` AS keys FROM workflow_defs
		WHERE tenant_id = ? AND name = ? ORDER BY version`, tenant, library+"/member")
	if len(rows) != 2 || rows[0]["keys"] != declaration || rows[1]["keys"] != "<NULL>" {
		t.Fatalf("refresh must preserve the existing set and insert NULL for a new version: %v", rows)
	}
}
