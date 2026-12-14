//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// The defer-suspension rule (ABI.md section 2.10c, cleat#4183), held for every SDK that runs under this package.
//
// One rule, and it depends on WHO runs the drain, because only one of the two drains is ever resumed:
//   - R1: a drain the GUEST runs (the entry wrapper, after the workflow body returned or threw) stops at the first
//     defer body that suspends. The segment returns the suspension, and the wake finishes that body and then runs the
//     rest.
//   - R2: a drain the HOST runs (a defer segment, or after a kill) continues past a body that suspends, because
//     nothing resumes a host drain and stopping consumes cleanup that nothing will run.
//
// The engine enforces neither (inDeferDrain and guestDrainIsExempt let every drain call through), so conformance is
// each SDK's own and this file is what holds it. The Rust, Java and Python tests in this package call
// runDeferSuspensionArms and assertDeferSuspensionRule. tests/typescript and tests/csharp cannot import them and copy
// the want-lists below with the comment
//
//	// keep in sync: engine/defer_suspension_rule_test.go deferSuspensionWant* (H, G1, G2, All, Reason, Result)
//
// There are SIX want-lists and every copy carries all six: deferSuspensionWantH, deferSuspensionWantG1,
// deferSuspensionWantG2, deferSuspensionWantAll, deferSuspensionWantReason and deferSuspensionWantResult.
var (
	deferSuspensionWantH      = []string{"newer_before", "older"}
	deferSuspensionWantG1     = []string{"body", "newer_before"}
	deferSuspensionWantG2     = []string{"newer_after", "older"}
	deferSuspensionWantAll    = []string{"body", "newer_before", "newer_after", "older"} // G1 then G2: each call once
	deferSuspensionWantReason = "cleat_sleep(60000ms)"                                   // observed on arm H, see the PR
	deferSuspensionWantResult = map[string]any{"result": "done"}
)

// H is its own workflow. G1 and G2 are ONE workflow: G2 replays G1's history, and workflow identity feeds
// deterministic guest values, so a wake under another ID than the segment it resumes is not a wake of that workflow.
const (
	deferSuspensionWorkflowH = "wf-defer-suspension-rule-h"
	deferSuspensionWorkflowG = "wf-defer-suspension-rule-g"
)

// deferSuspensionArm is one arm's full observation.
type deferSuspensionArm struct {
	Name      string         // "H", "G1", "G2"
	Err       error          //
	Suspended *SuspendResult // nil if not suspended
	Result    any            // json.Unmarshal of RawResult; nil if none or undecodable
	RawResult string
	Ops       []string
	History   []EventRecord
	Pre       string // the bracketed preconditions, logged with the observation
}

func (a deferSuspensionArm) reason() string {
	if a.Suspended == nil {
		return ""
	}
	return a.Suspended.Reason
}

// runDeferSuspensionArms runs arms H, G1 and G2 of the fixture on wasmBytes through a wasmtime backend registered for
// langs, and logs every arm's full observation (preconditions in brackets) before returning. Each arm gets a fresh
// runtime, backend and recording caller: the backend carries per-execution state (the defer phase, the budget), so
// sharing one would let arm H's defer phase leak into G1.
func runDeferSuspensionArms(t *testing.T, wasmBytes []byte, langs []string, entry string, input []byte) (h, g1, g2 deferSuspensionArm) {
	t.Helper()
	ctx := context.Background()

	newEng := func(caller *mockCaller, workflowID string, opts ...EngineOption) *Engine {
		rt, err := NewRuntime(ctx, 0, 0)
		if err != nil {
			t.Fatalf("NewRuntime: %v", err)
		}
		t.Cleanup(func() { rt.Close(ctx) })
		wt, err := NewWasmtimeBackend(ctx)
		if err != nil {
			t.Fatalf("NewWasmtimeBackend: %v", err)
		}
		t.Cleanup(func() { wt.Close(ctx) })
		return NewEngine(rt, caller, append([]EngineOption{WithBackends(langs, wt), WithWorkflowID(workflowID)}, opts...)...)
	}
	observe := func(name, pre string, caller *mockCaller, result string, hist []EventRecord, susp *SuspendResult, err error) deferSuspensionArm {
		a := deferSuspensionArm{Name: name, Err: err, Suspended: susp, RawResult: result, Ops: operationsCalled(caller), History: hist, Pre: pre}
		if result != "" {
			var v any
			if json.Unmarshal([]byte(result), &v) == nil {
				a.Result = v
			}
		}
		return a
	}

	// H: a defer segment with an empty history. The body's own call is refused, so the execution is already
	// suspended before the host drain starts; the Reason is what shows NEWER reached its sleep.
	cH := &mockCaller{}
	res, hist, susp, _, _, err := newEng(cH, deferSuspensionWorkflowH, WithDeferPhase()).Execute(ctx, wasmBytes, entry, json.RawMessage(input))
	h = observe("H", "[arm=H wf="+deferSuspensionWorkflowH+" defer_phase=yes history=0 clock=real]", cH, res, hist, susp, err)

	// G1: an ordinary first segment.
	cG1 := &mockCaller{}
	res, hist, susp, _, _, err = newEng(cG1, deferSuspensionWorkflowG).Execute(ctx, wasmBytes, entry, json.RawMessage(input))
	g1 = observe("G1", "[arm=G1 wf="+deferSuspensionWorkflowG+" defer_phase=no history=0 clock=real]", cG1, res, hist, susp, err)

	// G2: the wake. Same workflow as G1, G1's history, and a clock an hour on so the sleep has elapsed. Run even if G1
	// misbehaved: observe everything, then judge.
	cG2 := &mockCaller{}
	clock := func() int64 { return time.Now().Add(time.Hour).UnixMilli() }
	res, hist, susp, _, _, err = newEng(cG2, deferSuspensionWorkflowG, WithClock(clock)).Replay(ctx, wasmBytes, entry, json.RawMessage(input), g1.History)
	g2 = observe("G2", fmt.Sprintf("[arm=G2 wf=%s defer_phase=no history=%d clock=+1h]", deferSuspensionWorkflowG, len(g1.History)), cG2, res, hist, susp, err)

	for _, a := range []deferSuspensionArm{h, g1, g2} {
		t.Logf("%s err=%v suspended=%t reason=%q result=%s ops=%v", a.Pre, a.Err, a.Suspended != nil, a.reason(), a.RawResult, a.Ops)
	}
	return h, g1, g2
}

// assertDeferSuspensionRule checks all three arms with t.Errorf, naming the SDK, the arm and the rule on each
// departure. The two preconditions are t.Fatalf UNMEASURED: a run that failed to reach them measured nothing.
func assertDeferSuspensionRule(t *testing.T, sdk string, h, g1, g2 deferSuspensionArm) {
	t.Helper()

	var pre []string
	if g1.Suspended == nil {
		pre = append(pre, fmt.Sprintf("%s arm G1: the sleep completed in the first segment (not suspended), so nothing was measured", sdk))
	}
	if slices.Contains(h.Ops, "body") {
		pre = append(pre, fmt.Sprintf("%s arm H: the body's call was not refused (ops=%v contain \"body\"), so arm H did not reach a host drain", sdk, h.Ops))
	}
	if len(pre) > 0 {
		t.Fatalf("PRECONDITION FAILED (UNMEASURED): %s", strings.Join(pre, "; "))
	}

	fail := func(a deferSuspensionArm, rule, format string, args ...any) {
		t.Errorf("%s arm %s (%s): %s", sdk, a.Name, rule, fmt.Sprintf(format, args...))
	}
	isPrefix := func(got, want []string) bool { return len(got) < len(want) && slices.Equal(got, want[:len(got)]) }
	isExtended := func(got, want []string) bool { return len(got) > len(want) && slices.Equal(got[:len(want)], want) }

	// H (R2): the host drain continues past NEWER.
	if h.Err != nil {
		fail(h, "R2", "err = %v, want nil", h.Err)
	}
	if h.Suspended == nil {
		fail(h, "R2", "not suspended, want a suspension with reason %q", deferSuspensionWantReason)
	} else if h.reason() != deferSuspensionWantReason {
		fail(h, "R2", "reason = %q, want %q (the sleep in NEWER was not reached)", h.reason(), deferSuspensionWantReason)
	}
	if !slices.Equal(h.Ops, deferSuspensionWantH) {
		msg := ""
		if isPrefix(h.Ops, deferSuspensionWantH) {
			msg = ": a host drain stopped at the suspending body and the later bodies were consumed unrun"
		}
		fail(h, "R2", "ops = %v, want %v%s", h.Ops, deferSuspensionWantH, msg)
	}

	// G1 (R1): the guest drain stops at NEWER.
	if g1.Err != nil {
		fail(g1, "R1", "err = %v, want nil", g1.Err)
	}
	if g1.reason() != deferSuspensionWantReason {
		fail(g1, "R1", "reason = %q, want %q", g1.reason(), deferSuspensionWantReason)
	}
	if !slices.Equal(g1.Ops, deferSuspensionWantG1) {
		msg := ""
		if isExtended(g1.Ops, deferSuspensionWantG1) {
			msg = ": a guest drain continued past the suspending body"
		}
		fail(g1, "R1", "ops = %v, want %v%s", g1.Ops, deferSuspensionWantG1, msg)
	}

	// G2 (R1): the wake finishes NEWER, then runs OLDER, once each.
	if g2.Err != nil {
		fail(g2, "R1", "err = %v, want nil", g2.Err)
	}
	if g2.Suspended != nil {
		fail(g2, "R1", "suspended again (reason %q), want a completed run", g2.reason())
	}
	if !reflect.DeepEqual(g2.Result, deferSuspensionWantResult) {
		fail(g2, "R1", "result = %q (decoded %v), want %v", g2.RawResult, g2.Result, deferSuspensionWantResult)
	}
	if !slices.Equal(g2.Ops, deferSuspensionWantG2) {
		fail(g2, "R1", "ops = %v, want %v", g2.Ops, deferSuspensionWantG2)
	}

	// Across the two segments, each call happens once.
	if all := append(slices.Clone(g1.Ops), g2.Ops...); !slices.Equal(all, deferSuspensionWantAll) {
		fail(g2, "R1", "G1 ops then G2 ops = %v, want %v (each call once across the two segments)", all, deferSuspensionWantAll)
	}
}

func TestGoDeferSuspensionRule(t *testing.T) {
	wasmBytes, err := os.ReadFile(buildFixtureWasm(t, "deferfunc"))
	if err != nil {
		t.Fatalf("reading fixture: %v", err)
	}
	h, g1, g2 := runDeferSuspensionArms(t, wasmBytes, WasmtimeLanguages, "defer_suspends_in_drain", []byte(`{}`))
	assertDeferSuspensionRule(t, "go", h, g1, g2)
}
