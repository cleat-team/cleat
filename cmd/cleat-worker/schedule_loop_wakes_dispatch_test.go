package main

// cleat#4133: a run scheduleLoop created wakes this worker's own idle dispatch loop.
//
// The end-to-end guard for this is TestACatchUpScheduleDeliversAfterARestartOnEveryDialect, and it cannot protect the fix in CI: on PostgreSQL a change notification wakes dispatch
// without the call, and no CI job that sets a SQL Server DSN runs ./cmd/.... This test needs no database, so every job that runs this package runs it. It asserts the one thing the
// fix adds: after the compare-and-swap that made this worker the owner of the instant, one token is on timerWakeCh; after a lost compare-and-swap, none (the worker that won woke its
// own loop, and this one has no run to claim).

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// claimOutcomeStore answers ClaimDueSchedule with a fixed outcome; mockStore always answers true.
type claimOutcomeStore struct {
	*mockStore
	claimed bool
}

func (s *claimOutcomeStore) ClaimDueSchedule(context.Context, string, time.Time, time.Time, string) (bool, error) {
	return s.claimed, nil
}

func TestScheduleLoopWakesTheIdleDispatchLoopOnlyWhenItClaimedTheInstant(t *testing.T) {
	for _, tc := range []struct {
		name      string
		claimed   bool
		wantToken bool
	}{
		{"the compare-and-swap is won", true, true},
		{"the compare-and-swap is lost to another worker", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{}, 8)
			ms := &mockStore{}
			ms.listVersionsFn = func(context.Context, string) ([]int, error) { return []int{1}, nil }
			ms.startNewRunFn = func(_ context.Context, _, _ string, _ int, _ json.RawMessage, _, _ string, _ int) (string, bool, error) {
				select {
				case started <- struct{}{}:
				default:
				}
				return "run-1", false, nil
			}
			ms.getDueSchedulesFn = func(context.Context) ([]engine.Schedule, error) {
				return []engine.Schedule{{
					Name:           "wake-probe",
					DefName:        "sched-wf",
					CronExpression: "* * * * *",
					Input:          json.RawMessage(`{}`),
					NextRunAt:      time.Now().Add(-time.Minute),
					Timezone:       "UTC",
					MisfirePolicy:  "catch_up",
					OverlapPolicy:  "allow",
				}}, nil
			}

			w := newTestWorker(ms)
			w.store = &claimOutcomeStore{mockStore: ms, claimed: tc.claimed}
			defer w.cancel()
			w.scheduleInterval = 5 * time.Millisecond
			w.timerWakeCh = make(chan struct{}, 1)

			w.wg.Add(1)
			go w.scheduleLoop()

			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("scheduleLoop never started the run, so the test measured nothing")
			}
			// StartNewRun precedes ClaimDueSchedule and the wake follows it, so let the loop pass the claim before reading the channel. Stopping the loop and waiting for it is the
			// barrier: after wg.Wait no further pass can add a token.
			time.Sleep(50 * time.Millisecond)
			w.cancel()
			w.wg.Wait()

			if got := tokenWaiting(w.timerWakeCh); got != tc.wantToken {
				if tc.wantToken {
					t.Fatal("scheduleLoop created a run and advanced the schedule but put nothing on timerWakeCh: an idle dispatch loop with no change notification (SQL Server) would sleep up to --idle-pass-period before claiming it (cleat#4133)")
				}
				t.Fatal("scheduleLoop woke the idle dispatch loop for a firing another worker claimed")
			}
		})
	}
}
