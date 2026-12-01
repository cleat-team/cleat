package scheduler

// cleat#4630 and cleat#4686 on the scheduler plugin's own table. schedules.next_run_at and last_run_at were TIMESTAMP(6) on MySQL (version 1), which ends at 2038-01-19 03:14:07 UTC; version 6
// makes them DATETIME(6), and background.go's MySQL due-query compares with UTC_TIMESTAMP(6) because a DATETIME holds the UTC literal the Go driver sends while NOW() is the session's local
// time. Three sessions, because UTC is the one in which that difference does not show. The same shape as engine's
// TestAScheduleTimeReachesPast2038AndIsDueExactlyOnAnyMySQLSession, through the plugin's own migrations and its own due-query text.

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
)

func TestSchedulesTimeReachesPast2038AndIsDueExactlyOnAnyMySQLSession(t *testing.T) {
	baseDSN := os.Getenv("CLEAT_TEST_MYSQL")
	if baseDSN == "" {
		t.Skip("CLEAT_TEST_MYSQL not set, skipping MySQL tests")
	}
	for _, zone := range []string{"+00:00", "+02:00", "-05:00"} {
		zone := zone
		t.Run("session "+zone, func(t *testing.T) {
			db, err := sql.Open("mysql", baseDSN+"&time_zone="+url.QueryEscape("'"+zone+"'"))
			if err != nil {
				t.Fatalf("open MySQL with session time_zone %s: %v", zone, err)
			}
			t.Cleanup(func() { db.Close() })
			var got string
			if err := db.QueryRow(`SELECT @@session.time_zone`).Scan(&got); err != nil || got != zone {
				t.Fatalf("the session time_zone is %q (err %v), want %q: the DSN parameter did not take, so this would measure a UTC session", got, err, zone)
			}

			ctx := context.Background()
			testutil.SetupFullSchema(t, db, testutil.DialectMySQL)
			p := &Plugin{dialect: plugin.DialectMySQL}
			if err := plugin.RunMigrations(ctx, db, plugin.DialectMySQL, nil, []*plugin.LoadedPlugin{{Plugin: p, Healthy: true}}); err != nil {
				t.Fatalf("plugin migrations: %v", err)
			}
			if _, err := db.ExecContext(ctx, `DELETE FROM schedules`); err != nil {
				t.Fatalf("clear schedules: %v", err)
			}
			t.Cleanup(func() { db.Exec(`DELETE FROM schedules`) })

			for _, col := range []string{"next_run_at", "last_run_at"} {
				var ty string
				if err := db.QueryRow(`SELECT COLUMN_TYPE FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'schedules' AND COLUMN_NAME = ?`, col).Scan(&ty); err != nil {
					t.Fatalf("read the type of schedules.%s: %v", col, err)
				}
				if ty != "datetime(6)" {
					t.Errorf("schedules.%s is %s, want datetime(6) (migration version 6)", col, ty)
				}
			}

			tenant := uuid.New().String()
			insert := func(t *testing.T, name string, next time.Time) string {
				t.Helper()
				id := uuid.New().String()
				if _, err := db.ExecContext(ctx, `
					INSERT INTO schedules (tenant_id, id, name, cron, workflow_name, input, enabled, next_run_at, created_at, updated_at)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, NOW(6), NOW(6))`, tenant, id, name, "0 0 29 2 *", "wf", "{}", true, next); err != nil {
					t.Fatalf("insert %s at %s: %v", name, next.Format(time.RFC3339Nano), err)
				}
				return id
			}

			t.Run("times past 2038 are stored and read back exactly", func(t *testing.T) {
				want := map[string]time.Time{
					"last-timestamp-second": time.Date(2038, 1, 19, 3, 14, 7, 999999000, time.UTC),
					"first-after":           time.Date(2038, 1, 19, 3, 14, 8, 0, time.UTC),
					"leap-day-2040":         time.Date(2040, 2, 29, 0, 0, 0, 0, time.UTC),
					"datetime-maximum":      time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC),
				}
				for name, at := range want {
					insert(t, name, at)
				}
				for name, at := range want {
					var read time.Time
					if err := db.QueryRowContext(ctx, `SELECT next_run_at FROM schedules WHERE tenant_id = ? AND name = ?`, tenant, name).Scan(&read); err != nil {
						t.Fatalf("read %s back: %v", name, err)
					}
					if !read.Equal(at) {
						t.Errorf("%s: next_run_at read back as %s, want %s", name, read.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
					}
				}
			})

			// The plugin's own due-query text, as background.go runs it.
			t.Run("the due-query returns the overdue schedule and not the one an hour ahead", func(t *testing.T) {
				now := time.Now().UTC()
				overdue := insert(t, "overdue", now.Add(-time.Minute).Truncate(time.Microsecond))
				ahead := insert(t, "an-hour-ahead", now.Add(time.Hour).Truncate(time.Microsecond))
				rows, err := db.QueryContext(ctx, dueSchedulesQuery.MySQL)
				if err != nil {
					t.Fatalf("the due-query: %v", err)
				}
				defer rows.Close()
				due := map[string]bool{}
				for rows.Next() {
					var id, tid, name, cron, wf, input string
					var next time.Time
					if err := rows.Scan(&id, &tid, &name, &cron, &wf, &input, &next); err != nil {
						t.Fatalf("scan: %v", err)
					}
					due[id] = true
				}
				if err := rows.Err(); err != nil {
					t.Fatalf("rows: %v", err)
				}
				if !due[overdue] {
					t.Errorf("a schedule 1 minute overdue was not returned in a %s session: read as not yet due", zone)
				}
				if due[ahead] {
					t.Errorf("a schedule 60 minutes AHEAD was returned as due in a %s session: read as due early", zone)
				}
			})
		})
	}
}
