package engine_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#3552 S5c-1, the tenant half of the guarded cancel (case f). PostgreSQL and SQL Server only:
// MySQL is single-tenant and declares no suspension (NoTenantSuspensionMarker), so it has no tenant row to
// lock, and its cancel skips both the lock and the read.
//
// WHAT "UNDER THE LOCK" MEANS AND HOW IT IS MEASURED. A suspend and a guarded cancel must be ordered, or a
// cancel that read "not suspended" can still write after the tenant was suspended. The cancel therefore
// takes the same row lock a tenant drop takes (`FOR UPDATE` / `WITH (UPDLOCK, ROWLOCK)` on the tenant's
// admin.tenants row) and reads `suspended` from the locked row. F2 holds that lock from another connection,
// starts a cancel, waits until THE SERVER says the cancel is blocked behind the holder (pg_blocking_pids /
// sys.dm_exec_requests), flips `suspended`, and commits: the cancel must then refuse. The server's own view
// of the block is the evidence; a sleep is not.

var tenantLockDialects = []guardedDialect{guardedPostgres, guardedSQLServer}

// tenantHolder is a second connection holding the tenant's row with the lock clause a drop uses.
type tenantHolder struct {
	f   *guardedFixture
	c   *sql.Conn
	tx  *sql.Tx
	pid int64
}

// holdTenantRow begins a transaction on a dedicated owner connection, locks the tenant row, and records the
// connection's own server process id.
func (f *guardedFixture) holdTenantRow() *tenantHolder {
	t := f.t
	t.Helper()
	ctx := context.Background()
	c, err := f.owner.Conn(ctx)
	must(t, err)
	tx, err := c.BeginTx(ctx, nil)
	must(t, err)
	h := &tenantHolder{f: f, c: c, tx: tx}
	switch f.dialect {
	case testutil.DialectPostgres:
		must(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&h.pid))
		var s bool
		must(t, tx.QueryRowContext(ctx, `SELECT suspended FROM admin.tenants WHERE tenant_id = $1 FOR UPDATE`, f.tenant).Scan(&s))
	default:
		must(t, tx.QueryRowContext(ctx, `SELECT @@SPID`).Scan(&h.pid))
		var s bool
		must(t, tx.QueryRowContext(ctx, `SELECT suspended FROM admin.tenants WITH (UPDLOCK, ROWLOCK) WHERE tenant_id = @p1`, f.tenant).Scan(&s))
	}
	t.Cleanup(func() { h.release(false) })
	return h
}

// blockedBehind reports how many sessions the server says are waiting on this holder.
func (h *tenantHolder) blockedBehind() int {
	var n int
	var err error
	switch h.f.dialect {
	case testutil.DialectPostgres:
		err = h.f.owner.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, h.pid).Scan(&n)
	default:
		err = h.f.owner.QueryRow(`SELECT COUNT(*) FROM sys.dm_exec_requests WHERE blocking_session_id = @p1`, h.pid).Scan(&n)
	}
	must(h.f.t, err)
	return n
}

// release ends the holder's transaction, writing suspended first when asked. It is safe to call twice.
func (h *tenantHolder) release(suspend bool) {
	if h.tx == nil {
		return
	}
	tx, c := h.tx, h.c
	h.tx = nil
	if suspend {
		var err error
		if h.f.dialect == testutil.DialectPostgres {
			_, err = tx.Exec(`UPDATE admin.tenants SET suspended = true WHERE tenant_id = $1`, h.f.tenant)
		} else {
			_, err = tx.Exec(`UPDATE admin.tenants SET suspended = 1 WHERE tenant_id = @p1`, h.f.tenant)
		}
		must(h.f.t, err)
	}
	must(h.f.t, tx.Commit())
	c.Close()
}

func (f *guardedFixture) setSuspended(v bool) {
	f.t.Helper()
	if f.dialect == testutil.DialectPostgres {
		f.exec(f.tenant, `UPDATE admin.tenants SET suspended = $1 WHERE tenant_id = $2`, v, f.tenant)
	} else {
		f.exec(f.tenant, `UPDATE admin.tenants SET suspended = @p1 WHERE tenant_id = @p2`, v, f.tenant)
	}
}

// F1 (case f): a suspended tenant's guarded cancel of a running run that owes defers is refused with
// ErrTenantSuspended by both forms, and status, pending_terminal_status, generation and assigned_to are
// unchanged. Control: with the tenant not suspended the same cancel acts.
func TestAGuardedCancelOfASuspendedTenantsRunIsRefusedAndWritesNothing(t *testing.T) {
	for _, d := range tenantLockDialects {
		d := d
		t.Run(d.name, func(t *testing.T) {
			requireGuardedDialect(t, d)
			f := newGuardedFixture(t, d)
			ctx := context.Background()
			store := f.runtimeStore(f.tenant)
			for _, form := range guardedForms {
				form := form
				t.Run(form.name, func(t *testing.T) {
					f.setSuspended(false)
					control := f.seed(f.tenant, runningOwingDefers)
					before, _ := f.read(f.tenant, control)
					if _, err := form.do(ctx, store, control); err != nil {
						t.Fatalf("CONTROL: the guarded %s cancel with the tenant not suspended = %v", form.name, err)
					}
					if after, _ := f.read(f.tenant, control); after == before {
						t.Fatalf("CONTROL: the cancel changed nothing, so the refusal below proves nothing")
					}

					id := f.seed(f.tenant, runningOwingDefers)
					f.setSuspended(true)
					before, _ = f.read(f.tenant, id)
					_, err := form.do(ctx, store, id)
					if !errors.Is(err, engine.ErrTenantSuspended) {
						t.Fatalf("guarded %s cancel for a suspended tenant = %v, want ErrTenantSuspended", form.name, err)
					}
					if errors.Is(err, engine.ErrAdminStateConflict) || errors.Is(err, engine.ErrDeferPhaseInProgress) {
						t.Errorf("the refusal %v is also read as another refusal", err)
					}
					if after, _ := f.read(f.tenant, id); after != before {
						t.Errorf("the run changed:\n before: %s\n after:  %s", before, after)
					}
					// The unguarded form does not know about suspension: it still acts, which is why the
					// guarded route exists.
					if _, perr := form.plain(ctx, store, id); perr != nil {
						t.Errorf("the unguarded %s cancel for a suspended tenant = %v, want it to act as it always did", form.name, perr)
					}
				})
			}
		})
	}
}

// F2 (case f, the blocked variant): the refusal is read under the tenant row's lock. With the row held by
// another transaction the cancel blocks, which the SERVER reports; the holder suspends the tenant and
// commits, and the cancel then refuses with the run unchanged. F3 is the same hold released without a
// change: the cancel then proceeds.
func TestAGuardedCancelReadsTheSuspendedFlagUnderTheTenantRowLock(t *testing.T) {
	for _, d := range tenantLockDialects {
		d := d
		t.Run(d.name, func(t *testing.T) {
			requireGuardedDialect(t, d)
			for _, form := range guardedForms {
				form := form
				for _, suspend := range []bool{true, false} {
					suspend := suspend
					name := form.name + "/the holder suspends the tenant"
					if !suspend {
						name = form.name + "/the holder changes nothing"
					}
					t.Run(name, func(t *testing.T) {
						f := newGuardedFixture(t, d)
						store := f.runtimeStore(f.tenant)
						id := f.seed(f.tenant, runningOwingDefers)
						before, _ := f.read(f.tenant, id)

						h := f.holdTenantRow()
						type result struct{ err error }
						done := make(chan result, 1)
						go func() {
							_, err := form.do(context.Background(), store, id)
							done <- result{err}
						}()

						// Wait for the server to say the cancel is waiting on the holder. A cancel that
						// returns before that never took the lock.
						limit := 45 * time.Second // UNMEASURED bound; failing it fails the test
						var blocked bool
						deadline := time.Now().Add(limit)
						for time.Now().Before(deadline) {
							select {
							case r := <-done:
								t.Fatalf("the guarded %s cancel returned (%v) while the tenant row was held by another transaction: it did not take the row lock", form.name, r.err)
							default:
							}
							if h.blockedBehind() > 0 {
								blocked = true
								break
							}
							time.Sleep(25 * time.Millisecond)
						}
						if !blocked {
							h.release(false)
							t.Fatalf("the server never reported a session blocked behind the holder within %s", limit)
						}
						select {
						case r := <-done:
							t.Fatalf("the guarded %s cancel returned (%v) while blocked on the tenant row", form.name, r.err)
						default:
						}
						if after, _ := f.read(f.tenant, id); after != before {
							t.Errorf("the run changed while the cancel was blocked:\n before: %s\n after:  %s", before, after)
						}

						h.release(suspend)
						var r result
						select {
						case r = <-done:
						case <-time.After(45 * time.Second):
							t.Fatalf("the cancel did not finish after the holder committed")
						}
						after, _ := f.read(f.tenant, id)
						if suspend {
							if !errors.Is(r.err, engine.ErrTenantSuspended) {
								t.Fatalf("the cancel that waited on a suspend = %v, want ErrTenantSuspended", r.err)
							}
							if after != before {
								t.Errorf("the run changed:\n before: %s\n after:  %s", before, after)
							}
							return
						}
						if r.err != nil {
							t.Fatalf("the cancel that waited on a release that changed nothing = %v, want it to proceed", r.err)
						}
						if after == before {
							t.Errorf("the cancel proceeded and changed nothing: %s", after)
						}
					})
				}
			}
		})
	}
}

// F4 and F5: a tenant with no admin.tenants row is not suspended and has no row to lock, so the cancel
// proceeds; a tombstone with no tenant row (a dropped tenant) counts as suspended, as IsTenantSuspended
// reads it.
func TestAGuardedCancelTreatsAMissingTenantRowAsNotSuspendedAndATombstoneAsSuspended(t *testing.T) {
	for _, d := range tenantLockDialects {
		d := d
		t.Run(d.name, func(t *testing.T) {
			requireGuardedDialect(t, d)
			for _, form := range guardedForms {
				form := form
				t.Run(form.name, func(t *testing.T) {
					f := newGuardedFixture(t, d)
					ctx := context.Background()
					store := f.runtimeStore(f.tenant)
					id := f.seed(f.tenant, runningOwingDefers)

					if d.dialect == testutil.DialectPostgres {
						f.exec(f.tenant, `DELETE FROM admin.tenants WHERE tenant_id = $1`, f.tenant)
					} else {
						f.exec(f.tenant, `DELETE FROM admin.tenants WHERE tenant_id = @p1`, f.tenant)
					}
					if n := f.countTenantRows(); n != 0 {
						t.Fatalf("UNMEASURED: the tenant row did not go (%d left)", n)
					}
					before, _ := f.read(f.tenant, id)
					// F4: no row, no tombstone.
					if _, err := form.do(ctx, store, id); err != nil {
						t.Fatalf("F4: the guarded %s cancel with no tenant row and no tombstone = %v, want it to proceed", form.name, err)
					}
					if after, _ := f.read(f.tenant, id); after == before {
						t.Fatalf("F4: the cancel proceeded and changed nothing")
					}

					// F5: a tombstone with no tenant row.
					id2 := f.seed(f.tenant, runningOwingDefers)
					if d.dialect == testutil.DialectPostgres {
						f.exec(f.tenant, `INSERT INTO admin.tenant_tombstones (dropped_tenant_id, name, org_id, dropped_by) VALUES ($1, 't', $2, 'test')`, f.tenant, engine.DefaultTenantUUID)
					} else {
						f.exec(f.tenant, `INSERT INTO admin.tenant_tombstones (dropped_tenant_id, name, org_id, dropped_by) VALUES (@p1, N't', @p2, N'test')`, f.tenant, engine.DefaultTenantUUID)
					}
					before, _ = f.read(f.tenant, id2)
					if _, err := form.do(ctx, store, id2); !errors.Is(err, engine.ErrTenantSuspended) {
						t.Fatalf("F5: the guarded %s cancel of a dropped tenant's run = %v, want ErrTenantSuspended", form.name, err)
					}
					if after, _ := f.read(f.tenant, id2); after != before {
						t.Errorf("F5: the run changed:\n before: %s\n after:  %s", before, after)
					}
				})
			}
		})
	}
}

func (f *guardedFixture) countTenantRows() int {
	f.t.Helper()
	var n int
	var err error
	if f.dialect == testutil.DialectPostgres {
		err = f.owner.QueryRow(`SELECT count(*) FROM admin.tenants WHERE tenant_id = $1`, f.tenant).Scan(&n)
	} else {
		err = f.owner.QueryRow(`SELECT COUNT(*) FROM admin.tenants WHERE tenant_id = @p1`, f.tenant).Scan(&n)
	}
	must(f.t, err)
	return n
}

// P2: what the lock needs, MEASURED on both dialects, and a runtime role without it FAILS the cancel rather
// than skipping the guard.
//
//   - PostgreSQL: `FOR UPDATE` needs UPDATE on admin.tenants, which `cleat_app` holds. With it revoked in the
//     scratch database the guarded cancel fails with SQLSTATE 42501 and writes nothing.
//   - SQL Server: `UPDLOCK` needs only SELECT. MEASURED 2026-12-27 on mssql/server:2022-latest: with
//     `DENY UPDATE` on admin.tenants to `cleat_app_role` (and the role's plain UPDATE then refused, as the
//     control below proves) the guarded cancel still takes the lock and succeeds. The task said to confirm the
//     privilege "READ, not assumed"; this is that. With `DENY SELECT` the cancel fails and writes nothing.
func TestAGuardedCancelFailsClosedWhenTheRuntimeRoleCannotTakeTheTenantLock(t *testing.T) {
	for _, d := range tenantLockDialects {
		d := d
		t.Run(d.name, func(t *testing.T) {
			requireGuardedDialect(t, d)
			f := newGuardedFixture(t, d)
			ctx := context.Background()
			store := f.runtimeStore(f.tenant)
			for _, form := range guardedForms {
				id := f.seed(f.tenant, runningOwingDefers)
				if _, err := form.do(ctx, store, id); err != nil {
					t.Fatalf("CONTROL: with the grants in place the guarded %s cancel = %v", form.name, err)
				}
			}

			refused := func(t *testing.T, label string) {
				t.Helper()
				for _, form := range guardedForms {
					form := form
					t.Run(label+"/"+form.name, func(t *testing.T) {
						id := f.seed(f.tenant, runningOwingDefers)
						before, _ := f.read(f.tenant, id)
						_, err := form.do(ctx, store, id)
						if err == nil {
							t.Fatalf("the guarded %s cancel succeeded without the privilege to take the tenant lock", form.name)
						}
						if errors.Is(err, engine.ErrTenantSuspended) || errors.Is(err, engine.ErrDeferPhaseInProgress) {
							t.Errorf("a permission failure is read as a refusal: %v", err)
						}
						if d.dialect == testutil.DialectPostgres && !strings.Contains(err.Error(), "42501") && !strings.Contains(err.Error(), "permission denied") {
							t.Errorf("the failure %v is not a permission failure", err)
						}
						if after, _ := f.read(f.tenant, id); after != before {
							t.Errorf("the run changed:\n before: %s\n after:  %s", before, after)
						}
					})
				}
			}

			if d.dialect == testutil.DialectPostgres {
				f.exec(f.tenant, `REVOKE UPDATE ON admin.tenants FROM cleat_app`)
				refused(t, "update revoked")
				return
			}
			f.exec(f.tenant, `DENY UPDATE ON admin.tenants TO cleat_app_role`)
			// The control for the DENY itself: the runtime role really cannot update the row now.
			if _, err := f.runtime.Exec(`UPDATE admin.tenants SET suspended = suspended WHERE tenant_id = @p1`, f.tenant); err == nil {
				t.Fatalf("UNMEASURED: DENY UPDATE did not stop the runtime role updating admin.tenants, so the result below says nothing about UPDLOCK")
			}
			for _, form := range guardedForms {
				id := f.seed(f.tenant, runningOwingDefers)
				if _, err := form.do(ctx, store, id); err != nil {
					t.Errorf("with UPDATE denied the guarded %s cancel = %v; UPDLOCK was measured to need only SELECT", form.name, err)
				}
			}
			f.exec(f.tenant, `DENY SELECT ON admin.tenants TO cleat_app_role`)
			refused(t, "select denied")
		})
	}
}
