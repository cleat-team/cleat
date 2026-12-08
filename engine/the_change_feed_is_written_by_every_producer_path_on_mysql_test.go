package engine

// cleat#4553 (MySQL). The row triggers write one feed row per transaction that changes a run, on every producer path: create, publish, finalize, admin
// force-complete, admin force-fail, parent-close terminate, and retention delete.
//
// The feed is enabled BEFORE the fixtures exist, so each create emits; every subtest then measures the delta its own operation adds to its own run.
//
// Mutants (each a migration-SQL edit, applied to the working tree only, run with -run naming only this test):
//   * remove `DROP TRIGGER IF EXISTS change_feed_created` + its CREATE --> the create subtest reds;
//   * remove the change_feed_deleted trigger --> the retention-delete subtest reds. That is the one proving AFTER DELETE is installed at all: a
//     table-level delete leaves no other trace.

import (
	"encoding/json"
	"testing"
	"time"
)

// feedJSONEqual compares two JSON documents semantically, so key order and whitespace do not matter.
func feedJSONEqual(a, b string) bool {
	var av, bv any
	if json.Unmarshal([]byte(a), &av) != nil || json.Unmarshal([]byte(b), &bv) != nil {
		return false
	}
	ab, _ := json.Marshal(av)
	bb, _ := json.Marshal(bv)
	return string(ab) == string(bb)
}

// runState reads the run's own query_state column, normalised by the server to text.
func (h *feedHarness) runState(runID string) string {
	h.t.Helper()
	var state string
	if err := h.db.QueryRowContext(h.ctx, `SELECT COALESCE(CAST(query_state AS CHAR), 'null') FROM workflow_instances WHERE id = ?`, runID).Scan(&state); err != nil {
		h.t.Fatalf("read the state of %s: %v", runID, err)
	}
	return state
}

// runStatus reads the run's own status column.
func (h *feedHarness) runStatus(runID string) string {
	h.t.Helper()
	var status string
	if err := h.db.QueryRowContext(h.ctx, `SELECT status FROM workflow_instances WHERE id = ?`, runID).Scan(&status); err != nil {
		h.t.Fatalf("read the status of %s: %v", runID, err)
	}
	return status
}

// expectOne asserts exactly one feed row for runID, of the given kind, whose status and state match the run's own row.
func (h *feedHarness) expectOne(what, runID, kind string) mysqlFeedRow {
	h.t.Helper()
	rows := h.rowsFor(runID)
	if len(rows) != 1 {
		h.t.Fatalf("%s: %s has %d feed row(s), want exactly 1: %+v", what, runID, len(rows), rows)
	}
	r := rows[0]
	if r.Kind != kind {
		h.t.Fatalf("%s: the row for %s is kind %q, want %q", what, runID, r.Kind, kind)
	}
	if r.DefName != "feed-producer" {
		h.t.Errorf("%s: def_name is %q, want feed-producer", what, r.DefName)
	}
	if r.ChangeSeq != 1 {
		h.t.Errorf("%s: change_seq is %d, want 1 (first emission for this run)", what, r.ChangeSeq)
	}
	if kind != "deleted" {
		if !feedJSONEqual(r.State.String, h.runState(runID)) {
			h.t.Errorf("%s: the feed row's state does not equal the run's own state", what)
		}
		if r.Status.String != h.runStatus(runID) {
			h.t.Errorf("%s: the feed row's status is %q, the run's is %q", what, r.Status.String, h.runStatus(runID))
		}
	}
	return r
}

func TestTheChangeFeedIsWrittenByEveryProducerPathOnMySQL(t *testing.T) {
	h := newFeedHarness(t, 0)
	h.deployFeedDef("feed-producer", 1)
	h.enable()

	t.Run("create", func(t *testing.T) {
		h.startRun("pp-create", "feed-producer", 1)
		r := h.expectOne("create", "pp-create", "created")
		if r.Status.String != "ready" {
			t.Errorf("a created row's status is %q, want ready", r.Status.String)
		}
	})

	t.Run("publish", func(t *testing.T) {
		h.startRun("pp-publish", "feed-producer", 1)
		wf, err := claimSpecific(t, h.ctx, h.store, "pp-publish", "w-feed")
		if err != nil {
			t.Fatalf("claim: %v", err)
		}
		if err := h.store.PublishQueryState(h.ctx, "pp-publish", "w-feed", wf.Generation, map[string]string{"p": "1"}); err != nil {
			t.Fatalf("PublishQueryState: %v", err)
		}
		rows := h.rowsFor("pp-publish")
		// One created row and one changed row, in that order, change_seq 1 then 2.
		if len(rows) != 2 || rows[0].Kind != "created" || rows[1].Kind != "changed" || rows[1].ChangeSeq != 2 {
			t.Fatalf("publish left %d row(s) (%+v), want created then changed with change_seq 2", len(rows), rows)
		}
		if !feedJSONEqual(rows[1].State.String, h.runState("pp-publish")) {
			t.Error("the publish row's state does not equal the run's state")
		}
		h.assertChangeSeqContiguous("pp-publish")
	})

	t.Run("finalize", func(t *testing.T) {
		h.startRun("pp-finalize", "feed-producer", 1)
		wf, err := claimSpecific(t, h.ctx, h.store, "pp-finalize", "w-feed")
		if err != nil {
			t.Fatalf("claim: %v", err)
		}
		if err := h.store.FinalizeWorkflowSegment(h.ctx, "pp-finalize", "w-feed", wf.Generation, nil,
			"done", `{"ok":true}`, "", "", map[string]string{"f": "1"}, time.Time{}); err != nil {
			t.Fatalf("FinalizeWorkflowSegment: %v", err)
		}
		rows := h.rowsFor("pp-finalize")
		if len(rows) != 2 || rows[1].Kind != "changed" || rows[1].Status.String != "done" {
			t.Fatalf("finalize left %d row(s) (%+v), want a changed row with status done", len(rows), rows)
		}
		if !feedJSONEqual(rows[1].State.String, h.runState("pp-finalize")) {
			t.Error("the finalize row's state does not equal the run's state")
		}
	})

	t.Run("admin force-complete", func(t *testing.T) {
		h.startRun("pp-admin-complete", "feed-producer", 1)
		wf, err := claimSpecific(t, h.ctx, h.store, "pp-admin-complete", "w-feed")
		if err != nil {
			t.Fatalf("claim: %v", err)
		}
		if err := h.store.AdminForceComplete(h.ctx, "pp-admin-complete", wf.Generation, `{"forced":true}`, "operator"); err != nil {
			t.Fatalf("AdminForceComplete: %v", err)
		}
		rows := h.rowsFor("pp-admin-complete")
		if len(rows) != 2 || rows[1].Kind != "changed" {
			t.Fatalf("force-complete left %d row(s) (%+v), want one changed row", len(rows), rows)
		}
		if rows[1].Status.String != h.runStatus("pp-admin-complete") {
			t.Errorf("the feed row's status is %q, the run's is %q", rows[1].Status.String, h.runStatus("pp-admin-complete"))
		}
	})

	t.Run("admin force-fail", func(t *testing.T) {
		h.startRun("pp-admin-fail", "feed-producer", 1)
		wf, err := claimSpecific(t, h.ctx, h.store, "pp-admin-fail", "w-feed")
		if err != nil {
			t.Fatalf("claim: %v", err)
		}
		if err := h.store.AdminForceFail(h.ctx, "pp-admin-fail", wf.Generation, "forced failure", "E_TEST", "operator"); err != nil {
			t.Fatalf("AdminForceFail: %v", err)
		}
		rows := h.rowsFor("pp-admin-fail")
		if len(rows) != 2 || rows[1].Kind != "changed" {
			t.Fatalf("force-fail left %d row(s) (%+v), want one changed row", len(rows), rows)
		}
		if rows[1].Status.String != "failed" {
			t.Errorf("the force-fail row's status is %q, want failed", rows[1].Status.String)
		}
	})

	t.Run("parent-close terminate", func(t *testing.T) {
		h.startRun("pp-parent", "feed-producer", 1)
		var children []string
		for i := 0; i < 2; i++ {
			child, err := h.store.StartChildWorkflow(h.ctx, "pp-parent", "feed-producer", `{}`, 1, ParentClosePolicyTerminate, 0)
			if err != nil {
				t.Fatalf("StartChildWorkflow %d: %v", i, err)
			}
			children = append(children, child)
		}
		if err := h.store.TerminateWorkflow(h.ctx, "pp-parent", "terminated by the producer-path test"); err != nil {
			t.Fatalf("TerminateWorkflow: %v", err)
		}
		// ONE transaction closes the parent and both children, and the trigger emits per ROW, so there are three rows: the parent's own terminate and
		// one per child. "Exactly one row" is per run whose row changed -- not per transaction.
		for _, child := range children {
			rows := h.rowsFor(child)
			if len(rows) != 2 || rows[1].Kind != "changed" {
				t.Fatalf("child %s has %d row(s) (%+v), want created then changed", child, len(rows), rows)
			}
			if rows[1].Status.String != h.runStatus(child) {
				t.Errorf("the child's feed status is %q, the run's is %q", rows[1].Status.String, h.runStatus(child))
			}
		}
		if rows := h.rowsFor("pp-parent"); len(rows) != 2 {
			t.Errorf("the parent has %d row(s), want created then changed", len(rows))
		}
	})

	t.Run("retention delete", func(t *testing.T) {
		h.startRun("pp-delete", "feed-producer", 1)
		wf, err := claimSpecific(t, h.ctx, h.store, "pp-delete", "w-feed")
		if err != nil {
			t.Fatalf("claim: %v", err)
		}
		if err := h.store.FinalizeWorkflowSegment(h.ctx, "pp-delete", "w-feed", wf.Generation, nil,
			"done", `{}`, "", "", map[string]string{}, time.Time{}); err != nil {
			t.Fatalf("FinalizeWorkflowSegment: %v", err)
		}
		// Backdate so the retention sweep takes it.
		h.mustExec("backdate the completed run", `UPDATE workflow_instances SET completed_at = NOW(6) - INTERVAL 2 DAY WHERE id = ?`, "pp-delete")
		if _, err := h.store.DeleteCompletedWorkflows(h.ctx, time.Now().Add(-24*time.Hour)); err != nil {
			t.Fatalf("DeleteCompletedWorkflows: %v", err)
		}
		var survivors int
		if err := h.db.QueryRowContext(h.ctx, `SELECT COUNT(*) FROM workflow_instances WHERE id = ?`, "pp-delete").Scan(&survivors); err != nil || survivors != 0 {
			t.Fatalf("the run survives the retention sweep (count %d, err %v)", survivors, err)
		}
		rows := h.rowsFor("pp-delete")
		if len(rows) != 3 || rows[2].Kind != "deleted" {
			t.Fatalf("retention delete left %d row(s) (%+v), want created, changed, then deleted", len(rows), rows)
		}
		if rows[2].Status.Valid || rows[2].State.Valid {
			t.Errorf("a tombstone carries status %v and state %v, want both NULL", rows[2].Status, rows[2].State)
		}
		if rows[2].StateVersion != 0 {
			// The finalize above published an empty state, so query_state_version stayed 0. The tombstone copies it from OLD.
			t.Logf("tombstone state_version = %d", rows[2].StateVersion)
		}
	})

	h.assertContiguousRun("after every producer path")
}
