package engine

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// cleat#4553, slice 1b. What the triggers must NOT write: a claim, a heartbeat, a release and a reap of a run that owes no defer phase, and a state write that stores what was already
// stored (plaintext, and sealed with a digest). And the one place the design's "a claim emits nothing" is not true, built as the design's rule says (D9 of the plan).

type headState struct {
	seq      int64
	lastXact sql.NullString
}

func readHead(t *testing.T, db *sql.DB, runID string) headState {
	t.Helper()
	var h headState
	err := db.QueryRow(`SELECT change_seq, last_xact::text FROM workflow_change_heads WHERE run_id = $1`, runID).Scan(&h.seq, &h.lastXact)
	if err != nil {
		t.Fatalf("reading the head row of %s: %v", runID, err)
	}
	return h
}

func ageHeartbeat(t *testing.T, db *sql.DB, runID string) {
	t.Helper()
	// Sets no status, so it does not fire the status trigger (TestAStatusTriggerFiresOnlyForAnUpdateThatSetsStatus measures that).
	if _, err := db.Exec(`UPDATE workflow_leases SET heartbeat_at = now() - interval '1 hour' WHERE id = $1`, runID); err != nil {
		t.Fatalf("aging the heartbeat: %v", err)
	}
}

func TestClaimsHeartbeatsAndUnchangedStatesEmitNothing(t *testing.T) {
	for _, sealed := range []bool{false, true} {
		sealed := sealed
		name := "plaintext"
		if sealed {
			name = "sealed"
		}
		t.Run(name, func(t *testing.T) {
			store, db, schema := newFeedStore(t, "cleat_feed_nothing_"+name, sealed)
			enableFeed(t, db, schema)
			ctx := context.Background()
			stateS := map[string]string{"k": "S"}

			t.Run("claim, heartbeat, batch heartbeat, release and reap of a run that owes no defer phase", func(t *testing.T) {
				id := newIntentWorkflow(t, ctx, store, "nothing-"+name)
				created := feedCount(t, db, id)
				head := readHead(t, db, id)
				wf, err := claimSpecific(t, ctx, store, id, "w-feed")
				if err != nil {
					t.Fatal(err)
				}
				if ok, err := store.Heartbeat(ctx, id, "w-feed", wf.Generation); err != nil || !ok {
					t.Fatalf("Heartbeat: ok=%v err=%v", ok, err)
				}
				if _, err := store.HeartbeatBatchFenced(ctx, "w-feed", []GenerationKey{{WorkflowID: id, Generation: wf.Generation}}); err != nil {
					t.Fatalf("HeartbeatBatchFenced: %v", err)
				}
				if err := store.ReleaseWorkflow(ctx, id, "w-feed", wf.Generation, time.Now().Add(-time.Minute)); err != nil {
					t.Fatalf("ReleaseWorkflow: %v", err)
				}
				if _, err = claimSpecific(t, ctx, store, id, "w-feed"); err != nil {
					t.Fatal(err)
				}
				ageHeartbeat(t, db, id)
				if n, err := store.ReapStaleInstances(ctx, time.Minute, 100); err != nil || n < 1 {
					t.Fatalf("ReapStaleInstances reclaimed %d (err %v), want at least 1 (the precondition of this step)", n, err)
				}
				if got := feedCount(t, db, id); got != created {
					t.Errorf("claim, heartbeat, batch heartbeat, release, reclaim and reap added %d feed row(s), want 0", got-created)
				}
				if h := readHead(t, db, id); h != head {
					t.Errorf("the head row moved (%+v -> %+v); a non-emitting write must leave it alone", head, h)
				}
			})

			t.Run("an unchanged state emits nothing", func(t *testing.T) {
				r := newClaimedRun(t, ctx, store, "unchanged-"+name)
				publish := func() int {
					return stepRows(t, db, r.ID, "publish", func() error { return store.PublishQueryState(ctx, r.ID, "w-feed", r.Gen, stateS) })
				}
				if n := publish(); n != 1 {
					t.Fatalf("PRECONDITION FAILED: the first publish added %d row(s), want 1", n)
				}
				if n := publish(); n != 0 {
					t.Errorf("publishing the same state again added %d row(s), want 0 (%s)", n, name)
				}
				n := stepRows(t, db, r.ID, "finalize ready with the same state", func() error {
					return store.FinalizeWorkflowSegment(ctx, r.ID, "w-feed", r.Gen, nil, "ready", "", "", "", stateS, time.Now().Add(time.Hour))
				})
				if n != 0 {
					t.Errorf("finalize-ready with the state last published added %d row(s), want 0 (%s)", n, name)
				}
			})
		})
	}
}

// TestADeferPhaseClaimAndReapEmitUnderTheDesignsRule pins the design's rule (section 5, row (b), "entering or leaving terminating emits"), which contradicts "claims emit nothing" for a
// run that owes a defer phase: the claim selects status IN ('ready', 'terminating') and the reap and the release write CASE WHEN pending_terminal_status IS NOT NULL THEN 'terminating'
// (READ, engine/store_lifecycle.go). Built as the task directs, and reported as a finding in the PR. If a maintainer adopts the proposed exemption (a move between ready, running and
// terminating while pending_terminal_status is unchanged), these counts become 0 and this test flips; it should.
func TestADeferPhaseClaimAndReapEmitUnderTheDesignsRule(t *testing.T) {
	store, db, schema := newFeedStore(t, "cleat_feed_defer_rule", false)
	enableFeed(t, db, schema)
	ctx := context.Background()
	r := newClaimedRun(t, ctx, store, "defer-rule")

	step := func(what string, want int, wantStatus string, fn func() error) {
		t.Helper()
		n := stepRows(t, db, r.ID, what, fn)
		if n != want {
			t.Errorf("%s added %d row(s), want %d", what, n, want)
		}
		if want > 0 {
			if row := lastRow(t, db, r.ID); row.Status.String != wantStatus {
				t.Errorf("%s: the last row's status is %q, want %q", what, row.Status.String, wantStatus)
			}
		}
	}
	step("MarkFailureForDeferPhase (entering terminating)", 1, "terminating", func() error {
		return store.MarkFailureForDeferPhase(ctx, r.ID, "w-feed", r.Gen, DeferPhaseFailure{Status: "failed", ErrorMsg: "boom", ErrorCode: "ERR", ErrorOp: "op"}, nil)
	})
	var gen int64
	step("the claim of a terminating run (terminating -> running)", 1, "running", func() error {
		wf, err := claimSpecific(t, ctx, store, r.ID, "w-feed")
		if err == nil {
			gen = wf.Generation
		}
		return err
	})
	ageHeartbeat(t, db, r.ID)
	step("ReapStaleInstances (running -> terminating)", 1, "terminating", func() error {
		n, err := store.ReapStaleInstances(ctx, time.Minute, 100)
		if err == nil && n < 1 {
			t.Fatalf("PRECONDITION FAILED: the reap reclaimed %d runs", n)
		}
		return err
	})
	step("a second claim", 1, "running", func() error {
		wf, err := claimSpecific(t, ctx, store, r.ID, "w-feed")
		if err == nil {
			gen = wf.Generation
		}
		return err
	})
	step("ReleaseWorkflow (running -> terminating)", 1, "terminating", func() error {
		return store.ReleaseWorkflow(ctx, r.ID, "w-feed", gen, time.Now().Add(-time.Minute))
	})
}
