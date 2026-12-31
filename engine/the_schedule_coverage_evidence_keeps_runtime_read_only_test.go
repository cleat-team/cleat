package engine_test

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/migration"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

func TestTheScheduleCoverageEvidenceKeepsRuntimeReadOnly(t *testing.T) {
	for _, tc := range []struct {
		name, file, appRole string
		dialect             testutil.Dialect
	}{
		{"postgresql", "034_schedule_coverage_evidence.sql", "cleat_app", testutil.DialectPostgres},
		{"sqlserver", "049_schedule_coverage_evidence.sql", "cleat_app_role", testutil.DialectMSSQL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.dialect == testutil.DialectPostgres && os.Getenv("CLEAT_TEST_POSTGRES") == "" && os.Getenv("CLEAT_TEST_DB") == "" {
				t.Skip("set CLEAT_TEST_POSTGRES or CLEAT_TEST_DB for the PostgreSQL coverage evidence test")
			}
			f := coverageEvidenceFixture{mssql: tc.dialect == testutil.DialectMSSQL}
			f.owner = testutil.ScratchDatabase(t, tc.dialect, "coverage_evidence")
			for _, table := range []string{"schedule_coverage_state", "schedule_coverage_marks"} {
				var count int
				if err := f.owner.QueryRow("SELECT COUNT(*) FROM admin." + table).Scan(&count); err != nil || count != 0 {
					t.Fatalf("fresh %s: count=%d err=%v", table, count, err)
				}
			}
			f.runtime = f.login(t, tc.appRole)
			f.publisher = f.login(t, "cleat_coverage_publisher")
			f.writer = f.login(t, "cleat_coverage_mark_writer")
			f.exercise(t, tc.file)
		})
	}
}

type coverageEvidenceFixture struct {
	mssql                             bool
	owner, runtime, publisher, writer *sql.DB
}

func (f coverageEvidenceFixture) login(t *testing.T, role string) *sql.DB {
	t.Helper()
	name := "coverage_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	password := "C1!" + uuid.NewString()
	dsn := testutil.PostgresTestDSN()
	driver := "postgres"
	databaseQuery := "SELECT current_database()"
	identityQuery := "SELECT current_user, current_database(), pg_has_role(current_user, $1, 'USAGE')"
	if f.mssql {
		dsn = os.Getenv("CLEAT_TEST_MSSQL")
		driver = "sqlserver"
		databaseQuery = "SELECT DB_NAME()"
		identityQuery = "SELECT USER_NAME(), DB_NAME(), IS_ROLEMEMBER(@p1)"
	}
	var database string
	if err := f.owner.QueryRow(databaseQuery).Scan(&database); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("could not parse test DSN")
	}
	u.User = url.UserPassword(name, password)
	if f.mssql {
		query := u.Query()
		query.Set("database", database)
		u.RawQuery = query.Encode()
		coverageExec(t, f.owner, "CREATE LOGIN "+name+" WITH PASSWORD = N'"+password+"', CHECK_POLICY = OFF")
		t.Cleanup(func() { dropMSSQLLogin(t, f.owner, name) })
		coverageExec(t, f.owner, "CREATE USER "+name+" FOR LOGIN "+name)
		t.Cleanup(func() { coverageExec(t, f.owner, "DROP USER "+name) })
		coverageExec(t, f.owner, "ALTER ROLE "+role+" ADD MEMBER "+name)
	} else {
		u.Path = "/" + database
		coverageExec(t, f.owner, "CREATE ROLE "+name+" LOGIN PASSWORD '"+password+"'")
		t.Cleanup(func() { coverageExec(t, f.owner, "DROP ROLE "+name) })
		coverageExec(t, f.owner, "GRANT "+role+" TO "+name)
	}
	db, err := sql.Open(driver, u.String())
	if err != nil {
		t.Fatal("could not open restricted coverage connection")
	}
	t.Cleanup(func() { db.Close() })
	// A restricted pool may hold two writer transactions at once (raceMark), so it is not capped; an
	// idle connection is released after a few seconds instead (cleat#5307).
	db.SetConnMaxIdleTime(5 * time.Second)
	var actualUser, actualDB string
	var member bool
	// The first query on a fresh pool is the one that opens its first connection, so it is the one a
	// full server refuses (53300, cleat#5307). Only PostgreSQL reports that code; on SQL Server
	// isSlotExhausted is false and the first error is returned at once.
	attempts, waited, err := retryWhileSlotsExhausted(slotRetryDeadline, slotRetryPause,
		func() error { return db.QueryRow(identityQuery, role).Scan(&actualUser, &actualDB, &member) },
		func() string { return pgSlotHolders(f.owner) })
	if err != nil {
		t.Fatalf("verify restricted connection for %s: %v", role, err)
	}
	if attempts > 1 {
		t.Logf("slot retry succeeded for %s: %d attempts over %s", role, attempts, waited.Round(time.Millisecond))
	}
	if actualUser != name || actualDB != database || !member {
		t.Fatalf("unexpected restricted connection for %s: user=%s database=%s member=%t", role, actualUser, actualDB, member)
	}
	return db
}

// slotRetryDeadline and slotRetryPause bound how long a restricted login waits for a PostgreSQL
// connection slot, with dropMSSQLLogin's constants: a give-up means a slot stayed held for 30s, which
// is a leak and not a transient.
const (
	slotRetryDeadline = 30 * time.Second
	slotRetryPause    = 250 * time.Millisecond
)

// isSlotExhausted reports whether err is PostgreSQL refusing a login because every slot open to
// ordinary roles is taken (SQLSTATE 53300, too_many_connections). It matches the code, not the text.
func isSlotExhausted(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code == "53300"
}

// retryWhileSlotsExhausted calls try until it succeeds, fails with something other than 53300, or
// deadline passes. It returns how many calls it made and how long it waited. On give-up the error
// names the attempts, the wait and holders() (what held the slots), and wraps the last error.
func retryWhileSlotsExhausted(deadline, pause time.Duration, try func() error, holders func() string) (attempts int, waited time.Duration, err error) {
	start := time.Now()
	for {
		attempts++
		err = try()
		if err == nil {
			return attempts, time.Since(start), nil
		}
		waited = time.Since(start)
		if !isSlotExhausted(err) {
			return attempts, waited, err
		}
		if waited >= deadline {
			return attempts, waited, fmt.Errorf("still refused a connection slot (53300) after %d attempts over %s; slot holders: %s: %w",
				attempts, waited.Round(time.Millisecond), holders(), err)
		}
		time.Sleep(pause)
	}
}

// pgSlotHolders says what holds the slots: the two limits, then the busiest client-backend groups.
// Any failure to ask is reported as UNMEASURED, never as zero. Queries mentioning a password are
// dropped, since this text reaches a CI log.
func pgSlotHolders(db *sql.DB) string {
	if db == nil {
		return "UNMEASURED: no owner connection"
	}
	var maxConns, reserved string
	if err := db.QueryRow("SHOW max_connections").Scan(&maxConns); err != nil {
		return "UNMEASURED: " + err.Error()
	}
	if err := db.QueryRow("SHOW superuser_reserved_connections").Scan(&reserved); err != nil {
		return "UNMEASURED: " + err.Error()
	}
	rows, err := db.Query(`SELECT coalesce(datname,''), coalesce(usename,''), coalesce(state,''), left(query, 40), count(*), min(backend_start)::text
FROM pg_stat_activity
WHERE backend_type = 'client backend' AND pid <> pg_backend_pid() AND query !~* 'password'
GROUP BY 1, 2, 3, 4 ORDER BY count(*) DESC LIMIT 8`)
	if err != nil {
		return "UNMEASURED: " + err.Error()
	}
	defer rows.Close()
	parts := []string{fmt.Sprintf("max_connections=%s superuser_reserved_connections=%s", maxConns, reserved)}
	for rows.Next() {
		var datname, usename, state, query, since string
		var n int
		if err := rows.Scan(&datname, &usename, &state, &query, &n, &since); err != nil {
			return "UNMEASURED: " + err.Error()
		}
		parts = append(parts, fmt.Sprintf("%dx db=%s user=%s state=%s since=%s query=%q", n, datname, usename, state, since, query))
	}
	if err := rows.Err(); err != nil {
		return "UNMEASURED: " + err.Error()
	}
	return strings.Join(parts, "; ")
}

// dropMSSQLLogin drops a test login once SQL Server has finished with its sessions.
// Closing the client's pool returns before the server notices every connection is
// gone (it reaps a session asynchronously, and slowly on an emulated host), so a
// DROP LOGIN issued straight after the close can fail with 15434, "currently logged
// in". That is a race in the teardown, not in what the test measured: end whatever
// session of the login is still listed, and retry for a bounded time. A failure that
// is not 15434, or that outlasts the deadline, is still reported.
func dropMSSQLLogin(t *testing.T, owner coverageExecutor, name string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		// name is "coverage_" plus 32 hex digits, generated above: no quoting is needed.
		_, _ = owner.Exec(`DECLARE @k nvarchar(max) = N'';
SELECT @k += N'KILL ' + CONVERT(nvarchar(10), session_id) + N';'
FROM sys.dm_exec_sessions WHERE login_name = N'` + name + `' AND session_id <> @@SPID;
IF LEN(@k) > 0 EXEC (@k);`)
		_, err := owner.Exec("DROP LOGIN " + name)
		if err == nil {
			return
		}
		if !strings.Contains(err.Error(), "15434") || time.Now().After(deadline) {
			t.Errorf("drop test login: %v", err)
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
}

type coverageExecutor interface {
	Exec(string, ...any) (sql.Result, error)
}

func coverageExec(t *testing.T, db coverageExecutor, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		// Login setup statements contain passwords.
		if strings.Contains(query, "PASSWORD") {
			t.Fatal("could not create restricted coverage principal")
		}
		t.Fatalf("execute %s: %v", query, err)
	}
}

var coverageMSSQLParameters = strings.NewReplacer(
	"$1", "@p1", "$2", "@p2", "$3", "@p3", "$4", "@p4", "$5", "@p5", "$6", "@p6", "$7", "@p7",
)

func (f coverageEvidenceFixture) query(statement string) string {
	if f.mssql {
		return coverageMSSQLParameters.Replace(statement)
	}
	return statement
}

func (f coverageEvidenceFixture) markStatement() string {
	if f.mssql {
		return "EXEC admin.record_schedule_coverage_mark @p1, @p2, @p3, @p4, @p5, @p6, @p7"
	}
	return "SELECT admin.record_schedule_coverage_mark($1, $2, $3, $4, $5, $6, $7)"
}

func (f coverageEvidenceFixture) expectError(t *testing.T, err error, pgCode string, msNumbers ...int32) {
	t.Helper()
	if f.mssql {
		var ms interface{ SQLErrorNumber() int32 }
		if errors.As(err, &ms) {
			for _, number := range msNumbers {
				if ms.SQLErrorNumber() == number {
					return
				}
			}
		}
	} else {
		var pg interface{ SQLState() string }
		if errors.As(err, &pg) && pg.SQLState() == pgCode {
			return
		}
	}
	t.Fatalf("expected database error %s / %v, got %v", pgCode, msNumbers, err)
}

const coverageStateInsert = `INSERT INTO admin.schedule_coverage_state
	(deployment_id, engine_lineage_id, destination_incarnation_id, generation_id) VALUES ($1, $2, $3, $4)`

// The test-only predicate reads both records inside a single consistent snapshot.
func (f coverageEvidenceFixture) eligible(t *testing.T, want bool, permit []any) {
	t.Helper()
	tx, err := f.runtime.BeginTx(t.Context(), &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var count int
	err = tx.QueryRow(f.query(`SELECT COUNT(*) FROM admin.schedule_coverage_state AS s
		WHERE s.deployment_id = $1 AND s.engine_lineage_id = $2 AND s.destination_incarnation_id = $3
		AND s.generation_id = $4 AND NOT EXISTS (
			SELECT 1 FROM admin.schedule_coverage_marks AS m WHERE m.engine_lineage_id = s.engine_lineage_id
		)`), permit...).Scan(&count)
	if err != nil || (count == 1) != want || count > 1 {
		t.Fatalf("coverage match: count=%d want eligible=%t err=%v", count, want, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func (f coverageEvidenceFixture) exercise(t *testing.T, file string) {
	t.Helper()
	deployment, lineage, incarnation, generation := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	permit := []any{deployment, lineage, incarnation, generation}
	f.eligible(t, false, permit)
	f.capabilityControl(t, permit)
	coverageExec(t, f.publisher, f.query(coverageStateInsert), permit...)
	f.eligible(t, true, permit)
	for i := range permit {
		mismatch := append([]any(nil), permit...)
		mismatch[i] = uuid.NewString()
		f.eligible(t, false, mismatch)
	}

	nextGeneration := uuid.NewString()
	coverageExec(t, f.publisher, f.query(`UPDATE admin.schedule_coverage_state SET generation_id = $3
		WHERE deployment_id = $1 AND engine_lineage_id = $2`), deployment, lineage, nextGeneration)
	replacement := []any{deployment, lineage, incarnation, nextGeneration}
	revoke := f.query(`DELETE FROM admin.schedule_coverage_state
		WHERE deployment_id = $1 AND engine_lineage_id = $2 AND destination_incarnation_id = $3 AND generation_id = $4`)
	f.eligible(t, false, permit)
	coverageExec(t, f.publisher, revoke, permit...)
	f.eligible(t, true, replacement)
	coverageExec(t, f.publisher, revoke, replacement...)
	f.eligible(t, false, replacement)

	destination, scheduler, otherLineage := "a"+uuid.NewString()[1:], uuid.NewString(), uuid.NewString()
	inventory := fmt.Sprintf(`["%s","%s"]`, lineage, otherLineage)
	mark := []any{lineage, uuid.NewString(), true, false, inventory, fmt.Sprintf(`["%s"]`, destination), nil}
	if f.mssql {
		_, err := f.writer.Exec(f.markStatement(), mark...)
		f.expectError(t, err, "", 51000)
	}
	if err := f.record(t, mark, true); err != nil {
		t.Fatal(err)
	}
	first := f.checkMark(t, mark)
	if err := f.record(t, mark, true); err != nil {
		t.Fatal(err)
	}
	if replay := f.checkMark(t, mark); !replay.Equal(first) {
		t.Fatalf("replay changed insertion timestamp from %v to %v", first, replay)
	}
	changed := append([]any(nil), mark...)
	changed[5] = fmt.Sprintf(`["%s"]`, scheduler)
	f.expectError(t, f.record(t, changed, true), "P0001", 51001)
	caseChanged := append([]any(nil), mark...)
	caseChanged[5] = strings.ToUpper(mark[5].(string))
	// UUID hex case is evidence text, including on case-insensitive databases.
	f.expectError(t, f.record(t, caseChanged, true), "P0001", 51001)
	if f.mssql {
		padded := append([]any(nil), mark...)
		padded[5] = mark[5].(string) + " "
		f.expectError(t, f.record(t, padded, true), "", 51001)
	}
	split := []any{lineage, uuid.NewString(), false, true, inventory, fmt.Sprintf(`["%s","%s"]`, destination, scheduler), scheduler}
	if err := f.record(t, split, true); err != nil {
		t.Fatal(err)
	}
	f.checkMark(t, split)

	for _, invalid := range []struct {
		field int
		value any
		state string
	}{
		{2, false, "23514"}, {3, true, "23514"}, {6, scheduler, "23514"},
		{4, "[ ]", "23514"}, {5, "{}", "23514"}, {5, "[", "22P02"},
	} {
		bad := append([]any(nil), mark...)
		bad[1], bad[invalid.field] = uuid.NewString(), invalid.value
		f.expectError(t, f.record(t, bad, true), invalid.state, 547)
	}
	rolledBack := append([]any(nil), mark...)
	rolledBack[1] = uuid.NewString()
	if err := f.record(t, rolledBack, false); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := f.runtime.QueryRow(f.query(`SELECT COUNT(*) FROM admin.schedule_coverage_marks WHERE event_id = $1`), rolledBack[1]).Scan(&count); err != nil || count != 0 {
		t.Fatalf("rolled-back mark: count=%d err=%v", count, err)
	}
	if err := f.record(t, rolledBack, true); err != nil {
		t.Fatal(err)
	}
	f.checkMark(t, rolledBack)

	// A completely new permit on the same lineage remains vetoed.
	current := []any{uuid.NewString(), lineage, uuid.NewString(), uuid.NewString()}
	coverageExec(t, f.publisher, f.query(coverageStateInsert), current...)
	f.eligible(t, false, current)
	unmarked := []any{current[0], otherLineage, current[2], current[3]}
	coverageExec(t, f.publisher, f.query(coverageStateInsert), unmarked...)
	f.eligible(t, true, unmarked)
	f.replayMigration(t, file)
	f.checkMark(t, split)
	f.eligible(t, true, unmarked)
	f.eligible(t, false, current)
	f.checkPermissions(t, unmarked, mark)
	if replay := f.checkMark(t, mark); !replay.Equal(first) {
		t.Fatalf("original insertion timestamp changed from %v to %v", first, replay)
	}
	f.eligible(t, true, unmarked)
	f.concurrentReplay(t, mark)
}

func (f coverageEvidenceFixture) record(t *testing.T, mark []any, commit bool) error {
	t.Helper()
	tx, err := f.writer.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(f.markStatement(), mark...); err != nil {
		return err
	}
	if commit {
		return tx.Commit()
	}
	return tx.Rollback()
}

func (f coverageEvidenceFixture) checkMark(t *testing.T, mark []any) time.Time {
	t.Helper()
	var sharded, split bool
	var lineages, destinations string
	var scheduler sql.NullString
	var timestamp time.Time
	castType := "text"
	if f.mssql {
		castType = "varchar(36)"
	}
	err := f.runtime.QueryRow(f.query(`SELECT is_sharded, is_split, affected_engine_lineage_ids, destination_ids,
		CAST(scheduler_destination_id AS `+castType+`), recorded_at FROM admin.schedule_coverage_marks
		WHERE engine_lineage_id = $1 AND event_id = $2`), mark[:2]...).Scan(&sharded, &split, &lineages, &destinations, &scheduler, &timestamp)
	wantScheduler, hasScheduler := mark[6].(string)
	if err != nil || sharded != mark[2] || split != mark[3] ||
		strings.ReplaceAll(lineages, " ", "") != mark[4] || strings.ReplaceAll(destinations, " ", "") != mark[5] ||
		scheduler.Valid != hasScheduler || !strings.EqualFold(scheduler.String, wantScheduler) || timestamp.IsZero() {
		t.Fatalf("mark %s: sharded=%t split=%t lineages=%s destinations=%s scheduler=%v timestamp=%v err=%v",
			mark[1], sharded, split, lineages, destinations, scheduler, timestamp, err)
	}
	return timestamp
}

func (f coverageEvidenceFixture) replayMigration(t *testing.T, file string) {
	t.Helper()
	dir := "postgres"
	if f.mssql {
		dir = "mssql"
	}
	text, err := os.ReadFile(filepath.Join("..", "migrations", dir, file))
	if err != nil {
		t.Fatal(err)
	}
	// PostgreSQL's runner sends the complete file, preserving dollar-quoted
	// bodies. SQL Server's runner splits on GO.
	statements := []string{string(text)}
	if f.mssql {
		statements = migration.SplitMSSQL(string(text))
	}
	if len(statements) == 0 {
		t.Fatal("empty coverage migration")
	}
	for _, query := range statements {
		coverageExec(t, f.owner, query)
	}
}

func (f coverageEvidenceFixture) checkPermissions(t *testing.T, permit, mark []any) {
	t.Helper()
	freshPermit := append([]any(nil), permit...)
	freshPermit[0] = uuid.NewString()
	freshMark := append([]any(nil), mark...)
	freshMark[1] = uuid.NewString()
	// Each DML statement is valid and targets a fresh key or a seeded row.
	for _, table := range []struct {
		name                   string
		insert, update, delete string
		insertArgs, keyArgs    []any
	}{
		{"schedule_coverage_state", coverageStateInsert,
			"UPDATE admin.schedule_coverage_state SET generation_id = deployment_id WHERE deployment_id = $1 AND engine_lineage_id = $2",
			"DELETE FROM admin.schedule_coverage_state WHERE deployment_id = $1 AND engine_lineage_id = $2", freshPermit, permit[:2]},
		{"schedule_coverage_marks", `INSERT INTO admin.schedule_coverage_marks
			(engine_lineage_id, event_id, is_sharded, is_split, affected_engine_lineage_ids, destination_ids, scheduler_destination_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			"UPDATE admin.schedule_coverage_marks SET recorded_at = CURRENT_TIMESTAMP WHERE engine_lineage_id = $1 AND event_id = $2",
			"DELETE FROM admin.schedule_coverage_marks WHERE engine_lineage_id = $1 AND event_id = $2", freshMark, mark[:2]},
	} {
		restricted := []*sql.DB{f.runtime, f.writer}
		if table.name == "schedule_coverage_marks" {
			restricted = append(restricted, f.publisher)
		}
		for _, db := range restricted {
			for _, probe := range []struct {
				query string
				args  []any
			}{
				{table.insert, table.insertArgs}, {table.update, table.keyArgs}, {table.delete, table.keyArgs},
			} {
				_, err := db.Exec(f.query(probe.query), probe.args...)
				f.expectError(t, err, "42501", 229)
			}
			if db != f.runtime {
				_, err := db.Exec("SELECT COUNT(*) FROM admin." + table.name)
				f.expectError(t, err, "42501", 229)
			}
		}
		for _, db := range []*sql.DB{f.runtime, f.publisher, f.writer} {
			for _, query := range []string{
				"TRUNCATE TABLE admin." + table.name,
				"ALTER TABLE admin." + table.name + " ADD coverage_test_column int",
			} {
				tx, err := db.BeginTx(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				_, err = tx.Exec(query)
				_ = tx.Rollback()
				f.expectError(t, err, "42501", 1088, 4902, 229)
			}
		}
	}
	for _, db := range []*sql.DB{f.runtime, f.publisher} {
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(f.markStatement(), freshMark...)
		_ = tx.Rollback()
		f.expectError(t, err, "42501", 229)
	}
}

func (f coverageEvidenceFixture) capabilityControl(t *testing.T, permit []any) {
	t.Helper()
	coverageExec(t, f.runtime, `INSERT INTO admin.registered_capabilities (capability_id, state) VALUES ('call.coverage_test', 'served')`)
	coverageExec(t, f.runtime, `UPDATE admin.registered_capabilities SET last_seen_at = CURRENT_TIMESTAMP WHERE capability_id = 'call.coverage_test'`)
	var state string
	if err := f.runtime.QueryRow(`SELECT state FROM admin.registered_capabilities WHERE capability_id = 'call.coverage_test'`).Scan(&state); err != nil || state != "served" {
		t.Fatalf("read registered capability: state=%q err=%v", state, err)
	}
	_, err := f.runtime.Exec(`DELETE FROM admin.registered_capabilities WHERE capability_id = 'call.coverage_test'`)
	f.expectError(t, err, "42501", 229)
	f.eligible(t, false, permit)
}

func (f coverageEvidenceFixture) concurrentReplay(t *testing.T, evidence []any) {
	t.Helper()
	// Both transactions hold dedicated connections before either invokes the
	// routine. Repeat on fresh event keys to exercise the absent-row path.
	for round := range 8 {
		mark := append([]any(nil), evidence...)
		mark[1] = uuid.NewString()
		f.raceMark(t, round, mark)
		f.checkMark(t, mark)
	}
}

func (f coverageEvidenceFixture) raceMark(t *testing.T, round int, mark []any) {
	t.Helper()
	first, err := f.writer.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback()
	second, err := f.writer.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Rollback()
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, tx := range []*sql.Tx{first, second} {
		go func() {
			defer tx.Rollback()
			<-start
			_, err := tx.Exec(f.markStatement(), mark...)
			if err == nil {
				err = tx.Commit()
			}
			results <- err
		}()
	}
	close(start)
	for range 2 {
		if err := <-results; err != nil {
			t.Errorf("concurrent mark replay round %d: %v", round, err)
		}
	}
}

// cleat#5307: a restricted login is refused with 53300 once the suite's own idle connections have taken
// every slot PostgreSQL leaves ordinary roles. These pin the retry that waits for one.

func slotErr() error {
	return &pq.Error{Code: "53300", Message: "remaining connection slots are reserved for roles with the SUPERUSER attribute"}
}

func TestSlotRetryRecoversAfterOne53300(t *testing.T) {
	calls := 0
	attempts, _, err := retryWhileSlotsExhausted(5*time.Second, time.Millisecond, func() error {
		calls++
		if calls == 1 {
			return slotErr()
		}
		return nil
	}, func() string { return "unused" })
	if err != nil || attempts != 2 || calls != 2 {
		t.Fatalf("want nil error after 2 attempts, got attempts=%d calls=%d err=%v", attempts, calls, err)
	}
}

func TestSlotRetryGivesUpWithHolders(t *testing.T) {
	done := make(chan error, 1)
	go func() {
		_, _, err := retryWhileSlotsExhausted(100*time.Millisecond, 10*time.Millisecond,
			func() error { return slotErr() }, func() string { return "HOLDERS-MARKER" })
		done <- err
	}()
	select {
	case err := <-done:
		var pqErr *pq.Error
		if err == nil || !errors.As(err, &pqErr) {
			t.Fatalf("want an error wrapping *pq.Error, got %v", err)
		}
		for _, want := range []string{"53300", "attempts", "HOLDERS-MARKER"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("give-up error lacks %q: %v", want, err)
			}
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the retry did not give up within 2s of a 100ms deadline")
	}
}

func TestSlotRetryPassesOtherErrorsThrough(t *testing.T) {
	other := &pq.Error{Code: "28P01", Message: "password authentication failed"}
	calls := 0
	attempts, _, err := retryWhileSlotsExhausted(5*time.Second, time.Millisecond, func() error { calls++; return other },
		func() string { t.Error("holders asked for a non-53300 error"); return "" })
	if !errors.Is(err, other) || attempts != 1 || calls != 1 {
		t.Fatalf("want the 28P01 error at once, got attempts=%d calls=%d err=%v", attempts, calls, err)
	}
}

func TestIsSlotExhausted(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"bare 53300", slotErr(), true},
		{"wrapped 53300", fmt.Errorf("verify: %w", slotErr()), true},
		{"53000 insufficient_resources", &pq.Error{Code: "53000"}, false},
		{"28P01", &pq.Error{Code: "28P01"}, false},
		{"not a pq error", errors.New("dial tcp: connection refused"), false},
		{"nil", nil, false},
		{"text mentions 53300, other code", &pq.Error{Code: "08006", Message: "see 53300"}, false},
	} {
		if got := isSlotExhausted(tc.err); got != tc.want {
			t.Errorf("%s: isSlotExhausted = %t, want %t", tc.name, got, tc.want)
		}
	}
}
