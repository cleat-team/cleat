package auth_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/internal/auditexpect"
	"github.com/cleat-team/cleat/internal/tenantdrop"
	droptest "github.com/cleat-team/cleat/internal/tenantdrop/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/plugins/auditlog"
)

func checkSubstitutedAuditCount(t *testing.T, f *checkedDropDB, p *auditlog.Plugin, source string) {
	id := uuid.New()
	inc := f.provision(t, id)
	for i := range 41 {
		recordDropAccess(p, id, fmt.Sprintf("/checked/swap/%d", i))
	}
	waitDropEvents(t, f, source, id, 41)
	expected := f.expect(t, id, map[string]*sql.DB{source: f.runtime})
	if len(expected.Schemas) != 1 || len(expected.Schemas[0].Streams) != 1 ||
		expected.Schemas[0].Streams[0].Seq != 41 || expected.Schemas[0].Streams[0].Events != 41 {
		t.Fatalf("export checkpoint before substitution = %+v", expected)
	}

	const target = "s_swap"
	expected.Schemas[0].Schema = target
	original := target + ".audit_events"
	staged := "s_count.audit_events"
	phase := "comparison_identity"
	checkedDropExec(t, f.owner, "CREATE SCHEMA "+target)
	if f.dialect == plugin.DialectPostgres {
		checkedDropExec(t, f.owner, "CREATE SCHEMA s_count")
		for _, schema := range []string{target, "s_count"} {
			checkedDropExec(t, f.owner, "GRANT USAGE ON SCHEMA "+schema+" TO cleat_app")
			checkedDropExec(t, f.owner, "CREATE TABLE "+schema+".audit_events (LIKE "+source+".audit_events INCLUDING ALL)")
			checkedDropExec(t, f.owner, "GRANT SELECT, INSERT, UPDATE, DELETE ON "+schema+".audit_events TO cleat_app")
		}
		checkedDropExec(t, f.owner, "CREATE TABLE "+target+".audit_chain_heads (LIKE "+source+".audit_chain_heads INCLUDING ALL)")
		checkedDropExec(t, f.owner, "GRANT SELECT, INSERT, UPDATE, DELETE ON "+target+".audit_chain_heads TO cleat_app")
		checkedDropExec(t, f.owner, "INSERT INTO admin.plugin_tables (plugin_name, schema_name, table_name, tenant_scoped) VALUES ('audit-log', 's_swap', 'audit_events', true), ('audit-log', 's_swap', 'audit_chain_heads', true)")
	} else {
		phase = "post_delete_inventory"
		staged = target + ".audit_events_x"
		droptest.StageAuditPairMSSQL(t, f.owner, target, "_o", true)
		droptest.StageAuditPairMSSQL(t, f.owner, target, "_x", false)
		checkedDropExec(t, f.owner, "EXEC sp_rename N's_swap.audit_events_o', N'audit_events', N'OBJECT'")
		checkedDropExec(t, f.owner, "EXEC sp_rename N's_swap.audit_chain_heads_o', N'audit_chain_heads', N'OBJECT'")
		t.Cleanup(func() {
			_, eventsErr := f.owner.Exec("EXEC sp_rename N's_swap.audit_events', N'audit_events_o', N'OBJECT'")
			_, headsErr := f.owner.Exec("EXEC sp_rename N's_swap.audit_chain_heads', N'audit_chain_heads_o', N'OBJECT'")
			if err := errors.Join(eventsErr, headsErr); err != nil {
				t.Errorf("restore staging table names: %v", err)
			}
		})
		for _, table := range []string{original, staged, target + ".audit_chain_heads"} {
			checkedDropExec(t, f.owner, "GRANT SELECT, INSERT, UPDATE, DELETE ON "+table+" TO cleat_app_role")
		}
	}

	// Copy the real checkpoint and events out of the writer's schema. Keep the
	// staged objects policy-free so the rename control measures the pin.
	owner := &engine.SQLDBAdapter{DB: f.owner, Dialect: f.dialect}
	ctx := plugin.ForTenant(t.Context(), id)
	eventCols := "id, tenant_id, method, path, seq, prev_hash, row_hash, stream"
	headCols := "tenant_id, seq, hash, floor_seq, floor_hash, floor_ts, stream"
	for _, c := range []struct{ table, from, columns string }{
		{original, source + ".audit_events", eventCols},
		{staged, source + ".audit_events", eventCols},
		{target + ".audit_chain_heads", source + ".audit_chain_heads", headCols},
	} {
		if _, err := owner.Exec(ctx, "INSERT INTO "+c.table+" ("+c.columns+") SELECT "+c.columns+
			" FROM "+c.from+" WHERE tenant_id = "+f.placeholder(), id.String()); err != nil {
			t.Fatalf("copy writer rows into %s: %v", c.table, err)
		}
	}
	for _, table := range []string{"audit_events", "audit_chain_heads"} {
		if _, err := owner.Exec(ctx, "DELETE FROM "+source+"."+table+" WHERE tenant_id = "+f.placeholder(), id.String()); err != nil {
			t.Fatal(err)
		}
	}
	extra := uuid.New()
	ph2 := "$2"
	if f.dialect == plugin.DialectMSSQL {
		ph2 = "@p2"
	}
	checkedDropExec(t, f.owner, "INSERT INTO "+original+" (id, tenant_id, method, path, stream, seq) VALUES ("+
		f.placeholder()+", "+ph2+", 'POST', '/outside-export', 'access', 43)", extra.String(), id.String())
	before := f.eventIDs(t, target, id)

	req := auth.DropRequest{TenantID: id, Schema: "public", DroppedBy: "checked-fixture", Incarnation: &inc, AuditExpectation: &expected}
	_, err := f.store.DropTenant(t.Context(), req)
	var coverage *auth.DropAuditCoverageError
	if !errors.As(err, &coverage) || len(coverage.Observed.Schemas) != 1 ||
		coverage.Observed.Schemas[0].Streams[0].Seq != 41 || coverage.Observed.Schemas[0].Streams[0].Events != 42 {
		t.Fatalf("out-of-export row 43 did not move the observed count at head 41: %v", err)
	}
	f.assertTenant(t, id, 1, 0)
	if got := f.eventIDs(t, target, id); !slices.Equal(got, before) {
		t.Fatalf("original event IDs changed on coverage refusal: got %v, want %v", got, before)
	}

	identity := func(table string) int64 {
		t.Helper()
		q := "SELECT " + f.placeholder() + "::regclass::oid::bigint"
		if f.dialect == plugin.DialectMSSQL {
			q = "SELECT OBJECT_ID(" + f.placeholder() + ", 'U')"
		}
		var n int64
		if err := f.owner.QueryRowContext(t.Context(), q, table).Scan(&n); err != nil {
			t.Fatalf("identity for %s: %v", table, err)
		}
		return n
	}
	originalID, stagedID := identity(original), identity(staged)
	if originalID == stagedID || len(before) != 42 {
		t.Fatalf("invalid staging: identities %d/%d, %d originals", originalID, stagedID, len(before))
	}

	swap := func(reverse bool) error {
		conn, err := f.owner.Conn(t.Context())
		if err != nil {
			return err
		}
		defer conn.Close()
		if f.dialect == plugin.DialectMSSQL {
			if _, err := conn.ExecContext(t.Context(), "SET LOCK_TIMEOUT 2000"); err != nil {
				return err
			}
			defer conn.ExecContext(context.Background(), "SET LOCK_TIMEOUT -1")
		}
		tx, err := conn.BeginTx(t.Context(), nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var statements []string
		if f.dialect == plugin.DialectPostgres {
			if _, err := tx.ExecContext(t.Context(), "SET LOCAL lock_timeout = '5s'"); err != nil {
				return err
			}
			statements = []string{"ALTER SCHEMA s_swap RENAME TO s_old", "ALTER SCHEMA s_count RENAME TO s_swap"}
			if reverse {
				statements = []string{"ALTER SCHEMA s_swap RENAME TO s_count", "ALTER SCHEMA s_old RENAME TO s_swap"}
			}
		} else {
			statements = []string{"EXEC sp_rename N's_swap.audit_events', N'audit_events_o', N'OBJECT'",
				"EXEC sp_rename N's_swap.audit_events_x', N'audit_events', N'OBJECT'"}
			if reverse {
				statements = []string{"EXEC sp_rename N's_swap.audit_events', N'audit_events_x', N'OBJECT'",
					"EXEC sp_rename N's_swap.audit_events_o', N'audit_events', N'OBJECT'"}
			}
		}
		for _, stmt := range statements {
			if _, err := tx.ExecContext(t.Context(), stmt); err != nil {
				return err
			}
		}
		return tx.Commit()
	}

	probe, err := f.runtime.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Rollback()
	if f.dialect == plugin.DialectPostgres {
		rows, err := probe.QueryContext(t.Context(), "SELECT stream, count(*) FROM "+original+" WHERE false GROUP BY stream")
		if err != nil {
			t.Fatal(err)
		}
		if rows.Next() {
			t.Fatal("empty grouped query returned a row")
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		var held bool
		if err := probe.QueryRowContext(t.Context(), "SELECT EXISTS (SELECT 1 FROM pg_locks WHERE pid = pg_backend_pid() AND relation = $1::oid AND mode = 'AccessShareLock' AND granted)", originalID).Scan(&held); err != nil || !held {
			t.Fatalf("empty grouped query did not acquire AccessShareLock on %d: %v", originalID, err)
		}
	} else {
		for _, table := range []string{"audit_events", "audit_events_x"} {
			var one int
			err := probe.QueryRowContext(t.Context(), tenantdrop.AuditEventsPinSQL(target, table), uuid.NewString()).Scan(&one)
			if !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("empty pin on %s: %v", table, err)
			}
		}
		if err := swap(false); !isDropLockTimeout(err) {
			if err != nil {
				t.Fatalf("empty pin probe failed for a reason other than contention: %v", err)
			}
			t.Error("empty pin did not block the owner rename")
			if err := swap(true); err != nil {
				t.Fatalf("restore unpinned probe: %v", err)
			}
		}
	}
	if err := probe.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := swap(false); err != nil {
		t.Fatalf("unpinned substitution: %v", err)
	}
	if err := swap(true); err != nil {
		t.Fatalf("unpinned restoration: %v", err)
	}

	var swapped bool
	var restoreErr error
	restore := func() {
		if swapped {
			restoreErr = swap(true)
			swapped = restoreErr != nil
		}
	}
	defer func() {
		restore()
		if restoreErr != nil {
			t.Errorf("cleanup of count substitution: %v", restoreErr)
		}
	}()
	auth.SetDropHooks(f.store, nil, func() {
		if err := swap(false); err != nil {
			t.Fatalf("substitution inside drop: %v", err)
		}
		swapped = true
		if got := identity(original); got != stagedID {
			t.Fatalf("substitution placed object %d at %s, want %d", got, original, stagedID)
		}
	}, restore, nil, nil)
	defer auth.SetDropHooks(f.store, nil, nil, nil, nil, nil)
	_, err = f.store.DropTenant(t.Context(), req)
	var moved *tenantdrop.ErrAuditMoved
	if !errors.As(err, &moved) || moved.Phase != phase {
		t.Fatalf("count substitution: want %s, got %v", phase, err)
	}
	if f.dialect == plugin.DialectPostgres {
		if moved.Expected.ID != originalID || !slices.ContainsFunc(moved.Locks, func(l tenantdrop.AuditLock) bool {
			return l.ID == stagedID && l.Mode == "AccessShareLock"
		}) {
			t.Fatalf("comparison identity omitted original %d or actual %d: %v", originalID, stagedID, moved)
		}
	} else if !isDropLockTimeout(restoreErr) {
		t.Fatalf("the checked drop's pin did not block name restoration: %v", restoreErr)
	}
	restore()
	if restoreErr != nil || identity(original) != originalID || identity(staged) != stagedID {
		t.Fatalf("restore original identities after rollback: %v", restoreErr)
	}
	if got := f.eventIDs(t, target, id); !slices.Equal(got, before) {
		t.Fatalf("original event IDs changed: got %v, want %v", got, before)
	}
	f.assertTenant(t, id, 1, 0)
	t.Logf("bound count rejected the substituted object %d for original %d at %s and preserved all 42 rows", stagedID, originalID, phase)
	t.Run("same count unchained substitution", func(t *testing.T) {
		if f.dialect == plugin.DialectPostgres {
			checkedDropExec(t, f.owner, "CREATE TABLE s_count.audit_chain_heads (LIKE s_swap.audit_chain_heads INCLUDING ALL)")
			checkedDropExec(t, f.owner, "INSERT INTO s_count.audit_chain_heads SELECT * FROM s_swap.audit_chain_heads")
			checkedDropExec(t, f.owner, "GRANT SELECT ON s_count.audit_chain_heads TO cleat_app")
		}
		checkedDropExec(t, f.owner, "DELETE FROM "+original+" WHERE id = "+f.placeholder(), extra.String())
		originalUnchained := []uuid.UUID{uuid.New(), uuid.New()}
		for _, pair := range []struct {
			table string
			ids   []uuid.UUID
		}{{original, originalUnchained}, {staged, []uuid.UUID{uuid.New(), uuid.New()}}} {
			for _, event := range pair.ids {
				checkedDropExec(t, f.owner, "INSERT INTO "+pair.table+" (id, tenant_id, method, path, stream) VALUES ("+
					f.placeholder()+", "+ph2+", 'POST', '/unchained', 'access')", event.String(), id.String())
			}
		}
		exportDB := f.auditSchemaRuntime(t, target)
		if err := swap(false); err != nil {
			t.Fatal(err)
		}
		swapped = true
		for i := range 2 {
			copy := f.expect(t, id, map[string]*sql.DB{target: exportDB})
			if len(copy.Schemas) != 1 || len(copy.Schemas[0].Streams) != 1 {
				t.Fatalf("staged export coverage = %+v", copy)
			}
			el := copy.Schemas[0].Streams[0]
			if el.Seq != 41 || el.Events != 43 || el.Unchained != 2 {
				t.Fatalf("staged export checkpoint = %+v, want 41/43/2", el)
			}
			if i == 0 {
				req.AuditExpectation = &copy
			} else if !auditexpect.EqualCoverage(*req.AuditExpectation, copy) {
				t.Fatal("the two substitute exports disagree")
			}
		}
		restore()
		if restoreErr != nil || identity(original) != originalID || identity(staged) != stagedID {
			t.Fatalf("restore unchained fixture: %v", restoreErr)
		}
		auth.SetDropHooks(f.store, nil, nil, nil, nil, nil)
		_, err := f.store.DropTenant(t.Context(), req)
		var unchained *auth.DropUnchainedError
		if !errors.As(err, &unchained) || len(unchained.Counts) != 1 ||
			unchained.Counts[0] != (auth.DropUnchainedCount{Schema: target, Stream: "access", Unchained: 2}) {
			t.Fatalf("expected unchained refusal on matching 41/43/2 coverage: %v", err)
		}
		f.assertTenant(t, id, 1, 0)
		for _, event := range originalUnchained {
			if f.count(t, original, "id", event) != 1 {
				t.Fatalf("unchained original %s missing after refusal", event)
			}
		}
		accepted := req.AuditExpectation.AcceptUnchainedLoss()
		req.AuditExpectation = &accepted
		res, err := f.store.DropTenant(t.Context(), req)
		if err != nil || res.AuditExpectation != "matched" || res.AuditUnchainedLoss != 2 {
			t.Fatalf("accepted unchained loss: %+v, %v", res, err)
		}
		f.assertTenant(t, id, 0, 1)
		if got := len(f.eventIDs(t, target, id)); got != 0 {
			t.Fatalf("unchained loss accepted, but %d original events survive", got)
		}
	})

}
