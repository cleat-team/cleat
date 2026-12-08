package engine

// cleat#4553 (SQL Server, producers, part two). Three tests about what the trigger does NOT write, and one about the exception the design did not expect:
//
//   * TestMSSQLClaimsHeartbeatsAndUnchangedStatesEmitNothing -- a claim of a run that owes no defer phase, a release, both heartbeats, a finalize back to `ready` with the same state and a
//     publish of an identical state each add 0 rows, with the feed ON. The finalize must also return nil: it is the one statement whose trigger writes nothing while the outer UPDATE touched
//     one row, so a trigger leaking into finalize_workflow_status's @@ROWCOUNT would surface here. Known-positives in the same test: a case-only change and a different state each add 1.
//   * TestMSSQLADeferPhaseClaimAndReapEmitUnderTheDesignsRule -- the opposite case. A run that owes a defer phase sits in `terminating`, and terminating <-> running is a status change the
//     design's rule does not exempt, so its claim, reap and release DO emit. Pinned as the MySQL and PostgreSQL tests pin it. It also runs both mssql_defer_phase.go statements (the
//     OUTPUT ... INTO rewrites) with the trigger installed, as the per-tenant app login.
//   * TestMSSQLTheTriggerEmitsNothingWhileTheSwitchIsOff -- with `enabled = 0` every producer path leaves the epoch unchanged and all three feed tables empty.
//
// Mutants (migration-SQL edits, working tree only): drop the {ready, running} exemption -> the claims test reds (a claim emits) AND the defer test stays green; widen it to include
// `terminating` -> the defer test reds (its claim emits 0); replace the BIN2 comparison with a plain `<>` -> the claims test reds on the case-only known-positive; delete the
// `IF @enabled ... RETURN` -> the switch-off test reds. Separately, revert one OUTPUT ... INTO in engine/mssql_defer_phase.go to a bare OUTPUT -> the defer test reds with Msg 334.

import (
	"context"
	"testing"
	"time"
)

func TestMSSQLClaimsHeartbeatsAndUnchangedStatesEmitNothing(t *testing.T) {
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, "t3")
	A := rig.tenantA
	obs := rig.observe(A)
	store := rig.storeFor(A)
	ctx := context.Background()
	rig.deployDef(A, "feed-claims")
	rig.startRun(A, "cq-run", "feed-claims")
	wf := rig.claim(A, "cq-run", "w-claims")
	// enable() truncates the feed tables, so every delta below is measured from zero.
	rig.enable()
	if n := rig.countAll(obs, "workflow_changes"); n != 0 {
		t.Fatalf("PRECONDITION FAILED: the enable left %d row(s)", n)
	}
	if rig.runStatus(obs, "cq-run") != "running" {
		t.Fatalf("PRECONDITION FAILED: the observer does not see cq-run running")
	}

	rig.expectDelta(obs, "a release (running -> ready)", "cq-run", 0, func() error {
		return store.ReleaseWorkflow(ctx, "cq-run", "w-claims", wf.Generation, time.Now())
	})
	var wf2 *WorkflowInstance
	rig.expectDelta(obs, "a claim (ready -> running) of a run that owes no defer phase", "cq-run", 0, func() error {
		wf2 = rig.claim(A, "cq-run", "w-claims")
		return nil
	})
	if wf2.Status != "running" {
		t.Fatalf("the claim returned status %q, want running", wf2.Status)
	}
	rig.expectDelta(obs, "Heartbeat", "cq-run", 0, func() error {
		ok, err := store.Heartbeat(ctx, "cq-run", "w-claims", wf2.Generation)
		if err == nil && !ok {
			t.Fatalf("Heartbeat reported the lease lost")
		}
		return err
	})
	rig.expectDelta(obs, "HeartbeatBatchFenced", "cq-run", 0, func() error {
		lost, err := store.HeartbeatBatchFenced(ctx, "w-claims", []GenerationKey{{WorkflowID: "cq-run", Generation: wf2.Generation}})
		if err == nil && len(lost) != 0 {
			t.Fatalf("the batched heartbeat reported %v lost", lost)
		}
		return err
	})
	// running -> ready with the state unchanged: the outer UPDATE touches one row, the trigger writes none, and the caller must still see success.
	rig.expectDelta(obs, "a finalize to ready with the same state", "cq-run", 0, func() error {
		return store.FinalizeWorkflowSegment(ctx, "cq-run", "w-claims", wf2.Generation, nil, "ready", "", "", "", map[string]string{}, time.Now())
	})
	if s := rig.runStatus(obs, "cq-run"); s != "ready" {
		t.Fatalf("after the finalize to ready the run is %q, want ready", s)
	}
	wf3 := rig.claim(A, "cq-run", "w-claims")

	// Known-positives, same run, same observer: a changed state emits, an identical one does not, a case-only change emits (BIN2).
	rig.expectDelta(obs, "a different state (known-positive)", "cq-run", 1, func() error {
		return store.PublishQueryState(ctx, "cq-run", "w-claims", wf3.Generation, map[string]string{"k": "abc"})
	})
	rig.expectDelta(obs, "a publish of an identical state", "cq-run", 0, func() error {
		return store.PublishQueryState(ctx, "cq-run", "w-claims", wf3.Generation, map[string]string{"k": "abc"})
	})
	rig.expectDelta(obs, "a publish that differs only in letter case (known-positive, BIN2)", "cq-run", 1, func() error {
		return store.PublishQueryState(ctx, "cq-run", "w-claims", wf3.Generation, map[string]string{"k": "ABC"})
	})
}

func TestMSSQLADeferPhaseClaimAndReapEmitUnderTheDesignsRule(t *testing.T) {
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, "t4")
	A := rig.tenantA
	obs := rig.observe(A)
	store := rig.storeFor(A)
	ctx := context.Background()
	rig.deployDef(A, "feed-defer")
	rig.startRun(A, "defer-run", "feed-defer")
	wf := rig.claim(A, "defer-run", "w-defer")
	gen := wf.Generation
	rig.enable()

	step := func(what string, wantStatus string, fn func() error) {
		t.Helper()
		r := rig.expectDelta(obs, what, "defer-run", 1, fn)
		if r.Status.String != wantStatus {
			t.Errorf("%s: the new row's status is %q, want %q", what, r.Status.String, wantStatus)
		}
	}
	step("MarkFailureForDeferPhase (running -> terminating)", "terminating", func() error {
		return store.MarkFailureForDeferPhase(ctx, "defer-run", "w-defer", gen, DeferPhaseFailure{Status: "failed", ErrorMsg: "boom", ErrorCode: "ERR", ErrorOp: "op"}, nil)
	})
	step("the claim of a terminating run (terminating -> running)", "running", func() error {
		w, err := claimSpecific(t, ctx, store, "defer-run", "w-defer")
		if err == nil {
			gen = w.Generation
		}
		return err
	})
	if _, err := obs.ExecContext(ctx, `UPDATE dbo.workflow_instances SET heartbeat_at = DATEADD(hour, -1, SYSDATETIMEOFFSET()) WHERE id = @p1`, "defer-run"); err != nil {
		t.Fatalf("age the heartbeat: %v", err)
	}
	step("ReapStaleInstances (running -> terminating)", "terminating", func() error {
		n, err := store.ReapStaleInstances(ctx, time.Minute, 100)
		if err == nil && n < 1 {
			t.Fatalf("PRECONDITION FAILED: the reap reclaimed %d run(s)", n)
		}
		return err
	})
	step("a second claim (terminating -> running)", "running", func() error {
		w, err := claimSpecific(t, ctx, store, "defer-run", "w-defer")
		if err == nil {
			gen = w.Generation
		}
		return err
	})
	step("ReleaseWorkflow (running -> terminating)", "terminating", func() error {
		return store.ReleaseWorkflow(ctx, "defer-run", "w-defer", gen, time.Now().Add(-time.Minute))
	})

	// The two OUTPUT ... INTO statements in mssql_defer_phase.go, run as the app login with the trigger installed and the feed on. Each ends a run's defer phase, so each emits one row.
	rig.startRun(A, "defer-fin", "feed-defer")
	wfFin := rig.claim(A, "defer-fin", "w-defer")
	if err := store.MarkFailureForDeferPhase(ctx, "defer-fin", "w-defer", wfFin.Generation, DeferPhaseFailure{Status: "failed", ErrorMsg: "boom", ErrorCode: "ERR", ErrorOp: "op"}, nil); err != nil {
		t.Fatalf("mark defer-fin: %v", err)
	}
	wfFin = rig.claim(A, "defer-fin", "w-defer")
	r := rig.expectDelta(obs, "FinalizeDeferPhase (running -> the pending terminal status)", "defer-fin", 1, func() error {
		return store.FinalizeDeferPhase(ctx, "defer-fin", "w-defer", wfFin.Generation, nil)
	})
	if r.Status.String != "failed" {
		t.Errorf("FinalizeDeferPhase: the new row's status is %q, want failed", r.Status.String)
	}

	rig.startRun(A, "defer-exp", "feed-defer")
	wfExp := rig.claim(A, "defer-exp", "w-defer")
	if err := store.MarkFailureForDeferPhase(ctx, "defer-exp", "w-defer", wfExp.Generation, DeferPhaseFailure{Status: "failed", ErrorMsg: "boom", ErrorCode: "ERR", ErrorOp: "op"}, nil); err != nil {
		t.Fatalf("mark defer-exp: %v", err)
	}
	if _, err := obs.ExecContext(ctx, `UPDATE dbo.workflow_instances SET defer_phase_deadline = DATEADD(hour, -1, SYSUTCDATETIME()) WHERE id = @p1`, "defer-exp"); err != nil {
		t.Fatalf("age the defer-phase deadline: %v", err)
	}
	r = rig.expectDelta(obs, "ExpireDeferPhases (terminating -> the pending terminal status)", "defer-exp", 1, func() error {
		n, err := store.ExpireDeferPhases(ctx)
		if err == nil && n < 1 {
			t.Fatalf("PRECONDITION FAILED: ExpireDeferPhases expired %d run(s)", n)
		}
		return err
	})
	if r.Status.String != "failed" {
		t.Errorf("ExpireDeferPhases: the new row's status is %q, want failed", r.Status.String)
	}
}

func TestMSSQLTheTriggerEmitsNothingWhileTheSwitchIsOff(t *testing.T) {
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, "t5")
	A := rig.tenantA
	obs := rig.observe(A)
	store := rig.storeFor(A)
	ctx := context.Background()
	if rig.countAll(obs, "workflow_changes") != 0 || mssqlFeedEnabled(t, rig.admin) {
		t.Fatalf("PRECONDITION FAILED: the switch is on or the feed is not empty on a fresh schema")
	}
	epoch := mssqlFeedEpoch(t, rig.admin)
	rig.deployDef(A, "feed-off")

	for _, id := range []string{"off-publish", "off-finalize", "off-complete", "off-fail", "off-delete"} {
		rig.startRun(A, id, "feed-off")
	}
	wf := rig.claim(A, "off-publish", "w-off")
	if err := store.PublishQueryState(ctx, "off-publish", "w-off", wf.Generation, map[string]string{"p": "1"}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	wf = rig.claim(A, "off-finalize", "w-off")
	if err := store.FinalizeWorkflowSegment(ctx, "off-finalize", "w-off", wf.Generation, nil, "done", `{}`, "", "", map[string]string{"f": "1"}, time.Time{}); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	wf = rig.claim(A, "off-complete", "w-off")
	if err := store.AdminForceComplete(ctx, "off-complete", wf.Generation, `{}`, "operator"); err != nil {
		t.Fatalf("force-complete: %v", err)
	}
	wf = rig.claim(A, "off-fail", "w-off")
	if err := store.AdminForceFail(ctx, "off-fail", wf.Generation, "x", "E", "operator"); err != nil {
		t.Fatalf("force-fail: %v", err)
	}
	wf = rig.claim(A, "off-delete", "w-off")
	if err := store.FinalizeWorkflowSegment(ctx, "off-delete", "w-off", wf.Generation, nil, "done", `{}`, "", "", map[string]string{}, time.Time{}); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	if _, err := obs.ExecContext(ctx, `UPDATE dbo.workflow_instances SET completed_at = DATEADD(day, -2, SYSUTCDATETIME()) WHERE id = @p1`, "off-delete"); err != nil {
		t.Fatalf("backdate: %v", err)
	}
	if n, err := store.DeleteCompletedWorkflows(ctx, time.Now().Add(-24*time.Hour)); err != nil || n < 1 {
		t.Fatalf("PRECONDITION FAILED: the sweep deleted %d run(s), err %v", n, err)
	}
	// The observer reads the runs it expects: the four survivors are visible, so a zero below is not blindness.
	for _, id := range []string{"off-publish", "off-finalize", "off-complete", "off-fail"} {
		rig.runStatus(obs, id)
	}
	if got := mssqlFeedEpoch(t, rig.admin); got != epoch {
		t.Fatalf("the epoch moved from %s to %s while the switch was off", epoch, got)
	}
	for _, tbl := range []string{"workflow_changes", "workflow_change_heads"} {
		if n := rig.countAll(obs, tbl); n != 0 {
			t.Errorf("%s holds %d row(s) after every producer path ran with the switch off, want 0", tbl, n)
		}
	}
	// Known-positive on the same observer: once enabled, one create is one row.
	rig.enable()
	rig.expectDelta(obs, "a create after enable (known-positive)", "off-on", 1, func() error { rig.startRun(A, "off-on", "feed-off"); return nil })
}
