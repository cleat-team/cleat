package typescript

import (
	"context"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// loopMarkingCaller is a recordingCaller that restarts the poll-gap measurement when the guest reaches probe/loop, so the
// statistics cover the LOOP and not the setup before it. Setup is not small and is not polled the same way: building 200k
// objects crosses QuickJS's cycle collector, one native operation of about 860 fuel per live object (172M at 200k objects,
// measured 2026-12-14), which the loop does not repeat. The first poll after the marker only sets the baseline, so the
// LEADING interval (marker to first poll) is censored; it is bounded by the first iteration of the loop and not measured.
type loopMarkingCaller struct{ recordingCaller }

func (c *loopMarkingCaller) Call(ctx context.Context, service, operation, payload string) (string, error) {
	out, err := c.recordingCaller.Call(ctx, service, operation, payload)
	if service == "probe" && operation == "loop" {
		engine.MeasureInterrupt()
	}
	return out, err
}

// interruptShapes is every endless shape in testdata/workflows/defer_kill_shapes.ts, as ABI entry names (cleat#4182).
// The acceptance test and the poll-gap measurement both read it, so a shape cannot be dropped from one and kept in the
// other. TestTypeScriptEveryEndlessShapeIsInTheTable fails when this list and the file disagree.
var interruptShapes = []string{
	"spin_loop",
	"spin_json",
	"spin_string",
	"spin_native",
	"spin_string_probe",
	"spin_string_big",
	"spin_concat",
	"spin_compare",
	"spin_bigint",
	"spin_spread",
	"spin_generic_receiver",
	"spin_json_parse_error",
	"spin_regex_scan",
	"spin_regex_backtrack",
	"spin_shift",
	"spin_join",
	"spin_split",
	"spin_sort",
	"spin_stringify",
	"spin_keys",
	"spin_indexof",
	"spin_typed_slice",
	"spin_typed_sort_cmp",
	"spin_stringify_flat",
	"spin_json_flat",
	"spin_json_small",
}

// shapeBudget is the kill budget a shape runs under, on each arm. Most shapes fit the default; the two that build or
// walk a payload of 200k objects need more, and get it here rather than being cut down (cleat#4182 review: the 26.2M
// before-gap came from a 200k-object parse, so the row that answers for it has to be that parse).
//
// The fuel reserve is min(32M, limit/10), so any limit from 320M up keeps the same 32M reserve and the figures stay
// comparable between rows.
type shapeBudget struct {
	fuel  uint64
	epoch time.Duration
}

var defaultShapeBudget = shapeBudget{fuel: 400_000_000, epoch: 800 * time.Millisecond}

var shapeBudgets = map[string]shapeBudget{
	"spin_json":           {fuel: 12_000_000_000, epoch: 6 * time.Second},
	"spin_json_flat":      {fuel: 12_000_000_000, epoch: 6 * time.Second},
	"spin_stringify_flat": {fuel: 12_000_000_000, epoch: 6 * time.Second},
}

// fuelResidue lists the shapes that lose their defers on the FUEL arm, and why. Every other row, on both arms, runs the
// defer. A row here is asserted to lose it, so an improvement is noticed (and DIVERGENCES.md D1 updated) rather than left
// describing a limit that moved.
//
// spin_json parses a 200k-object payload and drops the 200k-object result on every iteration. Releasing that graph is ONE
// native operation: about 860 fuel per object, 172M for 200k objects (freeing 200k live objects, measured 2026-12-14 on
// the control build as well as the shipped one: `a.length = 0` over 200k objects, gap 162M and 172M), with no poll
// inside it. The fuel reserve is at most 32M, so the budget ends inside a release (or the unwind frees the half-built
// result of an interrupted parse, which costs as much) and the hard trap ends the guest. The epoch arm's reserve is 120 ms
// at least, an order above the 13 ms such a release takes, so it keeps its defers (asserted).
var fuelResidue = map[string]string{
	"spin_json": "dropping a 200k-object JSON.parse result is one native release of about 172M fuel, over the 32M reserve",
}

func budgetFor(shape string) shapeBudget {
	if b, ok := shapeBudgets[shape]; ok {
		return b
	}
	return defaultShapeBudget
}
