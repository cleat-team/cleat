package wasmtest_test

import (
	"os"
	"testing"

	"github.com/cleat-team/cleat/cleat/wasmtest"
)

func TestTheSDKHarnessContractNeedsNoEngineTypes(t *testing.T) {
	guest, err := os.ReadFile("testdata/guest.wasm")
	if err != nil {
		t.Fatal(err)
	}
	env := wasmtest.NewWasmTestEnv(t)
	t.Cleanup(env.Close)

	// The explicit return type makes the compiler enforce the history's SDK type.
	execute := func() (string, []wasmtest.Event, error) {
		return env.Execute(t, guest, "run", "{}")
	}
	_, history, err := execute()
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 {
		t.Fatalf("got %d events, want one", len(history))
	}
	event := history[0]
	if event.Step != 0 || event.EventType != "call" || event.Service != "catalog" || event.Op != "LookupItem" {
		t.Fatalf("got step %d %s %s.%s, want step 0 call catalog.LookupItem", event.Step, event.EventType, event.Service, event.Op)
	}
	if _, err := env.Replay(t, guest, "run", "{}", history); err != nil {
		t.Fatal(err)
	}
	if _, err := env.ExecuteAndReplay(t, guest, "run", "{}"); err != nil {
		t.Fatal(err)
	}
}
