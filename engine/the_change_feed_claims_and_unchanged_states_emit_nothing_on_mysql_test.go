package engine

// cleat#4553 (MySQL). Claims, releases, heartbeats and an UNCHANGED published state write no feed row, and the claims still work with the triggers installed.
//
// The feed is enabled AFTER the fixtures: change_feed_enable() clears the three tenant tables, so every operation below is measured as a delta from zero
// and "emits nothing" is not vacuous.
//
// The unchanged-state arm is driven with RAW SQL, deliberately. PublishQueryState takes a map, marshals it canonically, and MySQL's json column
// canonicalises again, so two calls with the same map are byte-identical before the trigger compares them -- that arm would test the version bump, not
// the <=> semantics. The raw statement writes the same document with different key order and whitespace, which is what a semantic comparison is for.
//
// Mutants (each one run of this test):
//   * delete the `AND NOT (OLD.status IN ('ready','running') AND ...)` clause --> the claim arm reds with a row it must not have;
//   * delete the `OR NOT (OLD.query_state <=> NEW.query_state)` clause --> the changed-state arm reds with no row where one is required.

import (
	"testing"
	"time"
)

func TestTheChangeFeedClaimsAndUnchangedStatesEmitNothingOnMySQL(t *testing.T) {
	h := newFeedHarness(t, 0)
	h.deployFeedDef("feed-claims", 1)
	h.startRun("cq-run", "feed-claims", 1)
	wf, err := claimSpecific(t, h.ctx, h.store, "cq-run", "w-claims")
	if err != nil {
		t.Fatalf("first claim: %v", err)
	}

	h.enable()
	if h.count() != 0 {
		t.Fatalf("the enable left %d row(s) in workflow_changes; the deltas below would not be measured from zero", h.count())
	}

	// ready -> running (a claim after a release): exempt.
	if err := h.store.ReleaseWorkflow(h.ctx, "cq-run", "w-claims", wf.Generation, time.Now()); err != nil {
		t.Fatalf("ReleaseWorkflow: %v", err)
	}
	if n := h.count(); n != 0 {
		t.Fatalf("a release (running -> ready) emitted %d row(s), want 0", n)
	}
	wf2, err := claimSpecific(t, h.ctx, h.store, "cq-run", "w-claims")
	if err != nil {
		t.Fatalf("second claim: %v", err)
	}
	if wf2.Status != "running" {
		t.Fatalf("the claim returned status %q, want running -- the trigger must not break the claim path", wf2.Status)
	}
	if n := h.count(); n != 0 {
		t.Fatalf("a claim (ready -> running) emitted %d row(s), want 0", n)
	}

	// Both heartbeat statements.
	ok, err := h.store.Heartbeat(h.ctx, "cq-run", "w-claims", wf2.Generation)
	if err != nil || !ok {
		t.Fatalf("Heartbeat: ok=%v err=%v", ok, err)
	}
	if n := h.count(); n != 0 {
		t.Fatalf("a heartbeat emitted %d row(s), want 0", n)
	}
	lost, err := h.store.HeartbeatBatchFenced(h.ctx, "w-claims", []GenerationKey{{WorkflowID: "cq-run", Generation: wf2.Generation}})
	if err != nil {
		t.Fatalf("HeartbeatBatchFenced: %v", err)
	}
	if len(lost) != 0 {
		t.Fatalf("the batched heartbeat reported %v lost, want none", lost)
	}
	if n := h.count(); n != 0 {
		t.Fatalf("a batched heartbeat emitted %d row(s), want 0", n)
	}

	// An UNCHANGED state written by the store: the version bump is zero, so nothing changes and nothing is emitted. This arm exercises the version bump.
	if err := h.store.PublishQueryState(h.ctx, "cq-run", "w-claims", wf2.Generation, map[string]string{"a": "1", "b": "2"}); err != nil {
		t.Fatalf("PublishQueryState (first): %v", err)
	}
	if n := h.count(); n != 1 {
		t.Fatalf("a CHANGED publish emitted %d row(s), want 1", n)
	}
	if err := h.store.PublishQueryState(h.ctx, "cq-run", "w-claims", wf2.Generation, map[string]string{"a": "1", "b": "2"}); err != nil {
		t.Fatalf("PublishQueryState (same map): %v", err)
	}
	if n := h.count(); n != 1 {
		t.Fatalf("a publish of the SAME map emitted %d more row(s), want 0", n-1)
	}

	// The same document, different key order and whitespace, through raw SQL: semantically equal, so no emission.
	h.mustExec("rewrite the state without changing it",
		`UPDATE workflow_instances SET query_state = CAST('{ "b" : "2", "a" : "1" }' AS JSON) WHERE id = ?`, "cq-run")
	if n := h.count(); n != 1 {
		t.Fatalf("a whitespace/key-order rewrite of the same JSON emitted %d row(s), want 0", n-1)
	}

	// A genuinely different document emits exactly one.
	h.mustExec("change the state",
		`UPDATE workflow_instances SET query_state = CAST('{"a":"1","b":"3"}' AS JSON) WHERE id = ?`, "cq-run")
	if n := h.count(); n != 2 {
		t.Fatalf("a genuinely changed state left %d row(s), want 2 (the first publish plus this one)", n)
	}
	rows := h.rowsFor("cq-run")
	if rows[1].Kind != "changed" || !feedJSONEqual(rows[1].State.String, h.runState("cq-run")) {
		t.Errorf("the emitted row is (%s, %s), want changed with the run's new state", rows[1].Kind, rows[1].State.String)
	}

	// A status change that is NOT the exempt pair emits: a running run that fails.
	h.mustExec("fail the run", `UPDATE workflow_instances SET status = 'failed' WHERE id = ?`, "cq-run")
	if n := h.count(); n != 3 {
		t.Fatalf("a running -> failed status change left %d row(s), want 3: every status change except ready<->running emits", n)
	}

	h.assertContiguousRun("after the claim/heartbeat arms")
	h.assertChangeSeqContiguous("cq-run")
}
