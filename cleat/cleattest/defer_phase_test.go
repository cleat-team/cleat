package cleattest

import "testing"

// TestDeferPhaseIsWiredAndRecordsTheLastValue: the bracket is a host call the
// in-process environment answers without recording an event. cleat#5192.
func TestDeferPhaseIsWiredAndRecordsTheLastValue(t *testing.T) {
	e := NewTestEnv()
	h := e.H()

	h.DeferPhase(true)
	if !e.deferPhaseOn {
		t.Fatal("DeferPhase(true) did not reach the environment")
	}
	h.DeferPhase(false)
	if e.deferPhaseOn {
		t.Fatal("DeferPhase(false) did not reach the environment")
	}
}
