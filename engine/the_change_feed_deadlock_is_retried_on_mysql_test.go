package engine

// cleat#4553 (MySQL). The feed's counter creates a deadlock cycle that no run-row lock order removes (design section 5): finalize_workflow_status
// updates a child's row (the trigger takes the counter) and then the parent's row, while the parent's own publish holds the parent row and waits for the
// counter. This test proves the RETRY this change adds to PublishQueryState is what keeps the publish alive.
//
// ARM 1 is the falsification, and it makes the PUBLISH the deadlock victim deterministically, exactly as the shipped parent-close deadlock test does: a
// test transaction T holds the counter's exclusive lock and has changed six decoy rows; the publish takes the parent row and blocks on the counter; T
// then asks for the parent row. At that instant the publish has changed ONE row (the parent) and T has changed six, so InnoDB rolls back the one with
// less work -- the publish. Removing the retry reds THIS test with 1213; no test edit is needed.
//
// lockConflictRetries is incremented only by retryingLockConflict, so a non-zero reading is attributable to the new wiring (the finalize's own 16-attempt
// loop does not touch it).
//
// ARM 2 runs the task's literal pair -- a child finalize beside its parent's publish -- over many rounds. It asserts both commit and the positions stay
// contiguous, and it REPORTS two different numbers without asserting either: lockConflictRetries counts publish-path retries only, while the server-wide
// INNODB_METRICS lock_deadlocks counts every victim on either side. Two goroutines started at a barrier cannot promise which reaches the counter first,
// so demanding a publish-victim round here would flake; Arm 1 carries that assertion. MEASURED 2026-12-05: two runs of 12 rounds gave 0 publish-path
// retries / 0 server-wide deadlocks on one and 2 / 2 on the other -- the cycle is real but whether a barrier-started pair meets inside its window varies
// from run to run. So this arm REPORTS both numbers and asserts neither: it proves the two operations coexist and the positions stay contiguous, while
// Arm 1 constructs the cycle deterministically and is the retry proof.
//
// Mutants (both production code, neither edits the test):
//   * M1: PublishQueryState calls publishQueryStateOnce directly, without retryingLockConflict --> Arm 1 reds with "Deadlock found when trying to get lock";
//   * M2: retryingLockConflict's maxAttempts = 1 --> the same red, proving the RETRY (not merely the wrapper) is what the test needs.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// mysqlDeadlockMetrics reads the server-wide deadlock counter, or -1 when the server does not expose it.
func mysqlDeadlockMetrics(ctx context.Context, db *sql.DB) int64 {
	var n sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT COUNT FROM information_schema.INNODB_METRICS WHERE NAME = 'lock_deadlocks'`).Scan(&n); err != nil || !n.Valid {
		return -1
	}
	return n.Int64
}

func TestTheChangeFeedDeadlockIsRetriedOnMySQL(t *testing.T) {
	h := newFeedHarness(t, 0)
	h.deployFeedDef("feed-cycle", 1)
	ctx := context.Background()

	// The store-local retry counter, assigned only once the fixtures exist: retries.Load() must be attributable to the publish alone.
	h.store.lockConflictRetries = new(atomic.Int64)

	t.Run("Arm1", func(t *testing.T) {
		var madeVictim bool
		for round := 0; round < 10 && !madeVictim; round++ {
			parent := fmt.Sprintf("cyc-parent-%d", round)
			var decoys []string
			h.startRun(parent, "feed-cycle", 1)
			for i := 0; i < 6; i++ {
				id := fmt.Sprintf("cyc-decoy-%d-%d", round, i)
				h.startRun(id, "feed-cycle", 1)
				decoys = append(decoys, id)
			}
			wf, err := claimSpecific(t, h.ctx, h.store, parent, "w-cycle")
			if err != nil {
				t.Fatalf("claim the parent: %v", err)
			}
			// The fixtures' own emissions go away: from here the tables hold only this round's cycle.
			h.enable()
			before := h.store.lockConflictRetries.Load()

			tx, err := h.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatalf("begin T: %v", err)
			}
			rolledBack := false
			rollback := func() {
				if !rolledBack {
					_ = tx.Rollback()
					rolledBack = true
				}
			}
			// The rollback MUST run on the t.Fatalf paths too: an open transaction here holds the counter's exclusive lock, and every later emitting write
			// on this database would block on it (1205) instead of failing where the test points.
			defer rollback()
			pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()

			if _, err := tx.ExecContext(ctx, `SELECT pos FROM change_feed_counter WHERE id = 1 FOR UPDATE`); err != nil {
				t.Fatalf("T takes the counter: %v", err)
			}
			placeholder := strings.TrimSuffix(strings.Repeat("?,", len(decoys)), ",")
			args := make([]any, len(decoys))
			for i, d := range decoys {
				args[i] = d
			}
			if _, err := tx.ExecContext(ctx, `UPDATE workflow_instances SET next_wake_at = NOW(6) WHERE id IN (`+placeholder+`)`, args...); err != nil {
				t.Fatalf("T changes the six decoys: %v", err)
			}
			// AFTER the decoys UPDATE, not before: innodbTransactionID reads data_locks for workflow_instances, and T holds no lock on that table until
			// it has changed a row there. (The shipped parent-close test calls it in the same order, for the same reason.)
			tTrx := mustInnoDBTransactionID(ctx, t, tx)

			errCh := make(chan error, 1)
			go func() {
				errCh <- h.store.PublishQueryState(pctx, parent, "w-cycle", wf.Generation, map[string]string{"n": "1"})
			}()

			if _, ok := waitForMySQLLockWaitOn(ctx, h.db, tTrx, 20*time.Second); !ok {
				t.Fatalf("the publish never waited on the counter lock: the cycle was not made -- this is a failure of the test's construction, not a pass")
			}

			// Close the cycle: T asks for the row the publish holds.
			_, errT := tx.ExecContext(ctx, `UPDATE workflow_instances SET next_wake_at = NOW(6) WHERE id = ?`, parent)
			rollback()

			err = <-errCh

			switch {
			case errT != nil && isDeadlockError(errT):
				// InnoDB picked T. That is the arrangement failing, not the code under test: try again.
				t.Logf("round %d: T was the victim (%v); retrying the arrangement", round, errT)
				continue
			case errT != nil:
				t.Fatalf("round %d: T's closing UPDATE failed for a reason that is not a deadlock: %v", round, errT)
			case err != nil:
				t.Fatalf("round %d: the publish lost: %v -- with the retry wired this is the red M1/M2 produce", round, err)
			}
			madeVictim = true

			if got := h.store.lockConflictRetries.Load() - before; got < 1 {
				t.Fatalf("the publish committed without recording a retry (lockConflictRetries moved by %d): either the deadlock never happened or the retry did not run", got)
			}
			rows := h.rowsFor(parent)
			if len(rows) != 1 || rows[0].Kind != "changed" {
				t.Fatalf("the parent has %d feed row(s) (%+v), want exactly one changed row -- a retried transaction must not emit twice", len(rows), rows)
			}
			if !feedJSONEqual(rows[0].State.String, h.runState(parent)) {
				t.Error("the emitted row's state does not equal the parent's state")
			}
			h.assertContiguousRun("after Arm 1")
		}
		if !madeVictim {
			t.Fatalf("in 10 rounds the publish was never InnoDB's deadlock victim; this test measured nothing about the retry -- it is UNMEASURED, not passing")
		}

		// A lost fence still surfaces as ErrFenceLost through the retry wrapper: retryingLockConflict returns non-1213/1205 errors unwrapped.
		if err := h.store.PublishQueryState(ctx, "cyc-parent-0", "w-cycle", 999999, map[string]string{"n": "2"}); !errors.Is(err, ErrFenceLost) {
			t.Fatalf("a stale generation returned %v, want ErrFenceLost (the retry wrapper must not hide it)", err)
		}
	})

	t.Run("Arm2", func(t *testing.T) {
		const rounds = 12
		deadlocksBefore := mysqlDeadlockMetrics(ctx, h.db)
		retriesBefore := h.store.lockConflictRetries.Load()

		for round := 0; round < rounds; round++ {
			parent := fmt.Sprintf("pair-parent-%d", round)
			h.startRun(parent, "feed-cycle", 1)
			child, err := h.store.StartChildWorkflow(h.ctx, parent, "feed-cycle", `{}`, 1, ParentClosePolicyAbandon, 0)
			if err != nil {
				t.Fatalf("round %d: StartChildWorkflow: %v", round, err)
			}
			pwf, err := claimSpecific(t, h.ctx, h.store, parent, "w-pair")
			if err != nil {
				t.Fatalf("round %d: claim the parent: %v", round, err)
			}
			cwf, err := claimSpecific(t, h.ctx, h.store, child, "w-pair")
			if err != nil {
				t.Fatalf("round %d: claim the child: %v", round, err)
			}
			// SYNTHETIC, and only to put both REAL statements on one row: finalize_workflow_status's second UPDATE matches
			// status IN ('ready','suspended'), while PublishQueryState matches assigned_to/generation. A claimed row is 'running', so it is set back to
			// 'ready' here; the generation the claim took is kept, which is what the publish's fence checks.
			h.mustExec("make the parent addressable by both statements", `UPDATE workflow_instances SET status = 'ready' WHERE id = ?`, parent)
			h.enable()

			var wg sync.WaitGroup
			start := make(chan struct{})
			errs := make([]error, 2)
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				errs[0] = h.store.FinalizeWorkflowSegment(ctx, child, "w-pair", cwf.Generation, nil, "done", `{}`, "", "", map[string]string{"c": "1"}, time.Time{})
			}()
			go func() {
				defer wg.Done()
				<-start
				errs[1] = h.store.PublishQueryState(ctx, parent, "w-pair", pwf.Generation, map[string]string{"p": "1"})
			}()
			close(start)
			wg.Wait()
			for i, err := range errs {
				if err != nil {
					t.Fatalf("round %d: operation %d returned %v; both must commit (the retries exist for exactly this pair)", round, i, err)
				}
			}
			h.assertContiguousRun(fmt.Sprintf("after round %d", round))
			h.assertChangeSeqContiguous(parent)
			h.assertChangeSeqContiguous(child)
		}

		deadlocksAfter := mysqlDeadlockMetrics(ctx, h.db)
		t.Logf("diagnostics (not assertions): lockConflictRetries moved by %d (publish-path retries only); server-wide lock_deadlocks moved by %d (every victim; -1 means the server does not expose INNODB_METRICS)",
			h.store.lockConflictRetries.Load()-retriesBefore, deadlocksAfter-deadlocksBefore)
	})
}

// mustInnoDBTransactionID fails the test rather than returning a zero id when the transaction holds no row lock yet.
func mustInnoDBTransactionID(ctx context.Context, t *testing.T, tx *sql.Tx) uint64 {
	t.Helper()
	id, tries := innodbTransactionID(ctx, t, tx)
	if id == 0 {
		t.Fatalf("the transaction's InnoDB id read as 0 after %d attempt(s)", tries)
	}
	return id
}
