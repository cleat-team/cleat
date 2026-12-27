package auditlog

// S1's migration tests (cleat#4543): the v4 Up over a database that already has chains,
// the v4 Down's refusal and its reversal, and the older-worker probe.
//
// The pre-S1 database is built HONESTLY, by applying audit-log's own versions 1-3 through
// the real runner: the code under test cannot write a pre-S1 row, so a fixture written
// with the current insert text would measure the wrong schema.

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"

	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

// v3Plugin is audit-log's own migrations cut at Version 3: the pre-S1 shape. Embedding
// *Plugin supplies Info and Init; only Migrations is overridden, so it satisfies
// plugin.HasMigrations.
type v3Plugin struct{ *Plugin }

func (v3Plugin) Migrations() []plugin.Migration { return (&Plugin{}).Migrations()[:3] }

// newChainEnvAtV3 builds a scratch database with only versions 1-3 applied.
func newChainEnvAtV3(t *testing.T, d chainDialect) *chainEnv {
	t.Helper()
	return buildChainEnvWith(t, d, t.Cleanup, v3Plugin{&Plugin{}})
}

// migrateToV4 applies every version the shipping plugin has. On a v3 database that is version 4
// and, since cleat#3884, version 5 (MySQL only; a no-op on the other two dialects). The name is
// older than version 5 and the tests that call it all want "the shipping plugin's migrations".
func migrateToV4(t *testing.T, e *chainEnv) {
	t.Helper()
	if err := plugin.RunMigrations(context.Background(), e.owner, e.d.dialect, nil,
		[]*plugin.LoadedPlugin{{Plugin: &Plugin{}, Healthy: true}}, plugin.WithSchema("public")); err != nil {
		t.Fatalf("apply version 4: %v", err)
	}
}

// preS1InsertSQL is the INSERT the plugin ran before this slice: thirteen columns, no
// stream. Written as a literal because the whole point of test (a) is that a database
// written by the OLD code survives the new migration.
func preS1InsertSQL(d plugin.Dialect) string {
	ts := "timestamp"
	switch d {
	case plugin.DialectMySQL:
		ts = "`timestamp`"
	case plugin.DialectMSSQL:
		ts = "[timestamp]"
	}
	return `INSERT INTO audit_events
		(id, tenant_id, ` + ts + `, method, path, status_code, user_id, ip_address, user_agent, duration_ms, metadata,
		 seq, prev_hash)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`
}

// preS1HeadInsertSQL is the pre-S1 head creation statement, verbatim (test (f)).
const preS1HeadInsertSQL = `INSERT INTO audit_chain_heads (tenant_id, seq, hash) VALUES ($1, 0, $2) ON CONFLICT (tenant_id) DO NOTHING`

// ---- shape assertions ----

// normaliseSQL strips the delimiters a dialect puts around an identifier, so one
// assertion covers PostgreSQL and SQL Server: SQL Server renders the index predicate as
// "([seq] IS NOT NULL)" where PostgreSQL renders "(seq IS NOT NULL)".
func normaliseSQL(s string) string {
	s = strings.NewReplacer("[", "", "]", "", "(", "", ")", "", `"`, "", "`", "").Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

// queryStrings runs a catalogue query and returns its first column, one entry per row.
func (e *chainEnv) queryStrings(query string, args ...any) []string {
	e.t.Helper()
	rows, err := e.owner.QueryContext(context.Background(), query, args...)
	if err != nil {
		e.t.Fatalf("%v\n  %s", err, query)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			e.t.Fatalf("scan: %v\n  %s", err, query)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		e.t.Fatalf("%v\n  %s", err, query)
	}
	return out
}

func (e *chainEnv) eventColumns() []string {
	switch e.d.dialect {
	case plugin.DialectMySQL:
		return e.queryStrings(`SELECT column_name FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'audit_events' ORDER BY ordinal_position`)
	case plugin.DialectMSSQL:
		return e.queryStrings(`SELECT name FROM sys.columns WHERE object_id = OBJECT_ID('audit_events') ORDER BY column_id`)
	default:
		return e.queryStrings(`SELECT column_name FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'audit_events' ORDER BY ordinal_position`)
	}
}

func (e *chainEnv) headColumns() []string {
	switch e.d.dialect {
	case plugin.DialectMySQL:
		return e.queryStrings(`SELECT column_name FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'audit_chain_heads' ORDER BY ordinal_position`)
	case plugin.DialectMSSQL:
		return e.queryStrings(`SELECT name FROM sys.columns WHERE object_id = OBJECT_ID('audit_chain_heads') ORDER BY column_id`)
	default:
		return e.queryStrings(`SELECT column_name FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'audit_chain_heads' ORDER BY ordinal_position`)
	}
}

// headPKColumns is the head table's primary key, in key order.
func (e *chainEnv) headPKColumns() []string {
	switch e.d.dialect {
	case plugin.DialectMySQL:
		return e.queryStrings(`SELECT column_name FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'audit_chain_heads' AND index_name = 'PRIMARY' ORDER BY seq_in_index`)
	case plugin.DialectMSSQL:
		return e.queryStrings(`SELECT c.name FROM sys.key_constraints kc
			JOIN sys.index_columns ic ON ic.object_id = kc.parent_object_id AND ic.index_id = kc.unique_index_id
			JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id
			WHERE kc.parent_object_id = OBJECT_ID('audit_chain_heads') AND kc.type = 'PK'
			ORDER BY ic.key_ordinal`)
	default:
		return e.queryStrings(`SELECT a.attname FROM pg_constraint c
			CROSS JOIN LATERAL unnest(c.conkey) WITH ORDINALITY k(attnum, ord)
			JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.attnum
			WHERE c.conrelid = 'public.audit_chain_heads'::regclass AND c.contype = 'p'
			ORDER BY k.ord`)
	}
}

// indexColumns is the named index's column list, in key order -- the only assertion that
// can see an arm which kept v3's (tenant_id, seq) index under this slice's name.
func (e *chainEnv) indexColumns(name string) []string {
	switch e.d.dialect {
	case plugin.DialectMySQL:
		// queryStrings runs on the raw pool, not the adapter, so this uses MySQL's own
		// placeholder rather than the $N the adapter would rebind.
		return e.queryStrings(`SELECT column_name FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'audit_events' AND index_name = ? ORDER BY seq_in_index`, name)
	case plugin.DialectMSSQL:
		return e.queryStrings(`SELECT c.name FROM sys.indexes i
			JOIN sys.index_columns ic ON ic.object_id = i.object_id AND ic.index_id = i.index_id
			JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id
			WHERE i.object_id = OBJECT_ID('audit_events') AND i.name = @p1
			ORDER BY ic.key_ordinal`, name)
	default:
		return e.queryStrings(`SELECT a.attname FROM pg_index i
			CROSS JOIN LATERAL unnest(i.indkey::int2[]) WITH ORDINALITY k(attnum, ord)
			JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
			WHERE i.indexrelid = to_regclass('public.' || $1)
			ORDER BY k.ord`, name)
	}
}

// indexFilter is the index's predicate, and whether it has one. MySQL has no partial
// indexes; PostgreSQL and SQL Server must keep v3's WHERE seq IS NOT NULL, because SQL
// Server treats NULLs in a unique index as equal.
func (e *chainEnv) indexFilter(name string) (string, bool) {
	switch e.d.dialect {
	case plugin.DialectMySQL:
		return "", false
	case plugin.DialectMSSQL:
		var f sql.NullString
		e.scan(uuid.Nil, `SELECT filter_definition FROM sys.indexes WHERE object_id = OBJECT_ID('audit_events') AND name = @p1`, []any{name}, &f)
		return f.String, f.Valid && f.String != ""
	default:
		var f string
		e.scan(uuid.Nil, `SELECT COALESCE(pg_get_expr(i.indpred, i.indrelid), '') FROM pg_index i WHERE i.indexrelid = to_regclass('public.' || $1)`, []any{name}, &f)
		return f, f != ""
	}
}

// forceRowLevelSecurity reports PostgreSQL's FORCE flag. Meaningless on the dialects
// without row-level security, so callers guard it.
func (e *chainEnv) forceRowLevelSecurity() bool {
	var on bool
	e.scan(uuid.Nil, `SELECT relforcerowsecurity FROM pg_class WHERE oid = 'public.audit_events'::regclass`, nil, &on)
	return on
}

func contains(hay []string, needle string) bool {
	for _, h := range hay {
		if h == needle {
			return true
		}
	}
	return false
}

func sameStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// assertV4Shape checks the schema version 4 leaves, by column LISTS rather than by name
// existence: a name-guarded arm keeps v3's index and every existence check passes.
func assertV4Shape(t *testing.T, e *chainEnv) {
	t.Helper()
	events := e.eventColumns()
	for _, c := range []string{"stream", "run_id"} {
		if !contains(events, c) {
			t.Errorf("audit_events has no %s column; it has %v", c, events)
		}
	}
	if heads := e.headColumns(); !contains(heads, "stream") {
		t.Errorf("audit_chain_heads has no stream column; it has %v", heads)
	}
	if got, want := e.headPKColumns(), []string{"tenant_id", "stream"}; !sameStrings(got, want) {
		t.Errorf("audit_chain_heads's primary key is (%s), want (%s)", strings.Join(got, ", "), strings.Join(want, ", "))
	}
	if got, want := e.indexColumns("idx_audit_events_tenant_seq"), []string{"tenant_id", "stream", "seq"}; !sameStrings(got, want) {
		t.Errorf("idx_audit_events_tenant_seq covers (%s), want (%s)", strings.Join(got, ", "), strings.Join(want, ", "))
	}
	if e.d.dialect != plugin.DialectMySQL {
		filter, ok := e.indexFilter("idx_audit_events_tenant_seq")
		if !ok || !strings.Contains(strings.ToUpper(normaliseSQL(filter)), "SEQ IS NOT NULL") {
			t.Errorf("idx_audit_events_tenant_seq's filter is %q (present %v), want one on seq IS NOT NULL", filter, ok)
		}
	}
	if e.d.dialect == plugin.DialectPostgres && !e.forceRowLevelSecurity() {
		t.Errorf("audit_events lost FORCE ROW LEVEL SECURITY")
	}
}

// assertV3Shape checks the pre-S1 schema the Down restores.
func assertV3Shape(t *testing.T, e *chainEnv) {
	t.Helper()
	events := e.eventColumns()
	for _, c := range []string{"stream", "run_id"} {
		if contains(events, c) {
			t.Errorf("audit_events still has a %s column after the Down; it has %v", c, events)
		}
	}
	if heads := e.headColumns(); contains(heads, "stream") {
		t.Errorf("audit_chain_heads still has a stream column after the Down; it has %v", heads)
	}
	if got, want := e.headPKColumns(), []string{"tenant_id"}; !sameStrings(got, want) {
		t.Errorf("audit_chain_heads's primary key is (%s), want (%s)", strings.Join(got, ", "), strings.Join(want, ", "))
	}
	if got, want := e.indexColumns("idx_audit_events_tenant_seq"), []string{"tenant_id", "seq"}; !sameStrings(got, want) {
		t.Errorf("idx_audit_events_tenant_seq covers (%s), want (%s)", strings.Join(got, ", "), strings.Join(want, ", "))
	}
	if e.d.dialect != plugin.DialectMySQL {
		filter, ok := e.indexFilter("idx_audit_events_tenant_seq")
		if !ok || !strings.Contains(strings.ToUpper(normaliseSQL(filter)), "SEQ IS NOT NULL") {
			t.Errorf("idx_audit_events_tenant_seq's filter is %q (present %v), want one on seq IS NOT NULL", filter, ok)
		}
	}
	if e.d.dialect == plugin.DialectPostgres && !e.forceRowLevelSecurity() {
		t.Errorf("audit_events lost FORCE ROW LEVEL SECURITY")
	}
}

// ---- (a) the migration over existing rows ----

// TestMigrationV4WidensTheKeyOverExistingRows is the load-bearing test of item 1: a
// database written by the pre-S1 code comes out with every row readable, the key widened
// and the chain still verifying.
func TestMigrationV4WidensTheKeyOverExistingRows(t *testing.T) {
	for _, d := range chainDialects {
		t.Run(d.name, func(t *testing.T) {
			e := newChainEnvAtV3(t, d)
			tenant := uuid.New()

			// Three chained rows through the PRE-S1 insert text, hashed exactly as the
			// pre-S1 code hashed them, with the head pinned at seq 3 and row 3's hash.
			// (At seq 0 the post-migration verify reports extra rows and the fixture,
			// not the migration, is what reads as broken.)
			base := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
			prev := zeroHashHex
			var lastHash string
			for i := 1; i <= 3; i++ {
				ts := base.Add(time.Duration(i) * time.Second)
				rec := chainRecord{
					TenantID: tenant, Seq: int64(i), ID: uuid.New(), Timestamp: ts,
					Method: "GET", Path: fmt.Sprintf("/pre-s1/%d", i),
					StatusCode: sql.NullInt64{Int64: 200, Valid: true},
					UserID:     sql.NullString{String: "", Valid: true},
					IPAddress:  sql.NullString{String: "10.0.0.1", Valid: true},
					UserAgent:  sql.NullString{String: "pre-s1", Valid: true},
					DurationMs: sql.NullInt64{Int64: 5, Valid: true},
					Metadata:   sql.NullString{String: "{}", Valid: true},
				}
				prevBytes, err := hex.DecodeString(prev)
				if err != nil {
					t.Fatal(err)
				}
				var p [chainHashLen]byte
				copy(p[:], prevBytes)
				sum, err := chainHash(p, rec)
				if err != nil {
					t.Fatal(err)
				}
				lastHash = hex.EncodeToString(sum[:])
				e.exec(tenant, preS1InsertSQL(d.dialect),
					rec.ID.String(), tenant, timestampArg(d.dialect, ts),
					rec.Method, rec.Path, rec.StatusCode.Int64, rec.UserID.String, rec.IPAddress.String,
					rec.UserAgent.String, rec.DurationMs.Int64, rec.Metadata.String, rec.Seq, prev)
				// Pre-S1 appendOnce set row_hash in a second statement, after reading the
				// metadata back as stored; the fixture does the same, so the chain is a
				// faithful v3 chain rather than one whose rows all hash as empty.
				e.exec(tenant, `UPDATE audit_events SET row_hash = $1 WHERE id = $2`, lastHash, rec.ID.String())
				prev = lastHash
			}
			e.exec(tenant, `INSERT INTO audit_chain_heads (tenant_id, seq, hash) VALUES ($1, $2, $3)`, tenant, int64(3), lastHash)

			migrateToV4(t, e)

			assertV4Shape(t, e)

			var total, access, noRun, headStream int
			e.scan(tenant, `SELECT COUNT(*) FROM audit_events WHERE tenant_id = $1`, []any{tenant}, &total)
			e.scan(tenant, `SELECT COUNT(*) FROM audit_events WHERE tenant_id = $1 AND stream = 'access'`, []any{tenant}, &access)
			e.scan(tenant, `SELECT COUNT(*) FROM audit_events WHERE tenant_id = $1 AND run_id IS NULL`, []any{tenant}, &noRun)
			e.scan(tenant, `SELECT COUNT(*) FROM audit_chain_heads WHERE tenant_id = $1 AND stream = 'access'`, []any{tenant}, &headStream)
			if total != 3 || access != 3 {
				t.Errorf("%d of the 3 pre-existing rows read stream = 'access' (total %d)", access, total)
			}
			if noRun != 3 {
				t.Errorf("%d of the 3 pre-existing rows have run_id IS NULL, want 3", noRun)
			}
			if headStream != 1 {
				t.Errorf("the pre-existing head row did not come out as the access stream (%d rows)", headStream)
			}

			rep := e.verify(tenant)
			if !rep.OK() || rep.Checked != 3 || rep.HeadSeq != 3 {
				t.Errorf("the chain written before the migration verifies as %+v (break %+v), want ok with 3 checked", rep, rep.Break)
			}
		})
	}
}

// ---- (e) the Down ----

// execDown drives a migration's Down text the way plugin.RunDownMigrations does: on one
// pinned connection, in one transaction on PostgreSQL and SQL Server, statement by
// statement with the splitter's trim-and-discard behaviour, returning the FIRST error.
//
// The connection is pinned on every dialect because MySQL's user variables (@ddl, @col)
// and its PREPAREd statement do not survive being sent on different pooled connections.
// The transaction is omitted on MySQL because its DDL auto-commits; the arm's statement
// ORDER is what makes a partial reversal retryable there.
func execDown(ctx context.Context, db *sql.DB, dialect plugin.Dialect, sqlText string) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	run := func(exec func(context.Context, string, ...any) (sql.Result, error)) error {
		for _, part := range strings.Split(sqlText, ";") {
			stmt := strings.TrimSpace(part)
			if stmt == "" {
				continue
			}
			if _, err := exec(ctx, stmt); err != nil {
				return err
			}
		}
		return nil
	}
	if dialect == plugin.DialectMySQL {
		return run(conn.ExecContext)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := run(tx.ExecContext); err != nil {
		return err
	}
	return tx.Commit()
}

// migrationText returns a migration's Up or Down text for a dialect, with the same
// fallback plugin.downFor uses.
func migrationText(d plugin.Dialect, down bool) string {
	m := (&Plugin{}).Migrations()[3]
	if down {
		if d == plugin.DialectMySQL && m.DownMySQL != "" {
			return m.DownMySQL
		}
		if d == plugin.DialectMSSQL && m.DownMSSQL != "" {
			return m.DownMSSQL
		}
		return m.Down
	}
	if d == plugin.DialectMySQL && m.UpMySQL != "" {
		return m.UpMySQL
	}
	if d == plugin.DialectMSSQL && m.UpMSSQL != "" {
		return m.UpMSSQL
	}
	return m.Up
}

// TestTheV4DownRefusesWhileADomainRowExists drives the Down text directly, because
// RunDownMigrations reverses every applied version newest-first and cannot reverse v4
// alone. Three arms on one database per dialect: refuse, restore, re-apply.
func TestTheV4DownRefusesWhileADomainRowExists(t *testing.T) {
	for _, d := range chainDialects {
		t.Run(d.name, func(t *testing.T) {
			e := newChainEnv(t, d)
			tenant := uuid.New()
			ctx := plugin.ForTenant(context.Background(), tenant)

			// A domain row, by hand -- nothing in S1 wrote one (S3's record_event does; see
			// TestTheV4DownRefusesAfterARealRecordEvent for the producer's own path). The id is explicit on
			// every dialect: MySQL's audit_events.id is CHAR(36) with no default, so
			// leaving it out there reds with "Field 'id' doesn't have a default value",
			// which is a red for the wrong reason.
			e.exec(tenant, `INSERT INTO audit_events (id, tenant_id, method, path, stream) VALUES ($1, $2, $3, $4, 'domain')`,
				uuid.NewString(), tenant, "GET", "/domain/row")

			// Arm 1: the refusal.
			err := execDown(ctx, e.owner, d.dialect, migrationText(d.dialect, true))
			if err == nil {
				t.Fatalf("the Down succeeded while a stream = 'domain' row existed")
			}
			assertGuardRefusal(t, e, err)

			// Arm 2: the guard is the mechanism, not a side effect.
			e.mustChange(tenant, `UPDATE audit_events SET stream = 'access' WHERE tenant_id = $1 AND stream = 'domain'`, tenant)
			if err := execDown(ctx, e.owner, d.dialect, migrationText(d.dialect, true)); err != nil {
				t.Fatalf("the Down failed with no domain row present: %v", err)
			}
			assertV3Shape(t, e)

			// Arm 3: re-apply v4's Up and get the widened shape back. The Up text is
			// driven directly rather than through RunMigrations, because execDown never
			// deleted the tracking row and v4 is still recorded as applied.
			if err := execDown(ctx, e.owner, d.dialect, migrationText(d.dialect, false)); err != nil {
				t.Fatalf("re-applying the Up after the Down: %v", err)
			}
			assertV4Shape(t, e)
		})
	}
}

// TestTheV4DownRefusesAfterARealRecordEvent reaches the v4 Down's guard through the real
// producer: the row that blocks the Down is written by recordEvent, not by an INSERT in the
// test. It is the same guard S1's test exercises; this one pins that S3's producer is enough
// to trip it, which nothing did before S3 -- no production code wrote a domain row.
func TestTheV4DownRefusesAfterARealRecordEvent(t *testing.T) {
	for _, d := range chainDialects {
		t.Run(d.name, func(t *testing.T) {
			e := newChainEnv(t, d)
			tenant := uuid.New()
			ctx := plugin.ForTenant(context.Background(), tenant)

			p := e.plugin()
			if _, err := p.recordEvent(recordEventCallCtx(tenant, "wf-down", 0),
				RecordEventInput{EventType: "tenant.suspended"}); err != nil {
				t.Fatalf("recordEvent: %v", err)
			}

			err := execDown(ctx, e.owner, d.dialect, migrationText(d.dialect, true))
			if err == nil {
				t.Fatalf("the Down succeeded while a domain row written by record_event existed")
			}
			assertGuardRefusal(t, e, err)
		})
	}
}

// assertGuardRefusal checks WHICH error refused the Down. "The error names the
// constraint" is not enough: the Down's own DROP CONSTRAINT, run without its ADD, fails
// with SQLSTATE 42704 and names the constraint too, so a text-only assertion cannot tell
// a check violation from a missing constraint.
func assertGuardRefusal(t *testing.T, e *chainEnv, err error) {
	t.Helper()
	switch e.d.dialect {
	case plugin.DialectPostgres:
		var pqErr *pq.Error
		if errors.As(err, &pqErr) {
			if pqErr.Code != "23514" {
				t.Errorf("the Down refused with SQLSTATE %s (%v); want 23514, a check violation. A 42704 means the guard's DROP ran without its ADD; a P0001 means the row-level policy answered the validation scan instead of the constraint", pqErr.Code, err)
			}
		} else {
			t.Errorf("the Down refused with %v; it is not a *pq.Error, so its SQLSTATE is unknown", err)
		}
		if !strings.Contains(err.Error(), "audit_events_no_domain_rows") || !strings.Contains(err.Error(), "is violated by some row") {
			t.Errorf("the Down refused with %v; want a check violation naming audit_events_no_domain_rows", err)
		}
		if strings.Contains(err.Error(), "cleat.tenant_id is not set") {
			t.Errorf("the Down refused because the row-level policy answered the validation scan, not the constraint: %v (the NO FORCE wrapper is not doing its job)", err)
		}
		// The refusal is a rolled-back transaction: the schema must be untouched.
		if !e.forceRowLevelSecurity() {
			t.Errorf("the refusal left audit_events at NO FORCE ROW LEVEL SECURITY")
		}
		assertV4Shape(t, e)
	case plugin.DialectMySQL:
		var myErr *mysql.MySQLError
		if errors.As(err, &myErr) {
			if myErr.Number != 3819 {
				t.Errorf("the Down refused with MySQL error %d (%v); want 3819, a check violation", myErr.Number, err)
			}
		} else {
			t.Errorf("the Down refused with %v; it is not a *mysql.MySQLError, so its number is unknown", err)
		}
		if !strings.Contains(err.Error(), "audit_events_no_domain_rows") {
			t.Errorf("the Down refused with %v; want a check violation naming audit_events_no_domain_rows", err)
		}
		assertV4Shape(t, e)
	case plugin.DialectMSSQL:
		if !strings.Contains(err.Error(), "migration 4 cannot be reversed while domain-stream rows exist") {
			t.Errorf("the Down refused with %v; want the guard's own message", err)
		}
		assertV4Shape(t, e)
	}
}

// ---- (f) an older worker against the widened key ----

// TestAPreS1HeadInsertFailsOnAMigratedDatabase measures what the changelog tells an
// operator: a worker built before this slice cannot create a head row on a migrated
// database. The known-positive is the same statement succeeding on an unmigrated one --
// without it, a failure for any other reason (the row-level policy, a typo) would read as
// the expected failure.
func TestAPreS1HeadInsertFailsOnAMigratedDatabase(t *testing.T) {
	d := chainDialects[0] // PostgreSQL: this statement is PostgreSQL's own ON CONFLICT form
	e := newChainEnvAtV3(t, d)

	known := uuid.New()
	ctx := plugin.ForTenant(context.Background(), known)
	if _, err := e.admin().Exec(ctx, preS1HeadInsertSQL, known, zeroHashHex); err != nil {
		t.Fatalf("the known-positive failed: the pre-S1 head insert does not work on a v3 database: %v", err)
	}

	migrateToV4(t, e)

	fresh := uuid.New()
	_, err := e.admin().Exec(plugin.ForTenant(context.Background(), fresh), preS1HeadInsertSQL, fresh, zeroHashHex)
	if err == nil {
		t.Fatalf("the pre-S1 head insert SUCCEEDED on a migrated database; the changelog's \"stop every older worker first\" is not supported by this measurement")
	}
	var pqErr *pq.Error
	if !errors.As(err, &pqErr) || pqErr.Code != "42P10" {
		t.Fatalf("the pre-S1 head insert failed with %v; want SQLSTATE 42P10 (no unique or exclusion constraint matching the ON CONFLICT specification)", err)
	}
	if !strings.Contains(err.Error(), "no unique or exclusion constraint matching the ON CONFLICT specification") {
		t.Errorf("SQLSTATE 42P10 with an unexpected message: %v", err)
	}
	t.Logf("the pre-S1 head insert on a migrated database: %v", err)
}
