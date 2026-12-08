package engine

// cleat#4553 (SQL Server, producers, part two). A transaction that changes one run more than once emits ONE feed row: the head's token (transaction id, session id, login time) says the
// transaction already emitted, so the second change rewrites that row. This is also the "no double write" proof the task asks for: nothing but the trigger writes the outbox, and one
// transaction's several statements leave one row per run.
//
// Mutant (migration-SQL edit, working tree only): make the head's merge test always 0, so no statement ever coalesces. Subtests (a), (b) and (c) red with two rows where one is expected.
// Subtest (d) -- the same change in two separate transactions gives two rows -- is the known-positive that (a) is not green because emission broke.

import (
	"context"
	"testing"
)

func TestMSSQLOneTransactionThatChangesARunTwiceEmitsOneRow(t *testing.T) {
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, "t2")
	A := rig.tenantA
	obs := rig.observe(A)
	ctx := context.Background()
	rig.deployDef(A, "feed-once")
	rig.enable()

	inTx := func(t *testing.T, what string, stmts ...[]any) {
		t.Helper()
		conn := rig.appConn(A)
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("%s: begin: %v", what, err)
		}
		defer func() { _ = tx.Rollback() }()
		for _, s := range stmts {
			res, err := tx.ExecContext(ctx, s[0].(string), s[1:]...)
			if err != nil {
				t.Fatalf("%s: %v\n%s", what, err, s[0])
			}
			if n, _ := res.RowsAffected(); n != 1 {
				t.Fatalf("%s: a statement touched %d row(s), want 1: %s", what, n, mssqlFeedTrimSQL(s[0].(string)))
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("%s: commit: %v", what, err)
		}
	}
	setStatus := `UPDATE dbo.workflow_instances SET status = N'failed' WHERE id = @p1`
	setState := `UPDATE dbo.workflow_instances SET query_state = @p2 WHERE id = @p1`

	t.Run("a: status then state", func(t *testing.T) {
		rig.t = t
		rig.startRun(A, "tx-a", "feed-once")
		r := rig.expectDelta(obs, "status then state in one transaction", "tx-a", 1, func() error {
			inTx(t, "a", []any{setStatus, "tx-a"}, []any{setState, "tx-a", `{"v":"a"}`})
			return nil
		})
		if r.Kind != "changed" || r.Status.String != "failed" || !feedJSONEqual(r.State.String, `{"v":"a"}`) {
			t.Fatalf("the one row is %+v, want changed with the FINAL status failed and state {\"v\":\"a\"}", *r)
		}
	})

	t.Run("b: create then update", func(t *testing.T) {
		rig.t = t
		var r *mssqlFeedFullRow
		r = rig.expectDelta(obs, "create then update in one transaction", "tx-b", 1, func() error {
			inTx(t, "b",
				[]any{`INSERT INTO dbo.workflow_instances (id, def_name, def_version, tenant_id) VALUES (@p1, N'feed-once', 1, @p2)`, "tx-b", A},
				[]any{setStatus, "tx-b"})
			return nil
		})
		if r.Kind != "created" || r.Status.String != "failed" || r.ChangeSeq != 1 {
			t.Fatalf("the one row is %+v, want kind created (precedence), the latest status failed, change_seq 1", *r)
		}
	})

	t.Run("c: update then delete", func(t *testing.T) {
		rig.t = t
		rig.startRun(A, "tx-c", "feed-once")
		r := rig.expectDelta(obs, "update then delete in one transaction", "tx-c", 1, func() error {
			inTx(t, "c", []any{setState, "tx-c", `{"v":"c"}`}, []any{`DELETE FROM dbo.workflow_instances WHERE id = @p1`, "tx-c"})
			return nil
		})
		if r.Kind != "deleted" || r.Status.Valid || r.State.Valid {
			t.Fatalf("the one row is %+v, want deleted with NULL status and state", *r)
		}
	})

	t.Run("d: two transactions, two rows", func(t *testing.T) {
		rig.t = t
		rig.startRun(A, "tx-d", "feed-once")
		rig.expectDelta(obs, "the same change in two transactions", "tx-d", 2, func() error {
			inTx(t, "d1", []any{setState, "tx-d", `{"v":"d1"}`})
			inTx(t, "d2", []any{setState, "tx-d", `{"v":"d2"}`})
			return nil
		})
	})
}
