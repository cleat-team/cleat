package engine

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
)

// defaultTenantIncarnation is the incarnation the default tenant's admin.tenants row holds on the backend's database, read as the owner pool Setup itself uses (cleat#3552 S5e-3). A
// guarded cancel names it, and the row is what the lock function locks, so a test that named 1 would pass on a database whose row is another number only by luck. A backend with no row,
// or one at or below zero, is UNMEASURED: nothing below it would be evidence about the guard.
func defaultTenantIncarnation(t *testing.T, backendName string) int64 {
	t.Helper()
	var dialect testutil.Dialect
	q := `SELECT incarnation FROM admin.tenants WHERE tenant_id = $1`
	switch backendName {
	case "postgres":
		dialect = testutil.DialectPostgres
	case "mssql":
		dialect = testutil.DialectMSSQL
		q = `SELECT incarnation FROM admin.tenants WHERE tenant_id = @p1`
	default:
		t.Fatalf("UNMEASURED: %s has no tenant row to read an incarnation from", backendName)
	}
	db := testutil.TestDB(t, dialect)
	defer db.Close()
	var n int64
	if err := db.QueryRow(q, DefaultTenantUUID).Scan(&n); err != nil {
		t.Fatalf("UNMEASURED: read the default tenant's incarnation on %s: %v", backendName, err)
	}
	if n <= 0 {
		t.Fatalf("UNMEASURED: the default tenant's incarnation on %s is %d, want at least 1", backendName, n)
	}
	return n
}

// shardTenantIncarnation is defaultTenantIncarnation for one shard's own database, which holds its own copy of admin.tenants.
func shardTenantIncarnation(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	var n int64
	if err := db.QueryRow(`SELECT incarnation FROM admin.tenants WHERE tenant_id = $1`, DefaultTenantUUID).Scan(&n); err != nil || n <= 0 {
		t.Fatalf("UNMEASURED: read a shard's default tenant incarnation: %d, %v", n, err)
	}
	return n
}

// cleat#3552 S5c-1: a guarded cancel addressed to a run that continued as new acts on the END of its chain,
// as /cancel does (cleat#4340), and the guard is applied to THAT run. The addressed run is `done` and has
// no defer phase; the end is the run whose pending_terminal_status matters, so a guard read on the addressed
// run would pass a cancel the end must refuse.

// closeToDeferPhase puts a run that owes a defer into `terminating` the way a pre-emptive cancel does.
func closeToDeferPhase(t *testing.T, ctx context.Context, store WorkflowStore, run string) {
	t.Helper()
	if err := store.AppendEventHistoryBatch(ctx, run, []EventRecord{
		{Step: 0, EventType: EventTypeDefer, DeferID: "defer-0", DeferDescription: "cleanup"},
	}); err != nil {
		t.Fatalf("UNMEASURED: record a defer on %s: %v", run, err)
	}
	if err := store.CancelWorkflow(ctx, run, "to terminating"); err != nil {
		t.Fatalf("UNMEASURED: CancelWorkflow(%s): %v", run, err)
	}
	if got := statusOf(t, ctx, store, run); got != statusTerminating {
		t.Fatalf("UNMEASURED: %s is %q, want %q", run, got, statusTerminating)
	}
}

// C1: the end of the chain is `terminating`. A guarded cancel of either form addressed to the FIRST run
// refuses with ErrDeferPhaseInProgress and changes neither run. Control: the same form, addressed to the
// first run of a chain whose end is merely running, acts on the end (C2).
func TestAGuardedCancelToAContinuedRunRefusesWhenItsEndIsInItsDeferPhase(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			gs, ok := store.(GuardedSettleStore)
			if !ok {
				t.Fatalf("%T is not a GuardedSettleStore", store)
			}
			parent := newIntentWorkflow(t, ctx, store, "guarded-chain-parent")

			// MySQL has no tenant row to lock, so its guarded cancel refuses whatever it is given and writes nothing (cleat#3552 S5e-3). The name of this test describes the
			// mechanism the postgres and mssql arms still exercise.
			if backend.Name() == "mysql" {
				first := settleRunOpen(t, ctx, store, parent)
				end := continueChain(t, ctx, store, first)
				before := mustGetWorkflow(t, ctx, store, end)
				if _, err := gs.CancelWorkflowGuardedReceipt(ctx, first, "r", 1); !errors.Is(err, ErrAdminOpNotImplemented) {
					t.Errorf("the MySQL guarded pre-emptive cancel = %v, want ErrAdminOpNotImplemented", err)
				}
				if _, err := gs.RequestCancellationGuardedReceipt(ctx, first, "r", 1); !errors.Is(err, ErrAdminOpNotImplemented) {
					t.Errorf("the MySQL guarded cooperative cancel = %v, want ErrAdminOpNotImplemented", err)
				}
				if after := mustGetWorkflow(t, ctx, store, end); after.Status != before.Status || after.Generation != before.Generation {
					t.Errorf("the end changed: status %q -> %q", before.Status, after.Status)
				}
				return
			}
			inc := defaultTenantIncarnation(t, backend.Name())

			forms := []struct {
				name string
				do   func(id string) (SettleReceipt, error)
			}{
				{"pre-emptive", func(id string) (SettleReceipt, error) { return gs.CancelWorkflowGuardedReceipt(ctx, id, "r", inc) }},
				{"cooperative", func(id string) (SettleReceipt, error) { return gs.RequestCancellationGuardedReceipt(ctx, id, "r", inc) }},
			}
			for _, form := range forms {
				form := form
				t.Run(form.name, func(t *testing.T) {
					// C2, the control: an end that is only open is cancelled, and the receipt says it was forwarded.
					first := settleRunOpen(t, ctx, store, parent)
					end := continueChain(t, ctx, store, first)
					rec, err := form.do(first)
					if err != nil {
						t.Fatalf("CONTROL: the guarded %s cancel to the first run of an open chain = %v", form.name, err)
					}
					if rec.SettledRun != end || !rec.Forwarded {
						t.Errorf("CONTROL: receipt %+v, want SettledRun %s and Forwarded", rec, end)
					}
					if form.name == "pre-emptive" {
						if got := statusOf(t, ctx, store, end); got != statusCancelled {
							t.Errorf("CONTROL: the end is %q, want %q", got, statusCancelled)
						}
					}

					// C1: the same chain shape, with the end in its defer phase.
					first = settleRunOpen(t, ctx, store, parent)
					end = continueChain(t, ctx, store, first)
					closeToDeferPhase(t, ctx, store, end)
					endBefore := mustGetWorkflow(t, ctx, store, end)
					firstBefore := mustGetWorkflow(t, ctx, store, first)
					rec, err = form.do(first)
					if !errors.Is(err, ErrDeferPhaseInProgress) {
						t.Fatalf("the guarded %s cancel to the first run of a chain whose end is terminating = (%+v, %v), want ErrDeferPhaseInProgress", form.name, rec, err)
					}
					endAfter := mustGetWorkflow(t, ctx, store, end)
					firstAfter := mustGetWorkflow(t, ctx, store, first)
					for _, c := range []struct {
						name          string
						before, after *WorkflowInstance
					}{{"end", endBefore, endAfter}, {"first", firstBefore, firstAfter}} {
						if c.after.Status != c.before.Status || c.after.Generation != c.before.Generation {
							t.Errorf("the %s run changed: status %q -> %q, generation %d -> %d", c.name, c.before.Status, c.after.Status, c.before.Generation, c.after.Generation)
						}
					}
				})
			}
		})
	}
}

// unguardedShardStore hides every method but WorkflowStore's, so a ShardedStore built over it has a shard
// whose store cannot guard.
type unguardedShardStore struct{ WorkflowStore }

// S1: through a ShardedStore over two real databases the guarded forms reach the shard that holds the run
// (the chain walk happens inside it) and apply the guard to the chain's end there.
func TestAShardedStoreRunsAGuardedCancelOnTheShardThatHoldsTheChain(t *testing.T) {
	rs := newRealShards(t, []string{"a", "b"})
	ctx := context.Background()
	const name = "intent-workflow"
	if err := rs.store.DeployWorkflowDef(ctx, &WorkflowDef{Name: name, Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, ABIVersion: 1, MinVersion: 1}); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	for i := range rs.names {
		i := i
		t.Run(rs.names[i], func(t *testing.T) {
			first := rs.idOnShard(t, i, "guarded-chain")
			if _, _, err := rs.store.StartNewRun(ctx, first, name, 1, []byte(`{}`), "", DefaultTenantUUID, 0); err != nil {
				t.Fatalf("StartNewRun: %v", err)
			}
			end := continueChain(t, ctx, rs.store, first)
			holder := -1
			for j, db := range rs.dbs {
				var n int
				if err := db.QueryRow(`SELECT count(*) FROM workflow_leases WHERE id = $1`, end).Scan(&n); err != nil {
					t.Fatalf("locate %s: %v", end, err)
				}
				if n == 1 {
					holder = j
				}
			}
			if holder != i {
				t.Fatalf("UNMEASURED: the end of the chain is on shard %d, want the first run's own shard %d", holder, i)
			}
			// The end's defer phase, written on the holding shard's own database.
			if _, err := rs.dbs[holder].Exec(`INSERT INTO event_history (workflow_id, step, event_type, tenant_id) VALUES ($1, 0, 'defer', $2)`, end, DefaultTenantUUID); err != nil {
				t.Fatalf("UNMEASURED: record a defer: %v", err)
			}
			if _, err := rs.dbs[holder].Exec(`UPDATE workflow_leases SET status = 'terminating', pending_terminal_status = 'cancelled',
				defer_phase_deadline = now() + interval '60 seconds', assigned_to = NULL WHERE id = $1`, end); err != nil {
				t.Fatalf("UNMEASURED: mark the end terminating: %v", err)
			}
			if got := guardedLeaseStatus(t, rs.dbs[holder], end); got != statusTerminating {
				t.Fatalf("UNMEASURED: the end reads %q", got)
			}
			// The holder shard's own copy of the tenant row: that is the row its store locks.
			inc := shardTenantIncarnation(t, rs.dbs[holder])
			for name, do := range map[string]func() (SettleReceipt, error){
				"pre-emptive": func() (SettleReceipt, error) { return rs.store.CancelWorkflowGuardedReceipt(ctx, first, "r", inc) },
				"cooperative": func() (SettleReceipt, error) { return rs.store.RequestCancellationGuardedReceipt(ctx, first, "r", inc) },
			} {
				if _, err := do(); !errors.Is(err, ErrDeferPhaseInProgress) {
					t.Errorf("the sharded guarded %s cancel = %v, want ErrDeferPhaseInProgress", name, err)
				}
			}
			if got := guardedLeaseStatus(t, rs.dbs[holder], end); got != statusTerminating {
				t.Errorf("the end changed: %q", got)
			}
		})
	}
}

// S2: a shard whose store cannot guard FAILS CLOSED. The guarded form answers ErrAdminOpNotImplemented and
// the run is unchanged; it never does the unguarded cancel instead.
func TestAShardedStoreWithAShardThatCannotGuardRefusesAGuardedCancel(t *testing.T) {
	db := bootstrapScratchDB(t)
	st, err := NewShardedStore([]ShardConfig{{Name: "only"}}, []WorkflowStore{unguardedShardStore{NewPostgresStore(db)}}, []func() error{func() error { return nil }})
	if err != nil {
		t.Fatalf("NewShardedStore: %v", err)
	}
	ctx := context.Background()
	id := newIntentWorkflow(t, ctx, st, "guarded-plain-shard")
	// CONTROL: the shard's store is not a GuardedSettleStore, and the sharded one is.
	if _, ok := WorkflowStore(unguardedShardStore{}).(GuardedSettleStore); ok {
		t.Fatal("CONTROL: the shard double can guard, so S2 measures nothing")
	}
	for name, do := range map[string]func() (SettleReceipt, error){
		"pre-emptive": func() (SettleReceipt, error) { return st.CancelWorkflowGuardedReceipt(ctx, id, "r", 1) },
		"cooperative": func() (SettleReceipt, error) { return st.RequestCancellationGuardedReceipt(ctx, id, "r", 1) },
	} {
		before := guardedLeaseRow(t, db, id)
		if _, err := do(); !errors.Is(err, ErrAdminOpNotImplemented) {
			t.Errorf("the guarded %s cancel through a shard that cannot guard = %v, want ErrAdminOpNotImplemented", name, err)
		}
		if after := guardedLeaseRow(t, db, id); after != before {
			t.Errorf("the run changed on a refused guarded %s cancel: %q -> %q", name, before, after)
		}
	}
}

func guardedLeaseStatus(t *testing.T, db *sql.DB, id string) string {
	t.Helper()
	var s string
	if err := db.QueryRow(`SELECT status FROM workflow_leases WHERE id = $1`, id).Scan(&s); err != nil {
		t.Fatalf("read the status of %s: %v", id, err)
	}
	return s
}

// guardedLeaseRow is the columns a cancel writes, as one comparable string.
func guardedLeaseRow(t *testing.T, db *sql.DB, id string) string {
	t.Helper()
	var s string
	if err := db.QueryRow(`SELECT status || '|' || generation || '|' || cancellation_requested::text || '|' || coalesce(pending_terminal_status, '-') || '|' || coalesce(assigned_to, '-')
		FROM workflow_leases WHERE id = $1`, id).Scan(&s); err != nil {
		t.Fatalf("read %s: %v", id, err)
	}
	return s
}

// S3 (cleat#3552 S5c-1): a tenant suspended on a shard OTHER than the one that holds the run is refused. The holding shard's store reads its own copy of admin.tenants, which here says
// "not suspended"; only the other shard's copy says suspended. Control: with no shard suspended, the same cancel acts. Both forms, with the run on each shard in turn.
func TestAShardedGuardedCancelRefusesATenantSuspendedOnAnotherShard(t *testing.T) {
	rs := newRealShards(t, []string{"a", "b"})
	ctx := context.Background()
	const name = "intent-workflow"
	if err := rs.store.DeployWorkflowDef(ctx, &WorkflowDef{Name: name, Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, ABIVersion: 1, MinVersion: 1}); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	setSuspended := func(i int, v bool) {
		t.Helper()
		res, err := rs.dbs[i].Exec(`UPDATE admin.tenants SET suspended = $1 WHERE tenant_id = $2`, v, DefaultTenantUUID)
		if err != nil {
			t.Fatalf("UNMEASURED: set suspended=%v on shard %d: %v", v, i, err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			t.Fatalf("UNMEASURED: shard %d has %d admin.tenants row(s) for the tenant, want 1", i, n)
		}
	}
	// inc is the incarnation the HOLDER shard's own copy of the tenant row holds, set per subtest below.
	var inc int64
	forms := []struct {
		name string
		do   func(id string) (SettleReceipt, error)
	}{
		{"pre-emptive", func(id string) (SettleReceipt, error) {
			return rs.store.CancelWorkflowGuardedReceipt(ctx, id, "r", inc)
		}},
		{"cooperative", func(id string) (SettleReceipt, error) {
			return rs.store.RequestCancellationGuardedReceipt(ctx, id, "r", inc)
		}},
	}
	for holder := range rs.names {
		other := 1 - holder
		for _, form := range forms {
			holder, other, form := holder, other, form
			t.Run(rs.names[holder]+"/"+form.name, func(t *testing.T) {
				setSuspended(holder, false)
				setSuspended(other, false)
				inc = shardTenantIncarnation(t, rs.dbs[holder])
				// CONTROL: nothing suspended, so the cancel acts.
				ctl := rs.idOnShard(t, holder, "susp-ctl-"+form.name)
				if _, _, err := rs.store.StartNewRun(ctx, ctl, name, 1, []byte(`{}`), "", DefaultTenantUUID, 0); err != nil {
					t.Fatalf("StartNewRun: %v", err)
				}
				before := guardedLeaseRow(t, rs.dbs[holder], ctl)
				if _, err := form.do(ctl); err != nil {
					t.Fatalf("CONTROL: the guarded cancel with no shard suspended = %v", err)
				}
				if guardedLeaseRow(t, rs.dbs[holder], ctl) == before {
					t.Fatal("CONTROL: the guarded cancel with no shard suspended changed nothing, so a refusal below proves nothing")
				}
				// The tenant is suspended on the OTHER shard only.
				id := rs.idOnShard(t, holder, "susp-"+form.name)
				if _, _, err := rs.store.StartNewRun(ctx, id, name, 1, []byte(`{}`), "", DefaultTenantUUID, 0); err != nil {
					t.Fatalf("StartNewRun: %v", err)
				}
				setSuspended(other, true)
				defer setSuspended(other, false)
				if s, err := TenantSuspended(ctx, rs.store.Shards()[holder].Store, DefaultTenantUUID); err != nil || s {
					t.Fatalf("UNMEASURED: the holding shard reads suspended=%v err=%v, want false: the test needs only the OTHER shard to say suspended", s, err)
				}
				before = guardedLeaseRow(t, rs.dbs[holder], id)
				if _, err := form.do(id); !errors.Is(err, ErrTenantSuspended) {
					t.Errorf("the guarded %s cancel with the tenant suspended on the other shard = %v, want ErrTenantSuspended", form.name, err)
				}
				if after := guardedLeaseRow(t, rs.dbs[holder], id); after != before {
					t.Errorf("the run changed on a refused guarded cancel: %q -> %q", before, after)
				}
			})
		}
	}
}
