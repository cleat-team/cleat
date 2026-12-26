package main

import (
	"encoding/base64"
	"io"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/lib/pq"
)

func TestResealBindsThePayloadTenantForProjectionCleanup(t *testing.T) {
	db, ctx, _ := compactionResealFixture(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	const run, otherRun = "reseal-sort", "reseal-sort-other"
	const tenant, otherTenant = sixTablesTenant, resealTenant
	seedSixTablesFixture(t, db, ctx, tenant, run)
	seedSixTablesFixture(t, db, ctx, otherTenant, otherRun)
	for _, tenantID := range []string{tenant, otherTenant} {
		store := engine.NewPostgresStore(db).WithTenant(tenantID)
		err := store.DeployWorkflowDef(ctx, &engine.WorkflowDef{Name: "reseal-sort-def", Version: 1,
			ABIVersion: 1, MinVersion: 1, WASMBytes: []byte{0}, SortableStateKeys: []string{"rank"}})
		if err != nil {
			t.Fatal(err)
		}
	}
	const marker = `SELECT EXISTS(SELECT 1 FROM payload_encryption_ever_enabled)`
	var wasMarked bool
	if err := db.QueryRow(marker).Scan(&wasMarked); err != nil {
		t.Fatal(err)
	}
	exec(`DELETE FROM payload_encryption_ever_enabled`)
	if wasMarked {
		t.Cleanup(func() { markEncryptionEverEnabled(t, db, ctx) })
	}
	oldKey, err := base64.StdEncoding.DecodeString(resealKey(t))
	if err != nil {
		t.Fatal(err)
	}
	newKey, err := base64.StdEncoding.DecodeString(resealKey(t))
	if err != nil {
		t.Fatal(err)
	}
	ring, err := engine.NewKeyRing(engine.VersionedKey{Version: 2, Key: newKey}, engine.VersionedKey{Version: 1, Key: oldKey})
	if err != nil {
		t.Fatal(err)
	}
	enc, err := engine.NewPayloadEncryptionWithRing(ring)
	if err != nil {
		t.Fatal(err)
	}
	oldEnc, err := engine.NewPayloadEncryption(base64.StdEncoding.EncodeToString(oldKey))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := oldEnc.Encrypt(tenant, []byte(`{"rank":"secret"}`))
	if err != nil {
		t.Fatal(err)
	}
	legacy := `"` + base64.StdEncoding.EncodeToString(sealed) + `"`
	exec(`UPDATE workflow_payloads SET def_name = 'reseal-sort-def', def_version = 1,
		query_state = $2::jsonb WHERE id = $1`, run, legacy)
	exec(`UPDATE workflow_payloads SET def_name = 'reseal-sort-def', def_version = 1,
		query_state = '{"rank":"other"}' WHERE id = $1`, otherRun)
	exec(`INSERT INTO workflow_state_sort (tenant_id, run_id, state_key, sort_bytes)
		VALUES ($1,$2,'rank',decode('61','hex'))`, tenant, run)

	var owner string
	if err := db.QueryRow(`SELECT current_user`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	// Run the definer as a NOBYPASSRLS principal to expose an unset tenant.
	// Grant just the projection permission this fixture's delete path needs.
	exec(`GRANT DELETE ON workflow_state_sort TO cleat_app`)
	exec(`ALTER FUNCTION state_sort_project() OWNER TO cleat_app`)
	t.Cleanup(func() {
		exec(`ALTER FUNCTION state_sort_project() OWNER TO ` + pq.QuoteIdentifier(owner))
		exec(`REVOKE DELETE ON workflow_state_sort FROM cleat_app`)
	})

	_, result, err := resealSensitiveTables(ctx, db, enc, false, io.Discard)
	if err != nil || result.Rewrote != 1 {
		t.Fatalf("rekeying the payload: rewrote %d, err %v", result.Rewrote, err)
	}
	var got string
	if err := db.QueryRow(`SELECT query_state::text FROM workflow_payloads WHERE id = $1`, run).Scan(&got); err != nil || got == legacy {
		t.Fatalf("query_state was not rekeyed: %v", err)
	}
	var ownCount, otherCount int
	if err := db.QueryRow(`SELECT count(*) FILTER (WHERE run_id = $1), count(*) FILTER (WHERE run_id = $2)
		FROM workflow_state_sort`, run, otherRun).Scan(&ownCount, &otherCount); err != nil || ownCount != 0 || otherCount != 1 {
		t.Fatalf("projected rows after reseal: %d for rotated run, %d for other run, err %v", ownCount, otherCount, err)
	}
}
