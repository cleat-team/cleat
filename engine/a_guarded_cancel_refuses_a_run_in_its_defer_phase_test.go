package engine_test

import (
	"context"
	"errors"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/google/uuid"
)

// cleat#3552 S5c-1, the run-row half of the guarded cancel: the predicate on pending_terminal_status
// (cases a, b and c of the task), on both cancel forms, per dialect.
//
// The two forms are the ones /cancel runs: pre-emptive (CancelWorkflow) and cooperative
// (RequestCancellation). The unguarded form is the control in every comparison, so "the guarded run
// did what a cancel does" is measured against a cancel rather than against a belief about one.

type guardedForm struct {
	name string
	// do is the guarded form, naming the incarnation the tenant row holds (guardedFixture.guardIncarnation).
	do func(ctx context.Context, s guardedStore, id string, incarnation int64) (engine.SettleReceipt, error)
	// plain is the unguarded receipt form of the same verb.
	plain func(ctx context.Context, s guardedStore, id string) (engine.SettleReceipt, error)
}

var guardedForms = []guardedForm{
	{
		name: "pre-emptive",
		do: func(ctx context.Context, s guardedStore, id string, incarnation int64) (engine.SettleReceipt, error) {
			return s.CancelWorkflowGuardedReceipt(ctx, id, "guarded test", incarnation)
		},
		plain: func(ctx context.Context, s guardedStore, id string) (engine.SettleReceipt, error) {
			return s.CancelWorkflowReceipt(ctx, id, "guarded test")
		},
	},
	{
		name: "cooperative",
		do: func(ctx context.Context, s guardedStore, id string, incarnation int64) (engine.SettleReceipt, error) {
			return s.RequestCancellationGuardedReceipt(ctx, id, "guarded test", incarnation)
		},
		plain: func(ctx context.Context, s guardedStore, id string) (engine.SettleReceipt, error) {
			return s.RequestCancellationReceipt(ctx, id, "guarded test")
		},
	},
}

// mysqlRefusesAGuardedCancel is the MySQL arm of every test below (cleat#3552 S5e-3), and reports whether it ran. A guarded cancel names a tenant incarnation and MySQL has no tenant row
// to hold one, so both forms refuse with ErrAdminOpNotImplemented and write nothing, on every kind of run the dialect's S5c-1 subtests used to cover. The subtests named `mysql` in those
// tests therefore describe a mechanism they no longer exercise (the run-row guard, which is unreachable on MySQL now); what they assert is that the refusal comes before ANY of it.
func mysqlRefusesAGuardedCancel(t *testing.T, f *guardedFixture) bool {
	t.Helper()
	if f.dialect != testutil.DialectMySQL {
		return false
	}
	ctx := context.Background()
	store := f.runtimeStore(f.tenant)
	for _, kind := range []runKind{runningOwingDefers, terminatingRun, claimedDeferSegment, settledDone} {
		id := f.seed(f.tenant, kind)
		before, _ := f.read(f.tenant, id)
		for _, form := range guardedForms {
			if _, err := form.do(ctx, store, id, f.guardIncarnation()); !errors.Is(err, engine.ErrAdminOpNotImplemented) {
				t.Errorf("the MySQL guarded %s cancel of a %s run = %v, want ErrAdminOpNotImplemented", form.name, kind.name, err)
			}
			if after, _ := f.read(f.tenant, id); after != before {
				t.Errorf("the %s run changed on a refused guarded %s cancel:\n before: %s\n after:  %s", kind.name, form.name, before, after)
			}
		}
	}
	return true
}

var allGuardedDialects = []guardedDialect{guardedPostgres, guardedSQLServer, guardedMySQL}

// A1 and A2 (case a): a `terminating` run and a claimed defer segment (`running` with the marker set)
// are refused by both forms, and status, pending_terminal_status, defer_phase_deadline, generation,
// assigned_to and cancellation_requested are exactly what they were.
//
// The control first, in the same store: the same two forms DO act on a `running` run with nothing
// pending, so the refusals below cannot be a store that refuses everything.
func TestAGuardedCancelRefusesARunInItsDeferPhaseAndWritesNothing(t *testing.T) {
	for _, d := range allGuardedDialects {
		d := d
		t.Run(d.name, func(t *testing.T) {
			requireGuardedDialect(t, d)
			f := newGuardedFixture(t, d)
			if mysqlRefusesAGuardedCancel(t, f) {
				return
			}
			ctx := context.Background()
			store := f.runtimeStore(f.tenant)

			for _, form := range guardedForms {
				form := form
				t.Run(form.name, func(t *testing.T) {
					control := f.seed(f.tenant, runningOwingDefers)
					before, _ := f.read(f.tenant, control)
					if _, err := form.do(ctx, store, control, f.guardIncarnation()); err != nil {
						t.Fatalf("CONTROL: the guarded %s cancel of a running run with nothing pending = %v", form.name, err)
					}
					if after, _ := f.read(f.tenant, control); after == before {
						t.Fatalf("CONTROL: the guarded %s cancel of a running run changed nothing (%s), so a refusal below proves nothing", form.name, after)
					}

					for _, kind := range []runKind{terminatingRun, claimedDeferSegment} {
						kind := kind
						t.Run(kind.name, func(t *testing.T) {
							id := f.seed(f.tenant, kind)
							before, _ := f.read(f.tenant, id)
							rec, err := form.do(ctx, store, id, f.guardIncarnation())
							if !errors.Is(err, engine.ErrDeferPhaseInProgress) {
								t.Fatalf("guarded %s cancel of a %s run = (%+v, %v), want ErrDeferPhaseInProgress", form.name, kind.name, rec, err)
							}
							if errors.Is(err, engine.ErrAdminStateConflict) || errors.Is(err, engine.ErrTenantSuspended) {
								t.Errorf("the refusal %v is also read as another refusal", err)
							}
							after, ok := f.read(f.tenant, id)
							if !ok || after != before {
								t.Errorf("the run changed:\n before: %s\n after:  %s", before, after)
							}
						})
					}
				})
			}
		})
	}
}

// B1 and B3 (case b): a `running` run with nothing pending is cancelled exactly as /cancel cancels it.
// "Exactly" is measured against a twin run cancelled through the unguarded receipt form of the same store:
// same status, same pending_terminal_status, same generation step, same assigned_to, same flag.
func TestAGuardedCancelOfARunWithNothingPendingDoesWhatCancelDoes(t *testing.T) {
	for _, d := range allGuardedDialects {
		d := d
		t.Run(d.name, func(t *testing.T) {
			requireGuardedDialect(t, d)
			f := newGuardedFixture(t, d)
			if mysqlRefusesAGuardedCancel(t, f) {
				return
			}
			ctx := context.Background()
			store := f.runtimeStore(f.tenant)

			for _, form := range guardedForms {
				form := form
				for _, kind := range []runKind{runningOwingDefers, runningNoDefers} {
					kind := kind
					t.Run(form.name+"/"+kind.name, func(t *testing.T) {
						guarded, twin := f.seed(f.tenant, kind), f.seed(f.tenant, kind)
						gBefore, _ := f.read(f.tenant, guarded)
						tBefore, _ := f.read(f.tenant, twin)

						grec, gerr := form.do(ctx, store, guarded, f.guardIncarnation())
						trec, terr := form.plain(ctx, store, twin)
						if gerr != nil || terr != nil {
							t.Fatalf("guarded = %v, unguarded twin = %v, want both to succeed", gerr, terr)
						}
						if grec.SettledRun != guarded || grec.Forwarded || trec.SettledRun != twin || trec.Forwarded {
							t.Errorf("receipts %+v / %+v, want each to name its own run, unforwarded", grec, trec)
						}
						g, _ := f.read(f.tenant, guarded)
						tw, _ := f.read(f.tenant, twin)
						if g.Status != tw.Status || g.Pending != tw.Pending || g.Assigned != tw.Assigned || g.CancelReq != tw.CancelReq ||
							g.Generation-gBefore.Generation != tw.Generation-tBefore.Generation || g.Deadline.Valid != tw.Deadline.Valid {
							t.Errorf("the guarded cancel left a different row than the unguarded one:\n guarded:   %s (generation was %d)\n unguarded: %s (generation was %d)",
								g, gBefore.Generation, tw, tBefore.Generation)
						}
						switch {
						case form.name == "cooperative":
							if !g.CancelReq {
								t.Errorf("the cooperative form set no flag: %s", g)
							}
						case kind.defers:
							if g.Status != "terminating" || g.Pending.String != "cancelled" {
								t.Errorf("a run owing defers should be marked for its defer phase: %s", g)
							}
						default:
							if g.Status != "cancelled" || g.Pending.Valid {
								t.Errorf("a run owing no defers should be cancelled in one step: %s", g)
							}
						}
					})
				}
			}
		})
	}
}

// B2 (case b): a settled run is refused as it is today, with ErrAdminStateConflict (409 state_conflict at
// the worker) and not with either new sentinel, and the row is untouched.
func TestAGuardedCancelOfASettledRunIsAStateConflictAndWritesNothing(t *testing.T) {
	for _, d := range allGuardedDialects {
		d := d
		t.Run(d.name, func(t *testing.T) {
			requireGuardedDialect(t, d)
			f := newGuardedFixture(t, d)
			if mysqlRefusesAGuardedCancel(t, f) {
				return
			}
			ctx := context.Background()
			store := f.runtimeStore(f.tenant)
			for _, form := range guardedForms {
				form := form
				t.Run(form.name, func(t *testing.T) {
					id := f.seed(f.tenant, settledDone)
					before, _ := f.read(f.tenant, id)
					_, err := form.do(ctx, store, id, f.guardIncarnation())
					if !errors.Is(err, engine.ErrAdminStateConflict) {
						t.Fatalf("guarded %s cancel of a settled run = %v, want ErrAdminStateConflict", form.name, err)
					}
					if errors.Is(err, engine.ErrDeferPhaseInProgress) || errors.Is(err, engine.ErrTenantSuspended) {
						t.Errorf("a settled run's refusal %v is also read as a new refusal", err)
					}
					if after, _ := f.read(f.tenant, id); after != before {
						t.Errorf("the run changed:\n before: %s\n after:  %s", before, after)
					}
					// The unguarded form refuses it the same way, so the guard changed nothing for a settled run.
					if _, perr := form.plain(ctx, store, id); !errors.Is(perr, engine.ErrAdminStateConflict) {
						t.Errorf("the unguarded %s cancel of the same run = %v, want ErrAdminStateConflict as well", form.name, perr)
					}
				})
			}
		})
	}
}

// N1 (case c, store half): a run another tenant owns and a run that does not exist answer
// ErrWorkflowNotFound with nothing written, so the worker's one 404 body covers both. MySQL is
// single-tenant, so it has no foreign run to ask about; the unknown run is the case there.
func TestAGuardedCancelOfAForeignOrUnknownRunIsNotFoundAndWritesNothing(t *testing.T) {
	for _, d := range allGuardedDialects {
		d := d
		t.Run(d.name, func(t *testing.T) {
			requireGuardedDialect(t, d)
			f := newGuardedFixture(t, d)
			if mysqlRefusesAGuardedCancel(t, f) {
				return
			}
			ctx := context.Background()
			store := f.runtimeStore(f.tenant)

			type target struct {
				name, id, tenant string
			}
			targets := []target{{"unknown", uuid.NewString(), f.tenant}}
			if d.dialect != testutil.DialectMySQL {
				other := uuid.NewString()
				targets = append(targets, target{"foreign", f.seed(other, runningOwingDefers), other})
			}
			for _, form := range guardedForms {
				form := form
				for _, tg := range targets {
					tg := tg
					t.Run(form.name+"/"+tg.name, func(t *testing.T) {
						before, existed := f.read(tg.tenant, tg.id)
						if tg.name == "foreign" && !existed {
							t.Fatalf("UNMEASURED: the foreign run does not read back under its own tenant")
						}
						if _, err := form.do(ctx, store, tg.id, f.guardIncarnation()); !errors.Is(err, engine.ErrWorkflowNotFound) {
							t.Fatalf("guarded %s cancel of a %s run = %v, want ErrWorkflowNotFound", form.name, tg.name, err)
						}
						if after, _ := f.read(tg.tenant, tg.id); after != before {
							t.Errorf("the run changed:\n before: %s\n after:  %s", before, after)
						}
					})
				}
			}
		})
	}
}
