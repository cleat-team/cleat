package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/google/uuid"
)

func capturePolicyCommand(t *testing.T, db *sql.DB, d dialect, args ...string) (int, string) {
	t.Helper()
	oldExit, oldOut, oldErr := osExit, os.Stdout, os.Stderr
	out, err := os.CreateTemp(t.TempDir(), "bounds")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	os.Stdout, os.Stderr = out, out
	code := 0
	osExit = func(c int) { code = c; panic(c) }
	defer func() { osExit, os.Stdout, os.Stderr = oldExit, oldOut, oldErr }()
	func() {
		defer func() {
			if r := recover(); r != nil {
				if n, ok := r.(int); !ok || n != code {
					panic(r)
				}
			}
		}()
		runSetPolicyBounds(context.Background(), db, d, args)
	}()
	if _, err := out.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(out)
	if err != nil {
		t.Fatal(err)
	}
	return code, string(raw)
}
func seedPolicyBounds(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`UPDATE tenant_policy_bounds SET audit_read_floor = 'writes_only', retention_events_floor_days = NULL, retention_events_ceiling_days = NULL, retention_completed_floor_days = NULL, retention_completed_ceiling_days = NULL, retention_dead_letter_floor_days = NULL, retention_dead_letter_ceiling_days = NULL`)
	if err != nil {
		t.Fatal(err)
	}
}
func TestSetPolicyBoundsOnEveryDialect(t *testing.T) {
	for _, tc := range []struct {
		td testutil.Dialect
		d  dialect
	}{{testutil.DialectPostgres, dialectPostgres}, {testutil.DialectMySQL, dialectMySQL}, {testutil.DialectMSSQL, dialectMSSQL}} {
		t.Run(tc.d.name, func(t *testing.T) {
			db := testutil.TestDB(t, tc.td)
			seedPolicyBounds(t, db)
			t.Cleanup(func() { seedPolicyBounds(t, db); clearDefaultTenantPolicy(t, db, tc.td) })
			read := func() policyBoundsRow {
				row, err := readPolicyBounds(context.Background(), db, tc.d)
				if err != nil {
					t.Fatal(err)
				}
				return row
			}
			run := func(args ...string) string {
				code, out := capturePolicyCommand(t, db, tc.d, args...)
				if code != 0 {
					t.Fatalf("exit %d: %s", code, out)
				}
				return out
			}
			t.Run("writes_shows_singleton", func(t *testing.T) {
				out := run("--audit-read-floor", "all", "--events-floor-days", "7", "--events-ceiling-days", "30", "--completed-floor-days", "8", "--completed-ceiling-days", "40", "--dead-letter-floor-days", "9", "--dead-letter-ceiling-days", "50")
				if !strings.Contains(out, "no worker reads") {
					t.Fatal(out)
				}
				want := []int{7, 30, 8, 40, 9, 50}
				row := read()
				for i, p := range []*int{row.EventsFloor, row.EventsCeiling, row.CompletedFloor, row.CompletedCeiling, row.DeadLetterFloor, row.DeadLetterCeiling} {
					if p == nil || *p != want[i] {
						t.Fatalf("column %d: %+v", i, row)
					}
				}
				if row.ReadFloor != "all" {
					t.Fatal(row)
				}
				var shown policyBoundsRow
				if err := json.Unmarshal([]byte(run("--show")), &shown); err != nil {
					t.Fatal(err)
				}
				raw, _ := json.Marshal(row)
				rawShown, _ := json.Marshal(shown)
				if string(raw) != string(rawShown) {
					t.Fatalf("show %s != %s", rawShown, raw)
				}
				var count int
				if err := db.QueryRow(`SELECT count(*) FROM tenant_policy_bounds`).Scan(&count); err != nil || count != 1 {
					t.Fatalf("singleton: %d %v", count, err)
				}
				run("--clear-events-floor", "--clear-events-ceiling", "--clear-completed-floor", "--clear-completed-ceiling", "--clear-dead-letter-floor", "--clear-dead-letter-ceiling")
				row = read()
				if row.EventsFloor != nil || row.EventsCeiling != nil || row.CompletedFloor != nil || row.CompletedCeiling != nil || row.DeadLetterFloor != nil || row.DeadLetterCeiling != nil {
					t.Fatal(row)
				}
			})
			t.Run("floor_above_ceiling", func(t *testing.T) {
				seedPolicyBounds(t, db)
				run("--events-ceiling-days", "30")
				code, out := capturePolicyCommand(t, db, tc.d, "--events-floor-days", "90")
				if code != 2 || !strings.Contains(out, "events floor 90 is above its ceiling 30") {
					t.Fatalf("exit %d: %s", code, out)
				}
				row := read()
				if row.EventsFloor != nil || row.EventsCeiling == nil || *row.EventsCeiling != 30 {
					t.Fatal(row)
				}
			})
			t.Run("never_rewrites_tenant", func(t *testing.T) {
				var st engine.WorkflowStore
				switch tc.td {
				case testutil.DialectMySQL:
					st = engine.NewMySQLStore(db)
				case testutil.DialectMSSQL:
					st = engine.NewMSSQLStore(db)
				default:
					st = engine.NewPostgresStore(db)
				}
				w := st.(engine.TenantPolicyWriter)
				_, rev, err := w.ReadTenantPolicyForUpdate(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				if err := w.WriteTenantPolicy(context.Background(), engine.TenantPolicy{ReadLogging: engine.ReadLoggingWritesOnly}, rev); err != nil {
					t.Fatal(err)
				}
				run("--audit-read-floor", "all")
				p, _, err := w.ReadTenantPolicyForUpdate(context.Background())
				if err != nil || p.ReadLogging != engine.ReadLoggingWritesOnly {
					t.Fatalf("tenant policy %+v: %v", p, err)
				}
			})
		})
	}
}
func TestSetPolicyBoundsRejectsInvalidFlags(t *testing.T) {
	for _, args := range [][]string{{"--events-floor-days", "0"}, {"--events-floor-days", "-3"}, {"--audit-read-floor", "louder"}, {"--events-floor-days", "7", "--clear-events-floor"}, {"--show", "--audit-read-floor", "all"}, {}, {"operand"}} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			code, out := capturePolicyCommand(t, nil, dialectPostgres, args...)
			if code != 2 || !strings.Contains(out, "error:") {
				t.Fatalf("exit %d: %s", code, out)
			}
		})
	}
	for _, d := range []dialect{dialectMySQL, dialectMSSQL} {
		code, out := capturePolicyCommand(t, nil, d, "--schema", "other", "--show")
		if code != 2 || !strings.Contains(out, "PostgreSQL-only") {
			t.Fatalf("exit %d: %s", code, out)
		}
	}
}
func TestSetPolicyBoundsHonoursANonDefaultSchema(t *testing.T) {
	db := testutil.TestDB(t, testutil.DialectPostgres)
	seedPolicyBounds(t, db)
	t.Cleanup(func() { seedPolicyBounds(t, db) })
	schema := "policy_s5b_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := db.Exec(`CREATE SCHEMA ` + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec(`DROP SCHEMA ` + schema + ` CASCADE`); err != nil {
			t.Error(err)
		}
	})
	if _, err := db.Exec(`CREATE TABLE ` + schema + `.tenant_policy_bounds (LIKE public.tenant_policy_bounds INCLUDING ALL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ` + schema + `.tenant_policy_bounds (id,retention_events_ceiling_days) VALUES (true,30)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE public.tenant_policy_bounds SET retention_events_ceiling_days=90`); err != nil {
		t.Fatal(err)
	}
	code, out := capturePolicyCommand(t, db, dialectPostgres, "--schema", schema, "--events-floor-days", "7")
	if code != 0 {
		t.Fatalf("exit %d %s", code, out)
	}
	var floor, ceiling int
	if err := db.QueryRow(`SELECT retention_events_floor_days,retention_events_ceiling_days FROM `+schema+`.tenant_policy_bounds`).Scan(&floor, &ceiling); err != nil || floor != 7 || ceiling != 30 {
		t.Fatalf("custom schema %d/%d: %v", floor, ceiling, err)
	}
	row, err := readPolicyBounds(context.Background(), db, dialectPostgres)
	if err != nil || row.EventsFloor != nil || row.EventsCeiling == nil || *row.EventsCeiling != 90 {
		t.Fatalf("public %+v: %v", row, err)
	}
	code, out = capturePolicyCommand(t, db, dialectPostgres, "--schema", schema, "--show")
	if code != 0 || !strings.Contains(out, `"retention_events_floor_days": 7`) {
		t.Fatalf("show exit %d %s", code, out)
	}
}

func clearDefaultTenantPolicy(t *testing.T, db *sql.DB, d testutil.Dialect) {
	t.Helper()
	placeholder := "$1"
	switch d {
	case testutil.DialectMySQL:
		placeholder = "?"
	case testutil.DialectMSSQL:
		placeholder = "@p1"
	}
	if _, err := db.Exec("DELETE FROM tenant_settings WHERE tenant_id = "+placeholder, engine.DefaultTenantUUID); err != nil {
		t.Error(err)
	}
}
