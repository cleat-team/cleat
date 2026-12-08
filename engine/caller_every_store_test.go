package engine

import "testing"

// cleat#4514. CallerRecordingStore is asserted at RUN TIME by the poll sites' callers (the handlers), exactly as SignalIdempotencyStore is: a store
// that stops implementing it does not fail to build -- the request is admitted with no caller, the poll site copies "" onto the event, and nothing
// anywhere reports it. Every existing store test still passes, because a row with no caller is what most of them write.
//
// registeredBackends is the right population: it is exactly the stores this repo claims to support, and it grows when a dialect is added. The
// interface landed with an implementation on all three real stores (cleat#4764, #4772, #4773, #4774); this guard's job is to keep it that way.
//
// An empty registeredBackends would make this pass vacuously, so it is a Fatal, not an Errorf.
func TestEveryRealStoreCanRecordACaller(t *testing.T) {
	if len(registeredBackends) == 0 {
		t.Fatal("no registered backends; this guard would pass vacuously")
	}
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			if _, ok := store.(CallerRecordingStore); !ok {
				t.Errorf("%T does not implement CallerRecordingStore.\n\n"+
					"The interface is asserted at run time, so this does not break the build -- "+
					"the handlers quietly admit the request with no caller and the poll sites copy an "+
					"empty string onto the history event, so the record looks exactly like one made "+
					"before cleat#4514 (cleat#4514).", store)
			}
		})
	}
}
