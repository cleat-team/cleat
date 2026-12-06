package engine

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

func TestRetentionSweepRecordsAreTenantIsolated(t *testing.T) {
	db := bootstrapScratchDB(t, "cleat_sweep_record_rls")
	const a = "aaaaaaaa-0000-4000-8000-000000003707"
	const b = "bbbbbbbb-0000-4000-8000-000000003707"
	insert := `INSERT INTO workflow_retention_sweeps (tenant_id, arm, cutoff, swept_at) VALUES ($1, 'events', now(), now())`
	asRole(t, db, "cleat_app", a, true, func(tx *sql.Tx) {
		var bypass, super bool
		if err := tx.QueryRow(`SELECT rolbypassrls, rolsuper FROM pg_roles WHERE rolname=current_user`).Scan(&bypass, &super); err != nil {
			t.Fatal(err)
		}
		if bypass || super {
			t.Fatal("RLS fixture bypasses policies")
		}
		if _, err := tx.Exec(insert, a); err != nil {
			t.Fatal(err)
		}
	})
	for _, tc := range []struct {
		tenant string
		want   int
	}{{a, 1}, {b, 0}} {
		asRole(t, db, "cleat_app", tc.tenant, false, func(tx *sql.Tx) {
			var n int
			if err := tx.QueryRow(`SELECT count(*) FROM workflow_retention_sweeps WHERE tenant_id=$1`, a).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != tc.want {
				t.Fatalf("as %s read %d want %d", tc.tenant, n, tc.want)
			}
		})
	}
	asRole(t, db, "cleat_app", b, false, func(tx *sql.Tx) {
		_, err := tx.Exec(`INSERT INTO workflow_retention_sweeps (tenant_id, arm, cutoff, swept_at) VALUES ($1, 'completed', now(), now())`, a)
		if err == nil || !strings.Contains(err.Error(), "row-level security") {
			t.Fatalf("want RLS refusal, got %v", err)
		}
	})
	asRole(t, db, "cleat_app", b, false, func(tx *sql.Tx) {
		res, err := tx.Exec(`UPDATE workflow_retention_sweeps SET cutoff=now() WHERE tenant_id=$1`, a)
		if err != nil {
			t.Fatal(err)
		}
		n, err := res.RowsAffected()
		if err != nil || n != 0 {
			t.Fatalf("cross-tenant update: %d %v", n, err)
		}
	})
}

func TestRetentionCutoffUsesTheDeletionStatementsPrecision(t *testing.T) {
	db := bootstrapScratchDB(t, "cleat_sweep_record_precision")
	store := NewPostgresStore(db)
	ctx := context.Background()
	at := time.Date(2026, 12, 6, 12, 0, 0, 123456789, time.UTC)
	if err := store.RecordRetentionSweep(ctx, RetentionSweepRecord{Arm: RetentionArmEvents, Cutoff: at, SweptAt: at}); err != nil {
		t.Fatal(err)
	}
	var got, want time.Time
	if err := db.QueryRowContext(ctx, `SELECT cutoff, $1::timestamptz FROM workflow_retention_sweeps WHERE tenant_id=$2 AND arm='events'`, at, store.tenantID).Scan(&got, &want); err != nil {
		t.Fatal(err)
	}
	if !got.Equal(want) {
		t.Fatalf("record %v differs from deletion parameter %v", got, want)
	}
}
