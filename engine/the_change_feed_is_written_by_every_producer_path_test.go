package engine

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"
)

// cleat#4553, slice 1b: the triggers of migration 016 write one feed row per transaction that changes a run.
//
// HOW EACH PATH WAS FOUND (READ, 2026-12-01). The PostgreSQL writers of a run's status and state are the statements
//
//	git grep -n -E 'UPDATE workflow_leases[[:space:]]+SET[^;]*status' -- 'engine/*.go' | grep -v _test | grep -v -E 'mysql_|mssql_'    (multi-line statements: each `SET status` hit read by hand)
//	git grep -n 'UPDATE workflow_payloads' -- '*.go' | grep -v _test
//	git grep -n -i -E 'truncate|session_replication_role' -- engine cmd migrations | grep -v _test     (the design's census: the only hits that write a feed table are 014's two TRUNCATEs)
//
// and the paths below drive each of them through the store's own method. Not covered one by one, and why: ExpireDeferPhases is FinalizeDeferPhase's transition applied to many runs
// by one UPDATE (the same triggers, differing in cardinality, which the concurrency test does not drive either); the admin-delete of a single run shares deleteCompletedWorkflowsBatch.

func stateMatches(t *testing.T, store *PostgresStore, row feedRow, want map[string]string) bool {
	t.Helper()
	if !row.State.Valid {
		return false
	}
	raw := []byte(row.State.String)
	if store.encryption != nil && store.encryptSensitivePayloads {
		plain, err := store.encryption.DecryptJSON(tenantForAAD(store.tenantID), raw)
		if err != nil {
			return false
		}
		raw = plain
	}
	var got, exp map[string]string
	if json.Unmarshal(raw, &got) != nil {
		return false
	}
	_ = json.Unmarshal(marshalQueryState(want), &exp)
	return bytes.Equal(marshalQueryState(got), marshalQueryState(exp))
}

func TestEveryProducerPathEmitsOneRowPerTransaction(t *testing.T) {
	for _, sealed := range []bool{false, true} {
		sealed := sealed
		name := "plaintext"
		if sealed {
			name = "sealed"
		}
		t.Run(name, func(t *testing.T) {
			store, db, schema := newFeedStore(t, "cleat_feed_producer_"+name, sealed)
			enableFeed(t, db, schema)
			ctx := context.Background()
			newState := map[string]string{"s": "new-" + name}

			expect := func(t *testing.T, what string, runID string, got int, want int) {
				t.Helper()
				if got != want {
					t.Errorf("%s added %d feed row(s) for %s, want %d", what, got, runID, want)
				}
			}
			expectLast := func(t *testing.T, runID, kind, status string) feedRow {
				t.Helper()
				r := lastRow(t, db, runID)
				if r.Kind != kind || r.Status.String != status {
					t.Errorf("the last row of %s is (%s, %s), want (%s, %s)", runID, r.Kind, r.Status.String, kind, status)
				}
				return r
			}

			t.Run("create", func(t *testing.T) {
				id := newIntentWorkflow(t, ctx, store, "pp-create")
				rows := feedRows(t, db, id)
				if len(rows) != 1 || rows[0].Kind != "created" || rows[0].Status.String != "ready" || rows[0].ChangeSeq != 1 || !rows[0].RunCreatedAt.Valid || rows[0].DefName != "intent-workflow" {
					t.Errorf("create wrote %d row(s), first %+v; want exactly one (created, ready, change_seq 1, run_created_at set, def_name intent-workflow)", len(rows), rows[0])
				}
			})
			t.Run("claim", func(t *testing.T) {
				id := newIntentWorkflow(t, ctx, store, "pp-claim")
				n := stepRows(t, db, id, "claim", func() error { _, err := claimSpecific(t, ctx, store, id, "w-feed"); return err })
				expect(t, "claim", id, n, 0)
			})
			t.Run("PublishQueryState", func(t *testing.T) {
				r := newClaimedRun(t, ctx, store, "pp-pub")
				n := stepRows(t, db, r.ID, "publish", func() error { return store.PublishQueryState(ctx, r.ID, "w-feed", r.Gen, newState) })
				expect(t, "publish", r.ID, n, 1)
				row := expectLast(t, r.ID, "changed", "running")
				if !stateMatches(t, store, row, newState) {
					t.Errorf("the publish row's state does not match the published state (compared, not printed)")
				}
			})
			t.Run("FinalizeWorkflowSegment ready", func(t *testing.T) {
				r := newClaimedRun(t, ctx, store, "pp-fin-ready")
				n := stepRows(t, db, r.ID, "finalize ready", func() error {
					return store.FinalizeWorkflowSegment(ctx, r.ID, "w-feed", r.Gen, nil, "ready", "", "", "", newState, time.Now().Add(time.Hour))
				})
				expect(t, "finalize ready with a new state", r.ID, n, 1)
				row := expectLast(t, r.ID, "changed", "ready")
				if !stateMatches(t, store, row, newState) {
					t.Errorf("the finalize-ready row's state does not match (compared, not printed)")
				}
			})
			t.Run("FinalizeWorkflowSegment done is (done, new state) in ONE row", func(t *testing.T) {
				r := newClaimedRun(t, ctx, store, "pp-fin-done")
				n := stepRows(t, db, r.ID, "finalize done", func() error {
					return store.FinalizeWorkflowSegment(ctx, r.ID, "w-feed", r.Gen, nil, "done", `{}`, "", "", newState, time.Now())
				})
				expect(t, "finalize done", r.ID, n, 1)
				row := expectLast(t, r.ID, "changed", "done")
				if !stateMatches(t, store, row, newState) {
					t.Errorf("the finalize-done row carries the OLD state: the status trigger's row was not rewritten by the state trigger (compared, not printed)")
				}
			})
			t.Run("CompleteWorkflow", func(t *testing.T) {
				r := newClaimedRun(t, ctx, store, "pp-complete")
				n := stepRows(t, db, r.ID, "complete", func() error { return store.CompleteWorkflow(ctx, r.ID, "w-feed", r.Gen, `{}`, newState) })
				expect(t, "CompleteWorkflow", r.ID, n, 1)
				row := expectLast(t, r.ID, "changed", "done")
				if !stateMatches(t, store, row, newState) {
					t.Errorf("the CompleteWorkflow row's state does not match (compared, not printed)")
				}
			})
			t.Run("FailWorkflow", func(t *testing.T) {
				r := newClaimedRun(t, ctx, store, "pp-fail")
				n := stepRows(t, db, r.ID, "fail", func() error { return store.FailWorkflow(ctx, r.ID, "w-feed", r.Gen, "boom", "ERR", "op", newState) })
				expect(t, "FailWorkflow", r.ID, n, 1)
				row := expectLast(t, r.ID, "changed", "failed")
				if !stateMatches(t, store, row, newState) {
					t.Errorf("the FailWorkflow row's state does not match (compared, not printed)")
				}
			})
			t.Run("MoveToDeadLetterQueue", func(t *testing.T) {
				r := newClaimedRun(t, ctx, store, "pp-dlq")
				n := stepRows(t, db, r.ID, "dead letter", func() error {
					return store.MoveToDeadLetterQueue(ctx, r.ID, "w-feed", r.Gen, "boom", "ERR", "op", newState)
				})
				expect(t, "MoveToDeadLetterQueue", r.ID, n, 1)
				expectLast(t, r.ID, "changed", "dead_lettered")
			})
			t.Run("MarkFailureForDeferPhase then FinalizeDeferPhase", func(t *testing.T) {
				r := newClaimedRun(t, ctx, store, "pp-mark")
				n := stepRows(t, db, r.ID, "mark failure", func() error {
					return store.MarkFailureForDeferPhase(ctx, r.ID, "w-feed", r.Gen, DeferPhaseFailure{Status: "failed", ErrorMsg: "boom", ErrorCode: "ERR", ErrorOp: "op", QueryState: newState}, nil)
				})
				expect(t, "MarkFailureForDeferPhase", r.ID, n, 1)
				row := expectLast(t, r.ID, "changed", "terminating")
				if !stateMatches(t, store, row, newState) {
					t.Errorf("the MarkFailureForDeferPhase row's state does not match (compared, not printed)")
				}
				wf, err := claimSpecific(t, ctx, store, r.ID, "w-feed")
				if err != nil {
					t.Fatalf("claiming the terminating run: %v", err)
				}
				// The claim of a terminating run is the D9 finding; TestADeferPhaseClaimAndReapEmitUnderTheDesignsRule pins its count. Here only the finalize is counted.
				n = stepRows(t, db, r.ID, "finalize defer phase", func() error { return store.FinalizeDeferPhase(ctx, r.ID, "w-feed", wf.Generation, nil) })
				expect(t, "FinalizeDeferPhase", r.ID, n, 1)
				expectLast(t, r.ID, "changed", "failed")
			})
			t.Run("ContinueAsNew", func(t *testing.T) {
				r := newClaimedRun(t, ctx, store, "pp-can")
				var newID string
				n := stepRows(t, db, r.ID, "continue as new", func() error {
					var err error
					newID, err = store.ContinueAsNew(ctx, r.ID, "w-feed", r.Gen, "intent-workflow", 1, json.RawMessage(`{}`), nil, `{}`, newState, 0)
					return err
				})
				expect(t, "ContinueAsNew (the old run)", r.ID, n, 1)
				expectLast(t, r.ID, "changed", "done")
				if rows := feedRows(t, db, newID); len(rows) != 1 || rows[0].Kind != "created" {
					t.Errorf("the continued run %s has %d feed row(s), want one 'created'", newID, len(rows))
				}
			})
			t.Run("AdminForceFail", func(t *testing.T) {
				r := newClaimedRun(t, ctx, store, "pp-ff")
				n := stepRows(t, db, r.ID, "force fail", func() error { return store.AdminForceFail(ctx, r.ID, r.Gen, "operator says no", "ADMIN", "tester") })
				expect(t, "AdminForceFail", r.ID, n, 1)
				expectLast(t, r.ID, "changed", "failed")
			})
			t.Run("AdminForceComplete", func(t *testing.T) {
				r := newClaimedRun(t, ctx, store, "pp-fc")
				n := stepRows(t, db, r.ID, "force complete", func() error { return store.AdminForceComplete(ctx, r.ID, r.Gen, `{}`, "tester") })
				expect(t, "AdminForceComplete", r.ID, n, 1)
				expectLast(t, r.ID, "changed", "done")
			})
			t.Run("AdminReReplay", func(t *testing.T) {
				r := newClaimedRun(t, ctx, store, "pp-rr")
				if err := store.FailWorkflow(ctx, r.ID, "w-feed", r.Gen, "boom", "ERR", "op", newState); err != nil {
					t.Fatalf("PRECONDITION FAILED: fail: %v", err)
				}
				gen := currentGeneration(t, db, r.ID)
				n := stepRows(t, db, r.ID, "re-replay", func() error { return store.AdminReReplay(ctx, r.ID, gen, "tester") })
				expect(t, "AdminReReplay", r.ID, n, 1)
				expectLast(t, r.ID, "changed", "ready")
			})
			t.Run("TerminateWorkflow", func(t *testing.T) {
				id := newIntentWorkflow(t, ctx, store, "pp-term")
				n := stepRows(t, db, id, "terminate", func() error { return store.TerminateWorkflow(ctx, id, "because") })
				expect(t, "TerminateWorkflow", id, n, 1)
				expectLast(t, id, "changed", "terminated")
			})
			t.Run("CancelWorkflow", func(t *testing.T) {
				id := newIntentWorkflow(t, ctx, store, "pp-cancel")
				n := stepRows(t, db, id, "cancel", func() error { return store.CancelWorkflow(ctx, id, "because") })
				expect(t, "CancelWorkflow", id, n, 1)
				expectLast(t, id, "changed", "cancelled")
			})
			t.Run("parent-close terminate", func(t *testing.T) {
				parent := newClaimedRun(t, ctx, store, "pp-parent")
				child, err := store.StartChildWorkflow(ctx, parent.ID, "intent-workflow", `{}`, 1, "TERMINATE", 0)
				if err != nil {
					t.Fatalf("PRECONDITION FAILED: start child: %v", err)
				}
				before := feedCount(t, db, child)
				if err := store.FinalizeWorkflowSegment(ctx, parent.ID, "w-feed", parent.Gen, nil, "done", `{}`, "", "", newState, time.Now()); err != nil {
					t.Fatalf("finalize the parent: %v", err)
				}
				expect(t, "the parent's close", child, feedCount(t, db, child)-before, 1)
				expectLast(t, child, "changed", "terminated")
			})
			t.Run("retention delete and DeleteDeadLetteredWorkflows", func(t *testing.T) {
				done := newClaimedRun(t, ctx, store, "pp-ret")
				if err := store.CompleteWorkflow(ctx, done.ID, "w-feed", done.Gen, `{}`, newState); err != nil {
					t.Fatalf("PRECONDITION FAILED: complete: %v", err)
				}
				dead := newClaimedRun(t, ctx, store, "pp-ret-dlq")
				if err := store.MoveToDeadLetterQueue(ctx, dead.ID, "w-feed", dead.Gen, "boom", "ERR", "op", newState); err != nil {
					t.Fatalf("PRECONDITION FAILED: dead letter: %v", err)
				}
				cutoff := time.Now().Add(time.Hour)
				n := stepRows(t, db, done.ID, "retention delete", func() error { _, err := store.DeleteCompletedWorkflows(ctx, cutoff); return err })
				expect(t, "DeleteCompletedWorkflows", done.ID, n, 1)
				row := expectLast(t, done.ID, "deleted", "")
				if row.Status.Valid || row.State.Valid || row.DefName != "intent-workflow" {
					t.Errorf("the tombstone is %+v; want def_name intent-workflow with status and state NULL", row)
				}
				// D6: the cascade order PostgreSQL used. Valid means the lease was still visible when the payload's DELETE trigger ran.
				t.Logf("MEASURED cascade order: the tombstone's run_created_at is valid=%v (true: the lease row was still there when the payload row's delete trigger ran; false: the cascade had removed it)", row.RunCreatedAt.Valid)
				n = stepRows(t, db, dead.ID, "delete dead lettered", func() error { _, err := store.DeleteDeadLetteredWorkflows(ctx, cutoff); return err })
				expect(t, "DeleteDeadLetteredWorkflows", dead.ID, n, 1)
				expectLast(t, dead.ID, "deleted", "")
			})
		})
	}
}

func currentGeneration(t *testing.T, db *sql.DB, runID string) int64 {
	t.Helper()
	var g int64
	if err := db.QueryRow(`SELECT generation FROM workflow_leases WHERE id = $1`, runID).Scan(&g); err != nil {
		t.Fatalf("reading the generation of %s: %v", runID, err)
	}
	return g
}
