package auditlog

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/plugin"
)

// v4Plugin is audit-log's own migrations cut at Version 4: the shape every MySQL deployment had
// until cleat#3884, with audit_events.metadata a JSON column.
type v4Plugin struct{ *Plugin }

func (v4Plugin) Migrations() []plugin.Migration { return (&Plugin{}).Migrations()[:4] }

// TestV5KeepsAJSONEraChainVerifiableOnMySQL is cleat#3884's measurement AND its regression test.
//
// The chain hashes the metadata as the database STORES it (chain_store.go reads it back before
// hashing), so converting the column under existing rows is only safe if the stored text survives the
// ALTER byte for byte. If it did not, every chain written before the upgrade would report BreakEdited
// on its first verify. This test writes a chain while the column is still JSON, converts it, and asks.
//
// THE PRECONDITION IS ASSERTED, not assumed: the JSON column must have respelled the number on the
// way in. A chain whose stored text already held the 30 digits would survive any migration, and the
// test would be measuring nothing.
//
// MySQL only: PostgreSQL's JSONB keeps the digits and SQL Server's column was always text, so neither
// has a JSON-era column to convert.
func TestV5KeepsAJSONEraChainVerifiableOnMySQL(t *testing.T) {
	if os.Getenv("CLEAT_TEST_MYSQL") == "" {
		t.Skip("CLEAT_TEST_MYSQL not set, skipping MySQL tests")
	}
	const meta = `{"x":123456789012345678901234567890,"d":0.12345678901234567890123,"amount":2.50}`
	const digits30 = "123456789012345678901234567890"
	ctx := context.Background()
	d := chainDialects[1]
	if d.name != "mysql" {
		t.Fatalf("chainDialects[1] is %s, want mysql", d.name)
	}
	e := buildChainEnvWith(t, d, t.Cleanup, v4Plugin{&Plugin{}})
	p := e.plugin()
	tenant := uuid.New()

	appendRow := func(i int) {
		t.Helper()
		if err := p.appendChained(plugin.ForTenant(ctx, tenant), chainEvent{
			tenantID: tenant, method: "POST", path: "/v5/" + string(rune('a'+i)),
			statusCode: 200, metadata: meta,
		}); err != nil {
			t.Fatalf("appendChained %d: %v", i, err)
		}
	}
	type stored struct{ id, text string }
	snapshot := func() []stored {
		t.Helper()
		rows, err := e.admin().Query(plugin.ForTenant(ctx, tenant),
			`SELECT id, metadata FROM audit_events WHERE tenant_id = $1 ORDER BY seq`, tenant.String())
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []stored
		for rows.Next() {
			var s stored
			var m sql.NullString
			if err := plugin.ScanRow(rows, &s.id, &m); err != nil {
				t.Fatal(err)
			}
			s.text = m.String
			out = append(out, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	columnType := func() string {
		t.Helper()
		var typ string
		if err := e.owner.QueryRow(`SELECT DATA_TYPE FROM information_schema.COLUMNS
			WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'audit_events' AND COLUMN_NAME = 'metadata'`).Scan(&typ); err != nil {
			t.Fatal(err)
		}
		return typ
	}
	hasCheck := func() bool {
		t.Helper()
		var n int
		if err := e.owner.QueryRow(`SELECT COUNT(*) FROM information_schema.TABLE_CONSTRAINTS
			WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'audit_events'
			  AND CONSTRAINT_NAME = 'ck_audit_events_metadata' AND CONSTRAINT_TYPE = 'CHECK'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}

	// ---- before: a JSON-era chain ----
	if got := columnType(); got != "json" {
		t.Fatalf("the column is %q at version 4, want json: nothing to convert", got)
	}
	for i := 0; i < 3; i++ {
		appendRow(i)
	}
	before := snapshot()
	if len(before) != 3 {
		t.Fatalf("%d rows written, want 3", len(before))
	}
	for _, s := range before {
		if strings.Contains(s.text, digits30) {
			t.Fatalf("the JSON column stored %q with the 30 digits intact, so this MySQL no longer "+
				"respells the number and the test measures nothing", s.text)
		}
	}
	if rep := e.verify(tenant); !rep.OK() || rep.Checked != 3 {
		t.Fatalf("the JSON-era chain does not verify before the migration: %+v (break %+v)", rep, rep.Break)
	}

	// ---- the migration ----
	migrateToV4(t, e) // applies every version the plugin has: on this version-4 database, version 5 alone
	if got := columnType(); got != "longtext" {
		t.Errorf("the column is %q after the migration, want longtext", got)
	}
	if !hasCheck() {
		t.Errorf("ck_audit_events_metadata does not exist after the migration")
	}
	after := snapshot()
	if len(after) != len(before) {
		t.Fatalf("%d rows after the migration, %d before", len(after), len(before))
	}
	for i := range before {
		if after[i] != before[i] {
			t.Errorf("row %d's stored metadata changed across the ALTER:\n  before %q\n  after  %q", i+1, before[i].text, after[i].text)
		}
	}
	if rep := e.verify(tenant); !rep.OK() || rep.Checked != 3 {
		t.Fatalf("the chain written before the migration no longer verifies: %+v (break %+v)", rep, rep.Break)
	}

	// ---- after: a write keeps what it was given ----
	appendRow(3)
	all := snapshot()
	if len(all) != 4 || !strings.Contains(all[3].text, digits30) {
		t.Fatalf("the fourth row's stored metadata is %q, want the 30 digits kept", all[len(all)-1].text)
	}
	if rep := e.verify(tenant); !rep.OK() || rep.Checked != 4 {
		t.Fatalf("a chain that spans the migration does not verify: %+v (break %+v)", rep, rep.Break)
	}

	// ---- the export: a consumer holding the file agrees with the insert-time hash ----
	var lines [][]byte
	if err := ExportTenant(ctx, e.admin(), plugin.DialectMySQL, tenant, ExportOptions{}, func(l []byte) error {
		lines = append(lines, append([]byte(nil), l...))
		return nil
	}); err != nil {
		t.Fatalf("ExportTenant: %v", err)
	}
	var events []exportEvent
	for _, l := range lines {
		var ev exportEvent
		if err := json.Unmarshal(l, &ev); err != nil {
			t.Fatal(err)
		}
		if ev.Type == "event" {
			events = append(events, ev)
		}
	}
	if len(events) != 4 {
		t.Fatalf("%d events exported, want 4", len(events))
	}
	for i := 0; i < 3; i++ {
		want, err := canonicalJSON(before[i].text)
		if err != nil {
			t.Fatal(err)
		}
		if string(events[i].Metadata) != want {
			t.Errorf("exported row %d metadata = %s, want canonicalJSON of its stored text %s", i+1, events[i].Metadata, want)
		}
	}
	if !strings.Contains(string(events[3].Metadata), digits30) {
		t.Errorf("exported row 4 metadata = %s, want the 30 digits", events[3].Metadata)
	}

	// ---- idempotent, and the CHECK refuses what the JSON type refused ----
	var upSQL string
	for _, m := range (&Plugin{}).Migrations() {
		if m.Version == 5 {
			upSQL = m.UpMySQL
		}
	}
	if upSQL == "" {
		t.Fatal("version 5 has no UpMySQL")
	}
	for _, stmt := range strings.Split(upSQL, ";") {
		if stmt = strings.TrimSpace(stmt); stmt != "" {
			if _, err := e.owner.ExecContext(ctx, stmt); err != nil {
				t.Fatalf("re-running version 5's UpMySQL: %v\n%s", err, stmt)
			}
		}
	}
	if got := columnType(); got != "longtext" || !hasCheck() {
		t.Errorf("re-running version 5 left type %q, check present %v", got, hasCheck())
	}
	_, err := e.admin().Exec(plugin.ForTenant(ctx, tenant),
		`INSERT INTO audit_events (id, tenant_id, method, path, metadata) VALUES ($1, $2, 'GET', '/x', $3)`,
		uuid.NewString(), tenant.String(), "not json")
	if err == nil || !strings.Contains(err.Error(), "ck_audit_events_metadata") {
		t.Errorf("inserting text that is not JSON: err = %v, want a violation of ck_audit_events_metadata", err)
	}

	// ---- the reversal restores the JSON type and removes the CHECK ----
	// It is lossy by design (the ALTER respells a number JSON cannot keep), so this asserts the
	// shape and not the digits, and it runs last because it changes what the column holds.
	var downSQL string
	for _, m := range (&Plugin{}).Migrations() {
		if m.Version == 5 {
			downSQL = m.DownMySQL
		}
	}
	if downSQL == "" {
		t.Fatal("version 5 has no DownMySQL")
	}
	for _, stmt := range strings.Split(downSQL, ";") {
		if stmt = strings.TrimSpace(stmt); stmt != "" {
			if _, err := e.owner.ExecContext(ctx, stmt); err != nil {
				t.Fatalf("running version 5's DownMySQL: %v\n%s", err, stmt)
			}
		}
	}
	if got := columnType(); got != "json" || hasCheck() {
		t.Errorf("after DownMySQL the column is %q and the check is present=%v, want json and no check", got, hasCheck())
	}
}
