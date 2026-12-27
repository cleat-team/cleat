package engine

import (
	"context"
	"strings"
	"testing"
)

// cleat#5066, D2S. The digest separates two signal sends that differ only in their target because the target is a recorded RunID. That is only worth
// something if every dialect's store hands the RunID back on a signal_received record, so this writes the two sends of the D2 row through each registered
// store and reads them back: the target round-trips, and the two paths still digest differently after the store.
func TestASignalSendsTargetSurvivesEveryStoreAndSeparatesThePath(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			loadOne := func(label, target string) ([]EventRecord, []EventRecord) {
				wfID := newIntentWorkflow(t, ctx, store, "sendtarget-"+backend.Name()+"-"+label)
				written := []EventRecord{sendTo(target)}
				written[0].Step = 0
				for _, rec := range written {
					if err := store.AppendEventHistory(ctx, wfID, rec); err != nil {
						t.Fatalf("AppendEventHistory (%s): %v", label, err)
					}
				}
				loaded, err := store.LoadEventHistory(ctx, wfID)
				if err != nil || len(loaded) != len(written) {
					t.Fatalf("LoadEventHistory (%s) = %d records, err %v; want %d", label, len(loaded), err, len(written))
				}
				return written, loaded
			}
			writtenA, loadedA := loadOne("a", "run-aaaa")
			writtenB, loadedB := loadOne("b", "run-bbbb")
			if loadedA[0].RunID != "run-aaaa" || loadedB[0].RunID != "run-bbbb" {
				t.Fatalf("PRECONDITION FAILED: the %s store did not return the send's target: got %q and %q, want run-aaaa and run-bbbb", backend.Name(), loadedA[0].RunID, loadedB[0].RunID)
			}
			// Equal length, same signal, payload and outcome: the target is the only difference.
			if loadedA[0].SignalName != loadedB[0].SignalName || loadedA[0].SignalPayload != loadedB[0].SignalPayload || loadedA[0].Response != loadedB[0].Response || len(loadedA) != len(loadedB) {
				t.Fatalf("PRECONDITION FAILED: the two loaded sends differ in more than their target")
			}
			if waitPathDigest(loadedA) == waitPathDigest(loadedB) {
				t.Errorf("two sends to different runs digest the same after the %s store", backend.Name())
			}
			if waitPathDigest(loadedA) != waitPathDigest(writtenA) || waitPathDigest(loadedB) != waitPathDigest(writtenB) {
				t.Errorf("the %s store changed the path digest of a send: a digest written by the predecessor would not match the successor's", backend.Name())
			}
			if strings.TrimSpace(loadedA[0].RunID) != loadedA[0].RunID {
				t.Errorf("the %s store padded the target: %q", backend.Name(), loadedA[0].RunID)
			}
		})
	}
}
