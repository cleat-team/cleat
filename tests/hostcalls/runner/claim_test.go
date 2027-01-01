//go:build cgo

package runner

import (
	"context"
	"testing"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// waitForEventWat claims through cleat_wait_for_event once and returns. The engine's claim/register/re-claim loop is inside the host call, so one
// import is one run of the loop, and the claim fake's counter is where the loop's two claims are read. The module returns a fixed word: a claimed
// event's length is in the return word's top byte, but the guest's result is a buffer, not that word, so the length is read off the claim fake's
// answer rather than through the module.
const waitForEventWat = `(module
  (import "env" "cleat_wait_for_event" (func $wait (param i32 i32 i32 i32 i32 i32 i32 i32 i64 i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 16) "conformance")
  (data (i32.const 64) "claim")
  (data (i32.const 96) "{}")
  (data (i32.const 128) "approve")
  (func (export "run") (param i32 i32 i32 i32) (result i64) (local i64)
    (local.set 4 (call $wait (i32.const 16) (i32.const 11) (i32.const 64) (i32.const 5) (i32.const 96) (i32.const 2)
                            (i32.const 128) (i32.const 7) (i64.const 3600000) (i32.const 512) (i32.const 1024)))
    (i64.and (local.get 4) (i64.const -4294967296))))`

// TestClaimLateIsReachableFromACase: the claim counter is settable by a case's own `host.stores`, not only by Go. A case selecting
// `claim-late` gets a `Plugins` whose first claim answers `found:false`, so the engine's loop registers and awaits and the second claim finds —
// which is the shape S4c's `durable-wait-for-event` and its resumable sibling need. A bare `plugin` selection stays found-on-the-first-claim, which
// is what a case measuring an immediate answer wants.
//
// This goes through newStores, the path a case's tuple takes, rather than setting the field directly: the field being settable is not the claim,
// the case reaching it is.
func TestClaimLateIsReachableFromACase(t *testing.T) {
	e := &Env{SDK: "go", Tree: loadTree(t)}
	for _, tc := range []struct {
		store  string
		claims int
	}{
		{"plugin", 1},     // the first claim finds: the loop never registers
		{"claim-late", 2}, // the first claim misses, so the loop awaits and re-claims
	} {
		t.Run(tc.store, func(t *testing.T) {
			block, err := parseHost(guard.Host{Stores: []string{tc.store}})
			if err != nil {
				t.Fatal(err)
			}
			st := e.newStores(block, nil)
			if st.Plugins == nil {
				t.Fatalf("%s built no plugin store", tc.store)
			}
			// A queued delivery makes the loop go round after a not-found claim; without it the await suspends.
			st.Signals = NewSignalStore()
			st.Signals.Deliver("approve", "{}")
			out, err := Run(context.Background(), mustWat(t, waitForEventWat), Input{Nonce: "nc", Plugins: st.Plugins, Signals: st.Signals})
			if err != nil {
				t.Fatal(err)
			}
			if out.Suspension != nil {
				t.Fatalf("the run suspended at %q", out.Suspension.Reason)
			}
			if got := st.Plugins.Claims(); got != tc.claims {
				t.Errorf("claims = %d, want %d: the %s store did not set the claim shape a case expects", got, tc.claims, tc.store)
			}
		})
	}
	// A name the runner has no store for is refused by name, so a typo is a case error and not a plugin store silently absent.
	if _, err := parseHost(guard.Host{Stores: []string{"claim-late!"}}); err == nil {
		t.Error("an unknown store name was accepted")
	}
}

// TestClaimFakeFoundThenTrue: conformance/claim answers `{"found":false}` for the first ClaimFoundAfter claims and a claimed event after them, so
// the engine's loop re-claims and the second claim finds the event. The queued signal delivery is what makes the loop go round: without it the
// await after the first claim suspends the run and the second claim never happens.
//
// The negative control is conformance/echo, which answers `{"ok":true}`: the engine refuses it as "no boolean \"found\" field", so the two claims
// below are the fake's doing and not the engine's, and the loop's own await-suspends-without-a-delivery half is measured on its own.
func TestClaimFakeFoundThenTrue(t *testing.T) {
	ctx := context.Background()
	wasm := mustWat(t, waitForEventWat)

	plugins := NewPlugins()
	plugins.ClaimFoundAfter = 1
	signals := NewSignalStore()
	signals.Deliver("approve", "{}")
	out, err := Run(ctx, wasm, Input{Nonce: "nc", Plugins: plugins, Signals: signals})
	if err != nil {
		t.Fatal(err)
	}
	if out.Suspension != nil {
		t.Fatalf("the run suspended at %q: the delivery did not answer the await after the first claim", out.Suspension.Reason)
	}
	if got := plugins.Claims(); got != 2 {
		t.Errorf("claims = %d, want 2: one not-found, one found", got)
	}
	if got := keysOf(out.Accesses, "plugin"); len(got) != 2 || got[0] != PluginName+"/"+PluginClaim || got[1] != got[0] {
		t.Errorf("plugin accesses = %v, want two claims", got)
	}

	// One not-found claim and no delivery: the loop's await suspends the run, so there is exactly one claim and no event. This is what makes the
	// queued delivery load-bearing rather than decoration.
	suspended := NewPlugins()
	suspended.ClaimFoundAfter = 5
	out, err = Run(ctx, wasm, Input{Nonce: "nc", Plugins: suspended, Signals: NewSignalStore()})
	if err != nil {
		t.Fatal(err)
	}
	if out.Suspension == nil {
		t.Error("with no delivery queued the run did not suspend: the loop did not reach its await")
	}
	if got := suspended.Claims(); got != 1 {
		t.Errorf("claims = %d, want 1 before the await", got)
	}

	// The negative control: the echo fake has no `found` field, so the call is refused with the engine's own message and no claim is counted.
	echo := NewPlugins()
	out, err = Run(ctx, mustWat(t, pluginCallWat("cleat_wait_for_event", PluginEcho)), Input{Nonce: "nc", Plugins: echo})
	if err != nil {
		t.Fatal(err)
	}
	if got := echo.Claims(); got != 0 {
		t.Errorf("the echo control claimed %d times through conformance/claim, want 0", got)
	}
}

// TestClaimLateTwiceIsReachableFromACase: `claim-late-2` (cleat#5183) sets two not-found claims before the found one, and `claim-late` stays at one, so
// the two shapes are different knobs of one fake and a case reaches each by name.
func TestClaimLateTwiceIsReachableFromACase(t *testing.T) {
	e := &Env{SDK: "go", Tree: loadTree(t)}
	for store, want := range map[string]int{"plugin": 0, "claim-late": 1, "claim-late-2": 2} {
		block, err := parseHost(guard.Host{Stores: []string{store}})
		if err != nil {
			t.Fatal(err)
		}
		st := e.newStores(block, nil)
		if st.Plugins == nil {
			t.Fatalf("%s built no plugin store", store)
		}
		if st.Plugins.ClaimFoundAfter != want {
			t.Errorf("%s: ClaimFoundAfter = %d, want %d", store, st.Plugins.ClaimFoundAfter, want)
		}
	}
}
