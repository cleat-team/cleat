package engine

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// cleat#4553, slice 1b. Writers of one run racing each other, with the feed on.
//
// "Strictly increasing" means change_seq is strictly increasing IN PER-RUN COMMIT ORDER. Each emitting transaction takes the run's workflow_change_heads row FOR UPDATE before it
// computes change_seq + 1 and holds that lock to commit, so the next emitter for the run cannot read the head until the previous one has committed. "Distinct, and exactly 1..n with n
// the head's change_seq" is that property made checkable after the fact. (xid, seq) order is only LOGGED: xid is assigned at a transaction's first write, not at its commit, so a
// transaction that began earlier and took the head later sorts first by xid and carries the larger change_seq. That is the design's section 4 inversion, a property of the outbox key.
//
// Two kinds of round, because retention deletes only SETTLED runs (READ, engine/retention_predicates.go): a sweep racing a live run's finalize normally selects nothing, and a single
// kind of round could pass with zero deletes, a green that measured nothing. Round B's floor is the known-positive for that.
const (
	concurrencyRoundsA = 200
	concurrencyRoundsB = 200
	concurrencyFloorB  = 20 // rounds in which retention actually deleted the run
)

func TestConcurrentWritersOfOneRunNeitherDeadlockNorDuplicateAChangeSeq(t *testing.T) {
	store, db, schema := newFeedStore(t, "cleat_feed_concurrency", false)
	enableFeed(t, db, schema)
	ctx := context.Background()

	allowed := func(err error) bool {
		return err == nil || errors.Is(err, ErrFenceLost) || errors.Is(err, ErrAdminStateConflict) || errors.Is(err, ErrAdminGenerationMismatch) || errors.Is(err, ErrAdminNotFound)
	}
	var runs []string
	race := func(t *testing.T, round string, fns ...func() error) {
		t.Helper()
		start := make(chan struct{})
		errs := make([]error, len(fns))
		var wg sync.WaitGroup
		for i, fn := range fns {
			wg.Add(1)
			go func(i int, fn func() error) {
				defer wg.Done()
				<-start
				errs[i] = fn()
			}(i, fn)
		}
		close(start)
		wg.Wait()
		for i, err := range errs {
			if st := sqlState(err); st == "40P01" || st == "40001" {
				t.Fatalf("%s writer %d failed with SQLSTATE %s (deadlock or serialisation failure): %v", round, i, st, err)
			}
			if !allowed(err) {
				t.Fatalf("%s writer %d failed with an error that is not a lost race (SQLSTATE %q): %v", round, i, sqlState(err), err)
			}
		}
	}

	startA := time.Now()
	for i := 0; i < concurrencyRoundsA; i++ {
		r := newClaimedRun(t, ctx, store, "race-a")
		runs = append(runs, r.ID)
		race(t, "round A", func() error {
			return store.PublishQueryState(ctx, r.ID, "w-feed", r.Gen, map[string]string{"i": "a"})
		}, func() error {
			return store.FinalizeWorkflowSegment(ctx, r.ID, "w-feed", r.Gen, nil, "done", `{}`, "", "", map[string]string{"i": "b"}, time.Now())
		}, func() error {
			return store.AdminForceFail(ctx, r.ID, r.Gen, "operator", "ADMIN", "tester")
		}, func() error {
			_, err := store.DeleteCompletedWorkflows(ctx, time.Now().Add(time.Hour))
			return err
		})
	}
	elapsedA := time.Since(startA)

	startB := time.Now()
	deletedInRound, reReplayedFirst := 0, 0
	for i := 0; i < concurrencyRoundsB; i++ {
		r := newClaimedRun(t, ctx, store, "race-b")
		runs = append(runs, r.ID)
		if err := store.FailWorkflow(ctx, r.ID, "w-feed", r.Gen, "boom", "ERR", "op", map[string]string{"i": "b"}); err != nil {
			t.Fatalf("PRECONDITION FAILED: fail the run: %v", err)
		}
		gen := currentGeneration(t, db, r.ID)
		race(t, "round B", func() error {
			_, err := store.DeleteCompletedWorkflows(ctx, time.Now().Add(time.Hour))
			return err
		}, func() error {
			return store.AdminReReplay(ctx, r.ID, gen, "tester")
		}, func() error {
			return store.AdminForceFail(ctx, r.ID, gen, "operator", "ADMIN", "tester")
		})
		var gone bool
		if err := db.QueryRow(`SELECT NOT EXISTS (SELECT 1 FROM workflow_payloads WHERE id = $1)`, r.ID).Scan(&gone); err != nil {
			t.Fatal(err)
		}
		if gone {
			deletedInRound++
		} else {
			reReplayedFirst++
		}
	}
	elapsedB := time.Since(startB)
	t.Logf("MEASURED: %d round-A and %d round-B rounds; round A took %s, round B took %s; retention deleted the run within its own round in %d of %d round-B rounds (re-replayed first: %d)",
		concurrencyRoundsA, concurrencyRoundsB, elapsedA.Round(time.Millisecond), elapsedB.Round(time.Millisecond), deletedInRound, concurrencyRoundsB, reReplayedFirst)
	if deletedInRound < concurrencyFloorB {
		t.Fatalf("UNMEASURED: retention deleted a run in only %d of %d rounds; the race did not reach the delete path", deletedInRound, concurrencyRoundsB)
	}

	inversions := 0
	for _, id := range runs {
		rows := feedRows(t, db, id)
		var head int64
		if err := db.QueryRow(`SELECT change_seq FROM workflow_change_heads WHERE run_id = $1`, id).Scan(&head); err != nil {
			t.Fatalf("the head of %s: %v", id, err)
		}
		if int64(len(rows)) != head {
			t.Errorf("run %s has %d feed row(s) and the head says change_seq %d", id, len(rows), head)
		}
		seen := map[int64]bool{}
		for _, r := range rows {
			if seen[r.ChangeSeq] || r.ChangeSeq < 1 || r.ChangeSeq > int64(len(rows)) {
				t.Errorf("run %s: change_seq %d is duplicated or outside 1..%d", id, r.ChangeSeq, len(rows))
			}
			seen[r.ChangeSeq] = true
		}
		for i := 1; i < len(rows); i++ {
			if rows[i].ChangeSeq < rows[i-1].ChangeSeq {
				inversions++
				break
			}
		}
	}
	t.Logf("LOGGED: %d of %d runs show (xid, seq) order differing from change_seq order (the design's section 4 inversion; not a fault)", inversions, len(runs))
}

// TestTwoTransactionsOnDifferentRowsOfOneRunSerialiseOnTheHead is the deterministic half of the test above. In the racing test the run's writers mostly queue on the lease row long
// before they reach the head row. Two transactions that touch DIFFERENT rows of one run share no row lock but the head: a state write on the payload row (a reseal, which takes no lease
// lock, is such a writer) and a status write on the lease row. The second must wait for the first to commit, and the two change_seq values must differ.
//
// FINDING, MEASURED 2026-12-01, and it is why this test does not claim to guard the `FOR UPDATE` on the head SELECT: with that clause removed from migration 016 this test and the racing
// one above both stayed green. What serialises the two writers is the `INSERT ... ON CONFLICT DO NOTHING` of the head row that precedes the SELECT: it must wait for a transaction
// that has the head row mid-update. So the explicit lock is not shown to be necessary by anything here. It stays because it closes a window the tests cannot reach without a pause point
// (a third writer committing between the SELECT and the UPDATE, which would make the second writer's `change_seq + 1` stale), and its necessity is UNMEASURED.
func TestTwoTransactionsOnDifferentRowsOfOneRunSerialiseOnTheHead(t *testing.T) {
	store, db, schema := newFeedStore(t, "cleat_feed_head_serialises", false)
	enableFeed(t, db, schema)
	ctx := context.Background()
	id := newIntentWorkflow(t, ctx, store, "head-serialises")

	txA, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer txA.Rollback()
	if _, err := txA.Exec(`UPDATE workflow_payloads SET query_state = '{"a":"1"}'::jsonb WHERE id = $1`, id); err != nil {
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
	done := make(chan error, 1)
	go func() {
		_, err := connB.ExecContext(ctx, `UPDATE workflow_leases SET status = 'cancelled' WHERE id = $1`, id)
		done <- err
	}()
	blocked := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && !blocked; {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE pid = $1 AND wait_event_type = 'Lock'`, pidB).Scan(&n); err != nil {
			t.Fatal(err)
		}
		blocked = n > 0
		if !blocked {
			select {
			case err := <-done:
				t.Fatalf("the status write finished (err %v) while the state write on the same run was uncommitted: the two did not serialise on the head row", err)
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	if !blocked {
		t.Fatal("the status write is not waiting on a lock after 10s")
	}
	if err := txA.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the status write: %v", err)
	}
	rows := feedRows(t, db, id)
	seen := map[int64]bool{}
	for _, r := range rows {
		if seen[r.ChangeSeq] {
			t.Errorf("change_seq %d appears twice for one run", r.ChangeSeq)
		}
		seen[r.ChangeSeq] = true
	}
	for _, r := range rows {
		t.Logf("row seq=%d kind=%s status=%s", r.ChangeSeq, r.Kind, r.Status.String)
	}
	if len(rows) != 3 {
		t.Errorf("the run has %d feed row(s), want 3 (created, the state write, the status write)", len(rows))
	}
}
