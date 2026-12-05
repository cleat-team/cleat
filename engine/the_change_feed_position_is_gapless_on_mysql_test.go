package engine

// cleat#4553 (MySQL). The feed's positions are a contiguous run in commit order, with many concurrent emitting writers, and that is true of EVERY
// intermediate state a reader can observe -- not only of the final table.
//
// The counter is not reset by enable or disable, so the predicate is "the rows present are a contiguous run whose top is the counter" (MAX(pos) =
// counter.pos, COUNT(*) = MAX - MIN + 1), never "1..N".
//
// The poller's predicate allows COUNT(*) = 0 explicitly. The feed is enabled after the fixtures, so change_feed_enable() has just cleared
// workflow_changes and the poller's first sample(s) run against an empty table, where MIN/MAX are NULL and the equality is NULL -- neither true nor
// false. The empty set IS a contiguous run (the base case), and stating it here is clearer than an unexplained special case in the assertion.
//
// Mutant: move the capture procedure's read-back (`SELECT pos INTO v_pos ...`) to BEFORE the `UPDATE change_feed_counter SET pos = pos + 1`. Concurrent
// writers then read the same visible pos (a consistent read) and the second insert hits PRIMARY KEY (pos) with error 1062; the writers' errors and the
// contiguity assertion both red.

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestTheChangeFeedPositionIsGaplessOnMySQL(t *testing.T) {
	h := newFeedHarness(t, 0)
	h.deployFeedDef("feed-gapless", 1)
	ctx := context.Background()

	const (
		writers   = 8
		perWriter = 10
	)
	ids := make([]string, writers)
	for i := range ids {
		ids[i] = fmt.Sprintf("gap-run-%d", i)
		h.startRun(ids[i], "feed-gapless", 1)
	}
	// Enable AFTER the fixtures, so the only rows the run counts are the writers'.
	h.enable()

	var wg sync.WaitGroup
	errCh := make(chan error, writers)
	start := make(chan struct{})
	for i, id := range ids {
		i, id := i, id
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for n := 0; n < perWriter; n++ {
				if _, err := h.db.ExecContext(ctx,
					`UPDATE workflow_instances SET query_state = CAST(? AS JSON) WHERE id = ?`,
					fmt.Sprintf(`{"w":%d,"n":%d}`, i, n), id); err != nil {
					errCh <- fmt.Errorf("writer %d on %s at write %d: %w", i, id, n, err)
					return
				}
			}
		}()
	}

	// The poller, started before the writers so it observes the empty base case too.
	stopPoller := make(chan struct{})
	pollErr := make(chan string, 1)
	var pollSamples int
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		for {
			select {
			case <-stopPoller:
				return
			default:
			}
			var cnt int64
			var lo, hi sql.NullInt64
			if err := h.db.QueryRowContext(ctx, `SELECT COUNT(*), MIN(pos), MAX(pos) FROM workflow_changes`).Scan(&cnt, &lo, &hi); err != nil {
				select {
				case pollErr <- fmt.Sprintf("the poller's read failed: %v", err):
				default:
				}
				return
			}
			pollSamples++
			if cnt == 0 {
				continue // the empty set is a contiguous run
			}
			if !lo.Valid || !hi.Valid || hi.Int64-lo.Int64+1 != cnt {
				select {
				case pollErr <- fmt.Sprintf("a poller sample saw %d row(s) spanning %d..%d: a gap or a duplicate was visible mid-run",
					cnt, lo.Int64, hi.Int64):
				default:
				}
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()

	close(start)
	wg.Wait()
	close(stopPoller)
	<-pollDone
	close(errCh)
	for err := range errCh {
		t.Fatalf("an emitting writer failed: %v", err)
	}
	select {
	case msg := <-pollErr:
		t.Fatal(msg)
	default:
	}

	if pollSamples == 0 {
		t.Fatal("the poller took no sample: the mid-run assertion measured nothing")
	}
	if h.count() != writers*perWriter {
		t.Fatalf("workflow_changes holds %d row(s), want %d -- every emitting write must add exactly one", h.count(), writers*perWriter)
	}
	h.assertContiguousRun("after the concurrent writers")
	for _, id := range ids {
		h.assertChangeSeqContiguous(id)
	}
}
