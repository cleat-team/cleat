package engine

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/migrations"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

func TestPostgresSortableStateProjection(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	store := NewPostgresStore(db)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	assertState := func(id string, want map[string]string) {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT state_key, sort_bytes FROM workflow_state_sort WHERE run_id = $1`, id)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := make(map[string]string)
		for rows.Next() {
			var key string
			var value []byte
			if err := rows.Scan(&key, &value); err != nil {
				t.Fatal(err)
			}
			got[key] = string(value)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(got, want) {
			t.Fatalf("projection for %q: got %q, want %q", id, got, want)
		}
	}
	deploy := func(version int, keys []string) error {
		return store.DeployWorkflowDef(ctx, &WorkflowDef{Name: "state-sort-test", Version: version,
			ABIVersion: 1, MinVersion: 1, WASMBytes: []byte{0}, SortableStateKeys: keys})
	}

	unmarkSortableStateForTest(t, db)
	for version, keys := range [][]string{{"rank", "A"}, {"rank"}, nil} {
		if err := deploy(version+1, keys); err != nil {
			t.Fatal(err)
		}
	}
	gotKeys, err := WorkflowDefSortableStateKeys(ctx, store, "state-sort-test", 1)
	if err != nil || !slices.Equal(gotKeys, []string{"A", "rank"}) {
		t.Fatalf("stored declaration = %v, %v", gotKeys, err)
	}
	if err := deploy(1, []string{"rank", "a"}); !errors.Is(err, ErrSortableStateKeysImmutable) {
		t.Fatalf("changing a declaration: %v", err)
	}
	if err := deploy(3, []string{}); err != nil {
		t.Fatalf("stated empty on an existing undeclared version: %v", err)
	}
	requireSortableStateSQLState(t, func() error {
		_, err := db.Exec(`UPDATE workflow_defs SET sortable_state_keys = ARRAY['A', 'Rank']
			WHERE name = 'state-sort-test' AND version = 1`)
		return err
	}(), "55000")

	const id = "state-sort-projection"
	if _, _, err := store.StartNewRun(ctx, id, "state-sort-test", 1, []byte(`{}`), "", DefaultTenantUUID, 0); err != nil {
		t.Fatal(err)
	}
	claim, err := claimSpecific(t, ctx, store, id, "state-sort-publisher")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PublishQueryState(ctx, id, "state-sort-publisher", claim.Generation, map[string]string{"A": "", "rank": "one"}); err != nil {
		t.Fatal(err)
	}
	assertState(id, map[string]string{"A": "", "rank": "one"})
	t.Cleanup(func() {
		exec(`DROP TRIGGER IF EXISTS sort_test_reject_projected_write ON workflow_state_sort;
			DROP FUNCTION IF EXISTS sort_test_reject_projected_write()`)
	})
	exec(`
		CREATE FUNCTION sort_test_reject_projected_write() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'unchanged projected pair was written';
		END;
		$$;
		CREATE TRIGGER sort_test_reject_projected_write BEFORE INSERT OR UPDATE OR DELETE ON workflow_state_sort
			FOR EACH ROW EXECUTE FUNCTION sort_test_reject_projected_write();
	`)
	if err := store.PublishQueryState(ctx, id, "state-sort-publisher", claim.Generation, map[string]string{"A": "", "rank": "one"}); err != nil {
		t.Fatalf("unchanged publish tried to write the projection: %v", err)
	}
	exec(`UPDATE workflow_payloads SET query_state = '{"A":"","rank":"one","extra":true}' WHERE id = $1`, id)
	exec(`DROP TRIGGER sort_test_reject_projected_write ON workflow_state_sort`)
	update := func(doc any) {
		exec(`UPDATE workflow_payloads SET query_state = $2::jsonb WHERE id = $1`, id, doc)
	}
	update(`{"rank":"one","Rank":"ignored"}`)
	assertState(id, map[string]string{"rank": "one"})
	for _, value := range []any{nil, "123", `"sealed"`, `["one"]`, `{"rank":"one","rank":null}`, `{"rank":true,"A":[]}`} {
		update(`{"rank":"before"}`)
		update(value)
		assertState(id, nil)
	}
	update(`{"rank":null,"rank":"last"}`)
	assertState(id, map[string]string{"rank": "last"})
	prefix := strings.Repeat("a", 1100)
	update(`{"rank":"` + prefix + `z","A":"` + prefix + `y"}`)
	assertState(id, map[string]string{"A": prefix[:512], "rank": prefix[:512]})
	wide := strings.Repeat("界", 5000)
	update(`{"rank":"` + wide + `","A":""}`)
	assertState(id, map[string]string{"A": "", "rank": wide[:512]})
	for _, invalid := range []struct{ doc, state string }{
		{`{"rank":"\u0000"}`, "22P05"},
		{`{"rank":"\uD800"}`, "22P02"},
	} {
		_, err := db.Exec(`UPDATE workflow_payloads SET query_state = $2::jsonb WHERE id = $1`, id, invalid.doc)
		requireSortableStateSQLState(t, err, invalid.state)
		assertState(id, map[string]string{"A": "", "rank": wide[:512]})
	}

	const maxRunIDBytes = 1024
	for _, size := range []int{maxRunIDBytes, maxRunIDBytes + 1} {
		longID := strings.Repeat("x", size)
		if _, _, err := store.StartNewRun(ctx, longID, "state-sort-test", 1, []byte(`{}`), "", DefaultTenantUUID, 0); err != nil {
			t.Fatal(err)
		}
		exec(`UPDATE workflow_payloads SET query_state = '{"rank":"present"}' WHERE id = $1`, longID)
		if size == maxRunIDBytes {
			assertState(longID, map[string]string{"rank": "present"})
		} else {
			assertState(longID, nil)
		}
	}
	exec(`UPDATE workflow_payloads SET def_version = 2 WHERE id = $1`, id)
	assertState(id, map[string]string{"rank": wide[:512]})
	exec(`UPDATE workflow_payloads SET def_version = 3 WHERE id = $1`, id)
	assertState(id, nil)
	exec(`UPDATE workflow_payloads SET def_version = 1 WHERE id = $1`, id)
	assertState(id, map[string]string{"A": "", "rank": wide[:512]})

	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, err = tx.Exec(`UPDATE workflow_payloads SET query_state = '{"rank":"too high"}' WHERE id = $1`, id)
	requireSortableStateSQLState(t, err, "55000")
	_ = tx.Rollback()
	assertState(id, map[string]string{"A": "", "rank": wide[:512]})

	if err := store.MarkPayloadEncryptionEnabled(ctx); err != nil {
		t.Fatal(err)
	}
	assertState(id, nil)
	update(`{"rank":"after marking"}`)
	assertState(id, nil)
	exec(`DELETE FROM payload_encryption_ever_enabled`)
	update(`{"rank":"after owner reset"}`)
	assertState(id, map[string]string{"rank": "after owner reset"})
	exec(`DELETE FROM workflow_instances WHERE id = $1`, id)
	assertState(id, nil)
}

func requireSortableStateSQLState(t *testing.T, err error, state string) {
	t.Helper()
	var pgErr *pq.Error
	if !errors.As(err, &pgErr) || string(pgErr.Code) != state {
		t.Fatalf("SQLSTATE %s expected, got %v", state, err)
	}
}

func TestPostgresSortableStateWritersUseReadCommitted(t *testing.T) {
	db := testDB(t)
	unmarkSortableStateForTest(t, db)
	ctx := context.Background()
	store := NewPostgresStore(db)
	if err := store.DeployWorkflowDef(ctx, &WorkflowDef{
		Name: "intent-workflow", Version: 1, WASMBytes: []byte{0, 'a', 's', 'm'},
		ABIVersion: 1, MinVersion: 1, SortableStateKeys: []string{"rank"},
	}); err != nil {
		t.Fatal(err)
	}

	// A single connection makes the session default apply to every transaction
	// begun by the writer, while each writer still goes through its real store.
	db.SetMaxOpenConns(1)
	// The session default and the pg_temp objects below live on this one connection, so it must not be
	// reaped for idleness (TestDB bounds idle time, cleat#5307): a new connection would lose them silently.
	db.SetConnMaxIdleTime(0)
	t.Cleanup(func() {
		if _, err := db.Exec(`RESET default_transaction_isolation`); err != nil {
			t.Error(err)
		}
	})
	if _, err := db.Exec(`SET default_transaction_isolation = 'repeatable read'`); err != nil {
		t.Fatal(err)
	}
	def := &WorkflowDef{Name: "high-isolation", Version: 1, SortableStateKeys: []string{"rank"}}
	if err := store.DeployWorkflowDef(ctx, def); !errors.Is(err, ErrSortableStateKeysIsolation) {
		t.Fatalf("high isolation deploy: %v", err)
	}
	// nextval survives the rollback. Each writer encounters 40P01 once, then
	// must start a fresh transaction and commit exactly one update.
	if _, err := db.Exec(`
		CREATE TEMP SEQUENCE sort_writer_attempts;
		CREATE FUNCTION pg_temp.sort_writer_deadlock() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF nextval('pg_temp.sort_writer_attempts') = 1 THEN
				RAISE EXCEPTION 'injected projection deadlock' USING ERRCODE = '40P01';
			END IF;
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER sort_writer_deadlock BEFORE UPDATE OF query_state ON workflow_payloads
		FOR EACH ROW EXECUTE FUNCTION pg_temp.sort_writer_deadlock();
	`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec(`DROP TRIGGER sort_writer_deadlock ON workflow_payloads`); err != nil {
			t.Error(err)
		}
	})
	for _, writer := range queryStateWriters() {
		t.Run(writer.name, func(t *testing.T) {
			id := newIntentWorkflow(t, ctx, store, "state-sort-pin")
			wf, err := claimSpecific(t, ctx, store, id, "state-sort-pin")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`ALTER SEQUENCE pg_temp.sort_writer_attempts RESTART WITH 1`); err != nil {
				t.Fatal(err)
			}
			if err := writer.run(ctx, store, id, "state-sort-pin", wf.Generation, map[string]string{"rank": "pinned"}); err != nil {
				t.Fatal(err)
			}
			if got := versionOf(t, ctx, store, id); got != 1 {
				t.Fatalf("query state version after retry: got %d, want 1", got)
			}
			var attempts int
			if err := db.QueryRow(`SELECT last_value FROM pg_temp.sort_writer_attempts`).Scan(&attempts); err != nil || attempts != 2 {
				t.Fatalf("writer attempts = %d, %v; want 2", attempts, err)
			}
			var projected string
			err = db.QueryRow(`SELECT convert_from(sort_bytes, 'UTF8') FROM workflow_state_sort WHERE run_id = $1 AND state_key = 'rank'`, id).Scan(&projected)
			if err != nil || projected != "pinned" {
				t.Fatalf("projection for %s: %q, %v", id, projected, err)
			}
		})
	}
}

func TestPostgresSortableStateProjectionRoleBoundary(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	unmarkSortableStateForTest(t, db)
	tenantA, roleA, runA := newTenantWithRole(t, ctx, db, "sort-a")
	tenantB, roleB, runB := newTenantWithRole(t, ctx, db, "sort-b")
	const seedRun = "sort-seed-role"
	store := NewPostgresStore(db)
	if err := store.DeployWorkflowDef(ctx, &WorkflowDef{Name: seedRun, Version: 1, WASMBytes: []byte{0},
		ABIVersion: 1, MinVersion: 1, SortableStateKeys: []string{"rank"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.StartNewRun(ctx, seedRun, seedRun, 1, []byte(`{}`), "", DefaultTenantUUID, 0); err != nil {
		t.Fatal(err)
	}
	asRole(t, db, "cleat_tenant_00000000_0000_0000_0000_000000000000", DefaultTenantUUID, true, func(tx *sql.Tx) {
		if _, err := tx.Exec(`UPDATE workflow_payloads SET query_state = '{"rank":"seed"}' WHERE id = $1`, seedRun); err != nil {
			t.Fatal(err)
		}
	})
	for _, row := range []struct{ tenant, role, run string }{
		{tenantA, roleA, runA}, {tenantB, roleB, runB},
		{tenantA, "cleat_app", runA},
	} {
		asRole(t, db, row.role, row.tenant, true, func(tx *sql.Tx) {
			if _, err := tx.Exec(`INSERT INTO workflow_defs
				(tenant_id, name, version, abi_version, min_version, wasm_bytes, sortable_state_keys)
				VALUES ($1, 'feed-iso-def', 2, 1, 1, decode('00','hex'), ARRAY['rank'])
				ON CONFLICT DO NOTHING`, row.tenant); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(`UPDATE workflow_payloads
				SET def_version = 2, query_state = jsonb_build_object('rank', $2::text) WHERE id = $1`, row.run, row.role); err != nil {
				t.Fatalf("publish as %s: %v", row.role, err)
			}
		})
	}
	for _, change := range []struct {
		version int
		keys    any
	}{
		{1, pq.Array([]string{"rank"})},
		{1, pq.Array([]string{})},
		{2, pq.Array([]string{"Rank"})},
		{2, nil},
	} {
		asRole(t, db, roleA, tenantA, false, func(tx *sql.Tx) {
			_, err := tx.Exec(`UPDATE workflow_defs SET sortable_state_keys = $2::text[]
				WHERE name = 'feed-iso-def' AND version = $1`, change.version, change.keys)
			requireSortableStateSQLState(t, err, "55000")
		})
	}
	asRole(t, db, roleA, tenantA, false, func(tx *sql.Tx) {
		_, err := tx.Exec(`DELETE FROM workflow_defs WHERE name = 'feed-iso-def' AND version = 2`)
		requireSortableStateSQLState(t, err, "23503")
	})
	asRole(t, db, roleA, tenantA, false, func(tx *sql.Tx) {
		var total int
		if err := tx.QueryRow(`SELECT count(*) FROM workflow_state_sort WHERE run_id IN ($1, $2)`, runA, runB).Scan(&total); err != nil || total != 1 {
			t.Fatalf("visible projections: %d, %v", total, err)
		}
		_, err := tx.Exec(`SELECT * FROM payload_encryption_ever_enabled`)
		requireSortableStateSQLState(t, err, "42501")
	})
	for _, role := range []string{"cleat_app", "cleat_tenant_00000000_0000_0000_0000_000000000000", roleA, roleB} {
		for _, privilege := range []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE"} {
			var granted bool
			err := db.QueryRow(`SELECT has_table_privilege($1, 'workflow_state_sort', $2)`, role, privilege).Scan(&granted)
			if err != nil || granted != (privilege == "SELECT") {
				t.Errorf("%s projection %s = %v, %v", role, privilege, granted, err)
			}
			err = db.QueryRow(`SELECT has_table_privilege($1, 'payload_encryption_ever_enabled', $2)`, role, privilege).Scan(&granted)
			if err != nil || granted != (role == "cleat_app" && (privilege == "SELECT" || privilege == "INSERT")) {
				t.Errorf("%s marker %s = %v, %v", role, privilege, granted, err)
			}
		}
		for _, routine := range []string{"state_sort_project()", "state_sort_clear_on_seal()"} {
			var granted bool
			err := db.QueryRow(`SELECT has_function_privilege($1, $2, 'EXECUTE')`, role, routine).Scan(&granted)
			if err != nil || granted {
				t.Errorf("%s EXECUTE %s = %v, %v", role, routine, granted, err)
			}
		}
	}
	// No tenant setting is needed for the marker, even when it clears both tenants.
	asRole(t, db, "cleat_app", "", true, func(tx *sql.Tx) {
		if _, err := tx.Exec(`INSERT INTO payload_encryption_ever_enabled (singleton, enabled_at)
			VALUES (true, now()) ON CONFLICT (singleton) DO NOTHING`); err != nil {
			t.Fatal(err)
		}
	})
	asRole(t, db, "cleat_app", tenantA, false, func(tx *sql.Tx) {
		_, err := tx.Exec(`INSERT INTO workflow_state_sort (tenant_id, run_id, state_key, sort_bytes)
			VALUES ($1, $2, 'rank', decode('61','hex'))`, tenantA, runA)
		requireSortableStateSQLState(t, err, "42501")
	})
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM workflow_state_sort`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("projection after marking: %d, %v", count, err)
	}
}

func TestPostgresSortableStateBackfillsExistingTenantRole(t *testing.T) {
	db := testDB(t)
	defer db.Close()

	const migrationPath = "postgres/031_a_declared_state_key_is_projected.sql"
	source, err := migrations.FS.ReadFile(migrationPath)
	if err != nil {
		t.Fatal(err)
	}
	const opener, closer = "\nDO $$\n", "\n$$;\n"
	sqlSource := "\n" + string(source) + "\n"
	if strings.Count(sqlSource, opener) != 1 {
		t.Fatalf("%s: expected exactly one top-level DO block", migrationPath)
	}
	_, afterOpener, _ := strings.Cut(sqlSource, opener)
	body, _, found := strings.Cut(afterOpener, closer)
	if !found {
		t.Fatalf("%s: missing DO block terminator", migrationPath)
	}
	block := opener + body + closer

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}

	// The runner puts the projection and tracking table in the same schema.
	// The first schema on the connection's search path can be different.
	var schema string
	if err := tx.QueryRow(`SELECT nspname FROM pg_namespace
		JOIN pg_class ON relnamespace = pg_namespace.oid
		WHERE pg_class.oid = 'workflow_state_sort'::regclass`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	quotedSchema := pq.QuoteIdentifier(schema)
	exec("SET LOCAL search_path TO " + quotedSchema)
	projection := quotedSchema + ".workflow_state_sort"
	tracking := quotedSchema + ".schema_migrations"
	checkMigrationRecord := func() {
		t.Helper()
		var version string
		if err := tx.QueryRow("SELECT version FROM " + tracking + " WHERE version = '31'").Scan(&version); err != nil {
			t.Fatalf("read migration 31 from schema_migrations: %v", err)
		}
	}
	checkMigrationRecord()

	// Model a role already registered when 031 runs, without the grants
	// supplied by admin.create_tenant_role after 031.
	tenant := uuid.NewString()
	role := "sort_backfill_" + tenant
	quotedRole := pq.QuoteIdentifier(role)
	exec(`INSERT INTO admin.tenants (tenant_id, name) VALUES ($1, $2)`, tenant, role)
	exec("CREATE ROLE " + quotedRole + " NOLOGIN")
	exec(`INSERT INTO admin.tenant_roles (tenant_id, role_name) VALUES ($1, $2)`, tenant, role)
	exec("GRANT USAGE ON SCHEMA " + quotedSchema + " TO " + quotedRole)
	exec("GRANT USAGE ON SCHEMA cleat TO " + quotedRole)
	exec("GRANT EXECUTE ON FUNCTION cleat.assert_tenant_set() TO " + quotedRole)
	for _, table := range []string{projection, tracking} {
		var granted bool
		if err := tx.QueryRow(`SELECT has_table_privilege($1, $2, 'SELECT')`, role, table).Scan(&granted); err != nil {
			t.Fatalf("check initial SELECT privilege on %s: %v", table, err)
		}
		if granted {
			t.Fatalf("test role already has SELECT on %s before backfill", table)
		}
	}

	if _, err := tx.Exec(block); err != nil {
		t.Fatalf("replay DO block from %s: %v", migrationPath, err)
	}
	exec("SET LOCAL ROLE " + quotedRole)
	exec(`SELECT set_config('cleat.tenant_id', $1, true)`, tenant)
	var count int
	if err := tx.QueryRow("SELECT count(*) FROM " + projection).Scan(&count); err != nil {
		t.Fatalf("read workflow_state_sort as backfilled tenant: %v", err)
	}
	checkMigrationRecord()
}

func TestPostgresSortableStateDeclarationRequiresTheMigrationRecord(t *testing.T) {
	db := testDB(t)
	store := NewPostgresStore(db)
	ctx := context.Background()
	// Keep the DDL in place to distinguish checking the recorded migration from
	// checking the presence of its column. The restore runs even on failure.
	var name, checksum string
	if err := db.QueryRow(`DELETE FROM schema_migrations WHERE version = '31' RETURNING name, checksum`).Scan(&name, &checksum); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec(`INSERT INTO schema_migrations (version, applied_at, name, checksum)
			VALUES ('31', now(), $1, $2)`, name, checksum); err != nil {
			t.Error(err)
		}
	})
	def := &WorkflowDef{Name: "migration-gate", Version: 1, ABIVersion: 1, MinVersion: 1, WASMBytes: []byte{0}}
	for _, keys := range [][]string{{}, {"rank"}} {
		def.SortableStateKeys = keys
		if err := store.DeployWorkflowDef(ctx, def); !errors.Is(err, ErrSortableStateKeysUnsupported) {
			t.Fatalf("deployment stating %v without a migration record: %v", keys, err)
		}
		if err := store.preflightWorkflowDefReplacement(ctx, def); !errors.Is(err, ErrSortableStateKeysUnsupported) {
			t.Fatalf("preflight stating %v without a migration record: %v", keys, err)
		}
	}
	def.SortableStateKeys = nil
	if err := store.DeployWorkflowDef(ctx, def); err != nil {
		t.Fatalf("omitted deployment: %v", err)
	}
}

func TestPostgresSortableStateSealSerializesWithPublish(t *testing.T) {
	db := testDB(t)
	sqlExec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	const reset = `DELETE FROM payload_encryption_ever_enabled`
	unmarkSortableStateForTest(t, db)

	const id = "sort-seal-race"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store := NewPostgresStore(db)
	if err := store.DeployWorkflowDef(ctx, &WorkflowDef{Name: id, Version: 1, WASMBytes: []byte{0},
		ABIVersion: 1, MinVersion: 1, SortableStateKeys: []string{"rank"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.StartNewRun(ctx, id, id, 1, []byte(`{}`), "", DefaultTenantUUID, 0); err != nil {
		t.Fatal(err)
	}

	begin := func(t *testing.T) *sql.Tx {
		t.Helper()
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback() })
		return tx
	}
	assertCount := func(want int) {
		t.Helper()
		var count int
		if err := db.QueryRow(`SELECT count(*) FROM workflow_state_sort WHERE run_id = $1`, id).Scan(&count); err != nil || count != want {
			t.Fatalf("projection count = %d, %v; want %d", count, err, want)
		}
	}
	const mark = `INSERT INTO payload_encryption_ever_enabled (singleton, enabled_at)
		VALUES (true, now()) ON CONFLICT (singleton) DO NOTHING`
	for _, first := range []struct{ name, first, second string }{
		{"marker first", mark, `UPDATE workflow_payloads SET query_state = '{"rank":"after"}' WHERE id = 'sort-seal-race'`},
		{"writer first", `UPDATE workflow_payloads SET query_state = '{"rank":"before"}' WHERE id = 'sort-seal-race'`, mark},
	} {
		t.Run(first.name, func(t *testing.T) {
			sqlExec(reset)
			holder, waiter := begin(t), begin(t)
			if _, err := holder.Exec(first.first); err != nil {
				t.Fatal(err)
			}
			var waiterPID, holderPID int
			if err := holder.QueryRow(`SELECT pg_backend_pid()`).Scan(&holderPID); err != nil {
				t.Fatal(err)
			}
			if err := waiter.QueryRow(`SELECT pg_backend_pid()`).Scan(&waiterPID); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := waiter.ExecContext(ctx, first.second)
				done <- err
			}()
			waitForSortableStateBlock(t, ctx, db, holderPID, waiterPID, done)
			if err := holder.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if err := waiter.Commit(); err != nil {
				t.Fatal(err)
			}
			assertCount(0)
		})
	}

	// ON CONFLICT DO NOTHING must complete even while a side-table read lock
	// prevents TRUNCATE.
	reader := begin(t)
	if _, err := reader.Exec(`LOCK TABLE workflow_state_sort IN ACCESS SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	repeatCtx, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	if _, err := db.ExecContext(repeatCtx, mark); err != nil {
		t.Fatalf("repeating the marker while TRUNCATE would block: %v", err)
	}
	sqlExec(reset)
	sqlExec(`UPDATE workflow_payloads SET query_state = '{"rank":"survives timeout"}' WHERE id = 'sort-seal-race'`)
	assertCount(1)
	_, err := db.ExecContext(ctx, mark)
	requireSortableStateSQLState(t, err, "55P03")
	var marked bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM payload_encryption_ever_enabled)`).Scan(&marked); err != nil || marked {
		t.Fatalf("a marking that timed out must roll back: marker=%v, err=%v", marked, err)
	}
	assertCount(1)
}

func waitForSortableStateBlock(t *testing.T, ctx context.Context, db *sql.DB, holderPID, waiterPID int, done <-chan error) {
	t.Helper()
	for {
		var blocked bool
		err := db.QueryRowContext(ctx, `SELECT $1 = ANY(pg_blocking_pids($2))`, holderPID, waiterPID).Scan(&blocked)
		if err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("second transaction finished without waiting for the first: %v", err)
		case <-time.After(time.Millisecond):
		}
	}
}

func TestPostgresSortableStateConcurrentReconciliation(t *testing.T) {
	db := testDB(t)
	unmarkSortableStateForTest(t, db)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store := NewPostgresStore(db)
	const name = "sort-reconcile"
	startRun := func(id string) {
		t.Helper()
		if _, _, err := store.StartNewRun(ctx, id, name, 1, []byte(`{}`), "", DefaultTenantUUID, 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.DeployWorkflowDef(ctx, &WorkflowDef{Name: name, Version: 1, WASMBytes: []byte{0},
		ABIVersion: 1, MinVersion: 1, SortableStateKeys: []string{"rank", "tie"}}); err != nil {
		t.Fatal(err)
	}
	startRun(name)
	holder, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	waiter, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer waiter.Rollback()
	var holderPID, waiterPID int
	if err := holder.QueryRow(`SELECT pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}
	if err := waiter.QueryRow(`SELECT pg_backend_pid()`).Scan(&waiterPID); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(`UPDATE workflow_payloads SET query_state = '{"rank":"first","tie":"stale"}' WHERE id = $1`, name); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := waiter.Exec(`UPDATE workflow_payloads SET query_state = '{"rank":"last"}' WHERE id = $1`, name)
		done <- err
	}()
	waitForSortableStateBlock(t, ctx, db, holderPID, waiterPID, done)
	if err := holder.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := waiter.Commit(); err != nil {
		t.Fatal(err)
	}
	var got string
	err = db.QueryRow(`SELECT string_agg(state_key || '=' || convert_from(sort_bytes, 'UTF8'), ',')
		FROM workflow_state_sort WHERE run_id = $1`, name).Scan(&got)
	if err != nil || got != "rank=last" {
		t.Fatalf("after concurrent publishes: %q, %v", got, err)
	}

	snapshot, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Rollback()
	if _, err := snapshot.Exec(`SELECT count(*) FROM workflow_defs`); err != nil {
		t.Fatal(err)
	}
	const invisible = "sort-reconcile-later"
	if err := store.DeployWorkflowDef(ctx, &WorkflowDef{Name: invisible, Version: 1, WASMBytes: []byte{0},
		ABIVersion: 1, MinVersion: 1, SortableStateKeys: []string{"rank"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.StartNewRun(ctx, invisible, invisible, 1, []byte(`{}`), "", DefaultTenantUUID, 0); err != nil {
		t.Fatal(err)
	}
	result, err := snapshot.Exec(`UPDATE workflow_payloads SET query_state = '{"rank":"invisible"}' WHERE id = $1`, invisible)
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 0 {
		t.Fatalf("old snapshot updated %d rows, err %v", changed, err)
	}
	if err := snapshot.Commit(); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := db.QueryRow(`SELECT count(*) FROM workflow_state_sort WHERE run_id = $1`, invisible).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("invisible run projection = %d, %v", rows, err)
	}
}

func TestPostgresSortableStateDeploymentIsAtomic(t *testing.T) {
	db := testDB(t)
	store := NewPostgresStore(db)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	deploy := func(name, key string) error {
		return store.DeployWorkflowDef(ctx, &WorkflowDef{Name: name, Version: 1, WASMBytes: []byte{0},
			ABIVersion: 1, MinVersion: 1, SortableStateKeys: []string{key}})
	}
	// The deferred trigger fires after the store's upsert and readback but
	// before commit can expose the definition.
	if _, err := db.Exec(`
		CREATE FUNCTION sort_test_refuse_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'injected failure before definition commit' USING ERRCODE = 'P0001';
		END;
		$$;
		CREATE CONSTRAINT TRIGGER sort_test_refuse_commit AFTER INSERT ON workflow_defs
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.name = 'sort-abort')
			EXECUTE FUNCTION sort_test_refuse_commit();
		CREATE FUNCTION sort_test_wait_before_insert() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM pg_advisory_xact_lock(4647031);
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER sort_test_wait_before_insert BEFORE INSERT ON workflow_defs
			FOR EACH ROW WHEN (NEW.name = 'sort-first-race')
			EXECUTE FUNCTION sort_test_wait_before_insert();
	`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec(`DROP TRIGGER sort_test_refuse_commit ON workflow_defs;
			DROP FUNCTION sort_test_refuse_commit();
			DROP TRIGGER sort_test_wait_before_insert ON workflow_defs;
			DROP FUNCTION sort_test_wait_before_insert()`); err != nil {
			t.Error(err)
		}
	})
	requireSortableStateSQLState(t, deploy("sort-abort", "rank"), "P0001")
	if def, err := store.GetWorkflowDef(ctx, "sort-abort", 1); err != nil || def != nil {
		t.Fatalf("aborted deployment is visible: definition=%+v, err=%v", def, err)
	}

	barrier, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer barrier.Rollback()
	if _, err := barrier.Exec(`SELECT pg_advisory_xact_lock(4647031)`); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for _, key := range []string{"a", "b"} {
		go func() {
			results <- deploy("sort-first-race", key)
		}()
	}
	// Both have passed the absence check and reached BEFORE INSERT while
	// neither can commit. Only the post-upsert comparison can see the winner.
	for {
		var waiting int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_locks
			WHERE locktype = 'advisory' AND classid = 0 AND objid = 4647031 AND NOT granted`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == 2 {
			break
		}
		select {
		case err := <-results:
			t.Fatalf("a deploy returned before both reached the insert: %v", err)
		case <-time.After(time.Millisecond):
		}
	}
	if err := barrier.Commit(); err != nil {
		t.Fatal(err)
	}
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, ErrSortableStateKeysImmutable) {
		t.Fatalf("concurrent first deploys: %v, %v", first, second)
	}
}

func unmarkSortableStateForTest(t *testing.T, db *sql.DB) {
	t.Helper()
	var marked bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM payload_encryption_ever_enabled)`).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM payload_encryption_ever_enabled`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec(`DELETE FROM payload_encryption_ever_enabled`); err != nil {
			t.Error(err)
		}
		if marked {
			if err := NewPostgresStore(db).MarkPayloadEncryptionEnabled(context.Background()); err != nil {
				t.Error(err)
			}
		}
	})
}

func TestPostgresSortableStateDeployRepairsAnIncompleteFanOut(t *testing.T) {
	rs := newRealShards(t, []string{"a", "b", "c"})
	ctx := context.Background()
	const name = "sharded-sort-def"
	broken := otherThan(rs.shardOf(name), len(rs.names))
	exec := func(shard int, query string) {
		t.Helper()
		if _, err := rs.dbs[shard].Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	for i := range rs.names {
		// The raw-SQL shard fixture applies the DDL without tracking it. Set
		// up the gate's record here so the fixture can exercise fan-out.
		exec(i, `CREATE TABLE schema_migrations (version text PRIMARY KEY)`)
		if i != broken {
			exec(i, `INSERT INTO schema_migrations VALUES ('31')`)
		}
	}
	def := &WorkflowDef{Name: name, Version: 1, WASMBytes: defBytesA, ABIVersion: 1,
		MinVersion: 1, SortableStateKeys: []string{"rank", "A"}}
	if err := rs.store.DeployWorkflowDef(ctx, def); !errors.Is(err, ErrSortableStateKeysUnsupported) {
		t.Fatalf("preflight on the unrecorded shard: %v", err)
	}
	for i := range rs.names {
		if count := rs.defCount(t, i, name); count != 0 {
			t.Fatalf("preflight refusal wrote %d definitions on shard %s", count, rs.names[i])
		}
	}
	exec(broken, `INSERT INTO schema_migrations VALUES ('31')`)
	exec(broken, `ALTER TABLE workflow_defs ADD CONSTRAINT sort_def_fanout_failure
		CHECK (name <> 'sharded-sort-def') NOT VALID`)
	err := rs.store.DeployWorkflowDef(ctx, def)
	var partial *ShardedDefWriteError
	if !errors.As(err, &partial) || !slices.Equal(partial.Failed, []string{rs.names[broken]}) {
		t.Fatalf("expected one failed shard, got %v", err)
	}
	id := rs.idOnShard(t, broken, "sharded-sort-start")
	if _, _, err := rs.store.StartNewRun(ctx, id, name, 1, []byte(`{}`), "", DefaultTenantUUID, 0); err == nil {
		t.Fatal("started a run on the shard missing the declaring definition")
	}
	exec(broken, `ALTER TABLE workflow_defs DROP CONSTRAINT sort_def_fanout_failure`)
	if err := rs.store.DeployWorkflowDef(ctx, def); err != nil {
		t.Fatalf("same-declaration retry failed: %v", err)
	}
	if _, _, err := rs.store.StartNewRun(ctx, id, name, 1, []byte(`{}`), "", DefaultTenantUUID, 0); err != nil {
		t.Fatalf("start on the repaired shard: %v", err)
	}
	checkKeys := func(store WorkflowStore) {
		t.Helper()
		keys, err := WorkflowDefSortableStateKeys(ctx, store, name, 1)
		if err != nil || !slices.Equal(keys, []string{"A", "rank"}) {
			t.Fatalf("stored set = %v, %v", keys, err)
		}
	}
	checkKeys(rs.store)
	for _, shard := range rs.store.shards {
		checkKeys(shard.Store)
	}
}

// Keep the pre-031 store statement as shipped. Older workers can still use it
// during a rolling upgrade, including for a version already declaring keys.
const legacyPostgresSortableStateUpsert = `
		INSERT INTO workflow_defs (name, version, wasm_bytes, abi_version, min_version, plugin_deps, disabled_at, gc_eligible, tenant_id, max_history_length, entry_point_schemas, input_validation_disabled, exposure, task_queue)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		ON CONFLICT (tenant_id, name, version) DO UPDATE SET
			wasm_bytes = EXCLUDED.wasm_bytes,
			abi_version = EXCLUDED.abi_version,
			min_version = EXCLUDED.min_version,
			plugin_deps = EXCLUDED.plugin_deps,
			disabled_at = CASE WHEN $16::boolean THEN workflow_defs.disabled_at ELSE EXCLUDED.disabled_at END,
			gc_eligible = CASE WHEN $16::boolean THEN workflow_defs.gc_eligible ELSE EXCLUDED.gc_eligible END,
			max_history_length = EXCLUDED.max_history_length,
			entry_point_schemas = EXCLUDED.entry_point_schemas,
			input_validation_disabled = CASE WHEN $16::boolean THEN workflow_defs.input_validation_disabled ELSE EXCLUDED.input_validation_disabled END,
			exposure = CASE WHEN $16::boolean THEN workflow_defs.exposure ELSE EXCLUDED.exposure END,
			task_queue = COALESCE($15::text, workflow_defs.task_queue)
	`

func TestPostgresSortableStateLegacyUpsertKeepsDeclarations(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	store := NewPostgresStore(db)
	const name = "sort-legacy-upsert"
	def := &WorkflowDef{Name: name, Version: 1, WASMBytes: []byte{0},
		ABIVersion: 1, MinVersion: 1, SortableStateKeys: []string{"rank", "A"}}
	if err := store.DeployWorkflowDef(ctx, def); err != nil {
		t.Fatal(err)
	}
	if err := store.preflightWorkflowDefReplacement(ctx, def); err != nil {
		t.Fatalf("preflight with the reordered declaration: %v", err)
	}
	duplicate := *def
	duplicate.SortableStateKeys = []string{"rank", "A", "rank"}
	for _, admission := range []func(context.Context, *WorkflowDef) error{
		store.DeployWorkflowDef, store.preflightWorkflowDefReplacement,
	} {
		if err := admission(ctx, &duplicate); !errors.Is(err, ErrSortableStateKeysInvalid) {
			t.Fatalf("a duplicate declaration reached replacement: %v", err)
		}
	}
	for _, version := range []int{1, 2} {
		if _, err := db.Exec(legacyPostgresSortableStateUpsert, name, version, []byte{1}, 1, 1, "{}",
			nil, false, DefaultTenantUUID, 0, nil, false, "auth", "default", nil, false); err != nil {
			t.Fatal(err)
		}
		var keys []string
		err := db.QueryRow(`SELECT sortable_state_keys FROM workflow_defs WHERE name = $1 AND version = $2`, name, version).Scan(pq.Array(&keys))
		if err != nil || (version == 1 && !slices.Equal(keys, []string{"A", "rank"})) || (version == 2 && keys != nil) {
			t.Fatalf("legacy upsert version %d left %v, %v", version, keys, err)
		}
	}
}
