package engine

// cleat#4553 (SQL Server, producers, part two). The trigger in migration 031 writes ONE feed row per statement that changes a run, on every producer path: create, publish, finalize,
// admin force-complete, admin force-fail, parent-close terminate and retention delete. The feed is enabled BEFORE the fixtures exist, so each create emits, and every subtest measures the
// delta its own operation adds to its own run.
//
// Every producer call goes through the store opened on the NON-sa login (the grants on the feed tables are only exercised by a principal that is not the owner); every read goes through
// the tenant-pinned observer, because a context-free read sees no tenant row at all. The observer reads the run's own row first, so a zero below cannot be "the observer is blind".
//
// The force-fail and force-complete subtests drive a run that owes NO defer phase: store_admin.go sends one that owes a defer phase to `terminating`, and that run emits again later.
//
// Mutants (migration-SQL edits on the working tree, run with -run naming only this test): AFTER UPDATE, DELETE (drop INSERT) reds create; AFTER INSERT, DELETE (drop UPDATE) reds publish,
// finalize, force-complete, force-fail and terminate and leaves create and retention green; AFTER INSERT, UPDATE (drop DELETE) reds retention.

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestMSSQLTheChangeFeedIsWrittenByEveryProducerPath(t *testing.T) {
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, "t1")
	A := rig.tenantA
	obs := rig.observe(A)
	store := rig.storeFor(A)
	ctx := context.Background()
	rig.deployDef(A, "feed-producer")
	rig.enable()

	t.Run("create", func(t *testing.T) {
		var r *mssqlFeedFullRow
		rig.t = t
		r = rig.expectDelta(obs, "create", "pp-create", 1, func() error { rig.startRun(A, "pp-create", "feed-producer"); return nil })
		if r.Kind != "created" || r.Status.String != "ready" || r.ChangeSeq != 1 || r.DefName != "feed-producer" || !strings.EqualFold(r.Tenant, A) {
			t.Fatalf("the created row is %+v, want kind created, status ready, change_seq 1, def feed-producer, tenant %s", *r, A)
		}
		if !r.RunCreatedAt.Valid {
			t.Errorf("the created row carries no run_created_at")
		}
	})

	t.Run("publish", func(t *testing.T) {
		rig.t = t
		rig.startRun(A, "pp-publish", "feed-producer")
		wf := rig.claim(A, "pp-publish", "w-feed")
		r := rig.expectDelta(obs, "publish", "pp-publish", 1, func() error {
			return store.PublishQueryState(ctx, "pp-publish", "w-feed", wf.Generation, map[string]string{"p": "1"})
		})
		if r.Kind != "changed" || r.ChangeSeq != 2 || r.Status.String != "running" || !feedJSONEqual(r.State.String, rig.runState(obs, "pp-publish")) {
			t.Fatalf("the publish row is %+v (run state %s), want changed, change_seq 2, running, the run's state", *r, rig.runState(obs, "pp-publish"))
		}
	})

	t.Run("finalize", func(t *testing.T) {
		rig.t = t
		rig.startRun(A, "pp-finalize", "feed-producer")
		wf := rig.claim(A, "pp-finalize", "w-feed")
		r := rig.expectDelta(obs, "finalize to done", "pp-finalize", 1, func() error {
			return store.FinalizeWorkflowSegment(ctx, "pp-finalize", "w-feed", wf.Generation, nil, "done", `{"ok":true}`, "", "", map[string]string{"f": "1"}, time.Time{})
		})
		if r.Kind != "changed" || r.Status.String != "done" || !feedJSONEqual(r.State.String, rig.runState(obs, "pp-finalize")) {
			t.Fatalf("the finalize row is %+v (run state %s), want changed, done, the run's NEW state", *r, rig.runState(obs, "pp-finalize"))
		}
	})

	t.Run("admin force-complete", func(t *testing.T) {
		rig.t = t
		rig.startRun(A, "pp-admin-complete", "feed-producer")
		wf := rig.claim(A, "pp-admin-complete", "w-feed")
		r := rig.expectDelta(obs, "AdminForceComplete", "pp-admin-complete", 1, func() error {
			return store.AdminForceComplete(ctx, "pp-admin-complete", wf.Generation, `{"forced":true}`, "operator")
		})
		if r.Kind != "changed" || r.Status.String != rig.runStatus(obs, "pp-admin-complete") || r.Status.String == "running" {
			t.Fatalf("the force-complete row is %+v, the run is %q", *r, rig.runStatus(obs, "pp-admin-complete"))
		}
	})

	t.Run("admin force-fail", func(t *testing.T) {
		rig.t = t
		rig.startRun(A, "pp-admin-fail", "feed-producer")
		wf := rig.claim(A, "pp-admin-fail", "w-feed")
		r := rig.expectDelta(obs, "AdminForceFail", "pp-admin-fail", 1, func() error {
			return store.AdminForceFail(ctx, "pp-admin-fail", wf.Generation, "forced failure", "E_TEST", "operator")
		})
		if r.Kind != "changed" || r.Status.String != "failed" || rig.runStatus(obs, "pp-admin-fail") != "failed" {
			t.Fatalf("the force-fail row is %+v, the run is %q, want failed", *r, rig.runStatus(obs, "pp-admin-fail"))
		}
	})

	t.Run("parent-close terminate", func(t *testing.T) {
		rig.t = t
		rig.startRun(A, "pp-parent", "feed-producer")
		var kids []string
		for i := 0; i < 2; i++ {
			kid, err := store.StartChildWorkflow(ctx, "pp-parent", "feed-producer", `{}`, 1, ParentClosePolicyTerminate, 0)
			if err != nil {
				t.Fatalf("StartChildWorkflow %d: %v", i, err)
			}
			kids = append(kids, kid)
		}
		before := map[string]int{}
		for _, k := range append([]string{"pp-parent"}, kids...) {
			rig.runStatus(obs, k) // PRECONDITION: the observer sees the run
			before[k] = rig.count(obs, k)
		}
		if err := store.TerminateWorkflow(ctx, "pp-parent", "terminated by the producer-path test"); err != nil {
			t.Fatalf("TerminateWorkflow: %v", err)
		}
		// One transaction closes the parent and both children and the trigger emits per run whose row changed: one row each.
		for _, k := range append([]string{"pp-parent"}, kids...) {
			rows := rig.fullRows(obs, k)
			if got := len(rows) - before[k]; got != 1 {
				t.Fatalf("%s gained %d feed row(s), want exactly 1: %+v", k, got, rows)
			}
			last := rows[len(rows)-1]
			if last.Kind != "changed" || last.Status.String != rig.runStatus(obs, k) {
				t.Errorf("%s: the new row is %+v, the run's status is %q", k, last, rig.runStatus(obs, k))
			}
			rig.assertContiguous(k, rows)
		}
	})

	t.Run("retention delete", func(t *testing.T) {
		rig.t = t
		rig.startRun(A, "pp-delete", "feed-producer")
		wf := rig.claim(A, "pp-delete", "w-feed")
		if err := store.FinalizeWorkflowSegment(ctx, "pp-delete", "w-feed", wf.Generation, nil, "done", `{}`, "", "", map[string]string{}, time.Time{}); err != nil {
			t.Fatalf("finalize: %v", err)
		}
		res, err := obs.ExecContext(ctx, `UPDATE dbo.workflow_instances SET completed_at = DATEADD(day, -2, SYSUTCDATETIME()) WHERE id = @p1`, "pp-delete")
		if err != nil {
			t.Fatalf("backdate: %v", err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			t.Fatalf("PRECONDITION FAILED: the backdate touched %d row(s), want 1", n)
		}
		before := rig.fullRows(obs, "pp-delete")
		last := before[len(before)-1]
		var created time.Time
		var version int64
		if err := obs.QueryRowContext(ctx, `SELECT created_at, query_state_version FROM dbo.workflow_instances WHERE id = @p1`, "pp-delete").Scan(&created, &version); err != nil {
			t.Fatalf("read the run: %v", err)
		}
		n := 0
		r := rig.expectDelta(obs, "retention delete", "pp-delete", 1, func() error {
			var err error
			nn, err := store.DeleteCompletedWorkflows(ctx, time.Now().Add(-24*time.Hour))
			n = int(nn)
			return err
		})
		if n < 1 {
			t.Fatalf("PRECONDITION FAILED: the sweep deleted %d run(s)", n)
		}
		var survivors int
		if err := obs.QueryRowContext(ctx, `SELECT count(*) FROM dbo.workflow_instances WHERE id = @p1`, "pp-delete").Scan(&survivors); err != nil || survivors != 0 {
			t.Fatalf("the run survives the sweep (count %d, err %v)", survivors, err)
		}
		if r.Kind != "deleted" || r.Status.Valid || r.State.Valid || r.DefName != "feed-producer" || r.StateVersion != version || r.ChangeSeq != last.ChangeSeq+1 {
			t.Fatalf("the tombstone is %+v, want deleted, NULL status and state, def feed-producer, state_version %d, change_seq %d", *r, version, last.ChangeSeq+1)
		}
		if !r.RunCreatedAt.Valid || !r.RunCreatedAt.Time.Equal(created) {
			t.Errorf("the tombstone's run_created_at is %v, want the run's created_at %v", r.RunCreatedAt, created)
		}
	})
}
