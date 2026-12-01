package engine

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"
)

// cleat#4553, slice 1a. The change feed's switch: admin.change_feed_enable and admin.change_feed_disable.
//
// The scratch databases here are owned by a superuser, so a SECURITY DEFINER function runs as one and bypasses row-level security whatever it does. These tests therefore make no
// claim about RLS inside the functions; the one that does is the extension of TestTheMigrationSetAppliesWithoutASuperuser, whose owner is not a superuser.

type switchState struct {
	enabled bool
	epoch   string
}

func readSwitch(t *testing.T, db *sql.DB) switchState {
	t.Helper()
	var s switchState
	if err := db.QueryRow(`SELECT enabled, epoch::text FROM change_feed_meta`).Scan(&s.enabled, &s.epoch); err != nil {
		t.Fatalf("reading change_feed_meta: %v", err)
	}
	return s
}

func TestEnablingAndDisablingTheChangeFeedChangesTheEpoch(t *testing.T) {
	db := bootstrapScratchDB(t, "cleat_change_feed_epoch_test")
	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	call := func(fn string) string {
		t.Helper()
		var ret string
		if err := db.QueryRow(`SELECT admin.change_feed_`+fn+`($1)::text`, schema).Scan(&ret); err != nil {
			t.Fatalf("admin.change_feed_%s: %v", fn, err)
		}
		return ret
	}

	// Rows for two tenants in every feed table, so the clear has something to clear.
	seed := func() {
		t.Helper()
		for _, tenant := range []string{"aaaaaaaa-0000-4000-8000-000000004553", "bbbbbbbb-0000-4000-8000-000000004553"} {
			for _, tbl := range changeFeedTables {
				asRole(t, db, "cleat_app", tenant, true, func(tx *sql.Tx) {
					if _, err := tx.Exec(changeFeedInsert[tbl], tenant); err != nil {
						t.Fatalf("seeding %s: %v", tbl, err)
					}
				})
			}
		}
		for _, tbl := range changeFeedTables {
			if n := countRows(t, db, tbl); n != 2 {
				t.Fatalf("PRECONDITION FAILED: %s holds %d rows after seeding, want 2", tbl, n)
			}
		}
	}

	if s := readSwitch(t, db); s.enabled {
		t.Fatal("PRECONDITION FAILED: the switch is on before any call")
	}
	var seqBefore int64
	seed()
	if err := db.QueryRow(`SELECT max(seq) FROM workflow_changes`).Scan(&seqBefore); err != nil {
		t.Fatal(err)
	}

	steps := []struct {
		fn      string
		enabled bool
	}{
		{"enable", true}, {"enable", true}, {"disable", false}, {"disable", false}, {"enable", true},
	}
	seen := map[string]int{}
	for i, step := range steps {
		if i == 2 {
			seed() // rows present again before a disable, which clears too
		}
		ret := call(step.fn)
		s := readSwitch(t, db)
		if s.enabled != step.enabled {
			t.Errorf("step %d (%s): enabled = %v, want %v", i, step.fn, s.enabled, step.enabled)
		}
		if ret != s.epoch {
			t.Errorf("step %d (%s): the returned epoch is not the stored one", i, step.fn)
		}
		if j, dup := seen[s.epoch]; dup {
			t.Errorf("step %d (%s) produced the same epoch as step %d: every call must bring a new one", i, step.fn, j)
		}
		seen[s.epoch] = i
		for _, tbl := range changeFeedTables {
			if n := countRows(t, db, tbl); n != 0 {
				t.Errorf("step %d (%s): %s holds %d row(s) afterwards, want 0", i, step.fn, tbl, n)
			}
		}
	}

	// Identity continues: a row written after the clear gets a seq above the one written before it.
	asRole(t, db, "cleat_app", "aaaaaaaa-0000-4000-8000-000000004553", false, func(tx *sql.Tx) {
		var seqAfter int64
		if err := tx.QueryRow(`INSERT INTO workflow_changes (tenant_id, def_name, run_id, change_seq, kind) VALUES ($1, 'd', 'r', 1, 'created') RETURNING seq`,
			"aaaaaaaa-0000-4000-8000-000000004553").Scan(&seqAfter); err != nil {
			t.Fatal(err)
		}
		if seqAfter <= seqBefore {
			t.Errorf("seq restarted: %d after the clear, %d before it", seqAfter, seqBefore)
		}
	})

	for _, bad := range []string{"", "no_such_schema"} {
		if err := db.QueryRow(`SELECT admin.change_feed_enable($1)`, bad).Scan(new(any)); err == nil {
			t.Errorf("admin.change_feed_enable(%q) did not raise", bad)
		}
	}
	if err := db.QueryRow(`SELECT admin.change_feed_enable(NULL)`).Scan(new(any)); err == nil {
		t.Error("admin.change_feed_enable(NULL) did not raise")
	}
}

// TestEnablingTheChangeFeedWaitsForAnInFlightWriter is the design's "mixed configuration" case, with an explicit lock holder because no trigger exists yet: the holder takes the
// documented shared key as a tenant role, and the switch must wait for it to commit.
func TestEnablingTheChangeFeedWaitsForAnInFlightWriter(t *testing.T) {
	db := bootstrapScratchDB(t, "cleat_change_feed_wait_test")
	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	for _, fn := range []string{"enable", "disable"} {
		fn := fn
		t.Run(fn, func(t *testing.T) {
			ctx := context.Background()
			start := time.Now()
			before := readSwitch(t, db)

			// A: the writer, as the default tenant role, holding the shared lock.
			connA, err := db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer connA.Close()
			txA, err := connA.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			committed := false
			defer func() {
				if !committed {
					_ = txA.Rollback()
				}
			}()
			if _, err := txA.Exec(`SET LOCAL ROLE ` + defaultTenantRole); err != nil {
				t.Fatal(err)
			}
			if _, err := txA.Exec(`SELECT pg_catalog.pg_advisory_xact_lock_shared($1, pg_catalog.hashtext($2))`, changeFeedLockNamespace, schema); err != nil {
				t.Fatal(err)
			}

			// B: the switch, in a goroutine. statement_timeout is a bound, not a wait.
			type result struct {
				at  time.Time
				err error
			}
			done := make(chan result, 1)
			var pidB int
			connB, err := db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer connB.Close()
			if err := connB.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pidB); err != nil {
				t.Fatal(err)
			}
			if _, err := connB.ExecContext(ctx, `SET statement_timeout = '120s'`); err != nil {
				t.Fatal(err)
			}
			go func() {
				var ret string
				err := connB.QueryRowContext(ctx, `SELECT admin.change_feed_`+fn+`($1)::text`, schema).Scan(&ret)
				done <- result{time.Now(), err}
			}()

			// Blocked, shown by evidence: B waits on an ungranted advisory lock.
			deadline := time.Now().Add(30 * time.Second)
			waiting := false
			for time.Now().Before(deadline) {
				var n int
				if err := db.QueryRow(`SELECT count(*) FROM pg_locks WHERE pid = $1 AND locktype = 'advisory' AND NOT granted`, pidB).Scan(&n); err != nil {
					t.Fatal(err)
				}
				if n > 0 {
					waiting = true
					break
				}
				select {
				case r := <-done:
					t.Fatalf("B is not waiting on a lock: admin.change_feed_%s returned (err %v) while a writer held the shared lock", fn, r.err)
				case <-time.After(50 * time.Millisecond):
				}
			}
			if !waiting {
				t.Fatalf("B is not waiting on a lock: no ungranted advisory lock for pid %d within 30s", pidB)
			}
			select {
			case r := <-done:
				t.Fatalf("admin.change_feed_%s returned (err %v) while the writer still held its lock", fn, r.err)
			default:
			}
			if s := readSwitch(t, db); s != before {
				t.Errorf("the switch changed while the writer was in flight: %+v -> %+v", before, s)
			}

			// MEASURED, not asserted (design section 10, INFERRED): does an exclusive request queue ahead of a new shared locker?
			func() {
				txC, err := db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer txC.Rollback()
				var got bool
				if err := txC.QueryRow(`SELECT pg_try_advisory_xact_lock_shared($1, hashtext($2))`, changeFeedLockNamespace, schema).Scan(&got); err != nil {
					t.Fatal(err)
				}
				t.Logf("MEASURED: with the exclusive request waiting, a NEW shared locker got its lock immediately = %v", got)
			}()

			if err := txA.Commit(); err != nil {
				t.Fatal(err)
			}
			committed = true
			commitAt := time.Now()
			select {
			case r := <-done:
				if r.err != nil {
					t.Fatalf("admin.change_feed_%s: %v", fn, r.err)
				}
				if r.at.Before(commitAt) {
					t.Errorf("the switch returned before the writer committed")
				}
			case <-time.After(30 * time.Second):
				t.Fatalf("admin.change_feed_%s did not return within 30s of the writer's commit", fn)
			}
			after := readSwitch(t, db)
			if after.enabled != (fn == "enable") {
				t.Errorf("enabled = %v after %s", after.enabled, fn)
			}
			if after.epoch == before.epoch {
				t.Errorf("the epoch did not change")
			}
			t.Logf("MEASURED: %s returned %v after the writer committed; the subtest took %v", fn, time.Since(commitAt).Round(time.Millisecond), time.Since(start).Round(time.Millisecond))
		})
	}
}

// TestTheChangeFeedSwitchIsAnOperatorAction: who may call the switch. EXECUTE only: the body runs as the superuser owner here.
func TestTheChangeFeedSwitchIsAnOperatorAction(t *testing.T) {
	db := bootstrapScratchDB(t, "cleat_change_feed_privilege_test")
	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	for _, fn := range []string{"enable", "disable"} {
		q := fmt.Sprintf(`SELECT admin.change_feed_%s($1)`, fn)
		if err := db.QueryRow(q, schema).Scan(new(any)); err != nil {
			t.Errorf("a superuser cannot call change_feed_%s: %v", fn, err)
		}
		asRole(t, db, "cleat_app", "", false, func(tx *sql.Tx) {
			if err := tx.QueryRow(q, schema).Scan(new(any)); err != nil {
				t.Errorf("cleat_app cannot call change_feed_%s: %v", fn, err)
			}
		})
		asRole(t, db, defaultTenantRole, "00000000-0000-0000-0000-000000000000", false, func(tx *sql.Tx) {
			if err := tx.QueryRow(q, schema).Scan(new(any)); sqlState(err) != "42501" {
				t.Errorf("a tenant role calling change_feed_%s: err = %v, want 42501", fn, err)
			}
		})
		var public bool
		if err := db.QueryRow(`SELECT has_function_privilege('public', $1, 'EXECUTE')`, "admin.change_feed_"+fn+"(text)").Scan(&public); err != nil || public {
			t.Errorf("PUBLIC can execute admin.change_feed_%s (err %v)", fn, err)
		}
	}
	asRole(t, db, "cleat_app", "", false, func(tx *sql.Tx) {
		_, err := tx.Exec(`UPDATE change_feed_meta SET enabled = true`)
		if sqlState(err) != "42501" {
			t.Errorf("cleat_app updating change_feed_meta directly: err = %v, want 42501", err)
		}
	})
}
