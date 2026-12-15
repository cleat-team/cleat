package typescript

// The defer-suspension rule (ABI.md section 2.10c, cleat#4183) for the TypeScript SDK.
//
//   - R1: a drain the GUEST runs stops at the first defer body that suspends, and the wake finishes that body and then
//     the older ones.
//   - R2: a drain the HOST runs (a defer segment, or after a kill) continues past a body that suspends.
//
// This package cannot import engine's test harness (engine/defer_suspension_rule_test.go), so it mirrors it: the same
// fixture shape, the same three arms (H, G1, G2), the same want-lists, and every arm is OBSERVED and logged before any
// assertion is made, so one red run shows all three.
//
// defers_run is logged and never asserted. It is the engine's own report of a host drain ("ran a defer segment's
// defers", captured through WithWasmtimeLogger): 2 means the drain's promise resolved having entered both bodies, and 0
// means only that no completed body count was reported (a stall, a rejected drain, an empty registry and a plugin-side
// error all give 0). It is evidence for the mechanism, not part of the shared table.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/wasm"
)

// keep in sync: engine/defer_suspension_rule_test.go deferSuspensionWant* (H, G1, G2, All, Reason, Result)
var (
	deferSuspensionWantH      = []string{"newer_before", "older"}
	deferSuspensionWantG1     = []string{"body", "newer_before"}
	deferSuspensionWantG2     = []string{"newer_after", "older"}
	deferSuspensionWantAll    = []string{"body", "newer_before", "newer_after", "older"} // G1 then G2: each call once
	deferSuspensionWantReason = "cleat_sleep(60000ms)"                                   // observed on arm H, see the PR
	deferSuspensionWantResult = map[string]any{"result": "done"}
)

const (
	tsDeferSuspensionWorkflowH = "wf-ts-defer-suspension-rule-h"
	tsDeferSuspensionWorkflowG = "wf-ts-defer-suspension-rule-g"
)

// drainTrace captures the host drain's own report (engine/backend_wasmtime.go runGuestDefersAfterSuspend), so an arm's
// observation line can say whether the JavaScript drain resolved having entered both bodies (defers_run=2) or reported
// no completed count (0). Matched on the message text: if the engine rewords it, the field reads "none", which is
// logged as unmeasured and never asserted.
type drainTrace struct {
	mu   sync.Mutex
	runs []int64
	errs []string
}

type drainTraceHandler struct{ tr *drainTrace }

func (h drainTraceHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h drainTraceHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h drainTraceHandler) WithGroup(string) slog.Handler            { return h }
func (h drainTraceHandler) Handle(_ context.Context, r slog.Record) error {
	h.tr.mu.Lock()
	defer h.tr.mu.Unlock()
	r.Attrs(func(a slog.Attr) bool {
		switch {
		case r.Message == "ran a defer segment's defers" && a.Key == "defers_run":
			h.tr.runs = append(h.tr.runs, a.Value.Resolve().Int64())
		case r.Message == "a defer segment's defers could not be run" && a.Key == "error":
			h.tr.errs = append(h.tr.errs, fmt.Sprint(a.Value.Resolve().Any()))
		}
		return true
	})
	return nil
}

// String is "none" when no record arrived, "0 (no completed count)" for 0, otherwise the values (for example "2").
func (tr *drainTrace) String() string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var parts []string
	for _, n := range tr.runs {
		if n == 0 {
			parts = append(parts, "0 (no completed count)")
		} else {
			parts = append(parts, fmt.Sprint(n))
		}
	}
	for _, e := range tr.errs {
		parts = append(parts, "err="+e)
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ",")
}

type tsDeferArm struct {
	Name, Pre string
	Err       error
	Suspended *engine.SuspendResult
	RawResult string
	Result    any
	Full      []string
	Ops       []string
	History   []engine.EventRecord
	Drain     string // the drainTrace rendering; "-" in a guest-drain arm
}

func (a tsDeferArm) reason() string {
	if a.Suspended == nil {
		return ""
	}
	return a.Suspended.Reason
}

func deferRuleEngine(t *testing.T, c engine.ServiceCaller, tr *drainTrace, workflowID string, opts ...engine.EngineOption) *engine.Engine {
	t.Helper()
	ctx := context.Background()
	rt, err := engine.NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatalf("engine.NewRuntime: %v", err)
	}
	t.Cleanup(func() { _ = rt.Close(ctx) })
	wt, err := engine.NewWasmtimeBackend(ctx, engine.WithWasmtimeLogger(slog.New(drainTraceHandler{tr})))
	if err != nil {
		t.Fatalf("engine.NewWasmtimeBackend: %v", err)
	}
	return engine.NewEngine(rt, c, append([]engine.EngineOption{
		engine.WithBackends(engine.WasmtimeLanguages, wt), engine.WithWorkflowID(workflowID),
	}, opts...)...)
}

// buildDeferSuspensionFixture builds the fixture. The default build passes SUSPEND_MODE= explicitly: build() appends to
// os.Environ(), so an exported SUSPEND_MODE=throw would otherwise make both builds throw-mode. os/exec keeps the last
// value of a duplicated key, so the explicit empty value wins.
func buildDeferSuspensionFixture(t *testing.T, env ...string) []byte {
	t.Helper()
	root := needToolchain(t)
	src := "tests/typescript/testdata/workflows/defer_suspends_in_drain.ts"
	res := build(t, root, src, "defer_suspends_in_drain", env...)
	if res.exit != 0 {
		t.Fatalf("building %s failed (exit %d):\n%s", src, res.exit, res.output)
	}
	wasmBytes, err := os.ReadFile(res.module)
	if err != nil {
		t.Fatal(err)
	}
	if lang := wasm.DetectLanguage(wasmBytes); lang != "javascript" {
		t.Fatalf("the built module declares language %q, not \"javascript\"", lang)
	}
	return wasmBytes
}

// runTSDeferSuspensionArms runs H and G1 (and G2 unless arms is "H,G1"), logging every arm before returning.
func runTSDeferSuspensionArms(t *testing.T, wasmBytes []byte, label, suspendMode, arms string) (h, g1, g2 tsDeferArm) {
	t.Helper()
	ctx := context.Background()
	const entry = "defer_suspends_in_drain"
	input := json.RawMessage(`{}`)
	pre := func(arm, wf, phase string, hist int, clock string) string {
		return fmt.Sprintf("[sdk=typescript build=%s suspend_mode=%q arm=%s wf=%s defer_phase=%s history=%d clock=%s]", label, suspendMode, arm, wf, phase, hist, clock)
	}
	observe := func(name, p string, c *recordingCaller, tr *drainTrace, drain bool, result string, hist []engine.EventRecord, susp *engine.SuspendResult, err error) tsDeferArm {
		a := tsDeferArm{Name: name, Pre: p, Err: err, Suspended: susp, RawResult: result, History: hist, Full: c.snapshot(), Drain: "-"}
		for _, s := range a.Full {
			_, op, _ := strings.Cut(s, "/")
			a.Ops = append(a.Ops, op)
		}
		if drain {
			a.Drain = tr.String()
		}
		if result != "" {
			var v any
			if json.Unmarshal([]byte(result), &v) == nil {
				a.Result = v
			}
		}
		return a
	}

	cH, trH := &recordingCaller{}, &drainTrace{}
	res, hist, susp, _, _, err := deferRuleEngine(t, cH, trH, tsDeferSuspensionWorkflowH, engine.WithDeferPhase()).Execute(ctx, wasmBytes, entry, input)
	h = observe("H", pre("H", tsDeferSuspensionWorkflowH, "yes", 0, "real"), cH, trH, true, res, hist, susp, err)

	cG1, trG1 := &recordingCaller{}, &drainTrace{}
	res, hist, susp, _, _, err = deferRuleEngine(t, cG1, trG1, tsDeferSuspensionWorkflowG).Execute(ctx, wasmBytes, entry, input)
	g1 = observe("G1", pre("G1", tsDeferSuspensionWorkflowG, "no", 0, "real"), cG1, trG1, false, res, hist, susp, err)

	all := []tsDeferArm{h, g1}
	if arms != "H,G1" {
		cG2, trG2 := &recordingCaller{}, &drainTrace{}
		clock := func() int64 { return time.Now().Add(time.Hour).UnixMilli() }
		res, hist, susp, _, _, err = deferRuleEngine(t, cG2, trG2, tsDeferSuspensionWorkflowG, engine.WithClock(clock)).Replay(ctx, wasmBytes, entry, input, g1.History)
		g2 = observe("G2", pre("G2", tsDeferSuspensionWorkflowG, "no", len(g1.History), "+1h"), cG2, trG2, false, res, hist, susp, err)
		all = append(all, g2)
	}
	for _, a := range all {
		t.Logf("%s err=%v suspended=%t reason=%q result=%s ops=%v full=%v defers_run=%s", a.Pre, a.Err, a.Suspended != nil, a.reason(), a.RawResult, a.Ops, a.Full, a.Drain)
	}
	return h, g1, g2
}

// assertTSDeferSuspensionRule is a port of engine's assertDeferSuspensionRule.
func assertTSDeferSuspensionRule(t *testing.T, sdk string, h, g1, g2 tsDeferArm) {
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
	fail := func(a tsDeferArm, rule, format string, args ...any) {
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
			msg = fmt.Sprintf(": missing operations %v (drain trace %s; the trace records whether a body was entered, not inferred from the missing operations)", deferSuspensionWantH[len(h.Ops):], h.Drain)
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
	if all := append(slices.Clone(g1.Ops), g2.Ops...); !slices.Equal(all, deferSuspensionWantAll) {
		fail(g2, "R1", "G1 ops then G2 ops = %v, want %v (each call once across the two segments)", all, deferSuspensionWantAll)
	}
}

// TestTypeScriptDeferSuspensionRule is the holding test: the shipped (default) build, all three arms.
func TestTypeScriptDeferSuspensionRule(t *testing.T) {
	wasmBytes := buildDeferSuspensionFixture(t, "SUSPEND_MODE=")
	h, g1, g2 := runTSDeferSuspensionArms(t, wasmBytes, "default", "", "H,G1,G2")
	assertTSDeferSuspensionRule(t, "typescript", h, g1, g2)
}

// TestTypeScriptThrowModeDeferBodySuspensionIsRefusedAfterIt pins the non-shipped SUSPEND_MODE=throw red control. Its
// name deliberately avoids "DeferSuspensionRule": it is not the cross-SDK rule's test, and the cross-SDK name set is
// unchanged by it. In throw mode a suspended call REJECTS, so the guest drain's catch moves on and enters the older
// bodies, whose calls guarded() refuses because nothing outside a host drain clears the flag. That is an R1 departure
// in a build no user ships, left as it is. In a host drain throw mode and the default build behave the same.
// Arm H here is also the known-positive for the drain trace: OLDER is entered by construction, and the passing run logs defers_run=2.
func TestTypeScriptThrowModeDeferBodySuspensionIsRefusedAfterIt(t *testing.T) {
	wasmBytes := buildDeferSuspensionFixture(t, "SUSPEND_MODE=throw")
	h, g1, _ := runTSDeferSuspensionArms(t, wasmBytes, "throw", "throw", "H,G1")
	if g1.Suspended == nil || h.Suspended == nil {
		t.Fatalf("PRECONDITION FAILED (UNMEASURED): throw mode arms did not both suspend (G1 suspended=%t, H suspended=%t)", g1.Suspended != nil, h.Suspended != nil)
	}
	if g1.Err != nil || g1.reason() != deferSuspensionWantReason || !slices.Equal(g1.Ops, deferSuspensionWantG1) {
		t.Errorf("typescript throw-mode arm G1: err=%v reason=%q ops=%v, want nil, %q, %v (OLDER's JavaScript runs, its call is refused)",
			g1.Err, g1.reason(), g1.Ops, deferSuspensionWantReason, deferSuspensionWantG1)
	}
	if h.Err != nil || h.reason() != deferSuspensionWantReason || !slices.Equal(h.Ops, deferSuspensionWantH) {
		t.Errorf("typescript throw-mode arm H: err=%v reason=%q ops=%v, want nil, %q, %v",
			h.Err, h.reason(), h.Ops, deferSuspensionWantReason, deferSuspensionWantH)
	}
}
