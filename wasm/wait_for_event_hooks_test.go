package wasm

import "testing"

// TestWaitForEventImportsBothWaitHooks pins why the plain core:cleat_wait_for_event import is never dispatched from a Go module (cleat#5181).
//
// A workflow that calls WaitForEvent gets BOTH imports: the plain one (fieldImports maps the method to it) and the resumable one
// (compositeRequires adds it). The Go adapter therefore sets both hooks, and HostCallsImpl.WaitForEvent takes the resumable branch first
// (cleat/runtime_signals.go), so the plain hook is never called on a worker. tests/hostcalls/guard's permanentFor cites the plain assertion below as the
// record of that; this test fails if wasm/usage.go stops pairing the imports, which is the day the record would turn false.
func TestWaitForEventImportsBothWaitHooks(t *testing.T) {
	u := pluginUsage(t, "waitfor")
	if !u.Used["cleat_wait_for_event"] {
		t.Error(`a workflow that calls WaitForEvent does not import "cleat_wait_for_event"`)
	}
	if !u.Used["cleat_wait_for_event_resumable"] {
		t.Error("a workflow that calls WaitForEvent does not import the resumable wait, so its plain hook would be the one dispatched")
	}
}
