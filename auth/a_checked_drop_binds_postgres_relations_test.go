package auth_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/internal/tenantdrop"
	"github.com/cleat-team/cleat/plugins/auditlog"
)

func checkPostgresAuditRenames(t *testing.T, f *checkedDropDB, first, second string, p1, p2 *auditlog.Plugin, secondDB *sql.DB) {
	const stage = "z_audit_stage"
	const away = "z_audit_away"
	checkedDropExec(t, f.owner, "CREATE SCHEMA "+stage)
	checkedDropExec(t, f.owner, "GRANT USAGE ON SCHEMA "+stage+" TO cleat_app")
	checkedDropExec(t, f.owner, "CREATE TABLE "+stage+".audit_events (LIKE "+second+".audit_events INCLUDING ALL)")
	checkedDropExec(t, f.owner, "GRANT SELECT, DELETE ON "+stage+".audit_events TO cleat_app")
	regclass := func(t *testing.T, relation string) int64 {
		t.Helper()
		var oid int64
		if err := f.owner.QueryRowContext(t.Context(), "SELECT $1::regclass::oid::bigint", relation).Scan(&oid); err != nil {
			t.Fatalf("resolve %s: %v", relation, err)
		}
		return oid
	}
	secondEvents := regclass(t, second+".audit_events")
	secondHeads := regclass(t, second+".audit_chain_heads")
	stageEvents := regclass(t, stage+".audit_events")

	// A no-match DELETE still locks the resolved relation for deletion.
	probe, err := f.runtime.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Rollback()
	if _, err := probe.ExecContext(t.Context(), "SELECT set_config('cleat.tenant_id', $1, true)", uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if _, err := probe.ExecContext(t.Context(), "DELETE FROM "+second+".audit_events WHERE false"); err != nil {
		t.Fatal(err)
	}
	var deletionLock bool
	if err := probe.QueryRowContext(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_locks
		WHERE pid = pg_backend_pid() AND relation = $1::oid AND mode = 'RowExclusiveLock' AND granted)`, secondEvents).
		Scan(&deletionLock); err != nil || !deletionLock {
		t.Fatalf("the runtime no-match DELETE did not hold RowExclusiveLock on %d: %v", secondEvents, err)
	}
	if err := probe.Rollback(); err != nil {
		t.Fatal(err)
	}

	for _, mode := range []string{"replacement stays", "replacement reversed", "missing events", "rebound head", "reversed head rebound", "heads only", "registry wait"} {
		t.Run(mode, func(t *testing.T) {
			id := uuid.New()
			inc := f.provision(t, id)
			left, right := 1, 1
			if mode == "rebound head" || mode == "reversed head rebound" {
				left, right = 3, 5
				for _, schema := range []string{first, second} {
					checkedDropExec(t, f.owner, "INSERT INTO "+schema+".audit_chain_heads (tenant_id, seq, hash, stream) VALUES ($1, 0, $2, 'domain')",
						id.String(), strings.Repeat("0", 64))
				}
			}
			for i := range left {
				recordDropAccess(p1, id, fmt.Sprintf("/checked/first-original/%d", i))
			}
			for i := range right {
				recordDropAccess(p2, id, fmt.Sprintf("/checked/second-original/%d", i))
			}
			original1 := waitDropEvents(t, f, first, id, left)
			original2 := waitDropEvents(t, f, second, id, right)
			expected := f.expect(t, id, map[string]*sql.DB{first: f.runtime, second: secondDB})
			req := auth.DropRequest{TenantID: id, Schema: "public", DroppedBy: "checked-fixture",
				Incarnation: &inc, AuditExpectation: &expected}
			rename := func(statements ...string) {
				t.Helper()
				tx, err := f.owner.BeginTx(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				if _, err := tx.ExecContext(t.Context(), "SET LOCAL lock_timeout = '5s'"); err != nil {
					t.Fatal(err)
				}
				for _, stmt := range statements {
					if _, err := tx.ExecContext(t.Context(), stmt); err != nil {
						t.Fatalf("%s: %v", stmt, err)
					}
				}
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
			}
			var undo func()
			restore := func() {
				if undo != nil {
					undo()
					undo = nil
				}
			}
			defer restore()
			defer auth.SetDropHooks(f.store, nil, nil, nil, nil, nil)
			hideSecond := func() {
				rename("ALTER SCHEMA " + second + " RENAME TO " + away)
				undo = func() { rename("ALTER SCHEMA " + away + " RENAME TO " + second) }
			}
			var phase string
			var expectedID int64
			var check func(*tenantdrop.ErrAuditMoved) bool
			switch mode {
			case "replacement stays", "replacement reversed":
				g := uuid.New()
				checkedDropExec(t, f.owner, "INSERT INTO "+stage+".audit_events (id, tenant_id, method, path) VALUES ($1, $2, 'POST', '/replacement')", g.String(), id.String())
				swap := func() {
					rename("ALTER SCHEMA "+second+" RENAME TO "+away, "ALTER SCHEMA "+stage+" RENAME TO "+second)
					undo = func() {
						rename("ALTER SCHEMA "+second+" RENAME TO "+stage, "ALTER SCHEMA "+away+" RENAME TO "+second)
					}
					if regclass(t, second+".audit_events") != stageEvents {
						t.Fatal("replacement did not bind the staged events OID to the original name")
					}
				}
				var after func()
				if mode == "replacement reversed" {
					after = restore
				}
				auth.SetDropHooks(f.store, nil, nil, swap, after, nil)
				phase = "post_delete_identity"
				check = func(m *tenantdrop.ErrAuditMoved) bool {
					return slices.ContainsFunc(m.Locks, func(l tenantdrop.AuditLock) bool { return l.ID == stageEvents }) &&
						containsAuditRelation(m.Missing, secondEvents)
				}
				defer func() {
					restore()
					if f.count(t, stage+".audit_events", "id", g) != 1 {
						t.Errorf("replacement event %s missing after rollback", g)
					}
				}()
			case "missing events":
				auth.SetDropHooks(f.store, nil, nil, hideSecond, restore, nil)
				phase = "post_delete_identity"
				check = func(m *tenantdrop.ErrAuditMoved) bool { return containsAuditRelation(m.Missing, secondEvents) }
			case "rebound head", "reversed head rebound":
				rebind := func() {
					rename("ALTER SCHEMA "+second+" RENAME TO "+away, "ALTER SCHEMA "+first+" RENAME TO "+second)
					undo = func() {
						rename("ALTER SCHEMA "+second+" RENAME TO "+first, "ALTER SCHEMA "+away+" RENAME TO "+second)
					}
				}
				if mode == "rebound head" {
					auth.SetDropHooks(f.store, func(schema string) {
						if schema == first {
							rebind()
						}
					}, restore, nil, nil, nil)
					phase, expectedID = "comparison_identity", secondHeads
					check = func(m *tenantdrop.ErrAuditMoved) bool { return len(m.Locks) == 0 }
				} else {
					tag := "cleat-checked-domain-" + uuid.NewString()
					dsn, err := url.Parse(f.runtimeDSN)
					if err != nil {
						t.Fatal(err)
					}
					q := dsn.Query()
					q.Set("search_path", second+",public")
					q.Set("application_name", tag)
					dsn.RawQuery = q.Encode()
					db, err := sql.Open("postgres", dsn.String())
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = db.Close() })
					_, record := f.auditWriter(t, db)
					done := make(chan error, 1)
					eventID := uuid.NewString()
					var waited bool
					auth.SetDropHooks(f.store, func(schema string) {
						if schema == second {
							rebind()
						}
					}, restore, func() {
						go func() { done <- recordDropDomain(t.Context(), record, id, eventID) }()
						waited = waitPostgresDropContender(t, f.owner, tag, done)
					}, nil, nil)
					res, err := f.store.DropTenant(t.Context(), req)
					if err != nil || res.AuditExpectation != "matched" {
						t.Fatalf("reversed head rebound = %+v, %v", res, err)
					}
					want := uuid.NewSHA1(uuid.Nil, []byte("cleat-audit-record-event-v1\x00"+id.String()+"\x00checked-drop-test\x00"+eventID))
					if !waited {
						t.Fatalf("domain writer %s committed before release, surviving event IDs: %v", want, f.eventIDs(t, second, id))
					}
					awaitDropContender(t, done)
					after := waitDropEvents(t, f, second, id, 1)
					if after[0] != want.String() || slices.Contains(original2, after[0]) || len(f.eventIDs(t, first, id)) != 0 {
						t.Fatalf("expected only named domain event %s after the drop, got %v", want, after)
					}
					t.Logf("second-schema domain writer waited and committed %s after the checked drop", after[0])
					f.assertTenant(t, id, 0, 1)
					return
				}
			case "heads only":
				checkedDropExec(t, f.owner, "CREATE SCHEMA z_heads")
				checkedDropExec(t, f.owner, "GRANT USAGE ON SCHEMA z_heads TO cleat_app")
				checkedDropExec(t, f.owner, "CREATE TABLE z_heads.audit_chain_heads (LIKE "+second+".audit_chain_heads INCLUDING ALL)")
				checkedDropExec(t, f.owner, "GRANT SELECT, INSERT, UPDATE, DELETE ON z_heads.audit_chain_heads TO cleat_app")
				checkedDropExec(t, f.owner, "INSERT INTO admin.plugin_tables (plugin_name, schema_name, table_name, tenant_scoped) VALUES ('audit-log', 'z_heads', 'audit_chain_heads', true)")
				heads := regclass(t, "z_heads.audit_chain_heads")
				auth.SetDropHooks(f.store, nil, nil, func() {
					rename("ALTER SCHEMA z_heads RENAME TO z_heads_away")
					undo = func() { rename("ALTER SCHEMA z_heads_away RENAME TO z_heads") }
				}, nil, nil)
				phase = "post_delete_inventory"
				check = func(m *tenantdrop.ErrAuditMoved) bool { return containsAuditRelation(m.Missing, heads) }
			case "registry wait":
				checkedDropExec(t, f.owner, "CREATE SCHEMA z_registry")
				checkedDropExec(t, f.owner, "GRANT USAGE ON SCHEMA z_registry TO cleat_app")
				checkedDropExec(t, f.owner, "CREATE TABLE z_registry.audit_events (LIKE "+second+".audit_events INCLUDING ALL)")
				checkedDropExec(t, f.owner, "GRANT SELECT, DELETE ON z_registry.audit_events TO cleat_app")
				event := uuid.New()
				checkedDropExec(t, f.owner, "INSERT INTO z_registry.audit_events (id, tenant_id, method, path) VALUES ($1, $2, 'POST', '/registry-late')", event.String(), id.String())
				tag := "cleat-checked-registry"
				conn, err := f.owner.Conn(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				if _, err := conn.ExecContext(t.Context(), "SET application_name = '"+tag+"'"); err != nil {
					t.Fatal(err)
				}
				defer conn.ExecContext(context.Background(), "RESET application_name")
				done := make(chan error, 1)
				auth.SetDropHooks(f.store, nil, nil, func() {
					go func() {
						_, err := conn.ExecContext(t.Context(), `INSERT INTO admin.plugin_tables
							(plugin_name, schema_name, table_name, tenant_scoped) VALUES ('audit-log', 'z_registry', 'audit_events', true)
							ON CONFLICT (plugin_name, schema_name, table_name) DO UPDATE SET tenant_scoped = EXCLUDED.tenant_scoped`)
						done <- err
					}()
					if !waitPostgresDropContender(t, f.owner, tag, done) {
						t.Fatal("registry upsert committed before the lock was released")
					}
				}, nil, nil)
				res, err := f.store.DropTenant(t.Context(), req)
				if err != nil || res.AuditExpectation != "matched" {
					t.Fatalf("drop while registry updater waited = %+v, %v", res, err)
				}
				awaitDropContender(t, done)
				f.assertTenant(t, id, 0, 1)
				if f.count(t, "z_registry.audit_events", "id", event) != 1 {
					t.Fatalf("event %s was deleted from the relation whose upsert waited", event)
				}
				return
			}
			_, err := f.store.DropTenant(t.Context(), req)
			var moved *tenantdrop.ErrAuditMoved
			if !errors.As(err, &moved) || moved.Phase != phase || (expectedID != 0 && moved.Expected.ID != expectedID) || !check(moved) {
				t.Fatalf("expected %s with matching relation identities, got %v", phase, err)
			}
			restore()
			if regclass(t, second+".audit_events") != secondEvents || regclass(t, second+".audit_chain_heads") != secondHeads ||
				regclass(t, stage+".audit_events") != stageEvents {
				t.Fatal("audit names do not map to their original OIDs")
			}
			if !slices.Equal(original1, f.eventIDs(t, first, id)) || !slices.Equal(original2, f.eventIDs(t, second, id)) {
				t.Fatal("audit relation rollback did not preserve original event ids")
			}
			f.assertTenant(t, id, 1, 0)
			if mode == "heads only" && f.count(t, "z_heads.audit_chain_heads", "tenant_id", id) != 0 {
				t.Fatal("checked drop did not roll back its zero heads")
			}
			t.Logf("%s refused and preserved originals: %v", mode, moved)
		})
	}
}

func containsAuditRelation(relations []tenantdrop.AuditRelation, id int64) bool {
	return slices.ContainsFunc(relations, func(r tenantdrop.AuditRelation) bool { return r.ID == id })
}

func waitPostgresDropContender(t *testing.T, observer *sql.DB, tag string, done <-chan error) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("contender %s failed before the drop released its locks: %v", tag, err)
			}
			return false
		default:
		}
		var waiting bool
		err := observer.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE application_name = $1 AND wait_event_type = 'Lock' AND cardinality(pg_blocking_pids(pid)) > 0)`, tag).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("contender %s never waited", tag)
	return false
}

func awaitDropContender(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(fmt.Errorf("contender failed after release: %w", err))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("contender never completed after release")
	}
}
