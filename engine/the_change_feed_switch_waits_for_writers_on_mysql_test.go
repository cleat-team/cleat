package engine

// cleat#4553 (MySQL). The lock order: an emitting writer takes a SHARED lock on the switch row and then the counter's exclusive lock; the enabler takes
// only the switch row's exclusive lock. Two arms:
//
//  1. the mixed configuration, CONSTRUCTED: with the switch OFF, a writer's emitting write holds the switch's shared lock until it commits, and an enable
//     issued after it is observed WAITING on it (waitForMySQLLockWaitOn, with the writer as the blocker), then completes and changes the epoch;
//  2. many concurrent emitting writers plus an enable: no 1213 escapes, the enable completes, and the epoch changes.
//
// Arm 1 is the one that distinguishes "the enable waited" from "the enable ran immediately and the epoch changed anyway". It runs FIRST, while the switch
// is still off -- disabling first would work too, but then the epoch assertion would have two causes.
//
// Mutant for arm 1: move the capture procedure's `SELECT ... FOR SHARE` AFTER the `IF v_enabled = 1` test. The feed-off writer then takes no switch lock,
// the enable does not wait, and the wait guard fails with its own message.
//
// Mutant for arm 2, the S->X upgrade on ONE row, and there is a construction that does NOT falsify it. Adding `UPDATE change_feed_switch SET enabled = enabled`
// directly to change_feed_capture makes MySQL take an EXCLUSIVE lock at the `SELECT ... FOR SHARE` itself (MEASURED 2026-12-05: `performance_schema.data_locks`
// shows X,REC_NOT_GAP held by that transaction throughout a widened `DO SLEEP`; a routine that reads and writes the same table pre-acquires the write lock).
// Writers then serialise on the switch row, never co-hold S, and the test stays green however wide the window -- that mutant measures the pre-acquisition, not
// the S->X upgrade, and is NOT a falsification.
//
// The fair construction keeps the read shared and asks for X from a SEPARATE routine: add `DO SLEEP(0.05); CALL change_feed_touch_switch();` after the FOR SHARE
// in change_feed_capture, with `change_feed_touch_switch()` = `UPDATE change_feed_switch SET enabled = enabled WHERE id = 1`. Two writers then co-hold S, both
// ask for X, InnoDB resolves it as 1213, and this test reds at `an emitting writer lost a lock conflict` (MEASURED 2026-12-05, 3 of 3 runs; the enable is
// sometimes the victim instead and the `the enable failed while writers were running` guard fires).

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestTheChangeFeedSwitchWaitsForWritersOnMySQL(t *testing.T) {
	h := newFeedHarness(t, 0)
	h.deployFeedDef("feed-switch-wait", 1)
	ctx := context.Background()

	// ------------------------------------------------------------------
	// Arm 1: the mixed configuration, with the switch OFF.
	// ------------------------------------------------------------------
	h.startRun("sw-writer", "feed-switch-wait", 1)
	// The write below must CHANGE the state, or the trigger legitimately emits nothing and takes no lock. Establish a known pre-write value first.
	h.mustExec("set the run's starting state",
		`UPDATE workflow_instances SET query_state = CAST('{"mixed":"0"}' AS JSON) WHERE id = ?`, "sw-writer")
	epochBefore := h.epoch()

	wtx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin the writer's transaction: %v", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = wtx.Rollback()
		}
	}()
	if _, err := wtx.ExecContext(ctx,
		`UPDATE workflow_instances SET query_state = CAST('{"mixed":"1"}' AS JSON) WHERE id = ?`, "sw-writer"); err != nil {
		t.Fatalf("the writer's emitting UPDATE: %v", err)
	}
	writerTrx, tries := innodbTransactionID(ctx, t, wtx)
	t.Logf("writer InnoDB transaction %d (read after %d read(s))", writerTrx, tries)

	enablerCtx, cancelEnabler := context.WithCancel(ctx)
	defer cancelEnabler()
	ec, err := h.db.Conn(enablerCtx)
	if err != nil {
		t.Fatalf("open the enabler's connection: %v", err)
	}
	defer ec.Close()
	enabler := make(chan error, 1)
	go func() {
		_, err := ec.ExecContext(enablerCtx, "CALL change_feed_enable()")
		enabler <- err
	}()

	_, waited := waitForMySQLLockWaitOn(ctx, h.db, writerTrx, 20*time.Second)
	if !waited {
		// Release everything before failing: cancel the blocked CALL and roll the writer back, so no transaction or connection is left open.
		cancelEnabler()
		_ = wtx.Rollback()
		t.Fatalf("the enable never waited on the writer: either the write was not emitting or the lock order is wrong -- this is a failure of the test's " +
			"construction, not a pass")
	}
	if got := h.epoch(); got != epochBefore {
		t.Fatalf("the epoch changed while the enable was still waiting: %q -> %q", epochBefore, got)
	}

	if err := wtx.Commit(); err != nil {
		t.Fatalf("commit the writer: %v", err)
	}
	committed = true
	select {
	case err := <-enabler:
		if err != nil {
			t.Fatalf("the enable failed after the writer committed: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the enable did not finish within 30s after the writer committed: it was waiting on the writer's shared lock on change_feed_switch")
	}
	if !h.enabled() {
		t.Fatal("the feed is still off after an enable that waited for and outlived the writer")
	}
	if got := h.epoch(); got == epochBefore {
		t.Fatal("the enable completed but the epoch did not change")
	}
	if n := h.count(); n != 0 {
		t.Fatalf("the feed-off writer emitted %d row(s), want 0: the switch was off when it wrote", n)
	}

	// Positive control: the SAME statement with a DIFFERENT value, now that the feed is on, must emit exactly one row. Re-writing {"mixed":"1"} would be an
	// unchanged state and the trigger would correctly emit nothing, turning the control into an empty green.
	h.mustExec("the feed-on control write",
		`UPDATE workflow_instances SET query_state = CAST('{"mixed":"2"}' AS JSON) WHERE id = ?`, "sw-writer")
	if n := h.count(); n != 1 {
		t.Fatalf("the feed-on control emitted %d row(s), want exactly 1: the same statement is emitting, so arm 1's silence was the switch and not the write", n)
	}

	// ------------------------------------------------------------------
	// Arm 2: concurrent emitting writers and an enable. No deadlock escapes.
	// ------------------------------------------------------------------
	const (
		writers  = 8
		rounds   = 3
		perWrite = 12
	)
	for round := 0; round < rounds; round++ {
		ids := make([]string, writers)
		for i := range ids {
			ids[i] = fmt.Sprintf("sw-race-%d-%d", round, i)
			h.startRun(ids[i], "feed-switch-wait", 1)
		}
		epochBefore := h.epoch()

		var wg sync.WaitGroup
		errCh := make(chan error, writers)
		start := make(chan struct{})
		for i, id := range ids {
			i, id := i, id
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for n := 0; n < perWrite; n++ {
					value := fmt.Sprintf(`{"w":%d,"n":%d}`, i, n)
					if _, err := h.db.ExecContext(ctx,
						`UPDATE workflow_instances SET query_state = CAST(? AS JSON) WHERE id = ?`, value, id); err != nil {
						errCh <- fmt.Errorf("writer %d on %s: %w", i, id, err)
						return
					}
				}
			}()
		}
		close(start)
		enabled := make(chan error, 1)
		go func() {
			_, err := h.db.ExecContext(ctx, "CALL change_feed_enable()")
			enabled <- err
		}()

		wg.Wait()
		select {
		case err := <-enabled:
			if err != nil {
				t.Fatalf("round %d: the enable failed while writers were running: %v", round, err)
			}
		case <-time.After(60 * time.Second):
			t.Fatalf("round %d: the enable did not finish within 60s with 8 writers: either it is starved or a lock is held", round)
		}
		close(errCh)
		for err := range errCh {
			t.Fatalf("round %d: an emitting writer lost a lock conflict: %v -- the two-table lock order is supposed to prevent this", round, err)
		}
		if got := h.epoch(); got == epochBefore {
			t.Fatalf("round %d: the enable completed but the epoch did not change", round)
		}
	}

	h.assertContiguousRun("after the concurrent writers")
}
