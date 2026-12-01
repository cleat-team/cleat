package engine

// cleat#4630 and cleat#4686, through the REAL driver. workflow_schedules.next_run_at and last_run_at were timestamp(6) on MySQL, which ends at 2038-01-19 03:14:07 UTC, and next_run_at is
// computed from the cron expression up to four years ahead, so from about 2034 a schedule's INSERT or UPDATE failed with Error 1292 (22007). Migration 015 made them datetime(6).
//
// A datetime holds the literal it is given, and the Go driver sends a time.Time as a UTC literal, while NOW(6) is the SESSION's local time. So the due-query compares with
// UTC_TIMESTAMP(6). The old code (timestamp and NOW(6)) read a schedule as due early by the session's offset in a session ahead of UTC and late in one behind it (cleat#4686,
// measured in a client session; this test goes through the driver a worker uses). Three sessions, because UTC is the one in which the difference does not show.

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
)

// openMySQLWithSessionZone opens CLEAT_TEST_MYSQL's database with the session time_zone appended to the DSN, the way go-sql-driver/mysql sets it on connect, and fails the test if the
// session did not take it: a DSN that silently ignored the parameter would read as a UTC session and pass for the wrong reason.
func openMySQLWithSessionZone(t *testing.T, baseDSN, zone string) *sql.DB {
	t.Helper()
	db, err := sql.Open("mysql", baseDSN+"&time_zone="+url.QueryEscape("'"+zone+"'"))
	if err != nil {
		t.Fatalf("open MySQL with session time_zone %s: %v", zone, err)
	}
	t.Cleanup(func() { db.Close() })
	var got string
	if err := db.QueryRow(`SELECT @@session.time_zone`).Scan(&got); err != nil {
		t.Fatalf("read the session time_zone: %v", err)
	}
	if got != zone {
		t.Fatalf("the session time_zone is %q, want %q: the DSN parameter did not take, so this test would measure a UTC session", got, zone)
	}
	return db
}

func TestAScheduleTimeReachesPast2038AndIsDueExactlyOnAnyMySQLSession(t *testing.T) {
	baseDSN := os.Getenv("CLEAT_TEST_MYSQL")
	if baseDSN == "" {
		t.Skip("CLEAT_TEST_MYSQL not set, skipping MySQL tests")
	}
	for _, zone := range []string{"+00:00", "+02:00", "-05:00"} {
		zone := zone
		t.Run("session "+zone, func(t *testing.T) {
			db := openMySQLWithSessionZone(t, baseDSN, zone)
			testutil.SetupMySQLFullSchema(t, db)
			testutil.CleanupMySQLTestData(t, db)
			t.Cleanup(func() { testutil.CleanupMySQLTestData(t, db) })
			store := NewMySQLStore(db)
			ctx := context.Background()

			byName := func(t *testing.T) map[string]Schedule {
				t.Helper()
				all, err := store.ListSchedules(ctx)
				if err != nil {
					t.Fatalf("ListSchedules: %v", err)
				}
				m := map[string]Schedule{}
				for _, s := range all {
					m[s.Name] = s
				}
				return m
			}
			create := func(t *testing.T, name string, next time.Time) {
				t.Helper()
				if err := store.CreateSchedule(ctx, Schedule{Name: name, DefName: "wf", CronExpression: "0 0 29 2 *", NextRunAt: next}); err != nil {
					t.Fatalf("CreateSchedule %s at %s: %v", name, next.Format(time.RFC3339Nano), err)
				}
			}

			// The limit, measured both ways: the last second a timestamp holds and times a timestamp cannot hold at all.
			t.Run("times past 2038 are stored and read back exactly", func(t *testing.T) {
				want := map[string]time.Time{
					"last-timestamp-second": time.Date(2038, 1, 19, 3, 14, 7, 999999000, time.UTC),
					"first-after":           time.Date(2038, 1, 19, 3, 14, 8, 0, time.UTC),
					"leap-day-2040":         time.Date(2040, 2, 29, 0, 0, 0, 0, time.UTC),
					"datetime-maximum":      time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC),
				}
				for name, at := range want {
					create(t, name, at)
				}
				got := byName(t)
				for name, at := range want {
					if !got[name].NextRunAt.Equal(at) {
						t.Errorf("%s: next_run_at read back as %s, want %s", name, got[name].NextRunAt.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
					}
				}
			})

			// ClaimDueSchedule advances a schedule past 2038 and stamps last_run_at with the UTC clock.
			t.Run("a claim advances next_run_at past 2038 and last_run_at is the true now", func(t *testing.T) {
				due := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
				create(t, "claimed", due)
				far := time.Date(2040, 2, 29, 0, 0, 0, 0, time.UTC)
				before := time.Now().UTC()
				won, err := store.ClaimDueSchedule(ctx, "claimed", due, far, "run-1")
				if err != nil || !won {
					t.Fatalf("ClaimDueSchedule won=%v err=%v: a next_run_at past 2038 was refused", won, err)
				}
				s := byName(t)["claimed"]
				if !s.NextRunAt.Equal(far) {
					t.Errorf("next_run_at is %s after the claim, want %s", s.NextRunAt.Format(time.RFC3339Nano), far.Format(time.RFC3339Nano))
				}
				if s.LastRunAt == nil {
					t.Fatal("last_run_at is NULL after a claim")
				}
				// Within a minute of this process's own UTC clock, whatever the session zone is: the old NOW(6) was off by the session's offset (2 h, 5 h), which is far outside it.
				if d := s.LastRunAt.Sub(before); d < -time.Minute || d > time.Minute {
					t.Errorf("last_run_at is %s, %s from the true now %s in a %s session: written as the session's local time", s.LastRunAt.Format(time.RFC3339), d, before.Format(time.RFC3339), zone)
				}
			})

			// cleat#4686: the due-query is exact in every session. One schedule 1 minute overdue, one 60 minutes ahead.
			t.Run("the due-query returns the overdue schedule and not the one an hour ahead", func(t *testing.T) {
				now := time.Now().UTC()
				create(t, "overdue", now.Add(-time.Minute).Truncate(time.Microsecond))
				create(t, "an-hour-ahead", now.Add(time.Hour).Truncate(time.Microsecond))
				got, err := store.GetDueSchedules(ctx)
				if err != nil {
					t.Fatalf("GetDueSchedules: %v", err)
				}
				var names []string
				for _, s := range got {
					names = append(names, s.Name)
				}
				has := func(n string) bool {
					for _, g := range names {
						if g == n {
							return true
						}
					}
					return false
				}
				// Other schedules left by sibling subtests are far in the future or already claimed past now, so the two named here decide it.
				if !has("overdue") {
					t.Errorf("a schedule 1 minute overdue was not returned in a %s session (due: %v): read as not yet due", zone, names)
				}
				if has("an-hour-ahead") {
					t.Errorf("a schedule 60 minutes AHEAD was returned as due in a %s session (due: %v): read as due early", zone, names)
				}
			})
		})
	}
}
