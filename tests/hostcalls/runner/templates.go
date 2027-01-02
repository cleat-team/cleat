//go:build cgo

package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// The four scaffold modes of design section 3.6: g1 (a fresh first segment), g2 (the wake of a g1 run), h (a defer segment) and d0reg (a
// history cut after a defer registration and replayed with stop-at-last-stoppable). Each runs a fixed script around the case's single call
// under test X, and the expected token sequence is the function below, written before the run and never read from the case.
//
// The templates are a second, written derivation of engine/defer_suspension_rule_test.go's want-lists (deferSuspensionWantH/G1/G2/All, :36-41).
// tests/hostcalls cannot import the engine's test files, so the Go sleep cross-check (scaffold_crosscheck_test.go) is what keeps the copy honest:
// it runs the same fixture as TestGoDeferSuspensionRule and the two disagreeing is the signal.

// ScaffoldX is the step path of the call under test inside the script a scaffold mode builds: step 1.1 of the second defer body for g1/g2/h,
// and step 1 for d0reg.
func ScaffoldX(mode guard.Mode) (string, error) {
	switch mode {
	case "g1", "g2", "h":
		return "1.1", nil
	case "d0reg":
		return "1", nil
	}
	return "", fmt.Errorf("mode %s is not a scaffold mode", mode)
}

// scaffoldMode says whether a mode is one of the four that run a generated template.
func scaffoldMode(mode guard.Mode) bool {
	switch mode {
	case "g1", "g2", "h", "d0reg":
		return true
	}
	return false
}

// caseDerivesModeIn says whether any of a case's credits derives one of modes.
func caseDerivesModeIn(c guard.Case, modes ...guard.Mode) bool {
	for _, credit := range c.Credits {
		for _, rule := range guard.ModesForOutcome(credit.Outcome) {
			if slices.Contains(modes, rule.Mode) {
				return true
			}
		}
	}
	return false
}

// caseDerivesWantBlockMode says whether a case derives a mode whose check compares its want.effects and want.outcomes: the fresh, replay and
// wake arms (checkWant's checkOutcomes, leg.go:1429, and effectsOf, leg.go:1039-1044). It is NOT any non-scaffold mode: the d0 arm runs
// checkD0 (leg.go:1104-1138), which compares neither block (its effects assertion is the hard-coded `svc/cleanup`), so a d0 credit does not make
// a stated want.effects harmless — only fresh/wake/replay does.
func caseDerivesWantBlockMode(c guard.Case) bool {
	return caseDerivesModeIn(c, "fresh", "replay", "wake")
}

// g2ClockMs is arm G2's clock offset: one hour on, so a `durable-sleep(60000)` in the fresh half has elapsed by the replay
// (engine/defer_suspension_rule_test.go:113-118). A case's advance_clock still wins when it is larger.
const g2ClockMs = int64(3_600_000)

// ScaffoldScript builds the script a scaffold mode runs from the case's single X step (design section 3.6, exploration section 1.2). The three
// wait modes run one script; d0reg runs its own, whose X is the defer registration itself. X's own step is copied, body and arguments included,
// so the case states the call and the scaffold states only where it sits.
func ScaffoldScript(mode guard.Mode, x guard.Step) ([]guard.Step, error) {
	switch mode {
	case "g1", "g2", "h":
		return []guard.Step{
			{Op: "defer", Body: []guard.Step{serviceStep("older")}},
			{Op: "defer", Body: []guard.Step{serviceStep("newer_before"), x, serviceStep("newer_after")}},
			serviceStep("body"),
		}, nil
	case "d0reg":
		// X is the registration itself, so the scaffold supplies its body: a `defer` with no body registers nothing to drain. A case that states
		// a body is refused by name rather than silently overridden — a body substituted for the one the case wrote is a case measuring
		// something it did not state.
		if len(x.Body) != 0 {
			return nil, fmt.Errorf("a d0reg case's call under test must state no body: the scaffold supplies the registration's body, so a stated one would be measured as the scaffold's")
		}
		return []guard.Step{serviceStep("before"), {Op: x.Op, Args: x.Args, Body: []guard.Step{serviceStep("cleanup")}}, serviceStep("after")}, nil
	}
	return nil, fmt.Errorf("mode %s is not a scaffold mode", mode)
}

// sentinelSuspend is the ops whose X suspends the run by returning the engine's suspend WORD, `callSuspendSentinel`, through
// suspendingAwaitResult (engine/signaller.go:391-396, reached by awaitSuspendOrPark, :326-349, from engine/signaller.go:197-246 and
// engine/promises.go:297-342). The trace records that word as `stop` as well as `suspends`, on core (engine/wasmtime_hostbudget.go:224-232) and on
// the components whose result type can carry it (`result<…, call-failure>`, python-sdk/wit/cleat.wit:212,319; engine/component_cgo.go:1293-1297),
// so their g1 token is `1.1 X stop suspends`. A sleep and the child awaits return non-sentinel words (engine/helpers.go:64,99) and keep
// `suspends`.
//
// The same function is why `h` cannot be written for them: inside a host-run drain it returns the TIMEOUT word instead (a stop raised from inside a
// defer body would abandon the cleanup after it), the SDKs decode that as a timeout and do not unwind, and the body goes on. That is the rule
// inside a host-run drain and not a departure from it (ABI.md:724 states why, cleat#5184), so R2's trigger does not occur and D2.continue is na for
// these ops; HTemplate refuses them by name so a case that credits D2.continue for one fails loud instead of comparing against a template the
// engine contradicts.
//
// The table is derived from the engine's code, not from a run; a run that disagrees is a stop-and-file, never an edit to this table.
var sentinelSuspend = map[string]string{
	"await_signals": "engine/signaller.go:197,213 (suspendingAwaitResult)",
	"await_promise": "engine/promises.go:297,324 (suspendingAwaitResult)",
}

// stopWordInADeferDrain is the ops whose X answers the stop word INSIDE a defer drain, so their `g1` and `h` token reads `X stop suspends`. For a member whose
// ordinary word differs (set_scope) a non-drain case of the op reads `X suspends`; wait_for_event_resumable has no ordinary-word mode and reads
// `X stop suspends` in every mode it suspends in (see its entry). The rule is drain-scoped, which is why this is not sentinelSuspend: that table's
// ops answer the word everywhere (and have no `h` template), while a contended set_scope is answered the ordinary word outside a drain and the stop word
// inside one (cleat#5191; ABI.md section 2.10c). Like sentinelSuspend it is derived from the engine's code and a run that disagrees is a stop-and-file.
var stopWordInADeferDrain = map[string]string{
	"set_scope": "engine/scope.go:229-232 (freshSetScope, cleat#5191)",
	// Not sentinelSuspend, though its `g1` token is the same: in a HOST-run drain the await answers the timeout word (suspendingAwaitResult), but the
	// loop returns callSuspendSentinel once suspendErr is set, whatever the await answered (waitForEventLoop), so the guest sees a stop. The host drain
	// swallows a per-body suspend and goes on to the next body, so an `h` template exists and the op earns D2.continue (cleat#5183).
	"wait_for_event_resumable": "engine/wait_for_event.go:253-266 (waitForEventLoop returns the sentinel once the session is suspended)",
	// The plain import runs the same loop (waitForEventLoop serves both cleat_wait_for_event and cleat_wait_for_event_resumable, engine/wait_for_event.go:122-139),
	// so it returns the same sentinel. wait_for_event_in_handler is not listed: no update handler runs in a defer drain (stopBeforeNewWork makes cleat_poll_update
	// refuse, engine/updater.go:126), so that route has no drain case (cleat#5424).
	"wait_for_event": "engine/wait_for_event.go:253-266 (waitForEventLoop returns the sentinel once the session is suspended; the plain import runs the same loop)",
}

// drainFlags is X's flags in a scaffold drain: `stop suspends` for an op that answers the stop word there, `suspends` for the rest.
func drainFlags(op string) string {
	_, sentinel := sentinelSuspend[op]
	_, inDrain := stopWordInADeferDrain[op]
	if sentinel || inDrain {
		return " stop suspends"
	}
	return " suspends"
}

// G1Template is `g1`'s expected sequence: a fresh first segment that suspends in X's body at 1.1. `omitted` names the steps that never open.
//
//	open 0, 0 defer, close 0, open 1, 1 defer, close 1, open 2, 2 service, close 2, return,
//	open 1.0, 1.0 service, close 1.0, open 1.1, 1.1 X [stop] suspends, end suspended <reason>
//
// X's flags are `suspends`, and `stop suspends` for the ops in sentinelSuspend and stopWordInADeferDrain (design section 3.6 writes `suspends` for every X; the departure is
// recorded in this slice's PR body).
func G1Template(op, reason string) (tokens, omitted []string, err error) {
	if err := scaffoldArgs(op, reason); err != nil {
		return nil, nil, err
	}
	return []string{
		"open 0", "0 defer", "close 0",
		"open 1", "1 defer", "close 1",
		"open 2", "2 service", "close 2", "return",
		"open 1.0", "1.0 service", "close 1.0",
		"open 1.1", "1.1 " + op + drainFlags(op),
		"end suspended " + reason,
	}, []string{"1.2", "0.0"}, nil
}

// G2Template is `g2`'s expected sequence: the replay of a g1 history, with X answered and the drain running to completion. It carries no
// reason: the run completes.
func G2Template(op string) (tokens, omitted []string, err error) {
	if strings.TrimSpace(op) == "" {
		return nil, nil, fmt.Errorf("a scaffold template needs the op of the call under test")
	}
	return []string{
		"open 0", "0 defer", "close 0",
		"open 1", "1 defer", "close 1",
		"open 2", "2 service", "close 2", "return",
		"open 1.0", "1.0 service", "close 1.0",
		"open 1.1", "1.1 " + op, "close 1.1",
		"open 1.2", "1.2 service", "close 1.2",
		"open 0.0", "0.0 service", "close 0.0",
		"end completed",
	}, nil, nil
}

// HTemplate is `h`'s expected sequence: a defer segment whose body call at step 2 is refused and whose host drain runs 1.0 before X suspends at
// 1.1 and then continues to 0.0. Two steps stay unclosed, one per body (design section 3.3's per-body bracket rule).
func HTemplate(op, reason string) (tokens, omitted []string, err error) {
	if err := scaffoldArgs(op, reason); err != nil {
		return nil, nil, err
	}
	if cite, sentinel := sentinelSuspend[op]; sentinel {
		return nil, nil, fmt.Errorf("op %q has no h template: inside a host-run drain the engine answers it with the timeout word and not a stop (%s), so the body goes on past it; ABI.md:724 states why this is the rule and not a departure, and a case declares D2.continue na for it", op, cite)
	}
	return []string{
		"open 0", "0 defer", "close 0",
		"open 1", "1 defer", "close 1",
		"open 2", "2 service refused stop", "drain host",
		"open 1.0", "1.0 service", "close 1.0",
		"open 1.1", "1.1 " + op + drainFlags(op),
		"open 0.0", "0.0 service", "close 0.0",
		"end suspended " + reason,
	}, []string{"1.2"}, nil
}

// D0RegTemplate is `d0reg`'s expected sequence: the registration is the last stoppable event, so a replay stops the guest AT it and the host
// drain runs its body. The terminal reason is fixed rather than derived from X's arguments — a cut history replays a registration, whose reason
// is the engine's fallback (d0End), not a wait's own text.
//
// The registration's token is `refused stop`, not the stop alone: MEASURED 2026-12-21 on the Python script guest,
// `1 defer refused stop`. The design's d0reg row (`docs/design/cross-sdk-conformance.md:684`) writes `1 defer stop`; the component
// dispatcher records the refusal as well, and the flag-source rule drops it on a leg with no source for it. (The row's `[f]` notation belongs
// to the d0 rows, whose X slot differs.)
func D0RegTemplate(op, reason string) (tokens, omitted []string, err error) {
	if err := scaffoldArgs(op, reason); err != nil {
		return nil, nil, err
	}
	return []string{
		"open 0", "0 service", "close 0",
		"open 1", "1 " + op + " refused stop", "drain host",
		"open 1.0", "1.0 service", "close 1.0",
		"end suspended " + reason,
	}, []string{"2"}, nil
}

// scaffoldArgs refuses an empty op or reason: a template built without them would compare nothing at the two tokens it exists to pin.
func scaffoldArgs(op, reason string) error {
	if strings.TrimSpace(op) == "" {
		return fmt.Errorf("a scaffold template needs the op of the call under test")
	}
	if strings.TrimSpace(reason) == "" {
		return fmt.Errorf("a scaffold template needs the suspension reason derived from X")
	}
	return nil
}

// ScaffoldEffects is a template's effects column (design section 3.6): the service accesses the mode makes, in order, keyed as the runner
// records them (`<service>/<operation>`). Every scaffold step is built by serviceStep, which calls service `svc`, so the keys are `svc/<op>`
// and the operations are deferSuspensionWantG1/G2/H's names.
func ScaffoldEffects(mode guard.Mode) (guard.Effects, error) {
	switch mode {
	case "g1":
		// body, then the guest drain's newer_before.
		return guard.Effects{"service": {"svc/body", "svc/newer_before"}}, nil
	case "g2":
		// the replay answers X, runs newer_after, then older.
		return guard.Effects{"service": {"svc/newer_after", "svc/older"}}, nil
	case "h":
		// the host drain runs newer_before, X suspends, the drain continues to older.
		return guard.Effects{"service": {"svc/newer_before", "svc/older"}}, nil
	case "d0reg":
		return guard.Effects{"service": {"svc/cleanup"}}, nil
	}
	return nil, fmt.Errorf("mode %s is not a scaffold mode", mode)
}

// ScaffoldDrainEffects is the g1+g2 pair's combined column, `deferSuspensionWantAll` (design section 3.6, `:1375`): each call once across the two
// segments. The cross-check asserts it literally.
func ScaffoldDrainEffects() []string {
	return []string{"svc/body", "svc/newer_before", "svc/newer_after", "svc/older"}
}

// reasonArgs names the argument each suspending op's reason is derived from. These are the argument names S4c/S4d write in their cases and
// guests, and they are published in this slice's PR body because the reason derivation is the one place the three slices must agree.
var reasonArgs = map[string]string{
	"sleep":                    "duration_ms",
	"await_child":              "run_id",
	"await_any_child":          "run_ids",
	"await_all_children":       "run_ids",
	"await_promise":            "promise_id",
	"await_signals":            "names",
	"set_scope":                "object_type",
	"wait_for_event":           "names",
	"wait_for_event_resumable": "names",
}

// waitForEventFirstSliceMs is the slice a wait-for-event suspends INSIDE on a FIRST call: engine/wait_for_event.go's eventRecheckMs (:35), chosen
// at :213-215 as waitMs = min(eventRecheckDelayMs(attempt), remaining). A first call starts at attempt 0, so the slice is 6000ms and the reason is
// `await_signals(<names>, 6000ms)` (the inner durableAwaitSignals, engine/signaller.go:248). It is a copy of an unexported engine constant.
//
// The boundary is NOT `timeout_ms > slice`, and treating it that way was wrong: the engine computes `deadline := s.nowMs + timeoutMs` BEFORE the
// claim (:147) and `remaining := deadline - s.nowMs` AFTER it (:205), and on a fresh run `s.nowMs` advances with real time as each event is
// recorded (engine/lifecycle.go:247-250, :299-304), so the claim's own dispatch moves the clock. `remaining` is therefore `timeout_ms - delta`
// for a delta no case argument states, and a timeout within `delta` of the slice makes `waitMs = remaining < slice` — a nondeterministic false
// red in the terminal token. The margin below is the bound: a timeout of at least twice the slice leaves the claim `waitForEventFirstSliceMs` of
// room, and the guard reports the bound rather than assuming it holds.
const waitForEventFirstSliceMs = int64(6000)

// waitForEventMinTimeoutMs is the smallest timeout whose slice the claim cannot consume: twice the first slice. It is a stated bound, not a
// derivation — a claim that takes longer than a whole slice under load can still under-run it, and the error says so.
const waitForEventMinTimeoutMs = 2 * waitForEventFirstSliceMs

// ReasonOf derives the terminal token's reason from X's `$handle`-substituted arguments (design section 3.6, contract item 3): the reason is the
// terminal token, so a case-stated reason could never disagree with the run and the template would stop being a second derivation. x is the step
// AFTER substituteHandles, so its argument values are the ids the guest was handed.
//
// pending says, per substituted child id, whether that child is still running: await_all_children's reason names the FIRST PENDING child
// (engine/children.go:792-812), not the first one listed, and a case that seeds c1 completed and c2 running suspends on c2. An id the map does
// not mention is treated as pending, which is what an unknown child (a lookup error) is to the engine.
//
// The two list-taking ops format the whole JSON list, and the engine echoes the GUEST's own bytes (engine/children.go:640, engine/signaller.go:248),
// so the list is rendered in the SDK's serialization: Go's compact `["c1","c2"]` (wasm/adapter_component.go buildJSONStringArray) versus
// Python's `["c1", "c2"]` (json.dumps, python-sdk/cleat_sdk/host_calls.py).
func ReasonOf(sdk, op string, x guard.Step, pending map[string]bool) (string, error) {
	arg, known := reasonArgs[op]
	if !known {
		return "", fmt.Errorf("op %q has no reason rule: the scaffold cannot derive X's suspension reason, so the tuple is UNMEASURED", op)
	}
	raw, ok := x.Args[arg]
	if !ok {
		return "", fmt.Errorf("op %q needs argument %q to derive its suspension reason", op, arg)
	}
	switch op {
	case "sleep":
		var ms int64
		if err := json.Unmarshal(raw, &ms); err != nil {
			return "", fmt.Errorf("sleep %s is not a number: %s", arg, raw)
		}
		return fmt.Sprintf("cleat_sleep(%dms)", ms), nil
	case "set_scope":
		// The contended attempt's suspension reason (engine/scope.go, freshSetScope's contended branch): the engine's own key, `vo:<type>:<instance>`
		// (scopeKeyOf), and the held-by-another text. It needs the instance key as well as the argument reasonArgs names.
		var objectType, instanceKey string
		rawKey, hasKey := x.Args["instance_key"]
		if err := json.Unmarshal(raw, &objectType); err != nil || objectType == "" || !hasKey || json.Unmarshal(rawKey, &instanceKey) != nil || instanceKey == "" {
			return "", fmt.Errorf("set_scope needs a nonempty object_type and instance_key to derive its suspension reason")
		}
		return fmt.Sprintf("virtual object scope vo:%s:%s held by another workflow", objectType, instanceKey), nil
	case "await_child", "await_promise":
		var id string
		if err := json.Unmarshal(raw, &id); err != nil || id == "" {
			return "", fmt.Errorf("%s %s is not a nonempty id: %s", op, arg, raw)
		}
		return fmt.Sprintf("%s(%s)", op, id), nil
	case "await_all_children":
		ids, err := reasonList(op, raw)
		if err != nil {
			return "", err
		}
		for _, id := range ids {
			if p, seeded := pending[id]; seeded && !p {
				continue
			}
			return fmt.Sprintf("await_all_children(%s)", id), nil
		}
		return "", fmt.Errorf("await_all_children(%v) names no pending child: the call cannot suspend, so the tuple is UNMEASURED", ids)
	case "await_any_child", "await_signals":
		ids, err := reasonList(op, raw)
		if err != nil {
			return "", err
		}
		if op == "await_any_child" {
			return "await_any_child(" + renderJSONList(sdk, ids) + ")", nil
		}
		var ms int64
		traw, ok := x.Args["timeout_ms"]
		if !ok || json.Unmarshal(traw, &ms) != nil {
			return "", fmt.Errorf("await_signals needs a numeric timeout_ms to derive its reason")
		}
		return fmt.Sprintf("await_signals(%s, %dms)", renderJSONList(sdk, ids), ms), nil
	case "wait_for_event", "wait_for_event_resumable":
		// Both suspend through the inner await_signals slice (engine/wait_for_event.go:234), so the reason is that call's, not the case's
		// timeout: the wait parks for the first recheck slice, not for the whole budget.
		ids, err := reasonList(op, raw)
		if err != nil {
			return "", err
		}
		// A resumed call carries its own deadline and attempt, and either one replaces what this rule derives: a non-zero deadline_ms is used
		// verbatim as the deadline (engine/wait_for_event.go:150-153), so `remaining` is measured against it rather than against timeout_ms, and a
		// non-zero start_attempt begins at a later recheck delay (eventRecheckDelayMs, 12000ms at attempt 1). Neither is derivable from the
		// case's arguments, so both are refused rather than guessed.
		for _, carried := range []string{"deadline_ms", "start_attempt"} {
			rawCarried, ok := x.Args[carried]
			if !ok {
				continue
			}
			var n int64
			if err := json.Unmarshal(rawCarried, &n); err != nil {
				return "", fmt.Errorf("%s %s is not a number: %s", op, carried, rawCarried)
			}
			if n != 0 {
				return "", fmt.Errorf("%s %s is %d: a resumed wait uses its carried deadline/attempt, which changes the slice this rule derives and which no case argument states, so the tuple is UNMEASURED", op, carried, n)
			}
		}
		var ms int64
		traw, ok := x.Args["timeout_ms"]
		if !ok || json.Unmarshal(traw, &ms) != nil {
			return "", fmt.Errorf("%s needs a numeric timeout_ms to derive its reason", op)
		}
		if ms < waitForEventMinTimeoutMs {
			return "", fmt.Errorf("%s timeout_ms %d is below the %dms this rule needs: the wait suspends on min(slice, remaining), remaining is the durable clock's reading after the claim, and a timeout within a claim's elapsed time of the %dms slice makes the reason under-run it, so the tuple is UNMEASURED", op, ms, waitForEventMinTimeoutMs, waitForEventFirstSliceMs)
		}
		return fmt.Sprintf("await_signals(%s, %dms)", renderJSONList(sdk, ids), waitForEventFirstSliceMs), nil
	}
	return "", fmt.Errorf("op %q has no reason rule", op)
}

// reasonList reads a list-taking op's argument as an ordered list of ids.
func reasonList(op string, raw json.RawMessage) ([]string, error) {
	var ids []string
	if err := json.Unmarshal(raw, &ids); err != nil {
		return nil, fmt.Errorf("%s takes a JSON array of ids: %s", op, raw)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("%s takes an empty list, which names nothing to wait for", op)
	}
	return ids, nil
}

// renderJSONList renders ids the way the SDK hands them to the engine. Only the two SDKs this slice covers have a rule; any other is the Go form,
// and an SDK whose spelling differs will show up as a terminal-token mismatch rather than as a silent pass.
func renderJSONList(sdk string, ids []string) string {
	quoted := make([]string, len(ids))
	for i, id := range ids {
		b, _ := json.Marshal(id)
		quoted[i] = string(b)
	}
	if sdk == "python" {
		return "[" + strings.Join(quoted, ", ") + "]"
	}
	return "[" + strings.Join(quoted, ",") + "]"
}

// CompareScaffold compares observed tokens with a scaffold template. It is CompareD0's comparison with one added tolerance, and for the same
// reason: the design's flag-source rule (section 3.6) covers every flag-bearing template token — X's `suspends`, h's `2 service refused stop` and
// d0reg's `1 defer refused stop` — so a component identity with no source for a flag drops it from the template token and the observed token alike.
//
// The tolerance is the update poll. Every suspending K2 binding calls DispatchUpdates before it suspends (cleat/runtime_workflow.go:20-22), so a
// real g1/g2/h run observes a `1.1 !core:cleat_poll_update` (or, under an in-step role, `1.1 <op>/<identity>`) that no section 3.6 template
// contains. The templates keep their literals; this drops an observed token only when all of three conditions hold:
//
//	(a) it sits exactly at X's step path (xPath);
//	(b) it is not the step's own target dispatch (the token labelled xOp, or xOp#k);
//	(c) its identity — after the `!` or the last `/` — is the poll_update target on this ABI.
//
// A poll anywhere else (1.0, 2, after the stop) is not dropped and fails the bracket rule like any undeclared dispatch. A target poll when X is
// itself poll_update is not dropped either: it is the step's target, condition (b). A drop is a Notes entry, never by itself UNMEASURED.
//
// This is a deliberate departure from design section 5.4's `<p> !<identity>` rule, which says no expected sequence contains such a token; it is
// named in this slice's PR body under Deviations.
func (e *Env) CompareScaffold(xPath, xOp string, template, observed []string, stepIdentity map[string]string, sources map[string]engine.HostCallFlagSources) D0Verdict {
	if i := slices.Index(observed, "open "+xPath); i >= 0 && (i+1 >= len(observed) || !strings.HasPrefix(observed[i+1], xPath+" ")) {
		return D0Verdict{Status: "unmeasured", Reasons: []string{fmt.Sprintf("X did not enter the host: `open %s` is followed by nothing inside step %s", xPath, xPath)}}
	}
	observed, notes := e.dropPolls(observed, []guard.ScriptStep{{Path: xPath, Op: xOp}})
	var reasons []string
	want, got := slices.Clone(template), slices.Clone(observed)
	for i, tok := range want {
		fields := strings.Fields(tok)
		if len(fields) < 3 {
			continue
		}
		path, identity := fields[0], stepIdentity[fields[0]]
		for _, flag := range fields[2:] {
			if hasSource(identity, flag, sources) {
				continue
			}
			reasons = append(reasons, fmt.Sprintf("`%s` has no source on %s at step %s", flag, identity, path))
			want[i] = dropFlag(want[i], flag)
			for j := range got {
				if strings.HasPrefix(got[j], path+" ") {
					got[j] = dropFlag(got[j], flag)
				}
			}
		}
	}
	if d := guard.FirstDifference("template", want, got); d != "" {
		return D0Verdict{Status: "fail", Difference: d, Notes: notes}
	}
	if len(reasons) != 0 {
		return D0Verdict{Status: "unmeasured", Reasons: reasons, Notes: notes}
	}
	return D0Verdict{Status: "pass", Notes: notes}
}

// pollingOps is, per SDK, the K2 ops whose binding calls the update dispatch point before it reaches the host call, so a `cleat_poll_update`
// dispatch lands inside that op's own bracket. It is READ from each binding, per op and per SDK, and the two SDKs differ:
//
//	go:     DurableSleepMs (cleat/runtime_workflow.go:22), AwaitChild, AwaitAllChildren, AwaitAnyChild (cleat/runtime_children.go:59,67,75) and
//	        AwaitPromise (cleat/runtime_promises.go:65). NOT DurableAwaitSignals, which has no dispatch point
//	        (cleat/runtime_signals.go:282-287): the arm calls it on purpose, because AwaitSignals refuses a timeout under 1 ms without a host call.
//	        WaitForEvent (op wait_for_event_resumable) dispatches updates before its first call (cleat/runtime_signals.go) and after each code-9 answer,
//	        once its refused-timeout guard has passed (cleat#5183).
//	python: sleep_ms, await_signals_ms, await_child, await_promise_ms and wait_for_event_ms (python-sdk/cleat_sdk/host_calls.py:2053,2318,2519,2764,
//	        and wait_for_event_ms's own, after it validates the timeout). NOT
//	        await_all_children or await_any_child, whose bodies call none.
//	java:   cleatSleepMs, awaitChild, awaitPromiseMs and awaitSignalsMs (`dispatchUpdates();` in crates/cleat-java/src/main/java/cleat/HostCalls.java), and the
//	        resumable wait (HostCalls.java:1448). NOT awaitAllChildren or awaitAnyChild, whose bodies call none.
//	csharp: SleepMs, AwaitSignalsMs, AwaitChild, AwaitPromiseMs and WaitForEventMs (packages/cleat-csharp/src/Bindings: HostCalls.cs,
//	        HostCalls.Signals.cs, HostCalls.Children.cs, HostCalls.Promises.cs, HostCalls.Wait.cs, each calling DispatchUpdates() on its first
//	        line, or after validating a refused argument). NOT AwaitAllChildren or AwaitAnyChild. WaitForEventMs is the op wait_for_event_resumable
//	        at the top level (HostCalls.Wait.cs:74) and wait_for_event_in_handler inside an update handler.
//	rust:   cleat_sleep_ms, await_child, await_signals_ms and await_promise_ms (crates/cleat-sdk/src/host_calls.rs, each a `self.dispatch_updates();` line),
//	        and wait_for_event_ms, which dispatches at the top of the resumable loop (:1571) and, on the handler route, inside the handler. NOT
//	        await_all_children or await_any_child, whose bodies call none.
//	typescript: sleep, waitForSignal, awaitPromise (packages/cleat-ts/index.ts) and awaitAll, awaitAny (packages/cleat-ts/groups/children.ts), each wrapping
//	        its host call in dispatchThen, and the resumable wait (packages/cleat-ts/groups/plugins.ts:167). Unlike Go, await_signals polls. There is no
//	        await_child arm: `ctx.child` starts the child as well.
//
// The plain wait_for_event import has two ops, one per route, and only the handler route is listed (cleat#5424). wait_for_event is the inert route: the
// arm puts the binding in the state a running update handler puts it in, so the binding takes its plain branch and does NOT dispatch, and a poll
// inside that op's bracket must be an untolerated token, or the no-poll claim of the case could never fail. wait_for_event_in_handler is the handler
// route, where the poll that runs the handler, and the registration and completion around it, are the binding's own.
//
// Re-derive with `grep -n 'DispatchUpdates()' cleat/*.go`, `grep -n 'dispatch_updates()' python-sdk/cleat_sdk/host_calls.py`,
// `grep -n 'dispatchUpdates();' crates/cleat-java/src/main/java/cleat/HostCalls.java`,
// `grep -n 'dispatch_updates()' crates/cleat-sdk/src/host_calls.rs`,
// `grep -n 'DispatchUpdates();' packages/cleat-csharp/src/Bindings/*.cs` (its `;` excludes the method's own definition, which is not a dispatch point) and
// `grep -n 'dispatchThen(' packages/cleat-ts/index.ts packages/cleat-ts/groups/children.ts`. An op outside this
// table gets no tolerance: a poll inside a step that should not have one is a departure, not a note. The first run of each tuple is the measurement
// that confirms the table; a tuple that disagrees fails, and the table is not edited to match it.
var pollingOps = map[string][]string{
	"go":         {"sleep", "await_child", "await_all_children", "await_any_child", "await_promise", "wait_for_event_resumable"},
	"python":     {"sleep", "await_signals", "await_child", "await_promise", "wait_for_event_resumable", "wait_for_event_in_handler"},
	"java":       {"sleep", "await_signals", "await_child", "await_promise", "wait_for_event_resumable"},
	"csharp":     {"sleep", "await_signals", "await_child", "await_promise", "wait_for_event_resumable", "wait_for_event_in_handler"},
	"rust":       {"sleep", "await_signals", "await_child", "await_promise", "wait_for_event_resumable", "wait_for_event_in_handler"},
	"typescript": {"sleep", "await_signals", "await_all_children", "await_any_child", "await_promise", "wait_for_event_resumable"},
}

// dropPolls removes from observed every update poll the binding dispatches inside a step whose op is in pollingOps for this leg's SDK, and says
// which ones it dropped. steps is each step the comparison may find a poll inside, as path and op. It is the one tolerance the scaffold
// comparison, the d0 comparison and the fresh/replay/wake trace comparison share: a case's want.trace is one literal for both legs, and the poll is
// per SDK and per op, so no shared sequence could hold it.
func (e *Env) dropPolls(observed []string, steps []guard.ScriptStep) ([]string, []string) {
	pollIdentity := e.target("poll_update")
	if pollIdentity == "" {
		return observed, nil
	}
	var notes []string
	kept := make([]string, 0, len(observed))
	for _, tok := range observed {
		dropped := false
		for _, s := range steps {
			if slices.Contains(pollingOps[e.SDK], s.Op) && toleratedPoll(tok, s.Path, s.Op, pollIdentity) {
				notes = append(notes, fmt.Sprintf("tolerated `%s`: the update poll the binding dispatches inside X's bracket at step %s", tok, s.Path))
				dropped = true
				break
			}
		}
		if !dropped {
			kept = append(kept, tok)
		}
	}
	return kept, notes
}

// toleratedPoll applies CompareScaffold's three conditions to one observed token; the fourth, that the step's op polls at all, is dropPolls's.
func toleratedPoll(tok, xPath, xOp, pollIdentity string) bool {
	if !strings.HasPrefix(tok, xPath+" ") {
		return false
	}
	fields := strings.Fields(tok)
	if len(fields) < 2 {
		return false
	}
	label := fields[1]
	if label == xOp || strings.HasPrefix(label, xOp+"#") {
		return false
	}
	identity := label
	if i := strings.IndexByte(identity, '!'); i >= 0 {
		identity = identity[i+1:]
	}
	if i := strings.LastIndexByte(identity, '/'); i >= 0 {
		identity = identity[i+1:]
	}
	return identity == pollIdentity
}

// d0XPath is where a d0 case's X sits: the d0 arm's script is [defer, X, after], and guard/handles.go:156-162 keys a D3.answers case's answer
// at exactly this path.
const d0XPath = "1"

// d0RegReason is the terminal reason a d0reg replay leaves. It is the engine's fallback when a stop unwound the guest without a reason of its
// own (engine/executor.go:580-583), which is the same value d0's template pins (d0End). A cut history replays a REGISTRATION, not a wait, so
// this is not ReasonOf's to derive; TestD0RegKnownPositive measures it and the template takes the measurement.
const d0RegReason = "workflow suspended"

// scaffoldX is the call under test's step inside a generated scaffold script.
func scaffoldX(mode guard.Mode, steps []guard.Step) (guard.Step, error) {
	switch mode {
	case "g1", "g2", "h":
		if len(steps) != 3 || len(steps[1].Body) != 3 {
			return guard.Step{}, fmt.Errorf("the %s scaffold script is not the three-step form ScaffoldScript builds", mode)
		}
		return steps[1].Body[1], nil
	case "d0reg":
		if len(steps) != 3 {
			return guard.Step{}, fmt.Errorf("the d0reg scaffold script is not the three-step form ScaffoldScript builds")
		}
		return steps[1], nil
	}
	return guard.Step{}, fmt.Errorf("mode %s is not a scaffold mode", mode)
}

// childPending says, per substituted child id, whether that child is still running. await_all_children's reason names the first PENDING child
// (engine/children.go:792-812), so a case seeding c1 completed and c2 running suspends on c2 and the terminal token must say so.
func childPending(c guard.Case) (map[string]bool, error) {
	seeds, err := ParseSeeds(c.Host.SeedValues)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool)
	for _, s := range seeds {
		if s.Kind != "child" {
			continue
		}
		out[SeedID(c.ID, s.ID)] = s.State == "running"
	}
	return out, nil
}

// ScaffoldPrecondition reports a named precondition failure for a scaffold mode's observed tokens, or "" when the mode measured what it exists to
// measure. d0reg's precondition — the cut history is `[call, defer]` — is a property of the history, not of the tokens, and lives in the arm
// (cutAfterDefer), so it is not here.
func ScaffoldPrecondition(mode guard.Mode, observed []string) string {
	switch mode {
	case "g1":
		if !scaffoldSuspended(observed) {
			return "arm G1: the call at 1.1 did not suspend, so no guest drain stopped there and nothing about the defer rule was measured"
		}
	case "h":
		// Arm H's precondition is that the body's call at step 2 was REFUSED, which is the rule test's own predicate — it fails when arm H's ops
		// contain `body` (engine/defer_suspension_rule_test.go:132-134). The h template leaves step 2 unclosed (`2 service refused stop`, no
		// `close 2`), so a `close 2` with no `refused` flag on a step-2 token is a body that ran. A `close 2` beside a `2 service refused stop` is
		// NOT this precondition: the host refused the call and the binding swallowed the stop instead of unwinding, which the template's unclosed
		// step 2 exists to report as a trace departure. `drain host` cannot stand in for this: a defer segment where the binding lets the body
		// run still reaches its own 1.1, suspends there, and then enters the host drain, so the host-drain event is emitted on exactly the run
		// this precondition exists to reject. Matching it alone turned such a run into a trace departure (ledger-able) instead of UNMEASURED.
		if slices.Contains(observed, "close 2") && !step2Refused(observed) {
			return "arm H never reached a host drain: the body's call at step 2 ran (`close 2` was observed, and it is refused in the h template), so the guest reached its own drain instead of the host's"
		}
		// Second condition, for the message: the body was refused, but the host drain still never switched on. Matching `drain host` (the engine's
		// own event at engine/durablecalls.go:114) rather than the `2 service refused stop` literal is what keeps a leg with no source for the
		// `refused` flag from being reported as "no drain": the flag-source rule drops the flag from the token while the drain did start.
		if !slices.Contains(observed, "drain host") {
			return "arm H never reached a host drain: the observed tokens carry no `drain host`, so the host drain did not switch on"
		}
		if !scaffoldSuspended(observed) {
			return "arm H: the call at 1.1 did not suspend, so the host drain did not continue past it"
		}
	}
	return ""
}

// step2Refused reports whether any step-2 token carries the `refused` flag: the host refused the body's call there. A leg with no source for
// the flag drops it from the token in place (the flag-source rule), so a sourceless refusal reads as not-refused here and a `close 2` beside
// it still counts as a body that ran. A `close 2` next to this flag is the binding swallowing the stop, not a body that ran, and is left to
// the template comparison to fail by name.
func step2Refused(observed []string) bool {
	for _, tok := range observed {
		fields := strings.Fields(tok)
		if len(fields) < 3 || fields[0] != "2" {
			continue
		}
		for _, f := range fields[2:] {
			if f == "refused" {
				return true
			}
		}
	}
	return false
}

// scaffoldSuspended says whether the call at 1.1 entered the host and suspended: some dispatch inside 1.1's bracket carries `suspends`.
//
// It scans the whole bracket, not the token after `open 1.1`, and that is load-bearing: the update poll the binding dispatches before it
// suspends sits at 1.1 too, so in a real g1/h run the suspending token is the SECOND inside the bracket. Reading only the first token reports
// a correct, suspending run as UNMEASURED — measured 2026-12-21 on TestScaffoldModesDriveTheRealArm's g1 arm, which the narrower version
// failed on a run whose tokens ended `1.1 sleep suspends`.
func scaffoldSuspended(observed []string) bool {
	inside := false
	for _, tok := range observed {
		fields := strings.Fields(tok)
		if len(fields) == 0 {
			continue
		}
		if fields[0] == "open" && len(fields) == 2 && fields[1] == "1.1" {
			inside = true
			continue
		}
		if !inside {
			continue
		}
		if fields[0] != "1.1" {
			return false // the bracket ended (or another step opened) before any suspending dispatch
		}
		if slices.Contains(fields[2:], "suspends") {
			return true
		}
	}
	return false
}

// cutAfterDefer cuts a fresh history after its first defer registration, which is where a run killed there ends (tests/csharp/defer_test.go:29-30).
// It reports the cut history's shape as a named precondition failure: anything but `[call, defer]` means the scaffold's own run did not look like
// a kill at the registration, so the replay below it measures nothing.
func cutAfterDefer(history []engine.EventRecord) ([]engine.EventRecord, error) {
	for i, ev := range history {
		if ev.EventType != engine.EventTypeDefer {
			continue
		}
		cut := cloneHistory(history[:i+1])
		if len(cut) != 2 || cut[0].EventType != engine.EventTypeCall || cut[1].EventType != engine.EventTypeDefer {
			kinds := make([]string, len(cut))
			for j, e := range cut {
				kinds[j] = string(e.EventType)
			}
			return nil, fmt.Errorf("the d0reg scaffold's cut history is %v, want [call, defer]: the run it cuts did not look like a kill at the registration", kinds)
		}
		return cut, nil
	}
	return nil, fmt.Errorf("the d0reg scaffold recorded no defer registration to cut after")
}

// deferPhaseMarked says whether a history holds a call the host drain made from a defer body: a `cleanup` call stamped `in_defer_phase`
// (design section 3.6's d0reg row). A replay that ignored WithStopAtLastStoppable cannot pass the token template alone, which is why this is
// asserted beside it.
func deferPhaseMarked(history []engine.EventRecord) bool {
	for _, ev := range history {
		if ev.EventType == engine.EventTypeCall && ev.Op == "cleanup" && ev.InDeferPhase {
			return true
		}
	}
	return false
}

// runD0Reg runs the d0reg scaffold: a fresh run, its history cut after the defer registration, and that history replayed with
// WithDeferPhase() and WithStopAtLastStoppable() (design section 3.6, tests/csharp/defer_test.go:17-63). The two halves share one store set so
// the replay's accesses are its own (AccessMark); the cut history's shape is the mode's precondition, checked before the replay runs.
func (e *Env) runD0Reg(ctx context.Context, c guard.Case, steps []guard.Step, nonce string) (ReplayRun, *Unmeasured, error) {
	var out ReplayRun
	block, err := parseHost(c.Host)
	if err != nil {
		return out, nil, err
	}
	seeds, err := ParseSeeds(c.Host.SeedValues)
	if err != nil {
		return out, nil, err
	}
	for i := range seeds {
		seeds[i].ID = seedID(c.ID, seeds[i])
	}
	st := e.newStores(block, seeds)
	args := scriptInput(nonce, false, steps)
	freshIn, u, err := e.fixtureOver(ctx, block, c.ID, seeds, args, nonce, nil, st, true)
	if err != nil {
		return out, nil, err
	}
	if u != nil {
		return out, u, nil
	}
	fresh, err := Run(ctx, e.Wasm, freshIn)
	if err != nil {
		return out, nil, err
	}
	out.Fresh = fresh
	cut, err := cutAfterDefer(fresh.History)
	if err != nil {
		return out, &Unmeasured{err.Error()}, nil
	}
	replayIn, u, err := e.fixtureOver(ctx, block, c.ID, seeds, args, nonce,
		[]engine.EngineOption{engine.WithDeferPhase(), engine.WithStopAtLastStoppable()}, st, false)
	if err != nil {
		return out, nil, err
	}
	if u != nil {
		return out, u, nil
	}
	replayIn.History = cut
	replayIn.AccessMark = st.Log.Mark()
	replay, err := Run(ctx, e.Wasm, replayIn)
	if err != nil {
		return out, nil, err
	}
	out.Replay = replay
	return out, nil, nil
}

// scaffoldIdentity maps each template step path to the identity its declared op dispatches on this ABI, for CompareScaffold's flag-source rule.
// X's path takes X's target; every scaffold-made step takes the target of the op the scaffold gave it.
func (e *Env) scaffoldIdentity(mode guard.Mode, xOp string) map[string]string {
	id := make(map[string]string)
	switch mode {
	case "g1", "g2", "h":
		id["0"], id["1"] = e.target("defer"), e.target("defer")
		id["2"], id["1.0"], id["1.2"], id["0.0"] = e.target("service"), e.target("service"), e.target("service"), e.target("service")
		id["1.1"] = e.target(xOp)
	case "d0reg":
		id["0"], id["1.0"] = e.target("service"), e.target("service")
		id["1"] = e.target(xOp)
	}
	return id
}

// checkScaffold evaluates a scaffold mode's non-d0 wants: the template comparison, the handle, pair and effects comparisons and any
// want.answer / want.suspended / want.history the case states. A precondition failure is UNMEASURED (never a trace departure, which the ledger
// would accept as a known failure), and so is a CompareScaffold verdict of unmeasured.
//
// Everything independent of the template is computed BEFORE the comparison, so an unmeasured verdict names the other departures too: a
// flag-source gap that hides a real handle or effects failure behind its own reason would send the next reader to fix the source and miss the
// second defect.
func (e *Env) checkScaffold(t guard.Tuple, c guard.Case, o observation, handles map[string][]string, xPath, xOp string, template []string, effects guard.Effects) ([]guard.Departure, *Unmeasured) {
	// A scaffold tuple takes its sequence AND its effects from the template. A case that states its own would have them ignored — a want block
	// nothing compares is a case that measured nothing, and silently. Refuse it by name, in the direction that cannot be mistaken for a pass.
	if _, stated := c.Want.Trace[t.Mode]; stated {
		return nil, &Unmeasured{fmt.Sprintf("a %s case states want.trace.%s, and the %s sequence is the runner's template: the case's block would be compared against nothing", t.Mode, t.Mode, t.Mode)}
	}
	// want.effects and want.outcomes are addressed to the modes that compare them: fresh, replay and wake (checkWant's checkOutcomes and
	// effectsOf). A scaffold tuple takes its effects from the template, so it must leave them to that tuple — but only a case that derives one
	// has anything comparing them. A d0 credit does NOT count (checkD0 compares neither block), so a D0.* + scaffold case has them compared by
	// nothing and is refused exactly like a scaffold-only one.
	if !caseDerivesWantBlockMode(c) {
		if len(c.Want.Effects) != 0 {
			return nil, &Unmeasured{fmt.Sprintf("a %s case states want.effects, and the %s effects are the template's column: the case's block would be compared against nothing", t.Mode, t.Mode)}
		}
		if len(c.Want.Outcomes) != 0 {
			return nil, &Unmeasured{fmt.Sprintf("a %s case states want.outcomes, which the scaffold arm does not compare: a stated expectation nothing checks is a case that measured nothing", t.Mode)}
		}
	}
	// want.answer is the answer for X's dispatch, read from the trace of a STOPPING run (design section 3.3:401-407). Its key names the path X
	// occupied in the script that ran, and each mode runs a different script: 1 in d0's ([defer, X, after]), 1.1 here (1 for d0reg). So this
	// tuple reads the key at its own X path, and when the case derives d0 — the shape a D3.answers credit forces — it reads d0's key and
	// compares it at this script's X path: the answer is a property of the seeded object, not of where X sits. Any other key is compared by
	// nothing here, so it is refused by name rather than silently ignored.
	answer, hasAnswer := c.Want.Answer[xPath]
	derivesD0 := caseDerivesModeIn(c, "d0")
	if !hasAnswer && derivesD0 {
		answer, hasAnswer = c.Want.Answer[d0XPath]
	}
	for path := range c.Want.Answer {
		if path == xPath || (path == d0XPath && derivesD0) {
			continue
		}
		return nil, &Unmeasured{fmt.Sprintf("a %s case states answer@%s, but this script runs X at %s: an answer key is written for the script its tuple runs, and no other tuple of this case runs that one", t.Mode, path, xPath)}
	}
	if p := ScaffoldPrecondition(t.Mode, o.tokens.Tokens); p != "" {
		// The precondition says WHY the mode measured nothing; the comparison says WHERE the run left the template. Both, because an early stop
		// at `close 1.0` and a run that skipped `1.0` entirely produce the same "did not suspend" text, and the first difference is what tells
		// them apart (design section 6.2).
		if v := e.CompareScaffold(xPath, xOp, template, o.tokens.Tokens, e.scaffoldIdentity(t.Mode, xOp), e.Sources); v.Status == "fail" {
			p += "; the first difference: " + v.Difference
		}
		return nil, &Unmeasured{p}
	}
	if t.Mode == "d0reg" && !deferPhaseMarked(o.obs.History) {
		// The token template alone cannot tell a replay that ran the registration's body from one that ignored WithStopAtLastStoppable, so this
		// history property is asserted beside it. It is checked here, before the comparison, so an UNMEASURED verdict still carries it.
		return nil, &Unmeasured{"the d0reg replay recorded no `cleanup` call stamped in_defer_phase: the replay did not run the registration's body from a defer body"}
	}
	var out []guard.Departure
	out = append(out, checkHandleIn(c.ID, o, handles)...)
	out = append(out, e.checkPairs(o)...)
	out = append(out, checkEffects(effects, o.obs.Accesses)...)
	for _, msg := range CheckStopSources(o.obs.Raw, e.Sources) {
		out = append(out, departure("trace", msg))
	}
	// The one answer this script can address: its own X dispatch, whether the case keyed it at xPath or (deriving d0) at d0's X path.
	if hasAnswer {
		if got := e.answerOf(o, xPath); got == nil {
			out = append(out, departure("answer@"+xPath, "no answer recorded for the dispatch"))
		} else if !jsonEqual(*got, string(answer)) {
			out = append(out, departure("answer@"+xPath, *got))
		}
	}
	// want.history and want.suspended are written against the case's own script, which the fresh, replay and wake arms run. Where the case
	// derives one of those, this tuple leaves the blocks to that tuple; a scaffold-only case has no such companion, so they are applied here.
	if !caseDerivesWantBlockMode(c) {
		if s := c.Want.Suspended; s != nil {
			suspended := o.obs.Suspension != nil
			reason := ""
			if suspended {
				reason = o.obs.Suspension.Reason
			}
			if s.ReasonContains == "" && suspended || s.ReasonContains != "" && !strings.Contains(reason, s.ReasonContains) {
				out = append(out, departure("suspended", map[string]any{"suspended": suspended, "reason": reason}))
			}
		}
		for i, want := range c.Want.History {
			out = append(out, checkHistory(i, want, o.obs.History)...)
		}
	}
	verdict := e.CompareScaffold(xPath, xOp, template, o.tokens.Tokens, e.scaffoldIdentity(t.Mode, xOp), e.Sources)
	switch verdict.Status {
	case "fail":
		out = append(out, departure("trace", verdict.Difference))
	case "unmeasured":
		reason := strings.Join(verdict.Reasons, "; ")
		if len(out) != 0 {
			reason += "; and this run also departed at " + describeDepartures(out)
		}
		return nil, &Unmeasured{reason}
	}
	return out, nil
}

// describeDepartures renders a departure set compactly, for an UNMEASURED reason that has to carry the departures it would otherwise hide.
func describeDepartures(ds []guard.Departure) string {
	parts := make([]string, len(ds))
	for i, d := range ds {
		parts[i] = d.Assertion + " " + string(d.Observed)
	}
	return strings.Join(parts, ", ")
}
