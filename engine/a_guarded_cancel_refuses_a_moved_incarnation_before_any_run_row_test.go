package engine_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#3552 S5e-3, the store half of the incarnation compare. A guarded cancel that names an incarnation other than the one the tenant row holds is ErrIncarnationMoved, and the run
// is exactly what it was: status, pending_terminal_status, generation, assigned_to and the cancellation flag, read back as the owner before and after. The same call naming the row's
// own incarnation acts, which is the control that the refusal is the compare and not a store that refuses everything.
//
// Both forms, on PostgreSQL and SQL Server as the runtime role (guardedFixture.login verifies it is neither the owner nor elevated). The incarnation read is the row's, never 1: a
// fixture whose tenant happened to hold 1 would pass a hard-coded one.
func TestAGuardedCancelRefusesAMovedIncarnationBeforeAnyRunRow(t *testing.T) {
	for _, d := range tenantLockDialects {
		d := d
		t.Run(d.name, func(t *testing.T) {
			requireGuardedDialect(t, d)
			f := newGuardedFixture(t, d)
			ctx := context.Background()
			store := f.runtimeStore(f.tenant)
			inc := f.guardIncarnation()
			for _, form := range guardedForms {
				form := form
				t.Run(form.name, func(t *testing.T) {
					id := f.seed(f.tenant, runningOwingDefers)
					before, _ := f.read(f.tenant, id)
					for _, wrong := range []int64{inc + 1, inc - 1, 0, -inc} {
						if _, err := form.do(ctx, store, id, wrong); !errors.Is(err, engine.ErrIncarnationMoved) {
							t.Fatalf("the guarded %s cancel naming incarnation %d, against a row holding %d = %v, want ErrIncarnationMoved", form.name, wrong, inc, err)
						}
						if after, _ := f.read(f.tenant, id); after != before {
							t.Fatalf("the run changed on a refused cancel naming %d:\n before: %s\n after:  %s", wrong, before, after)
						}
					}
					rec, err := form.do(ctx, store, id, inc)
					if err != nil {
						t.Fatalf("CONTROL: the guarded %s cancel naming the row's own incarnation %d = %v", form.name, inc, err)
					}
					if rec.SettledRun != id {
						t.Errorf("CONTROL: receipt %+v, want it to name %s", rec, id)
					}
					if after, _ := f.read(f.tenant, id); after == before {
						t.Errorf("CONTROL: the cancel naming the row's incarnation changed nothing, so the refusals above prove nothing")
					}
				})
			}
		})
	}
}

// "Before any run row is touched", measured with a held lock rather than read from the code. Another transaction holds the RUN's row lock (the one a cancel takes right after the
// tenant's); a guarded cancel that names the wrong incarnation must answer ErrIncarnationMoved WHILE that lock is still held. A cancel that took the run row first, and the tenant
// lock after, would wait on the holder, and a drop (which locks the tenant row and then run rows) could deadlock with it. The hold is released only after the answer, or after the bound,
// which is a hang guard and decides no assertion beyond "it did not come back".
func TestAGuardedCancelRefusesAMovedIncarnationWhileTheRunRowIsHeld(t *testing.T) {
	for _, d := range tenantLockDialects {
		d := d
		t.Run(d.name, func(t *testing.T) {
			requireGuardedDialect(t, d)
			f := newGuardedFixture(t, d)
			ctx := context.Background()
			store := f.runtimeStore(f.tenant)
			inc := f.guardIncarnation()
			for _, form := range guardedForms {
				form := form
				t.Run(form.name, func(t *testing.T) {
					id := f.seed(f.tenant, runningOwingDefers)
					before, _ := f.read(f.tenant, id)

					c, done := f.conn(f.tenant)
					defer done()
					tx, err := c.BeginTx(ctx, nil)
					must(t, err)
					defer tx.Rollback()
					lock := `SELECT id FROM workflow_leases WHERE id = $1 AND tenant_id = $2 FOR UPDATE`
					if d.dialect == testutil.DialectMSSQL {
						lock = `SELECT id FROM workflow_instances WITH (UPDLOCK, ROWLOCK) WHERE id = @p1 AND tenant_id = @p2`
					}
					var held string
					if err := tx.QueryRowContext(ctx, lock, id, f.tenant).Scan(&held); err != nil || held != id {
						t.Fatalf("UNMEASURED: the holder could not lock the run row: %q, %v", held, err)
					}

					answered := make(chan error, 1)
					go func() {
						_, err := form.do(ctx, store, id, inc+1)
						answered <- err
					}()
					select {
					case err := <-answered:
						if !errors.Is(err, engine.ErrIncarnationMoved) {
							t.Fatalf("the guarded %s cancel naming the wrong incarnation = %v, want ErrIncarnationMoved", form.name, err)
						}
					case <-time.After(20 * time.Second):
						must(t, tx.Rollback())
						<-answered
						t.Fatalf("the guarded %s cancel naming the wrong incarnation did not answer while the run row was held: it took the run row before the tenant's", form.name)
					}
					must(t, tx.Rollback())
					if after, _ := f.read(f.tenant, id); after != before {
						t.Errorf("the run changed:\n before: %s\n after:  %s", before, after)
					}
				})
			}
		})
	}
}
