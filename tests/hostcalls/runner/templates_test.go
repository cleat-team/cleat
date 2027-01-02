//go:build cgo

package runner

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// The four templates are pinned literally: an edit to one fails here first. The d0reg terminal reason is d0RegReason, the engine's
// fallback, not a wait's own text.
func TestScaffoldTemplatesPinned(t *testing.T) {
	for _, tc := range []struct {
		name    string
		got     func() ([]string, []string, error)
		want    []string
		omitted []string
	}{
		{
			name: "g1",
			got:  func() ([]string, []string, error) { return G1Template("sleep", "cleat_sleep(60000ms)") },
			want: []string{"open 0", "0 defer", "close 0", "open 1", "1 defer", "close 1", "open 2", "2 service", "close 2", "return",
				"open 1.0", "1.0 service", "close 1.0", "open 1.1", "1.1 sleep suspends", "end suspended cleat_sleep(60000ms)"},
			omitted: []string{"1.2", "0.0"},
		},
		{
			name: "g2",
			got:  func() ([]string, []string, error) { return G2Template("sleep") },
			want: []string{"open 0", "0 defer", "close 0", "open 1", "1 defer", "close 1", "open 2", "2 service", "close 2", "return",
				"open 1.0", "1.0 service", "close 1.0", "open 1.1", "1.1 sleep", "close 1.1", "open 1.2", "1.2 service", "close 1.2",
				"open 0.0", "0.0 service", "close 0.0", "end completed"},
			omitted: nil,
		},
		{
			name: "h",
			got:  func() ([]string, []string, error) { return HTemplate("sleep", "cleat_sleep(60000ms)") },
			want: []string{"open 0", "0 defer", "close 0", "open 1", "1 defer", "close 1", "open 2", "2 service refused stop", "drain host",
				"open 1.0", "1.0 service", "close 1.0", "open 1.1", "1.1 sleep suspends",
				"open 0.0", "0.0 service", "close 0.0", "end suspended cleat_sleep(60000ms)"},
			omitted: []string{"1.2"},
		},
		{
			name: "d0reg",
			got:  func() ([]string, []string, error) { return D0RegTemplate("defer", d0RegReason) },
			want: []string{"open 0", "0 service", "close 0", "open 1", "1 defer refused stop", "drain host",
				"open 1.0", "1.0 service", "close 1.0", "end suspended workflow suspended"},
			omitted: []string{"2"},
		},
	} {
		got, omitted, err := tc.got()
		if err != nil || !slices.Equal(got, tc.want) || !slices.Equal(omitted, tc.omitted) {
			t.Errorf("%s: %q omitted %q, %v; want %q omitted %q", tc.name, got, omitted, err, tc.want, tc.omitted)
		}
	}
	// A template built without an op or a reason compares nothing at the two tokens it exists to pin.
	if _, _, err := G1Template("", "r"); err == nil {
		t.Error("an empty op was accepted")
	}
	if _, _, err := HTemplate("sleep", ""); err == nil {
		t.Error("an empty reason was accepted")
	}
}

// The effects columns are a written copy of deferSuspensionWantG1/G2/H and the d0reg row, and g1 then g2 is deferSuspensionWantAll.
func TestScaffoldEffectsPinned(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want []string
	}{
		{"g1", []string{"svc/body", "svc/newer_before"}},
		{"g2", []string{"svc/newer_after", "svc/older"}},
		{"h", []string{"svc/newer_before", "svc/older"}},
		{"d0reg", []string{"svc/cleanup"}},
	} {
		got, err := ScaffoldEffects(guard.Mode(tc.mode))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got["service"], tc.want) {
			t.Errorf("%s effects = %v, want %v", tc.mode, got["service"], tc.want)
		}
	}
	g1, _ := ScaffoldEffects("g1")
	g2, _ := ScaffoldEffects("g2")
	if all := append(slices.Clone(g1["service"]), g2["service"]...); !slices.Equal(all, ScaffoldDrainEffects()) {
		t.Errorf("g1 then g2 = %v, want %v (each call once across the two segments)", all, ScaffoldDrainEffects())
	}
	if _, err := ScaffoldEffects("fresh"); err == nil {
		t.Error("a non-scaffold mode was given an effects column")
	}
}

// TestScaffoldScriptRefusesAD0RegBody: the d0reg scaffold supplies the registration's body (a bodyless `defer` registers nothing to drain), so a
// case that states one would have it silently replaced and measured as something it did not write. Refused by name, like checkScaffold's other
// refusals.
func TestScaffoldScriptRefusesAD0RegBody(t *testing.T) {
	if _, err := ScaffoldScript("d0reg", guard.Step{Op: "defer", Body: []guard.Step{serviceStep("case")}}); err == nil {
		t.Fatal("a d0reg case-stated body was accepted")
	}
	if _, err := ScaffoldScript("d0reg", guard.Step{Op: "defer"}); err != nil {
		t.Errorf("a bodyless d0reg registration was refused: %v", err)
	}
}

// scriptPaths is the step-path set a scaffold script covers, for the guard's trace check.
func scriptPaths(mode guard.Mode) map[string]bool {
	steps, err := ScaffoldScript(mode, guard.Step{Op: "sleep"})
	if err != nil {
		panic(err)
	}
	paths := make(map[string]bool)
	for _, s := range flatten(steps) {
		paths[s.Path] = true
	}
	return paths
}

// TestScaffoldTemplatesPassTheBracketRule runs the guard's own trace checks (the bracket rule, the per-body unclosed-step rule and the
// sequence/omitted coverage) over each GENERATED template. The clean twin removes `close 1.0`, and each names its violation: the design
// section 6.2 row's generated half, where guard_test.go pins the hand-written half.
func TestScaffoldTemplatesPassTheBracketRule(t *testing.T) {
	for _, tc := range []struct {
		mode    guard.Mode
		tokens  []string
		omitted []string
	}{
		{"g1", mustTemplate(G1Template("sleep", "cleat_sleep(60000ms)")), []string{"1.2", "0.0"}},
		{"g2", mustTemplate(G2Template("sleep")), nil},
		{"h", mustTemplate(HTemplate("sleep", "cleat_sleep(60000ms)")), []string{"1.2"}},
		{"d0reg", mustTemplate(D0RegTemplate("defer", d0RegReason)), []string{"2"}},
	} {
		paths := scriptPaths(tc.mode)
		if got := guard.CheckTrace(string(tc.mode), paths, guard.Trace{Sequence: tc.tokens, Omitted: tc.omitted}); len(got) != 0 {
			t.Errorf("%s template violates the trace checks: %v", tc.mode, got)
		}
		if tc.mode == "d0reg" {
			continue // d0reg's only body is 1.0 and its close is already checked by the twin below
		}
		// The clean twin: removing an unrelated close must fail by name, so the check is not vacuous on these templates.
		broken := make([]string, 0, len(tc.tokens))
		for _, tok := range tc.tokens {
			if tok == "close 1.0" {
				continue
			}
			broken = append(broken, tok)
		}
		got := guard.CheckTrace(string(tc.mode)+" twin", paths, guard.Trace{Sequence: broken, Omitted: tc.omitted})
		if len(got) == 0 {
			t.Errorf("%s: removing `close 1.0` passed the trace checks", tc.mode)
			continue
		}
		if !slices.ContainsFunc(got, func(v string) bool { return strings.Contains(v, "step 1.0 has open and no close") }) {
			t.Errorf("%s: the violation does not name step 1.0: %v", tc.mode, got)
		}
	}
	// The per-body rule: h leaves two steps unclosed, one per body, and both carry a stop token.
	hPaths := scriptPaths("h")
	hTokens := mustTemplate(HTemplate("sleep", "cleat_sleep(60000ms)"))
	if got := guard.CheckTrace("h per body", hPaths, guard.Trace{Sequence: hTokens, Omitted: []string{"1.2"}}); len(got) != 0 {
		t.Errorf("h leaves two steps unclosed, one per body, and is legal: %v", got)
	}
	removed := slices.DeleteFunc(slices.Clone(hTokens), func(tok string) bool { return tok == "close 0.0" })
	if got := guard.CheckTrace("h no close 0.0", hPaths, guard.Trace{Sequence: removed, Omitted: []string{"1.2"}}); len(got) == 0 {
		t.Error("h with `close 0.0` removed passed: the per-body rule is not checked")
	}
}

func mustTemplate(tokens, omitted []string, err error) []string {
	if err != nil {
		panic(err)
	}
	return tokens
}

// TestReasonOf pins the six format strings (contract item 3), the per-SDK list spacing, the first-PENDING child rule and the error for an op
// with no rule. X is the step AFTER substituteHandles, so its arguments are the ids the guest was handed.
func TestReasonOf(t *testing.T) {
	x := func(op string, args map[string]any) guard.Step {
		s := guard.Step{Op: op, Args: map[string]json.RawMessage{}}
		for k, v := range args {
			s.Args[k] = mustJSON(v)
		}
		return s
	}
	for _, tc := range []struct {
		name    string
		sdk     string
		x       guard.Step
		pending map[string]bool
		want    string
	}{
		{"sleep", "go", x("sleep", map[string]any{"duration_ms": 60000}), nil, "cleat_sleep(60000ms)"},
		{"durable-sleep(60000)", "go", x("sleep", map[string]any{"duration_ms": 60000}), nil, "cleat_sleep(60000ms)"},
		{"await_child", "go", x("await_child", map[string]any{"run_id": "case-c1"}), nil, "await_child(case-c1)"},
		{"await_promise", "python", x("await_promise", map[string]any{"promise_id": "case-p1"}), nil, "await_promise(case-p1)"},
		{"await_any_child, Go list", "go", x("await_any_child", map[string]any{"run_ids": []string{"c1", "c2"}}), nil, `await_any_child(["c1","c2"])`},
		{"await_any_child, Python list", "python", x("await_any_child", map[string]any{"run_ids": []string{"c1", "c2"}}), nil, `await_any_child(["c1", "c2"])`},
		{"await_all_children, first pending", "go", x("await_all_children", map[string]any{"run_ids": []string{"c1", "c2"}}), map[string]bool{"c1": false, "c2": true}, "await_all_children(c2)"},
		{"await_all_children, every child pending", "go", x("await_all_children", map[string]any{"run_ids": []string{"c1", "c2"}}), nil, "await_all_children(c1)"},
		{"await_signals", "go", x("await_signals", map[string]any{"names": []string{"approve"}, "timeout_ms": 3600000}), nil, `await_signals(["approve"], 3600000ms)`},
		{"await_signals, Python list", "python", x("await_signals", map[string]any{"names": []string{"a", "b"}, "timeout_ms": 5}), nil, `await_signals(["a", "b"], 5ms)`},
		// A wait-for-event suspends INSIDE its first recheck slice, not for the whole budget: the reason is the inner await_signals' with the
		// slice's 6000ms, whatever the case's timeout states (engine/wait_for_event.go:213-234).
		{"wait_for_event", "go", x("wait_for_event", map[string]any{"names": []string{"__evt:payment"}, "timeout_ms": 60000}), nil, `await_signals(["__evt:payment"], 6000ms)`},
		{"wait_for_event_resumable, Python list", "python", x("wait_for_event_resumable", map[string]any{"names": []string{"a", "b"}, "timeout_ms": 3600000}), nil, `await_signals(["a", "b"], 6000ms)`},
	} {
		got, err := ReasonOf(tc.sdk, tc.x.Op, tc.x, tc.pending)
		if err != nil || got != tc.want {
			t.Errorf("%s: %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
	// The first-pending case must be able to fail: an implementation that returned the first HANDLE would answer c1 here, and the row above
	// seeds c1 completed, so the two disagree.
	if got, _ := ReasonOf("go", "await_all_children", x("await_all_children", map[string]any{"run_ids": []string{"c1", "c2"}}), map[string]bool{"c1": false, "c2": true}); got == "await_all_children(c1)" {
		t.Error("the first-pending rule returned the first handle")
	}
	// An op with no rule, or a missing argument, is an error naming it — never an empty reason.
	if _, err := ReasonOf("go", "log", x("log", map[string]any{"message": "hi"}), nil); err == nil || !strings.Contains(err.Error(), "no reason rule") {
		t.Errorf("an op with no rule: %v", err)
	}
	if _, err := ReasonOf("go", "sleep", guard.Step{Op: "sleep", Args: map[string]json.RawMessage{}}, nil); err == nil {
		t.Error("a sleep with no duration_ms was accepted")
	}
	// A wait-for-event timeout below twice the first slice is NOT derivable: the engine suspends on min(slice, remaining), remaining is the durable
	// clock's reading after the claim, and the claim's own dispatch moves that clock by real elapsed time (engine/wait_for_event.go:147,205,
	// engine/lifecycle.go:247-250). 6001 is inside that band, which is why the bound is a margin and not `> slice`.
	for _, ms := range []int64{6000, 6001, waitForEventMinTimeoutMs - 1} {
		if _, err := ReasonOf("go", "wait_for_event", x("wait_for_event", map[string]any{"names": []string{"a"}, "timeout_ms": ms}), nil); err == nil {
			t.Errorf("a wait_for_event timeout of %dms, inside the claim's margin, was derived anyway", ms)
		}
	}
	// The bound itself is accepted: twice the slice leaves the claim a whole slice of room.
	if got, err := ReasonOf("go", "wait_for_event", x("wait_for_event", map[string]any{"names": []string{"a"}, "timeout_ms": waitForEventMinTimeoutMs}), nil); err != nil || got != `await_signals(["a"], 6000ms)` {
		t.Errorf("a wait_for_event at the stated bound: %q, %v", got, err)
	}
	// A resumed wait's carried deadline or attempt changes the slice, so neither is derived — each is refused with the value named.
	for _, carried := range []map[string]any{
		{"deadline_ms": 1},
		{"start_attempt": 1},
	} {
		args := map[string]any{"names": []string{"a"}, "timeout_ms": 60000}
		for k, v := range carried {
			args[k] = v
		}
		if _, err := ReasonOf("go", "wait_for_event_resumable", x("wait_for_event_resumable", args), nil); err == nil {
			t.Errorf("a resumable wait carrying %v was derived anyway", carried)
		}
	}
	if _, err := ReasonOf("go", "await_all_children", x("await_all_children", map[string]any{"run_ids": []string{"c1", "c2"}}), map[string]bool{"c1": false, "c2": false}); err == nil {
		t.Error("await_all_children with no pending child was accepted")
	}
}

// TestScaffoldPrecondition: arm G1's and arm H's preconditions are UNMEASURED, not a trace departure and not a pass, exactly as the rule test
// reports them (engine/defer_suspension_rule_test.go:130-137).
func TestScaffoldPrecondition(t *testing.T) {
	suspended := []string{"open 0", "0 defer", "close 0", "open 1", "1 defer", "close 1", "open 2", "2 service", "close 2", "return",
		"open 1.0", "1.0 service", "close 1.0", "open 1.1", "1.1 sleep suspends", "end suspended cleat_sleep(60000ms)"}
	if got := ScaffoldPrecondition("g1", suspended); got != "" {
		t.Errorf("a suspending g1 run: %q", got)
	}
	// The §6.2 early-stop fixture: X never entered, so the tuple measured nothing about the defer rule.
	early := []string{"open 0", "0 defer", "close 0", "open 1", "1 defer", "close 1", "open 2", "2 service", "close 2", "return",
		"open 1.0", "1.0 service", "close 1.0", "end suspended"}
	if got := ScaffoldPrecondition("g1", early); !strings.Contains(got, "did not suspend") {
		t.Errorf("the early stop: %q", got)
	}
	refused := []string{"open 2", "2 service refused stop", "drain host", "open 1.0", "1.0 service", "close 1.0", "open 1.1", "1.1 sleep suspends"}
	if got := ScaffoldPrecondition("h", refused); got != "" {
		t.Errorf("an h run that reached the drain: %q", got)
	}
	// The body's call RAN instead of being refused (the defect arm H exists to find): step 2 closes and the host drain is then entered anyway, so
	// `drain host` alone would accept it. The rule test's discriminator is whether arm H's ops contain `body` (engine/defer_suspension_rule_test.go:132-134),
	// which on the token stream is the `close 2` the h template does not have.
	bodyRan := []string{"open 2", "2 service", "close 2", "drain host", "open 1.0", "1.0 service", "close 1.0", "open 1.1", "1.1 sleep suspends"}
	if got := ScaffoldPrecondition("h", bodyRan); !strings.Contains(got, "never reached a host drain") {
		t.Errorf("h with a body that ran: %q", got)
	}
	// A refused body call whose binding swallowed the stop and still closed step 2: the host refused (the `refused` flag is on the step-2
	// token), so the precondition does NOT fire — the template comparison fails by name on the `close 2` the h template does not have. Without
	// the refused guard a `close 2` anywhere reported this run as "the body ran", turning a contract FAIL into UNMEASURED with a false cause.
	refusedButClosed := []string{"open 2", "2 service refused stop", "close 2", "drain host", "open 1.0", "1.0 service", "close 1.0", "open 1.1", "1.1 sleep suspends"}
	if got := ScaffoldPrecondition("h", refusedButClosed); got != "" {
		t.Errorf("h with a refused body that still closed: %q", got)
	}
	// A leg with no source for the `refused` flag drops it from the token in place while the drain still ran and step 2 still never closed. The
	// precondition must not read that as "never reached a host drain": CompareScaffold's flag-source path is what reports the missing source, and
	// it names the right cause. (The rule itself drops the flag from BOTH sides, so on its own it reports nothing.)
	sourceless := slices.Clone(refused)
	for i, tok := range sourceless {
		if tok == "2 service refused stop" {
			sourceless[i] = "2 service"
		}
	}
	if got := ScaffoldPrecondition("h", sourceless); got != "" {
		t.Errorf("h with a sourceless refusal flag but a running drain: %q", got)
	}
	// No `drain host` at all: the host drain never switched on.
	noDrain := slices.DeleteFunc(slices.Clone(refused), func(tok string) bool { return tok == "drain host" })
	if got := ScaffoldPrecondition("h", noDrain); !strings.Contains(got, "never reached a host drain") {
		t.Errorf("h without a host drain: %q", got)
	}
	if got := ScaffoldPrecondition("g2", early); got != "" {
		t.Errorf("g2 has no token precondition, its fresh half is checked in the arm: %q", got)
	}
}

// TestCutAfterDefer: the d0reg precondition is the shape of the history, so it is a function over []engine.EventRecord and not a token check.
func TestCutAfterDefer(t *testing.T) {
	call := engine.EventRecord{EventType: engine.EventTypeCall, Service: "work", Op: "before"}
	reg := engine.EventRecord{EventType: engine.EventTypeDefer}
	after := engine.EventRecord{EventType: engine.EventTypeCall, Service: "work", Op: "after"}
	got, err := cutAfterDefer([]engine.EventRecord{call, reg, after})
	if err != nil || len(got) != 2 || got[0].EventType != engine.EventTypeCall || got[1].EventType != engine.EventTypeDefer {
		t.Fatalf("cut = %v, %v; want [call, defer]", got, err)
	}
	if _, err := cutAfterDefer([]engine.EventRecord{reg}); err == nil || !strings.Contains(err.Error(), "want [call, defer]") {
		t.Errorf("a registation with no call before it: %v", err)
	}
	if _, err := cutAfterDefer([]engine.EventRecord{call, after}); err == nil || !strings.Contains(err.Error(), "no defer registration") {
		t.Errorf("a history with no registration: %v", err)
	}
}

// TestCompareScaffoldDropsASourcelessFlag is the d0_test.go TestD0MarkerWithNoSource twin for the scaffold templates: the flag-source rule
// covers X's `suspends`, so a component identity with no source for it is UNMEASURED, never a mismatch — and a structural difference still fails.
func TestCompareScaffoldDropsASourcelessFlag(t *testing.T) {
	const wit = "wit:durable-sleep"
	e := &Env{SDK: "python"}
	template := []string{"open 1.0", "1.0 service", "close 1.0", "open 1.1", "1.1 sleep suspends", "end suspended x"}
	observed := []string{"open 1.0", "1.0 service", "close 1.0", "open 1.1", "1.1 sleep", "end suspended x"}
	identity := map[string]string{"1.0": "wit:durable-call", "1.1": wit}
	noSource := map[string]engine.HostCallFlagSources{wit: {}}
	got := e.CompareScaffold("1.1", "sleep", template, observed, identity, noSource)
	if got.Status != "unmeasured" || !slices.Contains(got.Reasons, "`suspends` has no source on wit:durable-sleep at step 1.1") {
		t.Errorf("%+v", got)
	}
	// With a source the same tokens are a mismatch at the dispatch.
	withSource := map[string]engine.HostCallFlagSources{wit: {Suspends: true}}
	if got := e.CompareScaffold("1.1", "sleep", template, observed, identity, withSource); got.Status != "fail" ||
		!strings.Contains(got.Difference, "`1.1 sleep` where the template has `1.1 sleep suspends`") {
		t.Errorf("%+v", got)
	}
	// A structural difference still fails while the flag is sourceless: it does not depend on the missing source.
	past := []string{"open 1.0", "1.0 service", "close 1.0", "open 1.1", "1.1 sleep", "close 1.1", "end suspended x"}
	if got := e.CompareScaffold("1.1", "sleep", template, past, identity, noSource); got.Status != "fail" {
		t.Errorf("running past the suspension with a sourceless flag: %+v", got)
	}
}

// TestCompareScaffoldPollTolerance pins D1's three conditions: the update poll is dropped only at X's path, only when it is not the step's
// target, and only when its identity is the poll target. A poll anywhere else fails like any undeclared dispatch.
func TestCompareScaffoldPollTolerance(t *testing.T) {
	tree := loadTree(t)
	e := &Env{Tree: tree, SDK: "go"}
	const poll = "core:cleat_poll_update"
	if got := e.target("poll_update"); got != poll {
		t.Fatalf("e.target(poll_update) = %q, want %q", got, poll)
	}
	template := []string{"open 1.0", "1.0 service", "close 1.0", "open 1.1", "1.1 sleep suspends", "end suspended x"}
	identity := map[string]string{"1.0": "core:cleat_call", "1.1": "core:cleat_sleep"}
	pollToken := "1.1 !" + poll

	// A poll at X's path in either rendering is dropped, with a note.
	for _, tok := range []string{pollToken, "1.1 sleep/" + poll} {
		observed := []string{"open 1.0", "1.0 service", "close 1.0", "open 1.1", tok, "1.1 sleep suspends", "end suspended x"}
		got := e.CompareScaffold("1.1", "sleep", template, observed, identity, nil)
		if got.Status != "pass" {
			t.Errorf("%q: %+v", tok, got)
		}
		if len(got.Notes) != 1 || !strings.Contains(got.Notes[0], "update poll") {
			t.Errorf("%q: the drop is not noted: %v", tok, got.Notes)
		}
	}
	// A poll outside X's bracket is not dropped and fails.
	for _, at := range []string{"1.0", "2"} {
		observed := []string{"open " + at, at + " !" + poll, at + " service", "close " + at, "open 1.1", "1.1 sleep suspends", "end suspended x"}
		got := e.CompareScaffold("1.1", "sleep", template, observed, identity, nil)
		if got.Status != "fail" {
			t.Errorf("a poll at %s: %+v", at, got)
		}
	}
	// X is itself poll_update: the step's target token is never dropped, whatever its identity.
	pollTemplate := []string{"open 1.1", "1.1 poll_update suspends", "end suspended x"}
	pollIdentity := map[string]string{"1.1": poll}
	if got := e.CompareScaffold("1.1", "poll_update", pollTemplate, []string{"open 1.1", "1.1 poll_update suspends", "end suspended x"}, pollIdentity, nil); got.Status != "pass" || len(got.Notes) != 0 {
		t.Errorf("the target itself: %+v", got)
	}
	if got := e.CompareScaffold("1.1", "poll_update", pollTemplate, []string{"open 1.1", "1.1 poll_update", "end suspended x"}, pollIdentity, nil); got.Status != "fail" {
		t.Errorf("the target was tolerated away: %+v", got)
	}
	// A repeat of the target is the target too, so it is not dropped.
	if got := e.CompareScaffold("1.1", "poll_update", pollTemplate, []string{"open 1.1", "1.1 poll_update#2", "1.1 poll_update suspends", "end suspended x"}, pollIdentity, nil); got.Status != "fail" {
		t.Errorf("a repeated target was tolerated: %+v", got)
	}
}

// TestPollToleranceIsPerSDKAndPerOp pins the fourth condition (pollingOps): the poll is dropped only inside a step whose op's binding dispatches
// one on this SDK. Go's DurableAwaitSignals has no dispatch point and Python's await_all_children has none, so a poll inside either is a departure
// and not a note; the same op on the other SDK is where it is expected. The table is read from the bindings, and a run that disagrees fails
// rather than editing it.
func TestPollToleranceIsPerSDKAndPerOp(t *testing.T) {
	tree := loadTree(t)
	const poll = "core:cleat_poll_update"
	for _, tc := range []struct {
		sdk, op string
		dropped bool
	}{
		{"go", "sleep", true},
		{"go", "await_child", true},
		{"go", "await_all_children", true},
		{"go", "await_any_child", true},
		{"go", "await_promise", true},
		{"go", "await_signals", false},
		{"python", "sleep", true},
		{"python", "await_signals", true},
		{"python", "await_child", true},
		{"python", "await_promise", true},
		{"python", "await_all_children", false},
		{"python", "await_any_child", false},
		// The plain wait has two ops (cleat#5424): only the handler route polls. The inert route is in no SDK's table, so that a poll inside its bracket
		// stays an untolerated token (the no-poll claim of the case could otherwise never fail), and it is the known-positive for that.
		{"python", "wait_for_event_in_handler", true},
		{"python", "wait_for_event", false},
		{"rust", "wait_for_event_in_handler", true},
		{"rust", "wait_for_event", false},
		{"rust", "wait_for_event_resumable", true},
		{"csharp", "wait_for_event_in_handler", true},
		{"csharp", "wait_for_event", false},
		{"java", "wait_for_event", false},
		{"typescript", "wait_for_event", false},
		// C#'s dispatch points are Python's four (HostCalls.cs, .Signals.cs, .Children.cs, .Promises.cs call DispatchUpdates() first) and, since cleat#5202,
		// WaitForEventMs (HostCalls.Wait.cs), a fifth that is the ops wait_for_event_resumable and wait_for_event_in_handler (cleat#5424).
		{"csharp", "sleep", true},
		{"csharp", "await_signals", true},
		{"csharp", "await_child", true},
		{"csharp", "await_promise", true},
		{"csharp", "await_all_children", false},
		{"csharp", "await_any_child", false},
		// Rust's four are cleat_sleep_ms, await_signals_ms, await_child and await_promise_ms; the two list awaits have none (host_calls.rs:689,929,969,1297).
		{"rust", "sleep", true},
		{"rust", "await_signals", true},
		{"rust", "await_child", true},
		{"rust", "await_promise", true},
		{"rust", "await_all_children", false},
		{"rust", "await_any_child", false},
		{"go", "call", false},
	} {
		e := &Env{Tree: tree, SDK: tc.sdk}
		pollID := e.target("poll_update")
		observed := []string{"open 1", "1 !" + pollID, "1 " + tc.op + " suspends"}
		got, notes := e.dropPolls(observed, []guard.ScriptStep{{Path: "1", Op: tc.op}})
		if tc.dropped != (len(got) == 2 && len(notes) == 1) {
			t.Errorf("%s %s: dropped=%v, want %v (kept %q, notes %q)", tc.sdk, tc.op, !tc.dropped, tc.dropped, got, notes)
		}
		if !tc.dropped && !slices.Equal(got, observed) {
			t.Errorf("%s %s: a poll at a non-polling op was altered: %q", tc.sdk, tc.op, got)
		}
	}
	// A poll at a path whose step is not the polling one is kept, whatever the op elsewhere in the script.
	e := &Env{Tree: tree, SDK: "go"}
	got, _ := e.dropPolls([]string{"open 0", "0 !" + poll, "0 service", "close 0", "open 1", "1 sleep suspends"},
		[]guard.ScriptStep{{Path: "0", Op: "service"}, {Path: "1", Op: "sleep"}})
	if !slices.Contains(got, "0 !"+poll) {
		t.Errorf("a poll inside a non-polling step was dropped: %q", got)
	}
}

// TestSentinelSuspendingOpsCarryStopInG1AndHaveNoHTemplate pins the two consequences of an op suspending through the engine's suspend word:
// its g1 token is `stop suspends` and not `suspends`, and `h` has no template for it because the engine answers the timeout word inside a host
// drain. A sleep and the child awaits are the control: they keep `suspends` and keep their `h` template.
func TestSentinelSuspendingOpsCarryStopInG1AndHaveNoHTemplate(t *testing.T) {
	for _, op := range []string{"await_signals", "await_promise"} {
		g1, _, err := G1Template(op, "r")
		if err != nil || !slices.Contains(g1, "1.1 "+op+" stop suspends") || slices.Contains(g1, "1.1 "+op+" suspends") {
			t.Errorf("G1Template(%s) = %q, %v; want `stop suspends`", op, g1, err)
		}
		if _, _, err := HTemplate(op, "r"); err == nil || !strings.Contains(err.Error(), "no h template") {
			t.Errorf("HTemplate(%s) = %v, want a refusal by name", op, err)
		}
	}
	for _, op := range []string{"sleep", "await_child", "await_all_children", "await_any_child"} {
		g1, _, err := G1Template(op, "r")
		if err != nil || !slices.Contains(g1, "1.1 "+op+" suspends") {
			t.Errorf("G1Template(%s) = %q, %v; want plain `suspends`", op, g1, err)
		}
		if _, _, err := HTemplate(op, "r"); err != nil {
			t.Errorf("HTemplate(%s) refused: %v", op, err)
		}
	}
}

// TestAContendedSetScopeIsDerivedAndCarriesStopInADeferDrain: set_scope's reason is the engine's key and held-by-another text, built from BOTH its
// arguments, and its g1 and h tokens read `stop suspends` because the stop word is drain-scoped (stopWordInADeferDrain, cleat#5191). Unlike the
// sentinelSuspend ops it HAS an h template: a host drain answers it the stop word, and the next body runs.
func TestAContendedSetScopeIsDerivedAndCarriesStopInADeferDrain(t *testing.T) {
	step := func(args string) guard.Step {
		var m map[string]json.RawMessage
		_ = json.Unmarshal([]byte(args), &m)
		return guard.Step{Op: "set_scope", Args: m}
	}
	const want = "virtual object scope vo:order:o-1 held by another workflow"
	for _, sdk := range []string{"go", "python"} {
		if got, err := ReasonOf(sdk, "set_scope", step(`{"object_type":"order","instance_key":"o-1"}`), nil); err != nil || got != want {
			t.Errorf("ReasonOf(%s) = %q, %v; want %q", sdk, got, err, want)
		}
	}
	for _, bad := range []string{`{"object_type":"order"}`, `{"object_type":"order","instance_key":""}`, `{"instance_key":"o-1"}`, `{"object_type":"","instance_key":"o-1"}`} {
		if _, err := ReasonOf("go", "set_scope", step(bad), nil); err == nil {
			t.Errorf("ReasonOf accepted %s", bad)
		}
	}
	g1, omitted, err := G1Template("set_scope", want)
	if err != nil || !slices.Contains(g1, "1.1 set_scope stop suspends") || g1[len(g1)-1] != "end suspended "+want || !slices.Equal(omitted, []string{"1.2", "0.0"}) {
		t.Errorf("G1Template(set_scope) = %q (omitted %q), %v", g1, omitted, err)
	}
	h, _, err := HTemplate("set_scope", want)
	if err != nil || !slices.Contains(h, "1.1 set_scope stop suspends") || !slices.Contains(h, "open 0.0") {
		t.Errorf("HTemplate(set_scope) = %q, %v; want `stop suspends` and the next body running", h, err)
	}
}

// TestAnswerOfReadsTheStepsTargetNotTheUpdatePoll: a binding that polls for updates first puts a `cleat_poll_update` dispatch, answered `""`, ahead
// of its target inside the step's bracket, and answerAt returns the first answer in the bracket. answerOf takes the target's. A step whose bracket
// holds no dispatch of its target falls back to answerAt, which is what every step read before.
func TestAnswerOfReadsTheStepsTargetNotTheUpdatePoll(t *testing.T) {
	tree := loadTree(t)
	e := &Env{Tree: tree, SDK: "go"}
	str := func(s string) *string { return &s }
	poll := guard.Dispatch{Kind: "dispatch", Identity: e.target("poll_update"), Answer: str("")}
	target := guard.Dispatch{Kind: "dispatch", Identity: e.target("await_promise"), Answer: str(`"v1"`)}
	steps := []guard.ScriptStep{{Path: "1", Op: "await_promise"}}
	o := observation{steps: steps, tokens: guard.TokenResult{Inside: map[string][]guard.Dispatch{"1": {poll, target}}}}
	if got := e.answerOf(o, "1"); got == nil || *got != `"v1"` {
		t.Errorf("answerOf = %v, want the target's \"v1\"", got)
	}
	if got := answerAt(o, "1"); got == nil || *got != "" {
		t.Errorf("answerAt = %v: the control no longer reads the poll's answer first, so answerOf's test proves nothing", got)
	}
	noTarget := observation{steps: steps, tokens: guard.TokenResult{Inside: map[string][]guard.Dispatch{"1": {poll}}}}
	if got := e.answerOf(noTarget, "1"); got == nil || *got != "" {
		t.Errorf("a bracket with no target dispatch must fall back to answerAt, got %v", got)
	}
}

// TestAResumableWaitCarriesStopInG1AndInHAndHasAnHTemplate pins what separates it from the sentinelSuspend ops (cleat#5183): inside a HOST-run drain the await
// answers the timeout word, but the loop returns the suspend sentinel once the session is suspended, so the guest sees a stop; the host drain swallows
// the per-body suspend and goes on. Its g1 AND h tokens read `stop suspends`, and h has a template (the op earns D2.continue).
func TestAResumableWaitCarriesStopInG1AndInHAndHasAnHTemplate(t *testing.T) {
	const op = "wait_for_event_resumable"
	g1, _, err := G1Template(op, "r")
	if err != nil || !slices.Contains(g1, "1.1 "+op+" stop suspends") {
		t.Errorf("G1Template(%s) = %q, %v; want `stop suspends`", op, g1, err)
	}
	h, _, err := HTemplate(op, "r")
	if err != nil || !slices.Contains(h, "1.1 "+op+" stop suspends") || !slices.Contains(h, "open 0.0") {
		t.Errorf("HTemplate(%s) = %q, %v; want `1.1 %s stop suspends` and the next body's `open 0.0`", op, h, err, op)
	}
	if _, inSentinel := sentinelSuspend[op]; inSentinel {
		t.Errorf("%s is in sentinelSuspend, which would refuse its h template", op)
	}
	for _, sdk := range []string{"go", "python"} {
		if !slices.Contains(pollingOps[sdk], op) {
			t.Errorf("pollingOps[%s] lacks %s: its update poll inside the step would be an undeclared dispatch", sdk, op)
		}
	}
}
