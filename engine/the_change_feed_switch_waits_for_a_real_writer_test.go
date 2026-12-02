package engine

import (
	"context"
	"testing"
	"time"
)

// cleat#4553, slice 1b: design section 10, with the real triggers. A writer that read "off" holds its transaction; the enable is issued and waits for it; when the writer commits, the
// epoch changes, and the writer's own change was never recorded (it read off) while a write after the enable is.
//
// slice 1a's TestEnablingTheChangeFeedWaitsForAnInFlightWriter used an explicit lock holder because no trigger existed; this one needs none.
func TestEnablingTheChangeFeedWaitsForARealWriterThatReadItOff(t *testing.T) {
	store, db, schema := newFeedStore(t, "cleat_feed_real_writer", false)
	ctx := context.Background()
	id := newIntentWorkflow(t, ctx, store, "real-writer")
	before := readSwitch(t, db)
	if before.enabled {
		t.Fatal("PRECONDITION FAILED: the feed is on")
	}
	started := time.Now()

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
	// A real write that fires the state trigger: the trigger takes the shared lock, reads enabled = false, and returns.
	if _, err := txA.Exec(`UPDATE workflow_payloads SET query_state = '{"w":"1"}'::jsonb WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}

	connB, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connB.Close()
	var pidB int
	if err := connB.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pidB); err != nil {
		t.Fatal(err)
	}
	if _, err := connB.ExecContext(ctx, `SET statement_timeout = '120s'`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	var doneAt time.Time
	go func() {
		var ret string
		err := connB.QueryRowContext(ctx, `SELECT admin.change_feed_enable($1)::text`, schema).Scan(&ret)
		doneAt = time.Now()
		done <- err
	}()

	deadline := time.Now().Add(30 * time.Second)
	waiting := false
	for time.Now().Before(deadline) && !waiting {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM pg_locks WHERE pid = $1 AND locktype = 'advisory' AND classid = $2 AND NOT granted`, pidB, changeFeedLockNamespace).Scan(&n); err != nil {
			t.Fatal(err)
		}
		waiting = n > 0
		if !waiting {
			select {
			case err := <-done:
				t.Fatalf("the enable returned (err %v) while a writer that read the switch off was still in flight", err)
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	if !waiting {
		t.Fatal("the enable is not waiting on advisory lock 1668047718 after 30s")
	}
	time.Sleep(2 * time.Second) // a wait, not a race: it must STILL not have returned
	select {
	case err := <-done:
		t.Fatalf("the enable returned (err %v) 2s after it began waiting, with the writer uncommitted", err)
	default:
	}

	if err := txA.Commit(); err != nil {
		t.Fatal(err)
	}
	committed = true
	commitAt := time.Now()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the enable failed: %v", err)
		}
		if doneAt.Before(commitAt) {
			t.Error("the enable returned before the writer committed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the enable did not return within 5s of the writer's commit")
	}
	after := readSwitch(t, db)
	if !after.enabled || after.epoch == before.epoch {
		t.Errorf("after the enable: enabled=%v, epoch changed=%v; want on, and a new epoch", after.enabled, after.epoch != before.epoch)
	}
	if n := feedCount(t, db, id); n != 0 {
		t.Errorf("the writer that read the switch off left %d feed row(s), want 0", n)
	}
	if _, err := db.Exec(`UPDATE workflow_payloads SET query_state = '{"w":"2"}'::jsonb WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if n := feedCount(t, db, id); n != 1 {
		t.Errorf("a write after the enable left %d feed row(s), want 1", n)
	}
	t.Logf("MEASURED: the enable returned %v after the writer committed; the whole test took %v (it holds a 2s wait on purpose)", doneAt.Sub(commitAt).Round(time.Millisecond), time.Since(started).Round(time.Millisecond))
}
