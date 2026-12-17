package auth_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/cleat/backendkit"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/internal/tenantdrop"
	droptest "github.com/cleat-team/cleat/internal/tenantdrop/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/plugins/auditlog"
	"github.com/google/uuid"
)

func (f *checkedDropDB) dropReservation(t *testing.T, id uuid.UUID) disposalReservation {
	t.Helper()
	plan, err := f.store.DropPlanHeader(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.store.DropTenant(t.Context(), auth.DropRequest{
		TenantID: id, Schema: "public", DroppedBy: "reservation-fixture",
		Incarnation: &plan.Incarnation, AuditExpectation: &backendkit.AuditExpectation{},
	})
	if err != nil || res.AlreadyDropped || res.Tombstone.Incarnation == nil {
		t.Fatalf("drop reservation: %+v, %v", res, err)
	}
	return disposalReservation{id, res.Tombstone.DroppedAt.Truncate(time.Microsecond), sql.NullInt64{Int64: *res.Tombstone.Incarnation, Valid: true}}
}

func (f *checkedDropDB) releaseReservation(t *testing.T, id uuid.UUID) {
	t.Helper()
	if tomb, err := f.store.DeleteTombstone(t.Context(), id); err != nil || tomb.TenantID != id {
		t.Fatalf("release: %+v, %v", tomb, err)
	}
	f.assertTenant(t, id, 0, 0)
}

func (f *checkedDropDB) disposalPair(t *testing.T, schema string) disposalPair {
	t.Helper()
	pair := disposalPair{
		events: tenantdrop.AuditRelation{Schema: schema, Table: "audit_events"},
		heads:  tenantdrop.AuditRelation{Schema: schema, Table: "audit_chain_heads"},
	}
	for _, rel := range []*tenantdrop.AuditRelation{&pair.events, &pair.heads} {
		query := "SELECT to_regclass($1)::oid"
		if f.dialect == "mssql" {
			query = "SELECT OBJECT_ID(@p1, N'U')"
		}
		if err := f.owner.QueryRowContext(t.Context(), query, disposalQualified(string(f.dialect), *rel)).Scan(&rel.ID); err != nil {
			t.Fatalf("record %s identity: %v", rel.Table, err)
		}
	}
	return pair
}

func (f *checkedDropDB) disposalExport(t *testing.T, id uuid.UUID) []byte {
	t.Helper()
	var buf bytes.Buffer
	for _, stream := range []string{"access", "domain"} {
		err := auditlog.ExportTenant(t.Context(), &engine.SQLDBAdapter{DB: f.runtime, Dialect: f.dialect}, f.dialect, id,
			auditlog.ExportOptions{Stream: stream}, func(line []byte) error {
				_, err := buf.Write(line)
				return err
			})
		if err != nil {
			t.Fatalf("export %s: %v", stream, err)
		}
	}
	return buf.Bytes()
}

func (f *checkedDropDB) disposalRecords(t *testing.T, schema string, id uuid.UUID, beforeExports, afterExports func()) ([]disposalPair, map[string][]byte) {
	t.Helper()
	pair := f.disposalPair(t, schema)
	if beforeExports != nil {
		beforeExports()
	}
	files := f.disposalExport(t, id)
	if second := f.disposalExport(t, id); !bytes.Equal(second, files) {
		t.Fatal("disposal exports disagree")
	}
	if afterExports != nil {
		afterExports()
	}
	if after := f.disposalPair(t, schema); after.events.ID != pair.events.ID || after.heads.ID != pair.heads.ID {
		t.Fatalf("disposal record changed around exports: %+v -> %+v", pair, after)
	}
	return []disposalPair{pair}, map[string][]byte{schema: files}
}

func assertRowsRemain(t *testing.T, f *checkedDropDB, schema, table string, id uuid.UUID, count int64) {
	t.Helper()
	_, err := f.store.DeleteTombstone(t.Context(), id)
	var remain *auth.ErrAuditRowsRemain
	if !errors.As(err, &remain) || remain.Schema != schema || remain.Table != table || remain.Count != count {
		t.Errorf("release = %v, want %s.%s count %d", err, schema, table, count)
	}
	f.assertTenant(t, id, 0, 1)
}

func scopedAuditExec(t *testing.T, f *checkedDropDB, id uuid.UUID, query string, args ...any) {
	t.Helper()
	db := &engine.SQLDBAdapter{DB: f.owner, Dialect: f.dialect}
	if n, err := db.Exec(plugin.ForTenant(t.Context(), id), query, args...); err != nil || n < 1 {
		t.Fatalf("mutate audit fixture (%d rows): %v", n, err)
	}
}

func TestTombstoneReservation(t *testing.T) {
	for _, dialect := range []plugin.Dialect{plugin.DialectPostgres, plugin.DialectMSSQL} {
		t.Run(string(dialect), func(t *testing.T) {
			if _, err := exec.LookPath("python3"); err != nil {
				t.Skip("python3 unavailable for the disposal's reference verifier")
			}
			f := newCheckedDropDB(t, dialect, func(t *testing.T, db *sql.DB) {
				testutil.SetupFullSchema(t, db, testutil.Dialect(dialect))
			})
			schema := f.migrateAudit(t)
			writer, domain := f.auditWriter(t, f.runtime)
			newDrop := func(t *testing.T) disposalReservation {
				t.Helper()
				id := uuid.New()
				f.provision(t, id)
				return f.dropReservation(t, id)
			}
			appendOne := func(t *testing.T, id uuid.UUID, path string, want int) {
				t.Helper()
				recordDropAccess(writer, id, path)
				waitDropEvents(t, f, schema, id, want)
			}
			t.Run("t1i_queued_rows_refuse", func(t *testing.T) {
				res := newDrop(t)
				queued, _ := f.initAuditWriter(t, f.runtime)
				recordDropAccess(queued, res.id, "/queued")
				for range 2 {
					if len(f.eventIDs(t, schema, res.id)) != 0 || countDisposalHeads(t, f, schema, res.id) != 0 {
						t.Fatal("inventory before starting queued writer was nonempty")
					}
				}
				runDropAuditWriter(t, queued)
				ids := waitDropEvents(t, f, schema, res.id, 1)
				assertRowsRemain(t, f, schema, "audit_chain_heads", res.id, 1)
				if !slices.Equal(ids, f.eventIDs(t, schema, res.id)) {
					t.Fatal("refusal changed the queued event")
				}
			})
			t.Run("heads_only_and_events_only", func(t *testing.T) {
				res := newDrop(t)
				appendOne(t, res.id, "/access", 1)
				if err := recordDropDomain(t.Context(), domain, res.id, "domain"); err != nil {
					t.Fatal(err)
				}
				scopedAuditExec(t, f, res.id, "DELETE FROM "+schema+".audit_events WHERE tenant_id = "+f.placeholder(), res.id.String())
				assertRowsRemain(t, f, schema, "audit_chain_heads", res.id, 2)

				eventsOnly := newDrop(t)
				appendOne(t, eventsOnly.id, "/without-head", 1)
				scopedAuditExec(t, f, eventsOnly.id, "DELETE FROM "+schema+".audit_chain_heads WHERE tenant_id = "+f.placeholder(), eventsOnly.id.String())
				assertRowsRemain(t, f, schema, "audit_events", eventsOnly.id, 1)
			})
			t.Run("t1ii_disposal_holds_reservation", func(t *testing.T) {
				res := newDrop(t)
				appendOne(t, res.id, "/dispose", 1)
				rec, files := f.disposalRecords(t, schema, res.id, nil, nil)
				checkReservationWait(t, f, func(hold func()) error {
					return runDisposal(t, f, res, rec, files, hold)
				}, func() error {
					_, err := f.store.DeleteTombstone(t.Context(), res.id)
					return err
				}, nil)
				f.assertTenant(t, res.id, 0, 0)
				f.provision(t, res.id)
				if len(f.eventIDs(t, schema, res.id)) != 0 {
					t.Fatal("reprovisioned tenant inherited disposed rows")
				}
			})
			t.Run("t1iii_release_holds_reservation", func(t *testing.T) {
				res := newDrop(t)
				rec, files := f.disposalRecords(t, schema, res.id, nil, nil)
				releaseDone := make(chan struct{})
				auditReached := false
				checkReservationWait(t, f, func(hold func()) error {
					defer close(releaseDone)
					auth.SetTombstoneReleaseHooks(f.store, nil, hold)
					defer auth.SetTombstoneReleaseHooks(f.store, nil, nil)
					_, err := f.store.DeleteTombstone(t.Context(), res.id)
					return err
				}, func() error {
					return runDisposal(t, f, res, rec, files, func() {
						<-releaseDone
						auditReached = true
					})
				}, func(err error) { assertDisposalArm(t, err, "dropped_at") })
				if auditReached {
					t.Error("disposal reached audit SQL after release committed")
				}
				f.assertTenant(t, res.id, 0, 0)
			})
			t.Run("t1iv_graceful_shutdown", func(t *testing.T) {
				res := newDrop(t)
				queued, _ := f.initAuditWriter(t, f.runtime)
				recordDropAccess(queued, res.id, "/shutdown")
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				if err := queued.Run(ctx); err != nil {
					t.Fatal(err)
				}
				waitDropEvents(t, f, schema, res.id, 1)
				assertRowsRemain(t, f, schema, "audit_chain_heads", res.id, 1)
				rec, files := f.disposalRecords(t, schema, res.id, nil, nil)
				if err := runDisposal(t, f, res, rec, files); err != nil {
					t.Fatal(err)
				}
				f.assertTenant(t, res.id, 0, 1)
				f.releaseReservation(t, res.id)
				f.provision(t, res.id)
				if len(f.eventIDs(t, schema, res.id)) != 0 {
					t.Fatal("reprovisioned tenant inherited shutdown event")
				}
			})
			t.Run("t1v_reuse_before_old_queue_drains", func(t *testing.T) {
				res := newDrop(t)
				queued, _ := f.initAuditWriter(t, f.runtime)
				recordDropAccess(queued, res.id, "/old-queue")
				f.releaseReservation(t, res.id)
				if next := f.provision(t, res.id); next == res.incarnation.Int64 {
					t.Fatal("reuse kept the old incarnation")
				}
				runDropAuditWriter(t, queued)
				waitDropEvents(t, f, schema, res.id, 1)
				f.assertTenant(t, res.id, 1, 0)
			})
			t.Run("t2_replaced_release_relations", func(t *testing.T) {
				res := newDrop(t)
				f, schema, appendOne := swappableDisposalFixture(t, f)
				appendOne(t, res.id, "/original", 1)
				stageDisposalPair(t, f, schema)
				old := f.disposalPair(t, schema)
				var replacement disposalPair
				restored := false
				auth.SetTombstoneReleaseHooks(f.store, func() {
					swapDisposalPair(t, f, schema, false)
					replacement = f.disposalPair(t, schema)
				}, func() {
					if dialect == "mssql" {
						assertRenameTimeout(t, f, schema, "audit_events")
						assertRenameTimeout(t, f, schema, "audit_chain_heads")
					} else {
						swapDisposalPair(t, f, schema, true)
						restored = true
					}
				})
				defer auth.SetTombstoneReleaseHooks(f.store, nil, nil)
				_, err := f.store.DeleteTombstone(t.Context(), res.id)
				if !restored {
					swapDisposalPair(t, f, schema, true)
				}
				var moved *tenantdrop.ErrAuditMoved
				if !errors.As(err, &moved) {
					t.Errorf("release = %v, want identity refusal", err)
				} else if dialect == "postgres" {
					if moved.Phase != "comparison_identity" || moved.Expected.ID != old.heads.ID ||
						!slices.ContainsFunc(moved.Locks, func(lock tenantdrop.AuditLock) bool { return lock.ID == replacement.heads.ID }) {
						t.Fatalf("unexpected PostgreSQL identity refusal: %+v", moved)
					}
				} else {
					ids := func(relations []tenantdrop.AuditRelation, pair disposalPair) bool {
						return len(relations) == 2 && slices.ContainsFunc(relations, func(r tenantdrop.AuditRelation) bool { return r.ID == pair.heads.ID }) &&
							slices.ContainsFunc(relations, func(r tenantdrop.AuditRelation) bool { return r.ID == pair.events.ID })
					}
					if moved.Phase != "release_inventory" || !ids(moved.Added, replacement) || !ids(moved.Missing, old) {
						t.Fatalf("unexpected SQL Server inventory refusal: %+v", moved)
					}
				}
				f.assertTenant(t, res.id, 0, 1)
				if len(f.eventIDs(t, schema, res.id)) != 1 || countDisposalHeads(t, f, schema, res.id) != 1 {
					t.Fatal("original audit pair changed during refused release")
				}
			})
			if dialect == "mssql" {
				t.Run("t4_held_reads", func(t *testing.T) {
					res := newDrop(t)
					f, schema, _ := swappableDisposalFixture(t, f)
					neighbor := res.id
					// SQL Server compares the last six GUID bytes first.
					for i := 15; i >= 10; i-- {
						neighbor[i]++
						if neighbor[i] != 0 {
							break
						}
					}
					f.provision(t, neighbor)
					var ordered bool
					if err := f.owner.QueryRowContext(t.Context(), "SELECT CASE WHEN CAST(@p1 AS uniqueidentifier) < CAST(@p2 AS uniqueidentifier) THEN 1 ELSE 0 END",
						res.id.String(), neighbor.String()).Scan(&ordered); err != nil || !ordered {
						t.Fatalf("target and neighbor are out of SQL Server GUID order: %v", err)
					}
					done := make(chan error, 1)
					auth.SetTombstoneReleaseHooks(f.store, nil, func() {
						assertRenameTimeout(t, f, schema, "audit_chain_heads")
						assertRenameTimeout(t, f, schema, "audit_events")
						ensure, _ := tenantdrop.AuditHeadStatements("mssql", schema)
						go func() {
							ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
							defer cancel()
							db := &engine.SQLDBAdapter{DB: f.runtime, Dialect: f.dialect}
							_, err := db.Exec(plugin.ForTenant(ctx, neighbor), ensure, neighbor.String(), strings.Repeat("0", 64), "access")
							done <- err
						}()
						if !waitReservationSQL(t, f, "%audit_chain_heads%") {
							t.Error("neighbor ensure did not wait")
						}
					})
					defer auth.SetTombstoneReleaseHooks(f.store, nil, nil)
					f.releaseReservation(t, res.id)
					if err := <-done; err != nil {
						t.Fatal(err)
					}
					if countDisposalHeads(t, f, schema, neighbor) != 1 {
						t.Fatal("neighbor ensure did not commit")
					}
				})
			}
			testDisposalContent(t, f, schema, newDrop, appendOne)
			testDisposalIncarnation(t, f, schema, newDrop, appendOne)
		})
	}
}

func assertDisposalArm(t *testing.T, err error, arm string) {
	t.Helper()
	var reservation *errDisposalReservation
	if !errors.As(err, &reservation) || reservation.Arm != arm {
		t.Errorf("disposal = %v, want reservation arm %s", err, arm)
	}
}

func checkReservationWait(t *testing.T, f *checkedDropDB, first func(func()) error, second func() error, assertSecond func(error)) {
	t.Helper()
	locked, resume := make(chan struct{}), make(chan struct{})
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() { firstDone <- first(func() { close(locked); <-resume }) }()
	select {
	case <-locked:
	case err := <-firstDone:
		t.Fatalf("holder returned before acquiring the reservation: %v", err)
	case <-time.After(10 * time.Second):
		close(resume)
		t.Fatalf("holder did not reach the reservation hook: %v", <-firstDone)
	}
	go func() { secondDone <- second() }()
	waited := waitReservationSQL(t, f, "%admin.tenant_tombstones%")
	close(resume)
	if err := <-firstDone; err != nil {
		t.Errorf("reservation holder: %v", err)
	}
	err := <-secondDone
	if assertSecond != nil {
		assertSecond(err)
	} else if err != nil {
		t.Errorf("reservation waiter: %v", err)
	}
	if !waited {
		t.Error("no reservation lock wait observed")
	}
}

func waitReservationSQL(t *testing.T, f *checkedDropDB, pattern string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	query := `SELECT COUNT(*) FROM pg_stat_activity WHERE datname = current_database()
 AND wait_event_type = 'Lock' AND cardinality(pg_blocking_pids(pid)) > 0 AND query LIKE $1`
	if f.dialect == "mssql" {
		query = `SELECT COUNT(*) FROM sys.dm_exec_requests r CROSS APPLY sys.dm_exec_sql_text(r.sql_handle) q
 WHERE r.database_id = DB_ID() AND r.wait_type LIKE 'LCK[_]%' AND r.blocking_session_id <> 0 AND q.text LIKE @p1`
	}
	for ctx.Err() == nil {
		var n int
		if err := f.owner.QueryRowContext(ctx, query, pattern).Scan(&n); err != nil {
			t.Errorf("observe blocked statement: %v", err)
			return false
		}
		if n == 1 {
			return true
		}
		time.Sleep(15 * time.Millisecond)
	}
	return false
}

func stageDisposalPair(t *testing.T, f *checkedDropDB, schema string) {
	t.Helper()
	if f.dialect == "mssql" {
		droptest.StageAuditPairMSSQL(t, f.owner, schema, "_stage", true)
	} else {
		checkedDropExec(t, f.owner, "CREATE SCHEMA "+schema+"_stage")
		checkedDropExec(t, f.owner, "GRANT USAGE ON SCHEMA "+schema+"_stage TO cleat_app")
		t.Cleanup(func() {
			if _, err := f.owner.Exec("DROP SCHEMA " + schema + "_stage CASCADE"); err != nil {
				t.Error(err)
			}
		})
		for _, table := range []string{"audit_events", "audit_chain_heads"} {
			name := schema + "_stage." + table
			checkedDropExec(t, f.owner, "CREATE TABLE "+name+" (LIKE "+schema+"."+table+" INCLUDING ALL)")
			checkedDropExec(t, f.owner, "GRANT SELECT, INSERT, UPDATE, DELETE ON "+name+" TO cleat_app")
		}
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		query, name := "SELECT to_regnamespace($1)::oid", schema+"_original"
		if f.dialect == "mssql" {
			query, name = "SELECT OBJECT_ID(@p1, N'U')", schema+".audit_events_original"
		}
		var original sql.NullInt64
		if err := f.owner.QueryRowContext(ctx, query, name).Scan(&original); err != nil {
			t.Error(err)
		} else if original.Valid {
			if err := renameDisposalPair(ctx, f, schema, true); err != nil {
				t.Errorf("restore original audit pair: %v", err)
			}
		}
	})
}

func stagedDisposalTable(f *checkedDropDB, schema, table string) string {
	if f.dialect == "postgres" {
		return schema + "_stage." + table
	}
	return schema + "." + table + "_stage"
}

func swapDisposalPair(t *testing.T, f *checkedDropDB, schema string, restore bool) {
	t.Helper()
	if err := renameDisposalPair(t.Context(), f, schema, restore); err != nil {
		t.Fatal(err)
	}
}

func renameDisposalPair(ctx context.Context, f *checkedDropDB, schema string, restore bool) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	tx, err := f.owner.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if f.dialect == "postgres" {
		if _, err := tx.ExecContext(ctx, "SET LOCAL lock_timeout = '5s'"); err != nil {
			return err
		}
		from, to := schema+"_stage", schema+"_original"
		if restore {
			from, to = to, from
		}
		for _, rename := range [][2]string{{schema, to}, {from, schema}} {
			if _, err := tx.ExecContext(ctx, "ALTER SCHEMA "+rename[0]+" RENAME TO "+rename[1]); err != nil {
				return err
			}
		}
	} else {
		if _, err := tx.ExecContext(ctx, "SET LOCK_TIMEOUT 5000"); err != nil {
			return err
		}
		defer tx.ExecContext(ctx, "SET LOCK_TIMEOUT -1")
		for _, table := range []string{"audit_events", "audit_chain_heads"} {
			from, to := table+"_stage", table+"_original"
			if restore {
				from, to = to, from
			}
			for _, rename := range [][2]string{{table, to}, {from, table}} {
				if _, err := tx.ExecContext(ctx, renameDisposalSQL(f, schema, rename[0], rename[1])); err != nil {
					return err
				}
			}
		}
		if _, err := tx.ExecContext(ctx, "SET LOCK_TIMEOUT -1"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func renameDisposalSQL(f *checkedDropDB, schema, from, to string) string {
	if f.dialect == "mssql" {
		return fmt.Sprintf("EXEC sp_rename N'%s.%s', N'%s', N'OBJECT'", schema, from, to)
	}
	return fmt.Sprintf("ALTER TABLE %s.%s RENAME TO %s", schema, from, to)
}

func assertRenameTimeout(t *testing.T, f *checkedDropDB, schema, table string) {
	t.Helper()
	tx, err := f.owner.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(t.Context(), "SET LOCK_TIMEOUT 700"); err != nil {
		t.Fatal(err)
	}
	defer tx.ExecContext(t.Context(), "SET LOCK_TIMEOUT -1")
	if _, err := tx.ExecContext(t.Context(), renameDisposalSQL(f, schema, table, table+"_probe")); !isDropLockTimeout(err) {
		t.Errorf("rename %s: %v, want SQL Server 1222", table, err)
	}
}

func testDisposalContent(t *testing.T, f *checkedDropDB, schema string, newDrop func(*testing.T) disposalReservation, appendOne func(*testing.T, uuid.UUID, string, int)) {
	t.Helper()
	for _, tc := range []struct {
		name, phase, rule string
	}{
		{"t3a_substitute_after_recording", "identity", ""},
		{"t3b_exports_from_substitute", "heads", ""},
		{"t3c_forged_export", "verify", "EDITED"},
		{"t3d_edited_deleted_row", "rows", "own_hash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := newDrop(t)
			f, schema, appendOne := swappableDisposalFixture(t, f)
			appendOne(t, res.id, "/original", 1)
			first := f.eventIDs(t, schema, res.id)[0]
			appendOne(t, res.id, "/second-original", 2)
			originalIDs := f.eventIDs(t, schema, res.id)
			second := originalIDs[0]
			if second == first {
				second = originalIDs[1]
			}
			stageDisposalPair(t, f, schema)
			swap := func() { swapDisposalPair(t, f, schema, false) }
			restore := func() { swapDisposalPair(t, f, schema, true) }
			copyTable := func(table string) {
				name := schema + "." + table
				scopedAuditExec(t, f, res.id, "INSERT INTO "+stagedDisposalTable(f, schema, table)+" SELECT * FROM "+name+" WHERE tenant_id = "+f.placeholder(), res.id.String())
			}
			edit := func(table string) {
				scopedAuditExec(t, f, res.id, "UPDATE "+table+" SET path = '/forged' WHERE seq = 2 AND tenant_id = "+f.placeholder(), res.id.String())
			}
			var rec []disposalPair
			var files map[string][]byte
			var substitute disposalPair
			var substituteIDs []string
			switch tc.phase {
			case "identity", "heads":
				swap()
				appendOne(t, res.id, "/different", 1)
				appendOne(t, res.id, "/second-different", 2)
				substitute = f.disposalPair(t, schema)
				substituteIDs = f.eventIDs(t, schema, res.id)
				restore()
				if tc.phase == "identity" {
					scopedAuditExec(t, f, res.id, "DELETE FROM "+stagedDisposalTable(f, schema, "audit_chain_heads")+" WHERE tenant_id = "+f.placeholder(), res.id.String())
					copyTable("audit_chain_heads")
					rec, files = f.disposalRecords(t, schema, res.id, nil, nil)
					swap()
				} else {
					rec, files = f.disposalRecords(t, schema, res.id, swap, restore)
				}
			default:
				copyTable("audit_events")
				copyTable("audit_chain_heads")
				substituteIDs = originalIDs
				if tc.phase == "verify" {
					edit(stagedDisposalTable(f, schema, "audit_events"))
				} else {
					edit(schema + ".audit_events")
				}
				rec, files = f.disposalRecords(t, schema, res.id, swap, restore)
			}
			err := runDisposal(t, f, res, rec, files)
			if tc.phase == "identity" {
				restore()
				var identity *errDisposalIdentity
				if !errors.As(err, &identity) {
					t.Errorf("disposal = %v, want identity refusal", err)
				} else if f.dialect == "mssql" {
					if identity.relation.ID != rec[0].events.ID || identity.reached.Int64 != substitute.events.ID {
						t.Fatalf("unexpected object identity refusal: %v", identity)
					}
				} else if identity.relation.ID != rec[0].heads.ID || identity.binding == nil ||
					!slices.ContainsFunc(identity.binding.Locks, func(lock tenantdrop.AuditLock) bool { return lock.ID == substitute.heads.ID }) {
					t.Fatalf("unexpected lock identity refusal: %v", identity)
				}
			} else {
				var content *errDisposalContent
				if !errors.As(err, &content) || content.Phase != tc.phase || !strings.Contains(content.Detail, tc.rule) ||
					(tc.phase == "rows" && !strings.Contains(content.Detail, strings.ToLower(second))) ||
					(tc.phase == "verify" && !strings.Contains(content.Detail, "seq 2")) {
					t.Errorf("disposal = %v, want content phase %s rule %s", err, tc.phase, tc.rule)
				}
			}
			f.assertTenant(t, res.id, 0, 1)
			if got := f.eventIDs(t, schema, res.id); !slices.Equal(got, originalIDs) {
				t.Errorf("original events = %v, want %v", got, originalIDs)
			}
			swap()
			got := f.eventIDs(t, schema, res.id)
			restore()
			if !slices.Equal(got, substituteIDs) {
				t.Errorf("staged events = %v, want %v", got, substituteIDs)
			}
		})
	}
}

func testDisposalIncarnation(t *testing.T, f *checkedDropDB, schema string, newDrop func(*testing.T) disposalReservation, appendOne func(*testing.T, uuid.UUID, string, int)) {
	t.Helper()
	for _, tc := range []struct {
		name                         string
		legacy, secondNull, sameTime bool
	}{
		{"t5a_both_arms", false, false, false},
		{"t5b_legacy_first", true, false, false},
		{"t5c_dropped_at_only", true, true, false},
		{"t5d_incarnation_only", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := newDrop(t)
			where := " WHERE dropped_tenant_id = " + f.placeholder()
			if tc.legacy {
				checkedDropExec(t, f.owner, "UPDATE admin.tenant_tombstones SET incarnation = NULL"+where, res.id.String())
				res.incarnation = sql.NullInt64{}
			}
			appendOne(t, res.id, "/first", 1)
			rec, files := f.disposalRecords(t, schema, res.id, nil, nil)
			freshRec, freshFiles := f.disposalRecords(t, schema, res.id, nil, nil)
			other := uuid.New()
			appendOne(t, other, "/other-tenant", 1)
			if err := runDisposal(t, f, res, freshRec, freshFiles); err != nil {
				t.Fatal(err)
			}
			if len(f.eventIDs(t, schema, res.id)) != 0 || countDisposalHeads(t, f, schema, res.id) != 0 ||
				len(f.eventIDs(t, schema, other)) != 1 || countDisposalHeads(t, f, schema, other) != 1 {
				t.Fatal("disposal failed to remove only the reserved tenant's rows")
			}
			f.assertTenant(t, res.id, 0, 1)
			f.releaseReservation(t, res.id)
			f.provision(t, res.id)
			next := f.dropReservation(t, res.id)
			appendOne(t, res.id, "/second", 1)
			ids := f.eventIDs(t, schema, res.id)
			if tc.secondNull {
				checkedDropExec(t, f.owner, "UPDATE admin.tenant_tombstones SET incarnation = NULL"+where, res.id.String())
				next.incarnation = sql.NullInt64{}
			}
			want := "dropped_at"
			if tc.sameTime {
				timeParam := "$2"
				if f.dialect == "mssql" {
					timeParam = "@p2"
				}
				checkedDropExec(t, f.owner, "UPDATE admin.tenant_tombstones SET dropped_at = "+timeParam+where, res.id.String(), res.droppedAt)
				next.droppedAt = res.droppedAt
				want = "incarnation"
			}
			if (next.droppedAt.Equal(res.droppedAt) != tc.sameTime) || (next.incarnation == res.incarnation) != tc.secondNull {
				t.Fatalf("unexpected reservation control: first %+v, second %+v", res, next)
			}
			assertDisposalArm(t, runDisposal(t, f, res, rec, files), want)
			f.assertTenant(t, res.id, 0, 1)
			if got := f.eventIDs(t, schema, res.id); !slices.Equal(got, ids) {
				t.Errorf("delayed disposal changed %v to %v", ids, got)
			}
		})
	}
	t.Run("t5e_missing_column", func(t *testing.T) {
		legacy := newCheckedDropDB(t, f.dialect, func(t *testing.T, db *sql.DB) {
			testutil.SetupFullSchema(t, db, testutil.Dialect(f.dialect))
		})
		schema := legacy.migrateAudit(t)
		writer, _ := legacy.auditWriter(t, legacy.runtime)
		id := uuid.New()
		legacy.provision(t, id)
		res := legacy.dropReservation(t, id)
		recordDropAccess(writer, id, "/legacy")
		ids := waitDropEvents(t, legacy, schema, id, 1)
		rec, files := legacy.disposalRecords(t, schema, id, nil, nil)
		checkedDropExec(t, legacy.owner, "ALTER TABLE admin.tenant_tombstones DROP COLUMN incarnation")
		late := res
		late.incarnation = sql.NullInt64{}
		late.droppedAt = late.droppedAt.Add(time.Microsecond)
		var present int
		column := `SELECT count(*) FROM information_schema.columns
 WHERE table_schema = 'admin' AND table_name = 'tenant_tombstones' AND column_name = 'incarnation'`
		if legacy.dialect == "mssql" {
			column = "SELECT CASE WHEN COL_LENGTH(N'admin.tenant_tombstones', N'incarnation') IS NULL THEN 0 ELSE 1 END"
		}
		if err := legacy.owner.QueryRowContext(t.Context(), column).Scan(&present); err != nil || present != 0 {
			t.Fatalf("legacy tombstone schema: incarnation present = %d, %v", present, err)
		}
		for _, tc := range []struct {
			res disposalReservation
			arm string
		}{{late, "dropped_at"}, {res, "no_column"}} {
			assertDisposalArm(t, runDisposal(t, legacy, tc.res, rec, files), tc.arm)
			legacy.assertTenant(t, id, 0, 1)
			if !slices.Equal(ids, legacy.eventIDs(t, schema, id)) {
				t.Errorf("%s refusal changed audit events", tc.arm)
			}
		}
		res.incarnation = sql.NullInt64{}
		if err := runDisposal(t, legacy, res, rec, files); err != nil {
			t.Fatal(err)
		}
		legacy.assertTenant(t, id, 0, 1)
		if len(legacy.eventIDs(t, schema, id)) != 0 || countDisposalHeads(t, legacy, schema, id) != 0 {
			t.Fatal("legacy disposal retained audit rows")
		}
	})
}

func countDisposalHeads(t *testing.T, f *checkedDropDB, schema string, id uuid.UUID) int64 {
	t.Helper()
	db := &engine.SQLDBAdapter{DB: f.owner, Dialect: f.dialect}
	rows, err := db.Query(plugin.ForTenant(t.Context(), id),
		"SELECT COUNT(*) FROM "+schema+".audit_chain_heads WHERE tenant_id = "+f.placeholder(), id.String())
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var count int64
	if !rows.Next() {
		t.Fatalf("count heads: %v", rows.Err())
	}
	if err := rows.Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func swappableDisposalFixture(t *testing.T, f *checkedDropDB) (*checkedDropDB, string, func(*testing.T, uuid.UUID, string, int)) {
	t.Helper()
	// The standard SQL Server tables participate in a schema-bound RLS policy.
	// The S5k staging fixture provides a swappable pair for the identity probes.
	schema := "swap_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	copy := *f
	copy.runtime = f.secondAuditSchema(t, schema)
	p, _ := copy.auditWriter(t, copy.runtime)
	return &copy, schema, func(t *testing.T, id uuid.UUID, path string, want int) {
		t.Helper()
		recordDropAccess(p, id, path)
		waitDropEvents(t, &copy, schema, id, want)
	}
}
