//go:build cgo

package runner

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// resumableWat calls cleat_wait_for_event_resumable twice. The first call is a fresh wait: with an update pending, check F answers code 9 and writes
// "D,K" — the absolute deadline and the attempt — into the output buffer, and a real SDK's adapter parses those and calls again with them. This
// module does not parse: the engine clock is pinned at S0, so the deadline the engine hands back is S0+3600000 and the attempt is 0, and the
// second call passes exactly those. The pair the runner compares is still the engine's — pair_out is read from the answer the engine wrote, pair_in
// from the second call's arguments — and the mismatch control below is what proves the comparison can fail.
const resumableDeadline = 4102444800000 + 3600000

func resumableWat() string {
	return fmt.Sprintf(`(module
  (import "env" "cleat_wait_for_event_resumable" (func $wait (param i32 i32 i32 i32 i32 i32 i32 i32 i64 i64 i64 i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 16) "conformance")
  (data (i32.const 64) "claim")
  (data (i32.const 96) "{}")
  (data (i32.const 128) "approve")
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $wait (i32.const 16) (i32.const 11) (i32.const 64) (i32.const 5) (i32.const 96) (i32.const 2)
                      (i32.const 128) (i32.const 7) (i64.const 3600000) (i64.const 0) (i64.const 0)
                      (i32.const 512) (i32.const 1024)))
    (drop (call $wait (i32.const 16) (i32.const 11) (i32.const 64) (i32.const 5) (i32.const 96) (i32.const 2)
                      (i32.const 128) (i32.const 7) (i64.const 3600000) (i64.const %d) (i64.const 0)
                      (i32.const 2048) (i32.const 1024)))
    (i64.const 0)))`, resumableDeadline)
}

// resumableTargets is every target dispatch of the resumable wait in a run's trace, in order.
func resumableTargets(raw []guard.Dispatch) []guard.Dispatch {
	var out []guard.Dispatch
	for _, d := range raw {
		if d.Kind == "dispatch" && d.Identity == "core:cleat_wait_for_event_resumable" {
			out = append(out, d)
		}
	}
	return out
}

// TestForwardedPairsReentry: a pending update makes the resumable wait answer code 9 and re-enter, and the re-entry's pair_in equals the re-entry's
// own pair_out, deadline and attempt. Without the update the wait dispatches once and there is no pair to forward — which is what makes the update
// load-bearing rather than decoration.
//
// The runner's checkPairs is then driven over the same real dispatch list (the wait writes no step brackets, so the trace has no path to hang it
// on), and the mismatch control corrupts the second pair_in: the named pair_in departure is what proves the comparison, since (a) and (b) hold
// whether or not it is called.
func TestForwardedPairsReentry(t *testing.T) {
	ctx := context.Background()
	wasm := mustWat(t, resumableWat())
	updates := NewUpdateStore()
	updates.Enqueue("r1", "u", `{}`)
	plugins := NewPlugins()
	plugins.ClaimFoundAfter = 100 // never claims: every claim answers found:false, so the loop re-enters on the update
	signals := NewSignalStore()
	signals.Deliver("approve", "{}")

	out, err := Run(ctx, wasm, Input{Nonce: "npair", Updates: updates, Plugins: plugins, Signals: signals})
	if err != nil {
		t.Fatal(err)
	}
	targets := resumableTargets(out.Raw)
	if len(targets) < 2 {
		t.Fatalf("the wait dispatched its target %d time(s), want at least 2 (the re-entry): %v", len(targets), targets)
	}
	if targets[0].ABICode == nil || *targets[0].ABICode != 9 {
		t.Errorf("the first dispatch answered code %v, want the update-pending code 9", targets[0].ABICode)
	}
	if targets[0].PairOut == nil {
		t.Fatalf("the re-entry recorded no pair_out")
	}
	if targets[1].PairIn == nil || *targets[1].PairIn != *targets[0].PairOut {
		t.Errorf("the re-entry's pair_in %+v, the re-entry's pair_out %+v: the pair was not forwarded", targets[1].PairIn, targets[0].PairOut)
	}

	// (c) Without the update neither call answers code 9: the pair assertions above are therefore about the update and not about the module calling
	// twice. (The module calls twice either way, so the count cannot make this point; the code can.)
	bare, err := Run(ctx, wasm, Input{Nonce: "npair", Plugins: NewPlugins(), Signals: NewSignalStore()})
	if err != nil {
		t.Fatal(err)
	}
	for i, d := range resumableTargets(bare.Raw) {
		if d.ABICode != nil && *d.ABICode == 9 {
			t.Errorf("with no update dispatch %d answered code 9", i)
		}
	}

	// (b) and (d): checkWant — the wired path, so deleting the call it makes is what the mutation below reddens — over the real dispatch list, then
	// over a copy whose second pair_in is corrupted. A wake tuple's trace has no step brackets, so the observation is hand-built: the step list is
	// the case's own and Inside[path] holds the real dispatches.
	e := &Env{Tree: loadTree(t), SDK: "go"}
	c := guard.Case{ID: "pairs/hand-built", Steps: []guard.Step{{Op: "wait_for_event_resumable"}}}
	observe := func(dispatches []guard.Dispatch) observation {
		return observation{
			steps:  flatten(c.Steps),
			tokens: guard.TokenResult{Inside: map[string][]guard.Dispatch{"0": dispatches}},
		}
	}
	if got := e.checkWant(guard.Tuple{SDK: "go", Mode: "fresh"}, c, c.Steps, observe(targets), observe(targets), guard.Effects{}, nil); len(got) != 0 {
		t.Errorf("the real dispatch list produced %v, want no pair departure", got)
	}
	corrupt := append([]guard.Dispatch(nil), targets...)
	if corrupt[1].PairIn == nil {
		t.Fatalf("the re-entry has no pair_in to corrupt")
	}
	wrong := *corrupt[1].PairIn
	wrong.Attempt++
	corrupt[1].PairIn = &wrong
	got := e.checkWant(guard.Tuple{SDK: "go", Mode: "fresh"}, c, c.Steps, observe(corrupt), observe(corrupt), guard.Effects{}, nil)
	var pairs []guard.Departure
	for _, d := range got {
		if d.Assertion == "pair_in@0" {
			pairs = append(pairs, d)
		}
	}
	if len(pairs) != 1 || !strings.Contains(string(pairs[0].Observed), "I.deadline-unchanged is not earned") {
		t.Errorf("the corrupted pair: %v, want one pair_in@0 departure naming I.deadline-unchanged", got)
	}
}
