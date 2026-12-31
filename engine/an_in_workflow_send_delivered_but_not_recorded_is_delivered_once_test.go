package engine

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// cleat#4136: SignalWorkflow delivers FIRST and records the event after, so a crash between the two re-delivers on replay. Until this change that was a
// duplicate signal; the send now carries a key from its run and guest step, and the replay is absorbed by the store.
//
// THE CRASH WINDOW. Session 1 delivers through the real store and its event is never recorded: here the session is dropped, so its history is gone,
// which is what a worker lost between the delivery's commit and the event's write leaves. A new session for the same run, at the same guest step,
// sends again. A fresh send at that step is exactly what a replay does once it has consumed the recorded history before it.
//
// ROUNDS. cleat#1755's race was milliseconds wide and one round of eight racers caught it 4 times in 10; six rounds caught it 10 in 10. Each round
// here has a fresh sender and a fresh target, so every round has a cold key.
const crashWindowRounds = 6

func newSender(t *testing.T, store SignalStore, run string, step int) *execSession {
	t.Helper()
	s := newTestExecSession()
	s.engine.signalStore = store
	s.engine.workflowID = run
	s.workflowID = run
	s.stepCount = step
	return s
}

func TestAnInWorkflowSendDeliveredButNotRecordedIsDeliveredOnce(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			sigStore, ok := store.(SignalStore)
			if !ok {
				t.Fatalf("%T does not implement SignalStore", store)
			}
			ctx := context.Background()

			for round := 0; round < crashWindowRounds; round++ {
				t.Run(fmt.Sprintf("a: crash after the delivery, round %d", round), func(t *testing.T) {
					target := newIntentWorkflow(t, ctx, store, fmt.Sprintf("once-a%d", round))
					sender := fmt.Sprintf("once-sender-a%d-%d", round, time.Now().UnixNano())

					// Session 1: delivered, then lost before its event was recorded.
					s1 := newSender(t, sigStore, sender, 3)
					if got := s1.SignalWorkflow(ctx, nil, target, "approve", `{"n":1}`); got != 0 {
						t.Fatalf("PRECONDITION FAILED: the first send answered %d, want 0", got)
					}
					s1.history = nil

					// The replay: the same run at the same guest step.
					s2 := newSender(t, sigStore, sender, 3)
					if got := s2.SignalWorkflow(ctx, nil, target, "approve", `{"n":1}`); got != 0 {
						t.Fatalf("the replayed send answered %d, want 0: a duplicate is the original send's success", got)
					}
					if ev := lastEvent(t, s2); ev.Response != "" || ev.Op != SignalOpSend {
						t.Fatalf("the replayed send recorded op %q outcome %q, want a send with no outcome", ev.Op, ev.Response)
					}
					if n := drainSignals(t, ctx, store, target); n != 1 {
						t.Fatalf("the target holds %d signal(s) after a delivered-but-unrecorded send was replayed, want exactly 1", n)
					}
				})
			}

			for round := 0; round < crashWindowRounds; round++ {
				t.Run(fmt.Sprintf("b: eight sessions of one send together, round %d", round), func(t *testing.T) {
					// A lost-lease worker racing the run's new owner for the FIRST claim of the key: nothing has delivered yet, so the store's
					// own uniqueness is what must decide, and every one of them is told the send succeeded.
					target := newIntentWorkflow(t, ctx, store, fmt.Sprintf("once-b%d", round))
					sender := fmt.Sprintf("once-sender-b%d-%d", round, time.Now().UnixNano())
					const racers = 8
					results := make([]int64, racers)
					start := make(chan struct{})
					var wg sync.WaitGroup
					for i := 0; i < racers; i++ {
						wg.Add(1)
						go func(i int) {
							defer wg.Done()
							s := newSender(t, sigStore, sender, 5)
							<-start
							results[i] = s.SignalWorkflow(ctx, nil, target, "approve", `{}`)
						}(i)
					}
					close(start)
					wg.Wait()
					for i, r := range results {
						if r != 0 {
							t.Errorf("racer %d answered %d, want 0: the loser of a first claim is a duplicate, and a duplicate is success", i, r)
						}
					}
					if n := drainSignals(t, ctx, store, target); n != 1 {
						t.Fatalf("the target holds %d signal(s) after %d racing sends of one step, want exactly 1", n, racers)
					}
				})
			}

			t.Run("CONTROL: a different step of the same run delivers again", func(t *testing.T) {
				// Idempotency must not become once-ever: a loop sending at each iteration is a signal per iteration.
				target := newIntentWorkflow(t, ctx, store, "once-control")
				sender := fmt.Sprintf("once-sender-c-%d", time.Now().UnixNano())
				for step := 0; step < 3; step++ {
					if got := newSender(t, sigStore, sender, step).SignalWorkflow(ctx, nil, target, "approve", `{}`); got != 0 {
						t.Fatalf("step %d answered %d, want 0", step, got)
					}
				}
				if n := drainSignals(t, ctx, store, target); n != 3 {
					t.Fatalf("three sends from three steps produced %d signal(s), want 3", n)
				}
			})
		})
	}
}
