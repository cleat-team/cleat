package engine

// cleat#4553 (MySQL). The one exception to "a claim, a release and a heartbeat emit nothing" (design section 5, row (b)): a run that owes a defer phase is
// in `terminating`, and its claim, reap and release move it between `terminating` and `running`, which is NOT the exempt `ready` <-> `running` pair. Those
// write a row and take the counter's lock. This mirrors PostgreSQL's TestADeferPhaseClaimAndReapEmitUnderTheDesignsRule on MySQL, where
// TestTheChangeFeedClaimsAndUnchangedStatesEmitNothingOnMySQL only ever claims a `ready` run and so cannot see it.
//
// The feed is enabled AFTER the fixture run is claimed: change_feed_enable() clears the three tenant tables, so every step below is measured as a delta from
// zero and "emits nothing" would not be vacuous.
//
// Mutant: change the trigger's exempt pair from ('ready','running') to ('ready','running','terminating'). The FIRST step reds -- `MarkFailureForDeferPhase
// (running -> terminating) added 0 row(s), want 1` -- because running -> terminating is then exempt too, and every later step would as well (MEASURED
// 2026-12-05). That is the point of the test: the design's exception is exactly the two-value pair, not any pair that mentions those statuses.
//
// This is also the ONLY MySQL test that exercises a release writing `terminating`: ReleaseWorkflow writes it iff pending_terminal_status is set
// (engine/mysql_lifecycle.go, the same CASE as ReapStaleInstances), which MarkFailureForDeferPhase sets.

import (
	"testing"
	"time"
)

func TestTheChangeFeedDeferPhaseClaimAndReapEmitOnMySQL(t *testing.T) {
	h := newFeedHarness(t, 0)
	h.deployFeedDef("feed-defer", 1)
	h.startRun("defer-run", "feed-defer", 1)
	wf, err := claimSpecific(t, h.ctx, h.store, "defer-run", "w-defer")
	if err != nil {
		t.Fatalf("PRECONDITION FAILED: claim defer-run: %v", err)
	}
	gen := wf.Generation

	h.enable()
	if n := h.count(); n != 0 {
		t.Fatalf("the enable left %d row(s) in workflow_changes; the deltas below would not be measured from zero", n)
	}

	// step runs fn and checks the rows it added for the run, and the last row's status.
	step := func(what string, want int, wantStatus string, fn func() error) {
		t.Helper()
		before := h.count()
		if err := fn(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if got := h.count() - before; got != want {
			t.Errorf("%s added %d row(s), want %d", what, got, want)
		}
		if want > 0 {
			rows := h.rowsFor("defer-run")
			if len(rows) == 0 {
				t.Fatalf("%s: no row for defer-run after it emitted", what)
			}
			if last := rows[len(rows)-1]; last.Status.String != wantStatus {
				t.Errorf("%s: the last row's status is %q, want %q", what, last.Status.String, wantStatus)
			}
		}
	}

	step("MarkFailureForDeferPhase (running -> terminating)", 1, "terminating", func() error {
		return h.store.MarkFailureForDeferPhase(h.ctx, "defer-run", "w-defer", gen,
			DeferPhaseFailure{Status: "failed", ErrorMsg: "boom", ErrorCode: "ERR", ErrorOp: "op"}, nil)
	})

	step("the claim of a terminating run (terminating -> running)", 1, "running", func() error {
		w, err := claimSpecific(t, h.ctx, h.store, "defer-run", "w-defer")
		if err == nil {
			gen = w.Generation
		}
		return err
	})

	// The reap only sees a `running` run whose heartbeat is stale. Aging it writes no status and no state, so it emits nothing itself.
	h.mustExec("age the heartbeat", `UPDATE workflow_instances SET heartbeat_at = NOW(6) - INTERVAL 1 HOUR WHERE id = ?`, "defer-run")
	step("ReapStaleInstances (running -> terminating)", 1, "terminating", func() error {
		n, err := h.store.ReapStaleInstances(h.ctx, time.Minute, 100)
		if err == nil && n < 1 {
			t.Fatalf("PRECONDITION FAILED: the reap reclaimed %d runs", n)
		}
		return err
	})

	step("a second claim (terminating -> running)", 1, "running", func() error {
		w, err := claimSpecific(t, h.ctx, h.store, "defer-run", "w-defer")
		if err == nil {
			gen = w.Generation
		}
		return err
	})

	step("ReleaseWorkflow (running -> terminating)", 1, "terminating", func() error {
		return h.store.ReleaseWorkflow(h.ctx, "defer-run", "w-defer", gen, time.Now().Add(-time.Minute))
	})

	h.assertContiguousRun("after the defer-phase arms")
	h.assertChangeSeqContiguous("defer-run")
}
