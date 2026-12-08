package engine

// cleat#4553 (SQL Server, producers, part two). Concurrent writers of one run neither deadlock nor reorder the feed.
//
// Each round starts four runs concurrently (the head-insert path), claims one, then races publish x3 (distinct states), a finalize to done, AdminForceFail and the retention sweep against that
// run, all through the app-login store. Only the domain refusals on mssqlConcurrentRefusalExpected's explicit list (fence lost, not found, already settled, generation mismatch) are allowed; ANY other error, a deadlock victim or a lock timeout
// included, fails the arm and names the call, and in `feed_on` every round must have written a row beyond `created`. `feed_off` is the control: the same calls with the switch off, so a deadlock that exists without the trigger is told apart from one the trigger adds.
// `feed_on` additionally checks, per run, that change_seq is strictly increasing and contiguous in pos order, `created` is first and `deleted` only last.
//
// MEASURED and not asserted: `Number of Deadlocks/sec` (a cumulative counter) before and after each arm. It counts deadlocks the callers retried and swallowed.
//
// Disposition if red: feed_off red is a defect that predates 031 (open an issue); feed_on red with feed_off green is the trigger's, to be fixed in 031 (lock order, hints). The rounds are not
// reduced and no error is excused to make the arm pass.
//
// Mutant: no cheap one makes change_seq non-monotonic or produces a deadlock -- dropping UPDLOCK on the heads is predicted green (the run row's X lock already serialises two writers of one run),
// so the PR records "no mutant reddens T7" as a finding.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// mssqlConcurrentRefusalExpected is the explicit allow-list: the refusals a store gives a caller that lost the race for a run. Anything else is a defect.
func mssqlConcurrentRefusalExpected(err error) bool {
	for _, want := range []error{ErrFenceLost, ErrAdminNotFound, ErrAdminStateConflict, ErrAdminGenerationMismatch, ErrWorkflowNotFound} {
		if errors.Is(err, want) {
			return true
		}
	}
	return false
}

func mssqlDeadlockCounter(t *testing.T, rig *mssqlFeedRig) int64 {
	t.Helper()
	var n int64
	if err := rig.admin.QueryRow(`SELECT cntr_value FROM sys.dm_os_performance_counters WHERE counter_name = N'Number of Deadlocks/sec' AND instance_name = N'_Total'`).Scan(&n); err != nil {
		t.Logf("deadlock counter unavailable: %v", err)
		return -1
	}
	return n
}

func TestMSSQLConcurrentWritersOnOneRunDoNotDeadlockAndChangeSeqIncreases(t *testing.T) {
	mssqlFeedRequire(t)
	for _, arm := range []struct {
		name string
		on   bool
	}{{"feed_off", false}, {"feed_on", true}} {
		t.Run(arm.name, func(t *testing.T) {
			rig := mssqlFeedProducerRig(t, "t7"+arm.name[5:])
			rig.t = t
			A := rig.tenantA
			obs := rig.observe(A)
			store := rig.storeFor(A)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			rig.deployDef(A, "feed-race")
			if arm.on {
				rig.enable()
			}
			dlBefore := mssqlDeadlockCounter(t, rig)
			const rounds = 15
			var runIDs []string
			refusals := 0
			for round := 0; round < rounds; round++ {
				ids := make([]string, 4)
				var wg sync.WaitGroup
				startErrs := make([]error, 4)
				for i := range ids {
					ids[i] = fmt.Sprintf("race-%d-%d", round, i)
					wg.Add(1)
					go func(i int) {
						defer wg.Done()
						_, _, startErrs[i] = store.StartNewRun(ctx, ids[i], "feed-race", 1, []byte(`{}`), "", A, 0)
					}(i)
				}
				wg.Wait()
				for i, err := range startErrs {
					if err != nil {
						t.Fatalf("round %d: start %s: %v", round, ids[i], err)
					}
				}
				runIDs = append(runIDs, ids...)
				target := ids[0]
				wf, err := claimSpecific(t, ctx, store, target, "w-race")
				if err != nil {
					t.Fatalf("round %d: claim %s: %v", round, target, err)
				}
				gen := wf.Generation

				type call struct {
					name string
					fn   func() error
				}
				var calls []call
				for p := 0; p < 3; p++ {
					p := p
					calls = append(calls, call{fmt.Sprintf("PublishQueryState#%d", p), func() error {
						return store.PublishQueryState(ctx, target, "w-race", gen, map[string]string{"p": fmt.Sprint(round, "-", p)})
					}})
				}
				calls = append(calls,
					call{"FinalizeWorkflowSegment", func() error {
						return store.FinalizeWorkflowSegment(ctx, target, "w-race", gen, nil, "done", `{}`, "", "", map[string]string{"f": "1"}, time.Time{})
					}},
					call{"AdminForceFail", func() error { return store.AdminForceFail(ctx, target, gen, "race", "E_RACE", "operator") }},
					call{"DeleteCompletedWorkflows", func() error {
						_, err := store.DeleteCompletedWorkflows(ctx, time.Now().Add(time.Hour))
						return err
					}},
					call{"DeleteCompletedWorkflows#2", func() error {
						time.Sleep(5 * time.Millisecond)
						_, err := store.DeleteCompletedWorkflows(ctx, time.Now().Add(time.Hour))
						return err
					}},
				)
				errs := make([]error, len(calls))
				start := make(chan struct{})
				for i, c := range calls {
					wg.Add(1)
					go func(i int, c call) {
						defer wg.Done()
						<-start
						errs[i] = c.fn()
					}(i, c)
				}
				close(start)
				wg.Wait()
				for i, err := range errs {
					if err == nil {
						continue
					}
					if isMSSQLDeadlock(err) || containsAny(err.Error(), "lock request time out", "lock timeout") {
						t.Fatalf("round %d: %s surfaced a deadlock or lock timeout: %v", round, calls[i].name, err)
					}
					if !mssqlConcurrentRefusalExpected(err) {
						t.Fatalf("round %d: %s failed with an error that is not a domain refusal (a trigger-side failure rolls the statement back and would otherwise pass unseen): %v", round, calls[i].name, err)
					}
					refusals++
				}
				if arm.on {
					// The race must have WRITTEN: the target gained a row that is not the `created` one StartNewRun wrote outside the race.
					written := 0
					for _, r := range rig.fullRows(obs, target) {
						if r.Kind != "created" {
							written++
						}
					}
					if written == 0 {
						t.Fatalf("PRECONDITION FAILED: round %d: the racing writes added no row to %s beyond `created`; the race did not exercise the trigger (%d refusals so far)", round, target, refusals)
					}
				}
			}
			t.Logf("MEASURED (%s): %d domain refusals over %d rounds", arm.name, refusals, rounds)
			if dlAfter := mssqlDeadlockCounter(t, rig); dlBefore >= 0 && dlAfter >= 0 {
				t.Logf("MEASURED (%s): Number of Deadlocks/sec counter went from %d to %d over %d rounds", arm.name, dlBefore, dlAfter, rounds)
			}
			if !arm.on {
				if n := rig.countAll(obs, "workflow_changes"); n != 0 {
					t.Errorf("the control arm wrote %d feed row(s) with the switch off", n)
				}
				return
			}
			emitted := 0
			for _, id := range runIDs {
				rows := rig.fullRows(obs, id)
				emitted += len(rows)
				for i, r := range rows {
					if r.ChangeSeq != int64(i+1) {
						t.Fatalf("%s: change_seq is not contiguous in pos order: %+v", id, rows)
					}
					if i == 0 && r.Kind != "created" {
						t.Errorf("%s: the first row is %q, want created: %+v", id, r.Kind, rows)
					}
					if r.Kind == "deleted" && i != len(rows)-1 {
						t.Errorf("%s: a deleted row is not last: %+v", id, rows)
					}
				}
			}
			if emitted < len(runIDs) {
				t.Fatalf("PRECONDITION FAILED: %d feed rows for %d runs; the race did not produce the rows it checks", emitted, len(runIDs))
			}
		})
	}
}
