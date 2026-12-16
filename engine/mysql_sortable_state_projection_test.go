package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/go-sql-driver/mysql"
)

func TestMySQLSortableStateProjection(t *testing.T) {
	db, store, _ := mysqlChangeFeedDB(t, 0)
	ctx := context.Background()
	const name = "sort-projection"
	for i, keys := range [][]string{{"rank", "A.b-c"}, {"rank"}, nil} {
		if err := store.DeployWorkflowDef(ctx, &WorkflowDef{Name: name, Version: i + 1,
			WASMBytes: []byte{0}, ABIVersion: 1, MinVersion: 1, SortableStateKeys: keys}); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	assertState := func(id string, want map[string]string) {
		t.Helper()
		rows, err := db.Query(`SELECT state_key, sort_bytes FROM workflow_state_sort WHERE run_id = ?`, id)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := map[string]string{}
		for rows.Next() {
			var key, value string
			if err := rows.Scan(&key, &value); err != nil {
				t.Fatal(err)
			}
			got[key] = value
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(got, want) {
			t.Fatalf("projection for %s: got %q, want %q", id, got, want)
		}
	}
	const document = `{"rank":"one","A.b-c":""}`
	exec(`INSERT INTO workflow_instances (id, tenant_id, def_name, def_version, status, input, query_state)
		VALUES ('sort-first', ?, ?, 1, 'ready', '{}', ?), ('sort-second', ?, ?, 1, 'ready', '{}', ?)`,
		DefaultTenantUUID, name, document, DefaultTenantUUID, name, document)
	for _, id := range []string{"sort-first", "sort-second"} {
		assertState(id, map[string]string{"rank": "one", "A.b-c": ""})
	}
	exec(`UPDATE workflow_instances SET def_version = 2 WHERE id = 'sort-first'`)
	assertState("sort-first", map[string]string{"rank": "one"})
	exec(`UPDATE workflow_instances SET def_version = 3 WHERE id = 'sort-first'`)
	assertState("sort-first", nil)
	exec(`UPDATE workflow_instances SET def_version = 1 WHERE id = 'sort-first'`)
	assertState("sort-first", map[string]string{"rank": "one", "A.b-c": ""})

	exec(`INSERT INTO workflow_state_sort VALUES (?, 'sort-first', 'sentinel', 'keep')`, DefaultTenantUUID)
	for _, state := range []any{nil, `1`, `"scalar"`, `["one"]`, `{"rank":null,"A.b-c":1}`,
		`{"rank":false,"A.b-c":{}}`, `{"Rank":"case","rank ":"space","A":{"b-c":"nested"}}`,
		`{"rank":"first","rank":null}`} {
		exec(`UPDATE workflow_instances SET query_state = ? WHERE id = 'sort-first'`, state)
		assertState("sort-first", map[string]string{"sentinel": "keep"})
		exec(`UPDATE workflow_instances SET query_state = ? WHERE id = 'sort-first'`, document)
		assertState("sort-first", map[string]string{"sentinel": "keep", "rank": "one", "A.b-c": ""})
	}
	exec(`UPDATE workflow_instances SET query_state = '{"rank":null,"rank":"last"}' WHERE id IN ('sort-first','sort-second')`)
	assertState("sort-first", map[string]string{"sentinel": "keep", "rank": "last"})
	assertState("sort-second", map[string]string{"rank": "last"})

	for _, value := range []string{"", "\x00\x00", strings.Repeat("a", 511) + "\x00z",
		strings.Repeat("a", 511) + "€", strings.Repeat("b", 5000), strings.Repeat("c", 2<<20)} {
		raw, err := json.Marshal(map[string]string{"rank": value})
		if err != nil {
			t.Fatal(err)
		}
		exec(`UPDATE workflow_instances SET query_state = ? WHERE id = 'sort-second'`, string(raw))
		want := strings.TrimRight(value[:min(512, len(value))], "\x00")
		assertState("sort-second", map[string]string{"rank": want})
	}
	var mysqlErr *mysql.MySQLError
	_, err := db.Exec(`UPDATE workflow_instances SET query_state = ? WHERE id = 'sort-second'`, `{"rank":"\ud800"}`)
	if !errors.As(err, &mysqlErr) || mysqlErr.Number != 3140 {
		t.Fatalf("expected JSON parser error for unpaired surrogate, got %v", err)
	}

	// A projection write would raise on both the equal-document fast path and
	// a document change whose normalized rank remains equal.
	exec(`CREATE TRIGGER reject_sort_insert BEFORE INSERT ON workflow_state_sort FOR EACH ROW
		SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'redundant projection insert'`)
	exec(`CREATE TRIGGER reject_sort_update BEFORE UPDATE ON workflow_state_sort FOR EACH ROW
		SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'redundant projection update'`)
	exec(`CREATE TRIGGER reject_sort_delete BEFORE DELETE ON workflow_state_sort FOR EACH ROW
		SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'redundant projection delete'`)
	exec(`UPDATE workflow_instances SET query_state = query_state WHERE id = 'sort-second'`)
	exec(`UPDATE workflow_instances SET query_state = ? WHERE id = 'sort-second'`,
		`{"other":1,"rank":"`+strings.Repeat("c", 1100)+`"}`)
	exec(`DROP TRIGGER reject_sort_insert`)
	exec(`DROP TRIGGER reject_sort_update`)
	exec(`DROP TRIGGER reject_sort_delete`)

	exec(`UPDATE workflow_instances SET query_state = ? WHERE id = 'sort-first'`, `{"rank":"tie\u0000"}`)
	exec(`UPDATE workflow_instances SET query_state = '{"rank":"tie"}' WHERE id = 'sort-second'`)
	var tiedRuns string
	if err := db.QueryRow(`SELECT GROUP_CONCAT(run_id ORDER BY sort_bytes, run_id)
		FROM workflow_state_sort WHERE tenant_id = ? AND state_key = 'rank'`, DefaultTenantUUID).Scan(&tiedRuns); err != nil ||
		tiedRuns != "sort-first,sort-second" {
		t.Fatalf("normalized ties should order by run ID: %s, %v", tiedRuns, err)
	}
	assertState("sort-first", map[string]string{"rank": "tie", "sentinel": "keep"})
	assertState("sort-second", map[string]string{"rank": "tie"})

	_, err = db.Exec(`DELETE FROM workflow_defs WHERE tenant_id = ? AND name = ? AND version = 1`, DefaultTenantUUID, name)
	if !errors.As(err, &mysqlErr) || mysqlErr.Number != 1451 {
		t.Fatalf("live runs must protect their definition: %v", err)
	}
	exec(`DELETE FROM workflow_instances WHERE id = 'sort-first'`)
	assertState("sort-first", nil)
	testutil.CleanupMySQLTestData(t, db)
	assertState("sort-second", nil)
}

func TestMySQLSortableStateCurrentReads(t *testing.T) {
	db, store, _ := mysqlChangeFeedDB(t, 0)
	ctx := context.Background()
	start := func(name string) {
		t.Helper()
		if err := store.DeployWorkflowDef(ctx, &WorkflowDef{Name: name, Version: 1,
			WASMBytes: []byte{0}, SortableStateKeys: []string{"rank"}}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.StartNewRun(ctx, name, name, 1, []byte("{}"), "", DefaultTenantUUID, 0); err != nil {
			t.Fatal(err)
		}
	}
	start("before-snapshot")
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM workflow_state_sort`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("snapshot: %d rows, %v", count, err)
	}
	if _, err := db.Exec(`UPDATE workflow_instances SET query_state = '{"rank":"before-clear"}' WHERE id = 'before-snapshot'`); err != nil {
		t.Fatal(err)
	}
	const publishedProjection = `SELECT COUNT(*) FROM workflow_state_sort WHERE run_id = 'before-snapshot' AND state_key = 'rank'`
	if err := db.QueryRow(publishedProjection).Scan(&count); err != nil || count != 1 {
		t.Fatalf("committed publish: %d rows, %v", count, err)
	}
	if err := tx.QueryRow(publishedProjection).Scan(&count); err != nil || count != 0 {
		t.Fatalf("repeatable-read snapshot after publish: %d rows, %v", count, err)
	}
	start("after-snapshot")
	if _, err := tx.Exec(`UPDATE workflow_instances SET query_state = '{}' WHERE id = 'before-snapshot'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`UPDATE workflow_instances SET query_state = '{"rank":"current"}' WHERE id = 'after-snapshot'`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var id, value string
	if err := db.QueryRow(publishedProjection).Scan(&count); err != nil || count != 0 {
		t.Fatalf("reconcile left %d stale rows for before-snapshot/rank: %v", count, err)
	}
	if err := db.QueryRow(`SELECT run_id, sort_bytes FROM workflow_state_sort`).Scan(&id, &value); err != nil || id != "after-snapshot" || value != "current" {
		t.Fatalf("after-snapshot projection = %q/%q: %v", id, value, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM workflow_state_sort`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected exactly one row after reconcile: %d, %v", count, err)
	}
}

func TestMySQLSortableStateOutOfBandDeclarations(t *testing.T) {
	db, store, _ := mysqlChangeFeedDB(t, 0)
	ctx := context.Background()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for version, keys := range [][]string{nil, {"rank"}} {
		if err := store.DeployWorkflowDef(ctx, &WorkflowDef{Name: "sort-oob", Version: version + 1,
			WASMBytes: []byte{1}, SortableStateKeys: keys}); err != nil {
			t.Fatal(err)
		}
	}
	for version, raw := range map[int]string{3: `{"rank":true}`, 4: `["b\"ad"]`} {
		exec(`INSERT INTO workflow_defs (tenant_id, name, version, wasm_bytes, abi_version, min_version, sortable_state_keys)
			VALUES (?, 'sort-oob', ?, X'00', 1, 1, ?)`, DefaultTenantUUID, version, raw)
	}
	exec(`INSERT INTO workflow_instances (id, tenant_id, def_name, def_version, status, input, query_state)
		VALUES ('missing-old', ?, 'sort-oob', 1, 'ready', '{}', '{"rank":"one"}'),
		       ('non-array', ?, 'sort-oob', 3, 'ready', '{}', '{"rank":"one"}'),
		       ('invalid-key', ?, 'sort-oob', 4, 'ready', '{}', '{}')`,
		DefaultTenantUUID, DefaultTenantUUID, DefaultTenantUUID)
	exec(`INSERT INTO workflow_state_sort VALUES (?, 'missing-old', 'sentinel', 'keep')`, DefaultTenantUUID)
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `SET FOREIGN_KEY_CHECKS = 0`); err != nil {
		t.Fatal(err)
	}
	_, deleteErr := conn.ExecContext(ctx, `DELETE FROM workflow_defs WHERE tenant_id = ? AND name = 'sort-oob' AND version = 1`, DefaultTenantUUID)
	_, restoreErr := conn.ExecContext(ctx, `SET FOREIGN_KEY_CHECKS = 1`)
	if err := errors.Join(deleteErr, restoreErr); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE workflow_instances SET def_version = 2 WHERE id = 'missing-old'`)
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM workflow_state_sort WHERE run_id = 'missing-old'
		AND ((state_key = 'rank' AND sort_bytes = 'one') OR (state_key = 'sentinel' AND sort_bytes = 'keep'))`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("missing OLD definition must still allow reconciliation: %d, %v", count, err)
	}
	claim, err := claimSpecific(t, ctx, store, "invalid-key", "publisher")
	if err != nil {
		t.Fatal(err)
	}
	err = store.PublishQueryState(ctx, "invalid-key", "publisher", claim.Generation, map[string]string{"rank": "one"})
	var mysqlErr *mysql.MySQLError
	if !errors.As(err, &mysqlErr) || mysqlErr.Number != 3143 {
		t.Fatalf("expected invalid JSON extraction path: %v", err)
	}
	var state string
	if err := db.QueryRow(`SELECT query_state FROM workflow_instances WHERE id = 'invalid-key'`).Scan(&state); err != nil || state != "{}" {
		t.Fatalf("failed publish changed the document to %q: %v", state, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM workflow_state_sort WHERE run_id IN ('invalid-key', 'non-array')`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("malformed declarations have projection rows: %d, %v", count, err)
	}
}
