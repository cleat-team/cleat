package engine

// cleat#4630, migrations/mysql/015. The ALTER that turns workflow_schedules.next_run_at and last_run_at from timestamp(6) into datetime(6) shows each stored instant in the MIGRATION
// SESSION's time_zone and keeps that text. So a row keeps the value its writer meant (the UTC literal the Go driver sent) exactly when the migration session's zone equals the zone the
// workers wrote in, and moves by the difference when it does not. Migration 015 does not set a zone and its header says so; this test is what keeps that header honest, so the shifted
// cases are ASSERTED, not skipped: if MySQL's behaviour or the file changes, the header is wrong and this goes red.
//
// Real migration.Runner on a scratch database, applying 001 to 014 first, then writing rows through the real driver in the WRITERS' zone, then applying 015 in the MIGRATOR's zone.

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/migration"
	"github.com/go-sql-driver/mysql"
)

const migration015 = "015_a_schedules_fire_time_reaches_past_2038.sql"

// scratchMySQLDSN returns baseDSN with its database replaced by name and the session zone set.
func scratchMySQLDSN(t *testing.T, baseDSN, name, zone string) string {
	t.Helper()
	cfg, err := mysql.ParseDSN(baseDSN)
	if err != nil {
		t.Fatalf("parse CLEAT_TEST_MYSQL: %v", err)
	}
	cfg.DBName = name
	if cfg.Params == nil {
		cfg.Params = map[string]string{}
	}
	cfg.Params["time_zone"] = "'" + zone + "'"
	return cfg.FormatDSN()
}

func TestMigration015KeepsAScheduleInstantOnlyWhenItRunsInTheWorkersZone(t *testing.T) {
	baseDSN := os.Getenv("CLEAT_TEST_MYSQL")
	if baseDSN == "" {
		t.Skip("CLEAT_TEST_MYSQL not set, skipping MySQL tests")
	}
	admin, err := sql.Open("mysql", baseDSN)
	if err != nil {
		t.Fatalf("open admin connection: %v", err)
	}
	t.Cleanup(func() { admin.Close() })

	cases := []struct {
		name, writers, migrator string
		shift                   time.Duration // what the ALTER does to the value: the migrator's offset minus the writers'
	}{
		{"both UTC", "+00:00", "+00:00", 0},
		{"both +02:00", "+02:00", "+02:00", 0},
		{"writers UTC, migration +02:00: shifted +2 h", "+00:00", "+02:00", 2 * time.Hour},
		{"writers +02:00, migration UTC: shifted -2 h", "+02:00", "+00:00", -2 * time.Hour},
	}
	// The instant the writers meant: a Go time.Time, sent as a UTC literal.
	meant := time.Date(2030, 6, 1, 12, 0, 0, 0, time.UTC)
	meantLast := time.Date(2026, 11, 30, 5, 6, 0, 0, time.UTC)

	for i, c := range cases {
		c := c
		scratch := fmt.Sprintf("ws4630_mig_%d_%d", os.Getpid(), i)
		t.Run(c.name, func(t *testing.T) {
			if _, err := admin.Exec("CREATE DATABASE " + scratch); err != nil {
				t.Fatalf("create scratch database: %v", err)
			}
			t.Cleanup(func() { admin.Exec("DROP DATABASE IF EXISTS " + scratch) })

			// A migrations root holding 001 to 014 first, 015 added after the rows exist.
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "mysql"), 0o755); err != nil {
				t.Fatal(err)
			}
			src := filepath.Join("..", "migrations", "mysql")
			entries, err := os.ReadDir(src)
			if err != nil {
				t.Fatalf("read %s: %v", src, err)
			}
			var file015 string
			for _, e := range entries {
				data, err := os.ReadFile(filepath.Join(src, e.Name()))
				if err != nil {
					t.Fatal(err)
				}
				if e.Name() == migration015 {
					file015 = string(data)
					continue
				}
				if e.Name() > migration015 { // a later migration is not this test's concern and may need 015
					continue
				}
				if err := os.WriteFile(filepath.Join(root, "mysql", e.Name()), data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if file015 == "" {
				t.Fatalf("%s is not in %s", migration015, src)
			}

			mdb, err := sql.Open("mysql", scratchMySQLDSN(t, baseDSN, scratch, c.migrator))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { mdb.Close() })
			wdb, err := sql.Open("mysql", scratchMySQLDSN(t, baseDSN, scratch, c.writers))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { wdb.Close() })
			rdb, err := sql.Open("mysql", scratchMySQLDSN(t, baseDSN, scratch, "+00:00"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { rdb.Close() })

			ctx := context.Background()
			run := func() {
				t.Helper()
				if err := migration.NewRunner(mdb, migration.DialectMySQL, root).Run(ctx); err != nil {
					t.Fatalf("migration runner: %v", err)
				}
			}
			colType := func(col string) string {
				t.Helper()
				var ty string
				if err := mdb.QueryRow(`SELECT COLUMN_TYPE FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workflow_schedules' AND COLUMN_NAME = ?`, col).Scan(&ty); err != nil {
					t.Fatalf("read the type of %s: %v", col, err)
				}
				return ty
			}

			run() // 001 to 014
			if got := colType("next_run_at"); got != "timestamp(6)" {
				t.Fatalf("before 015 next_run_at is %s, want timestamp(6): the test would not be exercising the conversion", got)
			}
			// Written by the workers, in their zone, as the driver writes a time.Time.
			if _, err := wdb.Exec(`INSERT INTO workflow_schedules (name, def_name, cron_expression, next_run_at, last_run_at) VALUES ('s', 'wf', '0 0 1 6 *', ?, ?)`, meant, meantLast); err != nil {
				t.Fatalf("insert the schedule as the workers do: %v", err)
			}

			if err := os.WriteFile(filepath.Join(root, "mysql", migration015), []byte(file015), 0o644); err != nil {
				t.Fatal(err)
			}
			run() // 015, in the migrator's zone
			for _, col := range []string{"next_run_at", "last_run_at"} {
				if got := colType(col); got != "datetime(6)" {
					t.Errorf("after 015 %s is %s, want datetime(6)", col, got)
				}
			}
			var def sql.NullString
			if err := mdb.QueryRow(`SELECT COLUMN_DEFAULT FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workflow_schedules' AND COLUMN_NAME = 'next_run_at'`).Scan(&def); err != nil {
				t.Fatalf("read the default of next_run_at: %v", err)
			}
			if !strings.Contains(strings.ToLower(def.String), "utc_timestamp") {
				t.Errorf("next_run_at's default is %q, want an expression on UTC_TIMESTAMP(6): CURRENT_TIMESTAMP(6) on a datetime is the session's local time", def.String)
			}

			read := func(t *testing.T) (next, last time.Time) {
				t.Helper()
				if err := rdb.QueryRow(`SELECT next_run_at, last_run_at FROM workflow_schedules WHERE name = 's'`).Scan(&next, &last); err != nil {
					t.Fatalf("read the schedule back: %v", err)
				}
				return
			}
			next, last := read(t)
			if want := meant.Add(c.shift); !next.Equal(want) {
				t.Errorf("next_run_at after the ALTER is %s, want %s (the instant the workers wrote %s, moved by %s)", next.Format(time.RFC3339), want.Format(time.RFC3339), meant.Format(time.RFC3339), c.shift)
			}
			if want := meantLast.Add(c.shift); !last.Equal(want) {
				t.Errorf("last_run_at after the ALTER is %s, want %s", last.Format(time.RFC3339), want.Format(time.RFC3339))
			}

			// Safe to run twice: the file's own statements again, on one pinned connection, change nothing.
			conn, err := mdb.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			for _, stmt := range splitMySQLDelimited(file015) {
				if strings.TrimSpace(stmt) == "" {
					continue
				}
				if _, err := conn.ExecContext(ctx, stmt); err != nil {
					t.Fatalf("running 015 a second time: %v\nstatement: %.200s", err, stmt)
				}
			}
			if n2, l2 := read(t); !n2.Equal(next) || !l2.Equal(last) {
				t.Errorf("a second run of 015 moved the values: next %s -> %s, last %s -> %s", next.Format(time.RFC3339), n2.Format(time.RFC3339), last.Format(time.RFC3339), l2.Format(time.RFC3339))
			}
		})
	}
}
