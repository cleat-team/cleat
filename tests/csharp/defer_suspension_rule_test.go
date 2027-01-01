//go:build cgo

package csharp

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// The defer-suspension rule (ABI.md section 2.10c, cleat#4183) for the C# SDK.
//
//   - R1: a drain the GUEST runs stops at the first defer body that suspends; the wake finishes that body, then runs the rest.
//   - R2: a drain the HOST runs continues past a body that suspends.
//
// The fixture is the conformance entry defer_suspends_in_drain (packages/cleat-csharp/conformance/GroupDefer.cs). Not exercised here:
// the error path (EntryHost.Run's catch), a second suspension kind, a pending-child await inside a drain (R1 since cleat#5185) and O2 (a body that
// catches its own suspension). They are in defer_suspension_arms_test.go; the managed test
// ADeferThatSuspendsOnTheFailurePathTurnsItIntoASuspension also holds the error path.

// keep in sync: engine/defer_suspension_rule_test.go deferSuspensionWant* (H, G1, G2, All, Reason, Result)
var (
	deferSuspensionWantH      = []string{"newer_before", "older"}
	deferSuspensionWantG1     = []string{"body", "newer_before"}
	deferSuspensionWantG2     = []string{"newer_after", "older"}
	deferSuspensionWantAll    = []string{"body", "newer_before", "newer_after", "older"} // G1 then G2: each call once
	deferSuspensionWantReason = "cleat_sleep(60000ms)"                                   // observed on arm H, see the PR
	deferSuspensionWantResult = map[string]any{"result": "done"}
)

// H is its own workflow. G1 and G2 are ONE workflow: G2 replays G1's history under the same identity.
const (
	deferSuspensionWorkflowH = "wf-defer-suspension-rule-h"
	deferSuspensionWorkflowG = "wf-defer-suspension-rule-g"
)

type csDeferSuspensionArm struct {
	Name   string
	Pre    string // the bracketed preconditions, logged with the observation
	Res    conformanceResult
	Result any // json.Unmarshal of Res.Result; nil if none or undecodable
	Ops    []string
}

func (a csDeferSuspensionArm) reason() string {
	if a.Res.Suspended == nil {
		return ""
	}
	return a.Res.Suspended.Reason
}

// opNames is the bare operation name of each recorded call, in order: the want-lists hold bare names.
func opNames(res conformanceResult) []string {
	out := []string{}
	for _, c := range res.Calls {
		out = append(out, c.Operation)
	}
	return out
}

func TestCSharpDeferSuspensionRule(t *testing.T) {
	const entry = "defer_suspends_in_drain"
	observe := func(name, pre string, res conformanceResult) csDeferSuspensionArm {
		a := csDeferSuspensionArm{Name: name, Pre: pre, Res: res, Ops: opNames(res)}
		if res.Result != "" {
			var v any
			if json.Unmarshal([]byte(res.Result), &v) == nil {
				a.Result = v
			}
		}
		return a
	}

	// H: a defer segment with an empty history. The body's own call is refused, so the Reason is what shows NEWER reached its sleep.
	h := observe("H", "[arm=H sdk=csharp wf="+deferSuspensionWorkflowH+" defer_phase=yes history=0 clock=real]",
		runConformanceEntry(t, entry, entryRun{WorkflowID: deferSuspensionWorkflowH, Options: []engine.EngineOption{engine.WithDeferPhase()}}))

	// G1: an ordinary first segment.
	g1 := observe("G1", "[arm=G1 sdk=csharp wf="+deferSuspensionWorkflowG+" defer_phase=no history=0 clock=real]",
		runConformanceEntry(t, entry, entryRun{WorkflowID: deferSuspensionWorkflowG}))

	// G2: the wake, with a clock an hour on. A nil Replay would run a FRESH execution, so it is never nil.
	hist := g1.Res.History
	if hist == nil {
		hist = []engine.EventRecord{}
	}
	g2 := observe("G2", fmt.Sprintf("[arm=G2 sdk=csharp wf=%s defer_phase=no history=%d clock=+1h]", deferSuspensionWorkflowG, len(hist)),
		runConformanceEntry(t, entry, entryRun{
			WorkflowID: deferSuspensionWorkflowG,
			Replay:     hist,
			Options:    []engine.EngineOption{engine.WithClock(func() int64 { return time.Now().Add(time.Hour).UnixMilli() })},
		}))

	for _, a := range []csDeferSuspensionArm{h, g1, g2} {
		t.Logf("%s err=%v suspended=%t reason=%q result=%s ops=%v calls=%v", a.Pre, a.Res.Err, a.Res.Suspended != nil, a.reason(), a.Res.Result, a.Ops, opsOf(a.Res))
	}

	var pre []string
	if g1.Res.Suspended == nil {
		pre = append(pre, "csharp arm G1: the sleep completed in the first segment (not suspended), so nothing was measured")
	}
	if slices.Contains(h.Ops, "body") {
		pre = append(pre, fmt.Sprintf("csharp arm H: the body's call was not refused (ops=%v contain \"body\"), so arm H did not reach a host drain", h.Ops))
	}
	if len(pre) > 0 {
		t.Fatalf("PRECONDITION FAILED (UNMEASURED): %s", strings.Join(pre, "; "))
	}

	fail := func(a csDeferSuspensionArm, rule, format string, args ...any) {
		t.Errorf("csharp arm %s (%s): %s", a.Name, rule, fmt.Sprintf(format, args...))
	}
	isPrefix := func(got, want []string) bool { return len(got) < len(want) && slices.Equal(got, want[:len(got)]) }
	isExtended := func(got, want []string) bool { return len(got) > len(want) && slices.Equal(got[:len(want)], want) }

	// H (R2): the host drain continues past NEWER.
	if h.Res.Err != nil {
		fail(h, "R2", "err = %v, want nil", h.Res.Err)
	}
	if h.Res.Suspended == nil {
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
	if g1.Res.Err != nil {
		fail(g1, "R1", "err = %v, want nil", g1.Res.Err)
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
	if g2.Res.Err != nil {
		fail(g2, "R1", "err = %v, want nil", g2.Res.Err)
	}
	if g2.Res.Suspended != nil {
		fail(g2, "R1", "suspended again (reason %q), want a completed run", g2.reason())
	}
	if !reflect.DeepEqual(g2.Result, deferSuspensionWantResult) {
		fail(g2, "R1", "result = %q (decoded %v), want %v", g2.Res.Result, g2.Result, deferSuspensionWantResult)
	}
	if !slices.Equal(g2.Ops, deferSuspensionWantG2) {
		fail(g2, "R1", "ops = %v, want %v", g2.Ops, deferSuspensionWantG2)
	}

	// Across the two segments, each call happens once.
	if all := append(slices.Clone(g1.Ops), g2.Ops...); !slices.Equal(all, deferSuspensionWantAll) {
		fail(g2, "R1", "G1 ops then G2 ops = %v, want %v (each call once across the two segments)", all, deferSuspensionWantAll)
	}
}
