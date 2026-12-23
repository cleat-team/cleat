package cleat

import "testing"

// TestDeferPhaseForwardsItsValueToTheOption is the one thing the Go method
// does: hand the bool to the host-bound option. cleat#5192.
func TestDeferPhaseForwardsItsValueToTheOption(t *testing.T) {
	var got []bool
	h := NewHostCalls(HostCallsOptions{DeferPhase: func(on bool) { got = append(got, on) }})

	h.DeferPhase(true)
	h.DeferPhase(false)

	if len(got) != 2 || got[0] != true || got[1] != false {
		t.Fatalf("the option saw %v, want [true false]", got)
	}
}

// TestDeferPhaseWithNoOptionIsANoOp: a HostCallsImpl built without the option
// (a unit test, an in-process runner) neither panics nor reports an error.
func TestDeferPhaseWithNoOptionIsANoOp(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	h.DeferPhase(true)
	h.DeferPhase(false)
}
