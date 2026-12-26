package typescript

import (
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4182: the unit of the guarantee is not the loop but the SINGLE native operation.
//
// An endless loop of small operations reaches the interrupt poll between them. One operation that is longer than the
// fuel reserve by itself can only be stopped from inside, and QuickJS polls from inside four of them: the JSON parser, the
// JSON.stringify value walk, the String.prototype.repeat fill and append loops, and the default sort comparison. Every
// other single operation (this file pins Array.prototype.indexOf over a 40M-element holey receiver) has no poll inside it.
//
// Each row runs ONE operation costing more than the budget, with no loop, so the budget ends INSIDE the operation:
//   - rows that contain a poll site must still run the defer;
//   - the residue row must NOT, and the test says so in words, so that an improvement is noticed and DIVERGENCES.md D1
//     and ABI.md are updated rather than left describing a limit that moved.
//
// Each row has its own limit, a tenth of which is the reserve (the table's `limit` field). Each operation costs more than
// the limit, and setup is a fraction of it.
func TestTypeScriptASingleNativeOperationLongerThanTheReserve(t *testing.T) {
	src := "tests/typescript/testdata/workflows/defer_kill_single_op.ts"
	// Each limit was chosen from a measurement (2026-12-14, shipped plugin, this test with -v; the "unwind" figure is the fuel
	// from the soft stop to the end of the run, and the reserve is min(32M, limit/10)):
	//   one_repeat         limit 200M, reserve 20M: unwind 0.04M, largest gap between polls 0.77M, 644 polls. The 8M-character
	//                      repeat costs far more than 200M, so the budget ends inside it.
	//   one_sort           limit 100M, reserve 10M: unwind 6.04M (60% of the reserve), largest gap 10.7M, 4779 polls. Without
	//                      the comparison and the abort the sort used all of the reserve (see the pull request).
	//   one_holey_index_of limit 200M, reserve 20M: ONE poll in the whole run; the 40M-element generic indexOf costs more
	//                      than the limit with nothing polled inside it.
	rows := []struct {
		entry   string
		limit   uint64 // fuel; the reserve is a tenth of it
		defers  bool   // the operation contains a poll site
		residue string
	}{
		{"one_repeat", 200_000_000, true, ""},
		{"one_sort", 100_000_000, true, ""},
		{"one_holey_index_of", 200_000_000, false, "a generic Array.prototype.indexOf over a 40M-element holey receiver has no poll inside it"},
	}
	names := make([]string, len(rows))
	for i, r := range rows {
		names[i] = r.entry
	}
	wasmBytes := buildEntry(t, src, strings.Join(names, ","))
	for _, r := range rows {
		t.Run(r.entry, func(t *testing.T) {
			ctx := context.Background()
			rt, err := engine.NewRuntime(ctx, 0, 0)
			if err != nil {
				t.Fatalf("engine.NewRuntime: %v", err)
			}
			t.Cleanup(func() { _ = rt.Close(ctx) })
			var logs strings.Builder
			logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
			wt, err := engine.NewWasmtimeBackend(ctx, engine.WithWasmtimeInstructionLimit(r.limit), engine.WithWasmtimeLogger(logger))
			if err != nil {
				t.Fatalf("engine.NewWasmtimeBackend: %v", err)
			}
			caller := &recordingCaller{}
			e := engine.NewEngine(rt, caller,
				engine.WithWorkflowID("wf-single-op-"+r.entry), engine.WithDefName(r.entry), engine.WithDefVersion(1),
				engine.WithBackends(engine.WasmtimeLanguages, wt), engine.WithLogger(logger))
			engine.MeasureInterrupt()
			_, _, _, _, _, err = e.Execute(ctx, wasmBytes, r.entry, []byte(`{}`))
			polls, gap, _, unwind, unwindFuel := engine.InterruptStats()
			t.Logf("%s: polls=%d maxGapFuel=%d (whole run) unwind=%s unwindFuel=%d of a %d reserve; err=%s", r.entry, polls, gap, unwind, unwindFuel, min(32*1024*1024, r.limit/10), firstErrLine(err))
			if err == nil || !strings.Contains(err.Error(), "instruction limit") {
				t.Fatalf("the operation was not stopped by the instruction limit (it finished, or setup alone used the budget): %v", err)
			}
			got := caller.snapshot()
			if r.defers {
				if want := []string{"probe/loop", "inventory/cleanup"}; !reflect.DeepEqual(got, want) {
					t.Fatalf("recorded %v, want %v. Without probe/loop setup used the budget; without inventory/cleanup the poll inside the operation did not fire before the hard trap. logs=%s err=%v", got, want, logs.String(), err)
				}
				return
			}
			if want := []string{"probe/loop"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("the residue changed: recorded %v, want %v.\n\nIf inventory/cleanup is there, %s no longer holds: that is an improvement, not a breakage. "+
					"Update this test, DIVERGENCES.md D1 and the limit paragraph in ABI.md.", got, want, r.residue)
			}
			if !strings.Contains(logs.String(), "could not be run") {
				t.Fatalf("the drain neither ran the defers nor reported failing to. Logs:\n%s", logs.String())
			}
		})
	}
}

func firstErrLine(err error) string {
	if err == nil {
		return "<nil>"
	}
	s, _, _ := strings.Cut(err.Error(), "\n")
	return s
}
