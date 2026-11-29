package engine

import (
	"context"
	"testing"
	"time"
)

// cleat#4510. QueueDepth counted every run whose status is 'ready', and a run suspended on a timer or a signal wait is written as
// 'ready' with a FUTURE next_wake_at (ReleaseWorkflow), so it counted as a backlog it was not: it cannot be claimed until its wake time,
// and the claim's own predicate says so (next_wake_at <= now). cleat_queue_depth, --max-queued's 503 and cleat_scaling_pressure all read
// this number.
//
// Real stores, every registered dialect. Three runs are started, two are claimed, and both are released the way a suspension releases
// them: one with a wake time an hour away (PARKED), one with a wake time already past (due again). The third was never claimed (DUE).
// The depth must be exactly the two due ones. The old count gives all three, so the number that tells the two apart is 2, not 3; and
// a count that dropped every released run would give 1, so the due-after-release run is what keeps the filter honest in the other direction.
func TestARunSuspendedOnATimerIsNotQueueDepth(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()

			base, err := store.QueueDepth(ctx)
			if err != nil {
				t.Fatalf("QueueDepth before: %v", err)
			}
			for _, name := range []string{"qd-parked", "qd-due-after-release", "qd-never-claimed"} {
				newIntentWorkflow(t, ctx, store, name)
			}

			// CONTROL: all three are ready and due, so all three count. Without this, a count that is 2 at the end could be a verb that
			// never counted the third.
			if got, err := store.QueueDepth(ctx); err != nil || got != base+3 {
				t.Fatalf("CONTROL: QueueDepth with three due runs = %d (err %v), want %d", got, err, base+3)
			}

			first, err := store.ClaimWorkflow(ctx, "qd-worker")
			if err != nil || first == nil {
				t.Fatalf("ClaimWorkflow #1 = %v, %v", first, err)
			}
			second, err := store.ClaimWorkflow(ctx, "qd-worker")
			if err != nil || second == nil {
				t.Fatalf("ClaimWorkflow #2 = %v, %v", second, err)
			}
			if got, err := store.QueueDepth(ctx); err != nil || got != base+1 {
				t.Fatalf("CONTROL: QueueDepth with two of three claimed = %d (err %v), want %d", got, err, base+1)
			}

			if err := store.ReleaseWorkflow(ctx, first.ID, "qd-worker", first.Generation, time.Now().Add(time.Hour)); err != nil {
				t.Fatalf("ReleaseWorkflow (parked): %v", err)
			}
			if err := store.ReleaseWorkflow(ctx, second.ID, "qd-worker", second.Generation, time.Now().Add(-time.Minute)); err != nil {
				t.Fatalf("ReleaseWorkflow (due): %v", err)
			}

			got, err := store.QueueDepth(ctx)
			if err != nil {
				t.Fatalf("QueueDepth after: %v", err)
			}
			if got != base+2 {
				t.Fatalf("QueueDepth = %d, want %d: the run released with a wake time an hour away is parked and cannot be claimed, so it is "+
					"not a backlog; %d means it counted it, %d means a released run that is due again was dropped",
					got, base+2, base+3, base+1)
			}
		})
	}
}
