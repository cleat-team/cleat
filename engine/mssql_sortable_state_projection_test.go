package engine

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/migration"
	mssql "github.com/microsoft/go-mssqldb"
)

func requireMSSQLStateError(t *testing.T, err error, number int32, message string) {
	t.Helper()
	var serverErr mssql.Error
	if !errors.As(err, &serverErr) || serverErr.Number != number || !strings.Contains(serverErr.Message, message) {
		t.Fatalf("error = %v, want SQL Server %d containing %q", err, number, message)
	}
}

func execMSSQLState(t *testing.T, conn *sql.Conn, query string, args ...any) {
	t.Helper()
	if _, err := conn.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("%s: %v", firstLine(query), err)
	}
}

func requireMSSQLProjection(t *testing.T, conn *sql.Conn, id string, want map[string][]byte) {
	t.Helper()
	rows, err := conn.QueryContext(context.Background(),
		`SELECT state_key, sort_bytes FROM dbo.workflow_state_sort WHERE run_id = @p1`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var key string
		var value []byte
		if err := rows.Scan(&key, &value); err != nil {
			t.Fatal(err)
		}
		expected, ok := want[key]
		if !ok || !bytes.Equal(value, expected) {
			t.Errorf("%s[%s] = %x, want %x (present=%v)", id, key, value, expected, ok)
		}
		n++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if n != len(want) {
		t.Errorf("%s has %d projected keys, want %d", id, n, len(want))
	}
}

func deployMSSQLState(t *testing.T, store *MSSQLStore, version int, keys []string) {
	t.Helper()
	if err := store.DeployWorkflowDef(context.Background(), &WorkflowDef{
		Name: "sortable", Version: version, WASMBytes: []byte{0}, SortableStateKeys: keys,
	}); err != nil {
		t.Fatalf("deploy version %d: %v", version, err)
	}
}

func TestMSSQLSortableStateProjection(t *testing.T) {
	rig := mssqlFeedProducerRig(t, "4647_projection")
	ctx := rig.ctx
	store := rig.storeFor(rig.tenantA)
	app := rig.appConn(rig.tenantA)
	deployMSSQLState(t, store, 1, []string{"rank", "d.ot", "hy-phen"})
	deployMSSQLState(t, store, 2, []string{"d.ot"})
	deployMSSQLState(t, store, 3, []string{})

	execMSSQLState(t, app, `INSERT INTO dbo.workflow_instances (id, def_name, def_version, tenant_id, assigned_to, query_state)
		VALUES (N'a', N'sortable', 1, @p1, N'worker', N'{"rank":"initial","d.ot":"dot","hy-phen":"hyphen"}'),
		       (N'b', N'sortable', 1, @p1, N'worker', N'{"rank":"second"}')`, rig.tenantA)
	requireMSSQLProjection(t, app, "a", map[string][]byte{"rank": []byte("initial"), "d.ot": []byte("dot"), "hy-phen": []byte("hyphen")})
	requireMSSQLProjection(t, app, "b", map[string][]byte{"rank": []byte("second")})

	// Audit only actual changes. SQL Server can call an AFTER trigger for a
	// statement with zero affected rows, so counting trigger invocations lies.
	mssqlFeedExec(t, rig.admin, `CREATE TABLE dbo.sort_activity (counted int NOT NULL)`)
	mssqlFeedExec(t, rig.admin, `CREATE TRIGGER dbo.sort_activity_trigger ON dbo.workflow_state_sort AFTER INSERT, UPDATE, DELETE AS
		BEGIN
		    IF ROWCOUNT_BIG() = 0 RETURN;
		    SET NOCOUNT ON;
		    INSERT INTO dbo.sort_activity (counted) VALUES (1);
		END`)
	var before, after int
	if err := rig.admin.QueryRowContext(ctx, `SELECT COUNT(*) FROM dbo.sort_activity`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := store.PublishQueryState(ctx, "b", "worker", 0, map[string]string{"rank": "second"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PublishQueryState(ctx, "b", "worker", 0, map[string]string{"rank": "second", "other": "changed"}); err != nil {
		t.Fatal(err)
	}
	execMSSQLState(t, app, `UPDATE dbo.workflow_instances SET heartbeat_at = SYSUTCDATETIME(), status = N'running' WHERE id IN (N'a', N'b')`)
	if err := rig.admin.QueryRowContext(ctx, `SELECT COUNT(*) FROM dbo.sort_activity`).Scan(&after); err != nil || after != before {
		t.Fatalf("unchanged projected value or status/heartbeat wrote projection rows: %d -> %d, %v", before, after, err)
	}

	// A status-only update must not reach reconciliation even if an owner
	// has made the stored projection disagree with the document.
	execMSSQLState(t, rig.observe(rig.tenantA), `UPDATE dbo.workflow_state_sort SET sort_bytes = 0x00
		WHERE run_id = N'a' AND state_key = N'rank'`)
	execMSSQLState(t, app, `UPDATE dbo.workflow_instances SET status = N'ready' WHERE id = N'a'`)
	requireMSSQLProjection(t, app, "a", map[string][]byte{"rank": {0}, "d.ot": []byte("dot"), "hy-phen": []byte("hyphen")})

	execMSSQLState(t, app, `UPDATE dbo.workflow_instances SET def_version = 2 WHERE id = N'a'`)
	requireMSSQLProjection(t, app, "a", map[string][]byte{"d.ot": []byte("dot")})
	execMSSQLState(t, app, `UPDATE dbo.workflow_instances SET def_version = 3 WHERE id = N'a'`)
	requireMSSQLProjection(t, app, "a", nil)
	execMSSQLState(t, app, `UPDATE dbo.workflow_instances SET query_state = N'{"rank":"updated"}' WHERE id IN (N'a', N'b')`)
	requireMSSQLProjection(t, app, "a", nil)
	requireMSSQLProjection(t, app, "b", map[string][]byte{"rank": []byte("updated")})

	execMSSQLState(t, app, `MERGE dbo.workflow_instances AS target
		USING (VALUES (N'b'), (N'c')) AS source(id) ON target.id = source.id AND target.tenant_id = @p1
		WHEN MATCHED THEN UPDATE SET status = N'ready'
		WHEN NOT MATCHED THEN INSERT (id, def_name, def_version, tenant_id, query_state)
		    VALUES (source.id, N'sortable', 1, @p1, N'{"rank":"mixed"}');`, rig.tenantA)
	requireMSSQLProjection(t, app, "b", map[string][]byte{"rank": []byte("updated")})
	requireMSSQLProjection(t, app, "c", map[string][]byte{"rank": []byte("mixed")})

	const update = `UPDATE dbo.workflow_instances SET query_state = @p1 WHERE id = N'b'`
	for _, scalar := range []string{`3`, `"scalar"`} {
		_, err := app.ExecContext(ctx, update, scalar)
		requireMSSQLStateError(t, err, 547, "ck_workflow_instances_query_state")
		requireMSSQLProjection(t, app, "b", map[string][]byte{"rank": []byte("updated")})
	}
	for _, empty := range []any{nil, `["rank"]`, `{}`, `{"rank":"string","rank":null}`,
		`{"rank":null,"rank":"string"}`, `{"rank ":"alias"}`, `{"Rank":"case"}`,
		`{"rank":false}`, `{"rank":0}`, `{"rank":{}}`, `{"rank":[]}`, `{"rank":null}`} {
		execMSSQLState(t, app, update, `{"rank":"seed"}`)
		requireMSSQLProjection(t, app, "b", map[string][]byte{"rank": []byte("seed")})
		execMSSQLState(t, app, update, empty)
		requireMSSQLProjection(t, app, "b", nil)
	}
	execMSSQLState(t, app, update, `{"rank":"kept","rank ":"alias"}`)
	requireMSSQLProjection(t, app, "b", map[string][]byte{"rank": []byte("kept")})

	var version string
	var compat int
	if err := rig.admin.QueryRowContext(ctx, `SELECT CONVERT(varchar(32), SERVERPROPERTY('ProductVersion')), compatibility_level
		FROM sys.databases WHERE database_id = DB_ID()`).Scan(&version, &compat); err != nil {
		t.Fatal(err)
	}
	t.Logf("SQL Server %s compatibility %d", version, compat)
	for _, value := range []string{
		"", "end ", "a\x00b", "end\x00", "\x00\x00", "a\u0801\x00", "a\u030d\x00", "a\u2f8f\x00",
		"a\u0410\x00", "a\u061d\x00", strings.Repeat("x", 511) + "界",
		strings.Repeat("x", 511) + "\x00remainder", strings.Repeat("界", 5000), strings.Repeat("z", 2<<20),
	} {
		doc, err := json.Marshal(map[string]string{"rank": value})
		if err != nil {
			t.Fatal(err)
		}
		execMSSQLState(t, app, update, string(doc))
		want := bytes.TrimRight([]byte(value[:min(len(value), 512)]), "\x00")
		requireMSSQLProjection(t, app, "b", map[string][]byte{"rank": want})
	}
	execMSSQLState(t, app, update, `{"rank":"\ud800"}`)
	requireMSSQLProjection(t, app, "b", map[string][]byte{"rank": []byte("\ufffd")})

	for i, id := range []string{"b", "c"} {
		doc, err := json.Marshal(map[string]string{"rank": strings.Repeat("x", 1100) + fmt.Sprint(1-i)})
		if err != nil {
			t.Fatal(err)
		}
		execMSSQLState(t, app, `UPDATE dbo.workflow_instances SET query_state = @p1 WHERE id = @p2`, string(doc), id)
		requireMSSQLProjection(t, app, id, map[string][]byte{"rank": []byte(strings.Repeat("x", 512))})
	}
	var first string
	if err := app.QueryRowContext(ctx, `SELECT TOP (1) run_id FROM dbo.workflow_state_sort
		WHERE tenant_id = @p1 AND state_key = N'rank' ORDER BY sort_bytes, run_id`, rig.tenantA).Scan(&first); err != nil || first != "b" {
		t.Fatalf("tied run ID order: first = %q, err = %v", first, err)
	}
}

func TestMSSQLSortableStatePrivilegesAndReplay(t *testing.T) {
	rig := mssqlFeedProducerRig(t, "4647_privileges")
	ctx := rig.ctx
	app := rig.appConn(rig.tenantA)
	other := rig.appConn(rig.tenantB)
	store := rig.storeFor(rig.tenantA)
	deployMSSQLState(t, store, 1, []string{"rank"})
	execMSSQLState(t, app, `INSERT INTO dbo.workflow_instances (id, def_name, def_version, tenant_id, assigned_to)
		VALUES (N'run', N'sortable', 1, @p1, N'worker')`, rig.tenantA)
	if err := store.PublishQueryState(ctx, "run", "worker", 0, map[string]string{"rank": "legitimate"}); err != nil {
		t.Fatal(err)
	}
	want := map[string][]byte{"rank": []byte("legitimate")}
	requireMSSQLProjection(t, app, "run", want)
	requireMSSQLProjection(t, other, "run", nil)

	_, err := app.ExecContext(ctx, `INSERT INTO dbo.workflow_state_sort VALUES (@p1, N'run', N'forged', 0x01)`, rig.tenantA)
	requireMSSQLStateError(t, err, 229, "INSERT")
	_, err = app.ExecContext(ctx, `UPDATE dbo.workflow_state_sort SET sort_bytes = 0x01 WHERE run_id = N'run'`)
	requireMSSQLStateError(t, err, 229, "UPDATE")
	_, err = rig.observe(rig.tenantA).ExecContext(ctx, `INSERT INTO dbo.workflow_state_sort
		VALUES (@p1, N'run', N'cross-tenant', 0x01)`, rig.tenantB)
	requireMSSQLStateError(t, err, 33504, "block predicate")

	predicateCount := func(want int) {
		t.Helper()
		var n int
		err := rig.admin.QueryRowContext(ctx, `SELECT COUNT(*) FROM sys.security_policies AS p
			JOIN sys.security_predicates AS f ON p.object_id = f.object_id
			WHERE p.name = N'TenantFilter_WorkflowStateSort' AND p.is_enabled = 1
			  AND f.target_object_id = OBJECT_ID(N'dbo.workflow_state_sort')`).Scan(&n)
		if err != nil || n != want {
			t.Fatalf("enabled projection predicates = %d, want %d: %v", n, want, err)
		}
	}
	predicateCount(4)
	if err := testutil.MSSQLDropTenantFilterPolicies(rig.admin); err != nil {
		t.Fatal(err)
	}
	predicateCount(0)
	dir := filepath.Join(filepath.Dir(migrationsDir(t)), "mssql")
	for _, name := range []string{"002_defaults.sql", "003_procedures.sql"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		for _, batch := range migration.SplitMSSQL(string(data)) {
			if strings.TrimSpace(batch) != "" {
				mssqlFeedExec(t, rig.admin, batch)
			}
		}
	}
	for i := 0; i < 2; i++ {
		if err := testutil.MSSQLRestoreLaterFilterPolicies(rig.admin, dir); err != nil {
			t.Fatal(err)
		}
		predicateCount(4)
		requireMSSQLProjection(t, app, "run", want)
		requireMSSQLProjection(t, other, "run", nil)
	}

	execMSSQLState(t, app, `DELETE FROM dbo.workflow_instances WHERE id = N'run'`)
	requireMSSQLProjection(t, app, "run", nil)

	mssqlFeedExec(t, rig.admin, `DENY SELECT ON dbo.schema_migrations TO cleat_app_role`)
	err = CheckSortableStateKeysDeploy(ctx, store, []string{"rank"})
	requireMSSQLStateError(t, err, 229, "SELECT")
	err = store.DeployWorkflowDef(ctx, &WorkflowDef{
		Name: "sortable", Version: 1, WASMBytes: []byte{0}, SortableStateKeys: []string{"rank"},
	})
	requireMSSQLStateError(t, err, 229, "SELECT")
	deployMSSQLState(t, store, 1, nil)
}

// Some database defaults transcode even a varchar converted from varbinary
// when an explicit non-UTF-8 collation is applied for trimming.
func TestMSSQLSortableStateCutIgnoresDatabaseCollation(t *testing.T) {
	mssqlFeedRequire(t)
	for _, fixture := range []struct {
		name      string
		collation string
		compat    int
	}{
		{"utf8", "Latin1_General_100_CI_AS_SC_UTF8", 130},
		{"jis", "Japanese_CI_AS", 150},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			db, _ := mssqlFeedScratchDB(t, "4647_cut_"+fixture.name)
			// A connection pooled before the collation change cannot be reset
			// against the database's new collation.
			db.SetMaxIdleConns(0)
			mssqlFeedExec(t, db, "ALTER DATABASE CURRENT COLLATE "+fixture.collation)
			mssqlFeedExec(t, db, fmt.Sprintf("ALTER DATABASE CURRENT SET COMPATIBILITY_LEVEL = %d", fixture.compat))
			db.SetMaxIdleConns(2)
			testutil.SetupMSSQLFullSchema(t, db)
			conn := mssqlFeedConn(t, db, DefaultTenantUUID)
			deployMSSQLState(t, NewMSSQLStore(db), 1, []string{"rank"})
			execMSSQLState(t, conn, `INSERT INTO dbo.workflow_instances
				(id, def_name, def_version, tenant_id, query_state)
				VALUES (N'run', N'sortable', 1, @p1, N'{}')`, DefaultTenantUUID)
			for _, value := range []string{
				"a\u0801\x00", "a\u030d\x00", "a\u2f8f\x00", "a\u0410\x00", "a\u061d\x00",
				"\x00", strings.Repeat("x", 511) + "界", strings.Repeat("x", 511) + "\x00more",
			} {
				doc, err := json.Marshal(map[string]string{"rank": value})
				if err != nil {
					t.Fatal(err)
				}
				execMSSQLState(t, conn, `UPDATE dbo.workflow_instances SET query_state = @p1 WHERE id = N'run'`, string(doc))
				expected := bytes.TrimRight([]byte(value[:min(len(value), 512)]), "\x00")
				requireMSSQLProjection(t, conn, "run", map[string][]byte{"rank": expected})
			}
		})
	}
}
