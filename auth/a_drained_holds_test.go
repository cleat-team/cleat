package auth_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/plugin"
)

// cleat#3552 S5c-2b, the cases that need two parties at once: a hook holds one inside its transaction while
// another starts, and the SERVER says the second is waiting on a lock (pg_stat_activity, or
// sys.dm_exec_requests) before the first is released. No assertion depends on how long anything took: what is
// asserted is the order of the outcomes, and "observed waiting" is the server's own view.
//
// WHAT EACH HOLD STANDS FOR, and what is emulated. The engine has no hook inside cancel-guarded, so (i) builds
// its held transaction from the same two statements the cancel runs (the tenant row's lock, then a write to
// the run) rather than pausing the cancel itself; (i2) runs the real guarded cancel against the real held
// suspend. S5d (d) holds a raw resume UPDATE, the statement the store writes, uncommitted: the store's own
// resume is one autocommit statement on PostgreSQL and has no point after the UPDATE to pause at.
//
// SQL Server runs under BOTH settings of READ_COMMITTED_SNAPSHOT (the arms `mssql` and `mssql-rcsi`). With it OFF a
// plain read blocks behind an uncommitted writer and then reads the new row, so a store that compared the fence
// BEFORE taking its lock would still see the new fence there and answer fence_moved: S5d (d) cannot tell that
// mistake from the lock on that arm. With it ON a plain read returns the last committed row, which is the stale
// fence, so the same mistake commits a 200. Measured as cleat#3552's `compare before lock` mutant, 2026-12-27.
func TestDrainedHolds(t *testing.T) {
	arms := []struct {
		name    string
		dialect plugin.Dialect
		rcsi    bool
	}{
		{"postgres", plugin.DialectPostgres, false},
		{"mssql", plugin.DialectMSSQL, false},
		{"mssql-rcsi", plugin.DialectMSSQL, true},
	}
	for _, arm := range arms {
		t.Run(arm.name, func(t *testing.T) {
			f := newDrainedDBWithSnapshot(t, arm.dialect, arm.rcsi)
			ctx := t.Context()

			assertFlag := func(t *testing.T, id uuid.UUID, want bool) {
				t.Helper()
				if got, exists := f.suspended(t, id); !exists || got != want {
					t.Fatalf("tenant %s: exists=%v suspended=%v, want suspended=%v", id, exists, got, want)
				}
			}

			t.Run("h: the clock is read after the lock", func(t *testing.T) {
				for _, route := range []string{"suspend-drained", "drop-drained"} {
					t.Run(route, func(t *testing.T) {
						id := uuid.New()
						var h auth.DropPlanHeader
						if route == "drop-drained" {
							h = f.suspendedTenant(t, id)
						} else {
							h = f.liveTenant(t, id)
						}
						// not_after is one second ahead of the DATABASE's clock at the start. The hook holds the
						// transaction, with the lock taken, until a second connection reads the database clock past it;
						// the request is then expired by the clock the store reads AFTER the lock, though it was
						// current when it started.
						notAfter := f.dbClock(t).Add(time.Second)
						s := f.hooked(t)
						auth.SetDrainedHooks(s, func() {
							deadline := time.Now().Add(30 * time.Second)
							for f.dbClock(t).Before(notAfter) && time.Now().Before(deadline) {
								time.Sleep(50 * time.Millisecond)
							}
						}, nil)
						var err error
						if route == "drop-drained" {
							_, err = f.dropDrained(ctx, s, id, "", notAfter, i64(h.DrainFence), h.Incarnation)
						} else {
							_, err = f.suspendDrained(ctx, s, id, "", notAfter, i64(h.DrainFence), h.Incarnation)
						}
						f.assertTenant(t, id, 1, 0)
						assertFlag(t, id, route == "drop-drained")
						if !errors.Is(err, auth.ErrRequestExpired) {
							t.Fatalf("a request whose not_after passed while it waited on the lock = %v, want ErrRequestExpired", err)
						}
					})
				}
			})

			t.Run("i: a held guarded cancel makes suspend-drained wait", func(t *testing.T) {
				id := uuid.New()
				h := f.liveTenant(t, id)
				run := f.seedRun(t, id)
				f.settleRun(t, id, run) // the tenant has a run and no unsettled one: suspend-drained would succeed
				// The cancel's own statements, uncommitted: the tenant row's lock, then a write that makes the
				// run unsettled again (a pre-emptive cancel leaves it `terminating`).
				conn := f.ownerConn(t, id)
				tx, err := conn.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback() })
				lock := `SELECT suspended FROM admin.tenants WHERE tenant_id = $1 FOR UPDATE`
				if f.dialect == plugin.DialectMSSQL {
					lock = `SELECT suspended FROM admin.tenants WITH (UPDLOCK, ROWLOCK) WHERE tenant_id = @p1`
				}
				var s bool
				if err := tx.QueryRowContext(ctx, lock, id.String()).Scan(&s); err != nil {
					t.Fatal(err)
				}
				f.setRunStatus(t, tx, id, run, "terminating")

				done := make(chan drainedResult, 1)
				go func() {
					fence, err := f.suspendDrained(ctx, f.store, id, "", future(), i64(h.DrainFence), h.Incarnation)
					done <- drainedResult{fence: fence, err: err}
				}()
				f.waitBlocked(t, "suspend-drained behind the held cancel")
				select {
				case r := <-done:
					t.Fatalf("suspend-drained returned %v while the cancel held the tenant row", r.err)
				default:
				}
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
				r := within(t, done, "suspend-drained")
				var refused *auth.DropRefusedError
				assertFlag(t, id, false)
				if !errors.As(r.err, &refused) || refused.Reason != auth.DropRefusedUnsettledRuns || refused.Unsettled != 1 {
					t.Fatalf("after the cancel committed suspend-drained = %v, want unsettled_runs with a count of 1", r.err)
				}
			})

			t.Run("i2: a run started after the count is refused its cancel", func(t *testing.T) {
				id := uuid.New()
				h := f.liveTenant(t, id)
				g := newGate()
				s := f.hooked(t)
				auth.SetDrainedHooks(s, nil, g.hook()) // after the zero count and the write, before the commit
				done := make(chan drainedResult, 1)
				go func() {
					fence, err := f.suspendDrained(ctx, s, id, "", future(), i64(h.DrainFence), h.Incarnation)
					done <- drainedResult{fence: fence, err: err}
				}()
				g.waitReached(t)
				t.Cleanup(g.open)
				// A run inserted in the window: after the count, before the commit.
				run := f.seedRun(t, id)
				cancel := make(chan error, 1)
				go func() {
					_, err := f.engineStore(id).RequestCancellationGuardedReceipt(ctx, run, "i2", h.Incarnation)
					cancel <- err
				}()
				f.waitBlocked(t, "the guarded cancel of the new run")
				select {
				case err := <-cancel:
					t.Fatalf("the guarded cancel returned %v before the suspend committed", err)
				default:
				}
				g.open()
				if r := within(t, done, "suspend-drained"); r.err != nil {
					t.Fatalf("suspend-drained = %v", r.err)
				}
				if err := within(t, cancel, "the guarded cancel"); !errors.Is(err, engine.ErrTenantSuspended) {
					t.Fatalf("the guarded cancel after the suspend committed = %v, want ErrTenantSuspended", err)
				}
				assertFlag(t, id, true)
				if status, cancelled := f.runState(t, id, run); status != "ready" || cancelled {
					t.Fatalf("the run R reads back as status=%q cancellation_requested=%v, want it unchanged", status, cancelled)
				}
			})

			t.Run("k: the back-out's commit point", func(t *testing.T) {
				// A drop held after its lock makes a plain resume wait, and then the tenant is gone.
				id := uuid.New()
				h := f.suspendedTenant(t, id)
				g := newGate()
				s := f.hooked(t)
				auth.SetDrainedHooks(s, g.hook(), nil)
				drop := make(chan drainedResult, 1)
				go func() {
					res, err := f.dropDrained(ctx, s, id, "", future(), i64(h.DrainFence), h.Incarnation)
					drop <- drainedResult{drop: res, err: err}
				}()
				g.waitReached(t)
				t.Cleanup(g.open)
				resume := make(chan error, 1)
				go func() { resume <- f.store.SetTenantSuspended(ctx, id, false) }()
				f.waitBlocked(t, "resume behind the held drop")
				g.open()
				if r := within(t, drop, "drop-drained"); r.err != nil {
					t.Fatalf("drop-drained = %v", r.err)
				}
				if err := within(t, resume, "resume"); !errors.Is(err, auth.ErrTenantNotFound) {
					t.Fatalf("a resume that waited behind a drop = %v, want ErrTenantNotFound", err)
				}
				f.assertTenant(t, id, 0, 1)

				// A resume committed first makes the drop refuse not_suspended: the drop carries the fence the
				// resume moved the tenant to, so the refusal is the suspended check and not the fence compare.
				id2 := uuid.New()
				h2 := f.suspendedTenant(t, id2)
				held := f.holdResume(t, id2)
				if held.Fence == h2.DrainFence {
					t.Fatalf("UNMEASURED: the held resume did not move the fence")
				}
				dropped := make(chan drainedResult, 1)
				go func() {
					res, err := f.dropDrained(ctx, f.store, id2, "", future(), i64(held.Fence), h2.Incarnation)
					dropped <- drainedResult{drop: res, err: err}
				}()
				f.waitBlocked(t, "drop-drained behind the held resume")
				held.commit(t)
				r := within(t, dropped, "drop-drained")
				var refused *auth.DropRefusedError
				if !errors.As(r.err, &refused) || refused.Reason != auth.DropRefusedNotSuspended {
					t.Fatalf("a drop that waited behind a resume = %v, want not_suspended", r.err)
				}
				f.assertTenant(t, id2, 1, 0)
			})

			t.Run("k2: resume-drained and a drop order on the row lock", func(t *testing.T) {
				// resume-drained held after its lock: a plain drop waits, then finds the tenant resumed.
				id := uuid.New()
				h := f.suspendedTenant(t, id)
				g := newGate()
				s := f.hooked(t)
				auth.SetDrainedHooks(s, g.hook(), nil)
				resume := make(chan drainedResult, 1)
				go func() {
					fence, err := s.ResumeDrained(ctx, id, h.Incarnation)
					resume <- drainedResult{fence: fence, err: err}
				}()
				g.waitReached(t)
				t.Cleanup(g.open)
				plain := make(chan drainedResult, 1)
				go func() {
					res, err := f.store.DropTenant(ctx, auth.DropRequest{TenantID: id, Schema: "public", DroppedBy: "checked-fixture"})
					plain <- drainedResult{drop: res, err: err}
				}()
				f.waitBlocked(t, "a drop behind the held resume-drained")
				g.open()
				if r := within(t, resume, "resume-drained"); r.err != nil {
					t.Fatalf("resume-drained = %v", r.err)
				}
				var refused *auth.DropRefusedError
				if r := within(t, plain, "the drop"); !errors.As(r.err, &refused) || refused.Reason != auth.DropRefusedNotSuspended {
					t.Fatalf("a drop that waited behind resume-drained = %v, want not_suspended", r.err)
				}
				f.assertTenant(t, id, 1, 0)

				// A drop-drained that carried the OLD fence meets the resume's new one instead.
				id2 := uuid.New()
				h2 := f.suspendedTenant(t, id2)
				g2 := newGate()
				s2 := f.hooked(t)
				auth.SetDrainedHooks(s2, g2.hook(), nil)
				resume2 := make(chan drainedResult, 1)
				go func() {
					fence, err := s2.ResumeDrained(ctx, id2, h2.Incarnation)
					resume2 <- drainedResult{fence: fence, err: err}
				}()
				g2.waitReached(t)
				t.Cleanup(g2.open)
				stale := make(chan drainedResult, 1)
				go func() {
					res, err := f.dropDrained(ctx, f.store, id2, "", future(), i64(h2.DrainFence), h2.Incarnation)
					stale <- drainedResult{drop: res, err: err}
				}()
				f.waitBlocked(t, "drop-drained behind the held resume-drained")
				g2.open()
				within(t, resume2, "resume-drained")
				if r := within(t, stale, "drop-drained"); !errors.Is(r.err, auth.ErrFenceMoved) {
					t.Fatalf("drop-drained with the old fence behind resume-drained = %v, want fence_moved", r.err)
				}
				f.assertTenant(t, id2, 1, 0)

				// A drop held after its lock makes resume-drained wait, and then the tenant is gone.
				id3 := uuid.New()
				h3 := f.suspendedTenant(t, id3)
				g3 := newGate()
				s3 := f.hooked(t)
				auth.SetDrainedHooks(s3, g3.hook(), nil)
				drop := make(chan drainedResult, 1)
				go func() {
					res, err := f.dropDrained(ctx, s3, id3, "", future(), i64(h3.DrainFence), h3.Incarnation)
					drop <- drainedResult{drop: res, err: err}
				}()
				g3.waitReached(t)
				t.Cleanup(g3.open)
				back := make(chan drainedResult, 1)
				go func() {
					fence, err := f.store.ResumeDrained(ctx, id3, h3.Incarnation)
					back <- drainedResult{fence: fence, err: err}
				}()
				f.waitBlocked(t, "resume-drained behind the held drop")
				g3.open()
				if r := within(t, drop, "drop-drained"); r.err != nil {
					t.Fatalf("drop-drained = %v", r.err)
				}
				if r := within(t, back, "resume-drained"); !errors.Is(r.err, auth.ErrTenantNotFound) {
					t.Fatalf("resume-drained that waited behind a drop = %v, want ErrTenantNotFound", r.err)
				}
				f.assertTenant(t, id3, 0, 1)
			})

			t.Run("S5d (d): a held resume makes a suspend-drained with the old fence wait", func(t *testing.T) {
				id := uuid.New()
				h := f.suspendedTenant(t, id)
				held := f.holdResume(t, id)
				done := make(chan drainedResult, 1)
				go func() {
					fence, err := f.suspendDrained(ctx, f.store, id, "", future(), i64(h.DrainFence), h.Incarnation)
					done <- drainedResult{fence: fence, err: err}
				}()
				f.waitBlocked(t, "suspend-drained carrying the old fence")
				select {
				case r := <-done:
					t.Fatalf("suspend-drained returned %v while a resume held the row", r.err)
				default:
				}
				held.commit(t)
				if r := within(t, done, "suspend-drained"); !errors.Is(r.err, auth.ErrFenceMoved) {
					t.Fatalf("suspend-drained with the fence from before the resume = %v, want fence_moved", r.err)
				}
				assertFlag(t, id, false)
			})
		})
	}
}
