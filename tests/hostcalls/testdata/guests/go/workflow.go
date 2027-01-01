// Package hostcallsscript is the Go script guest of the cross-SDK host-call conformance suite (cleat#4193, docs/design/cross-sdk-conformance.md
// sections 5.2 and 5.4). One entry, `Run`, interprets a JSON step list; each step is looked up in a dispatch table of the SDK's real public
// bindings, run, and mapped onto the closed outcome vocabulary of section 3.4. The input is the step list and nothing else: no `want` crosses into
// the guest, so an outcome cannot be shaped to fit an expectation.
//
//	input:  {"nonce": "<run nonce>", "noBrackets": false, "steps": [{"op": "<name>", "args": {...}, "body": [...]}, ...]}
//	output: {"outcomes": [<outcome>, ...]}   one per top-level step, written only when the run completes
//
// Every step is bracketed through the SDK's log binding with `cleat-hostcalls/<nonce>/open/<path>` and `.../close/<path>`, and the script ends
// with `.../return`, so the runner can tell which host calls a step's own binding made (section 5.4). `noBrackets` suppresses every bracket and is the
// self-test's known-negative only: the runner never sets it for a real case.
//
// The arms call the adapter field names on a handle named `h` (`DurableCall`, `Now`, `SideEffect`, ...), because the method surface
// scripts/sdk-host-call-coverage.py computes for Go is the set of those field names and its call pattern is `\bh\.<Field>\s*\(`.
//
// There is deliberately NO arm for the ops whose Go binding does not dispatch the host call: uuid, json_parse, json_stringify and
// interrupt_requested. An arm calling h.UUID would dispatch `core:cleat_workflow_id` (through the host-backed WorkflowID closure), not
// `core:cleat_uuid`, inside its brackets: a dispatch of the wrong identity, not a conformance result. The step reports `unsupported`, which the
// leg accepts only for an identity Go declares in `expected_unsupported` — since cleat#5125, as a `permanent:` record under the guard's
// `permanentFor` allowlist. `fetch` is a K1 row with its own case file (cases/fetch.json) and has no arm either: the Go SDK's Fetch* methods map to cleat_call, so `core:cleat_fetch` is a `permanent:` record and every Go fetch tuple reports `unsupported` (cleat#5166). `defer_phase` has an arm since cleat#5192: Go has the public `h.DeferPhase`.
//
// The guest never catches the SDK's stop signal: a step that stops the run unwinds through the entry wrapper and no outcome list is written.
package hostcallsscript

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/cleat-team/cleat/cleat"
)

type step struct {
	Op   string                     `json:"op"`
	Args map[string]json.RawMessage `json:"args"`
	Body []step                     `json:"body"`
}

type scriptInput struct {
	Nonce      string `json:"nonce"`
	NoBrackets bool   `json:"noBrackets"`
	Steps      []step `json:"steps"`
}

// outcome is one step's normalised result (design section 3.4). A field the SDK does not expose is absent, never filled in.
type outcome struct {
	Path       string          `json:"path"`
	Op         string          `json:"op"`
	Kind       string          `json:"kind"`
	Value      json.RawMessage `json:"value,omitempty"`
	Empty      bool            `json:"empty,omitempty"`
	Code       *int            `json:"code,omitempty"`
	Retryable  *bool           `json:"retryable,omitempty"`
	Text       *string         `json:"text,omitempty"`
	DeadlineMs *int64          `json:"deadline_ms,omitempty"`
	Attempt    *int            `json:"attempt,omitempty"`
}

type guest struct {
	h        cleat.HostCalls
	nonce    string
	brackets bool
	outcomes map[string]outcome
}

// Run interprets the script.
func Run(h cleat.HostCalls, input string) (string, error) {
	// The Go runtime's collector reads the clock through WASI (clock_time_get) when it paces a cycle, and a cycle can start inside any allocation: one
	// landed inside a step's brackets in the g2 scaffold after a sleep wake, where the trace builder (rightly) labels any dispatch it does not
	// recognise `!core:clock_time_get`. The script's heap is a few kilobytes, so collecting is pure cost here and switching it off removes the one
	// runtime source of a dispatch inside a step (measured 2026-12-21: durable-sleep's g2 tuple, `1.2 !core:clock_time_get` twice, on every run).
	// It applies to EVERY case, not only the K2 ones: the K1 `L.payload.*` cases build payloads up to the cap and run with the collector off too.
	// Their Go leg stayed green with it, and a case that needs a collected heap must turn it back on for itself.
	debug.SetGCPercent(-1)
	var in scriptInput
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		return "", fmt.Errorf("hostcallsscript: input is not a script: %w", err)
	}
	g := &guest{h: h, nonce: in.Nonce, brackets: !in.NoBrackets, outcomes: map[string]outcome{}}
	var list []outcome
	for i, s := range in.Steps {
		list = append(list, g.runStep(s, fmt.Sprint(i)))
	}
	g.bracket("return")
	out, _ := json.Marshal(map[string]any{"outcomes": list})
	return string(out), nil
}

func (g *guest) bracket(what string) {
	if g.brackets {
		g.h.DurableLog("cleat-hostcalls/" + g.nonce + "/" + what)
	}
}

func (g *guest) runBody(steps []step, prefix string) {
	for i, s := range steps {
		g.runStep(s, prefix+fmt.Sprint(i))
	}
}

func (g *guest) runStep(s step, path string) outcome {
	g.bracket("open/" + path)
	o := g.dispatch(s, path)
	o.Path, o.Op = path, s.Op
	g.outcomes[path] = o
	g.bracket("close/" + path)
	return o
}

// arg resolves one argument: a literal, or the `value` of an earlier step's `ok` outcome for {"$from": "<path>"}.
func (g *guest) arg(s step, name string) (json.RawMessage, error) {
	raw, ok := s.Args[name]
	if !ok {
		return nil, nil
	}
	var ref struct {
		From *string `json:"$from"`
	}
	if json.Unmarshal(raw, &ref) == nil && ref.From != nil {
		prior, found := g.outcomes[*ref.From]
		if !found || prior.Kind != "ok" {
			return nil, fmt.Errorf("cleat-hostcalls: $from %s is not ok", *ref.From)
		}
		return prior.Value, nil
	}
	return raw, nil
}

func (g *guest) str(s step, name, def string) (string, error) {
	raw, err := g.arg(s, name)
	if err != nil {
		return "", err
	}
	if raw == nil {
		return def, nil
	}
	var v string
	if json.Unmarshal(raw, &v) == nil {
		return v, nil
	}
	return string(raw), nil
}

// int resolves a numeric argument, so a case can state an interval or a policy field as a JSON number rather than as text the arm re-parses.
func (g *guest) int(s step, name string, def int64) (int64, error) {
	raw, err := g.arg(s, name)
	if err != nil {
		return 0, err
	}
	if raw == nil {
		return def, nil
	}
	var v int64
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0, fmt.Errorf("cleat-hostcalls: argument %s is not a number: %s", name, string(raw))
	}
	return v, nil
}

// bool resolves a boolean argument. A value that is not a JSON boolean is an error, so a case that writes "true" as text is not read as true.
func (g *guest) bool(s step, name string, def bool) (bool, error) {
	raw, err := g.arg(s, name)
	if err != nil {
		return false, err
	}
	if raw == nil {
		return def, nil
	}
	var v bool
	if err := json.Unmarshal(raw, &v); err != nil {
		return false, fmt.Errorf("cleat-hostcalls: argument %s is not a boolean: %s", name, string(raw))
	}
	return v, nil
}

func ok(value string) outcome {
	raw, _ := json.Marshal(value)
	return outcome{Kind: "ok", Value: raw, Empty: value == ""}
}

func okNumber(n int64) outcome {
	return outcome{Kind: "ok", Value: json.RawMessage(fmt.Sprint(n))}
}

// okDocument is ok for a result that is a JSON document: it is decoded, and a string that is not JSON is kept as a string.
func okDocument(value string) outcome {
	if value != "" && json.Valid([]byte(value)) {
		return outcome{Kind: "ok", Value: json.RawMessage(value)}
	}
	return ok(value)
}

func notFound() outcome { return outcome{Kind: "not_found"} }

// raised maps an SDK error onto `raised`, with only the fields the SDK's public error exposes: Go's are code, retryable and text.
func raised(err error) outcome {
	text := fmt.Sprint(err)
	o := outcome{Kind: "raised", Text: &text}
	var ce *cleat.CallError
	if errors.As(err, &ce) {
		code, retry := int(ce.Code), ce.Retryable()
		o.Code, o.Retryable = &code, &retry
	}
	return o
}

// strings resolves an argument that is a JSON array of strings (a list parameter's ids or names). A missing argument is an empty list.
func (g *guest) strings(s step, name string) ([]string, error) {
	raw, err := g.arg(s, name)
	if err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, nil
	}
	var v []string
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("cleat-hostcalls: argument %s is not a list of strings: %s", name, string(raw))
	}
	return v, nil
}

// documentOf drops the empty fields of a document, so both script guests state the same JSON for a result the SDK leaves empty: a zero-value
// key is omitted, never null (cleat/runtime_children.go:9-13 is the Go SDK's own omit-empty form).
func documentOf(fields map[string]string) map[string]string {
	out := make(map[string]string, len(fields))
	// Sorted keys: the guest analyzer refuses a map range (E021), and the output is the same either way.
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		if fields[k] != "" {
			out[k] = fields[k]
		}
	}
	return out
}

// childDocument is one child's result as the document both guests state: {"run_id": r, "result": res}, with an empty field omitted.
func childDocument(r cleat.ChildResult) map[string]string {
	fields := map[string]string{"run_id": r.RunID, "result": r.Result}
	if r.Error != "" {
		fields["error"] = r.Error
	}
	return documentOf(fields)
}

func (g *guest) dispatch(s step, path string) outcome {
	h := g.h
	switch s.Op {
	case "log":
		msg, err := g.str(s, "message", "")
		if err != nil {
			return raised(err)
		}
		h.DurableLog(msg)
		return outcome{Kind: "ok"}
	case "now":
		return okNumber(h.Now().UnixMilli())
	case "random":
		return okNumber(h.Random())
	case "version":
		return okNumber(int64(h.Version()))
	case "min_version":
		return okNumber(int64(h.MinVersion()))
	case "workflow_id":
		return ok(h.WorkflowID())
	case "run_id":
		return ok(h.RunID())
	case "get_scope":
		objectType, instanceKey := h.GetScope()
		raw, _ := json.Marshal(map[string]string{"object_type": objectType, "instance_key": instanceKey})
		return outcome{Kind: "ok", Value: raw}
	case "poll_cancellation":
		// The host answers one string and "" means nothing is pending (engine/component_callbacks.go), so not-cancelled is `not_found` on both ABIs.
		cancelled, reason := h.PollCancellation()
		if !cancelled {
			return notFound()
		}
		return ok(reason)
	case "poll_signal":
		name, err := g.str(s, "name", "")
		if err != nil {
			return raised(err)
		}
		payload, found, err := h.PollSignal(name)
		switch {
		case err != nil:
			return raised(err)
		case !found:
			return notFound()
		}
		return okDocument(payload)
	case "poll_update":
		envelope, found, err := h.PollUpdate()
		switch {
		case err != nil:
			return raised(err)
		case !found:
			return notFound()
		}
		return okDocument(envelope)
	case "poll_child":
		runID, err := g.str(s, "run_id", "")
		if err != nil {
			return raised(err)
		}
		status, result, err := h.PollChild(runID)
		// cleat#5227: a FAILED child is an answer, not a host error. The adapter returns it as (status "failed", result, err) with err the
		// child's own error text, and a host error as ("", "", err); the status field is what separates them, with no reading of the text. The
		// guest states the failed child as the document the engine answered, as every other guest does.
		if err != nil && status == "" {
			return raised(err)
		}
		answer := map[string]string{"status": status}
		if result != "" {
			answer["result"] = result
		}
		if err != nil {
			answer["error"] = fmt.Sprint(err)
		}
		raw, _ := json.Marshal(answer)
		return outcome{Kind: "ok", Value: raw}
	case "side_effect_recorded":
		// The op under test is the lookup SideEffect makes first (cleat#4113); the closure's value is only what a fresh run records.
		value, err := g.str(s, "value", "v")
		if err != nil {
			return raised(err)
		}
		held, err := h.SideEffect(func() (string, error) { return value, nil })
		if err != nil {
			return raised(err)
		}
		return ok(held)
	case "side_effect":
		// The op under test is the direct write (cleat#5169): no lookup, so on a replay the write is dispatched inside this step's brackets and the
		// host answers the recorded value whatever is passed.
		value, err := g.str(s, "value", "v")
		if err != nil {
			return raised(err)
		}
		held, err := h.SideEffectWrite(value)
		if err != nil {
			return raised(err)
		}
		return ok(held)
	case "call", "service":
		svc, err := g.str(s, "svc", "svc")
		if err != nil {
			return raised(err)
		}
		operation, err := g.str(s, "operation", "op")
		if err != nil {
			return raised(err)
		}
		request, err := g.str(s, "request", "{}")
		if err != nil {
			return raised(err)
		}
		response, err := h.DurableCall(svc, operation, request)
		if err != nil {
			return raised(err)
		}
		return okDocument(response)
	case "call_retry":
		svc, err := g.str(s, "svc", "svc")
		if err != nil {
			return raised(err)
		}
		operation, err := g.str(s, "operation", "op")
		if err != nil {
			return raised(err)
		}
		request, err := g.str(s, "request", "{}")
		if err != nil {
			return raised(err)
		}
		maxAttempts, err := g.int(s, "max_attempts", 3)
		if err != nil {
			return raised(err)
		}
		initialMs, err := g.int(s, "initial_interval_ms", 1000)
		if err != nil {
			return raised(err)
		}
		backoff100x, err := g.int(s, "backoff_coefficient_100x", 200)
		if err != nil {
			return raised(err)
		}
		maxMs, err := g.int(s, "max_interval_ms", 30000)
		if err != nil {
			return raised(err)
		}
		nonRetryable, err := g.str(s, "non_retryable_errors", "")
		if err != nil {
			return raised(err)
		}
		policy := cleat.RetryPolicy{
			MaxAttempts:        int(maxAttempts),
			InitialInterval:    time.Duration(initialMs) * time.Millisecond,
			BackoffCoefficient: float64(backoff100x) / 100,
			MaxInterval:        time.Duration(maxMs) * time.Millisecond,
		}
		if nonRetryable != "" {
			policy.NonRetryableErrors = strings.Split(nonRetryable, ",")
		}
		response, err := h.DurableCallWithRetry(svc, operation, request, policy)
		if err != nil {
			return raised(err)
		}
		return okDocument(response)
	case "call_heartbeat":
		svc, err := g.str(s, "svc", "svc")
		if err != nil {
			return raised(err)
		}
		operation, err := g.str(s, "operation", "op")
		if err != nil {
			return raised(err)
		}
		request, err := g.str(s, "request", "{}")
		if err != nil {
			return raised(err)
		}
		intervalMs, err := g.int(s, "heartbeat_interval_ms", 1000)
		if err != nil {
			return raised(err)
		}
		response, err := h.DurableCallWithHeartbeat(svc, operation, request, time.Duration(intervalMs)*time.Millisecond)
		if err != nil {
			return raised(err)
		}
		return okDocument(response)
	case "send":
		svc, err := g.str(s, "svc", "svc")
		if err != nil {
			return raised(err)
		}
		operation, err := g.str(s, "operation", "op")
		if err != nil {
			return raised(err)
		}
		request, err := g.str(s, "request", "{}")
		if err != nil {
			return raised(err)
		}
		if err := h.DurableSend(svc, operation, request); err != nil {
			return raised(err)
		}
		return outcome{Kind: "ok"}
	case "schedule_invoke":
		svc, err := g.str(s, "svc", "svc")
		if err != nil {
			return raised(err)
		}
		operation, err := g.str(s, "operation", "op")
		if err != nil {
			return raised(err)
		}
		request, err := g.str(s, "request", "{}")
		if err != nil {
			return raised(err)
		}
		delayMs, err := g.int(s, "delay_ms", 0)
		if err != nil {
			return raised(err)
		}
		if err := h.ScheduleInvoke(svc, operation, request, delayMs); err != nil {
			return raised(err)
		}
		return outcome{Kind: "ok"}
	case "signal":
		target, err := g.str(s, "target", "")
		if err != nil {
			return raised(err)
		}
		name, err := g.str(s, "signal_name", "")
		if err != nil {
			return raised(err)
		}
		payload, err := g.str(s, "payload", "{}")
		if err != nil {
			return raised(err)
		}
		if err := h.SignalWorkflow(target, name, payload); err != nil {
			return raised(err)
		}
		return outcome{Kind: "ok"}
	case "child_workflow":
		name, err := g.str(s, "name", "")
		if err != nil {
			return raised(err)
		}
		input, err := g.str(s, "input", "{}")
		if err != nil {
			return raised(err)
		}
		id, err := h.ChildWorkflow(name, input)
		if err != nil {
			return raised(err)
		}
		return ok(id)
	case "child_workflow_with_options":
		name, err := g.str(s, "name", "")
		if err != nil {
			return raised(err)
		}
		input, err := g.str(s, "input", "{}")
		if err != nil {
			return raised(err)
		}
		version, err := g.int(s, "version", 0)
		if err != nil {
			return raised(err)
		}
		priority, err := g.int(s, "priority", 0)
		if err != nil {
			return raised(err)
		}
		policy, err := g.str(s, "parent_close_policy", "")
		if err != nil {
			return raised(err)
		}
		id, err := h.ChildWorkflowWithOptions(name, input, cleat.ChildWorkflowOptions{
			Version:           int(version),
			Priority:          int(priority),
			ParentClosePolicy: cleat.ParentClosePolicy(policy),
		})
		if err != nil {
			return raised(err)
		}
		return ok(id)
	case "create_promise":
		name, err := g.str(s, "name", "")
		if err != nil {
			return raised(err)
		}
		// The WIT carries ttl-ms; the Go surface takes only the name, so a case that states a ttl states one this arm ignores on purpose.
		id, err := h.CreatePromise(name)
		if err != nil {
			return raised(err)
		}
		return ok(id)
	case "resolve_promise":
		id, err := g.str(s, "id", "")
		if err != nil {
			return raised(err)
		}
		value, err := g.str(s, "value", "")
		if err != nil {
			return raised(err)
		}
		if err := h.ResolvePromise(id, value); err != nil {
			return raised(err)
		}
		return outcome{Kind: "ok"}
	case "reject_promise":
		id, err := g.str(s, "id", "")
		if err != nil {
			return raised(err)
		}
		message, err := g.str(s, "error", "")
		if err != nil {
			return raised(err)
		}
		if err := h.RejectPromise(id, message); err != nil {
			return raised(err)
		}
		return outcome{Kind: "ok"}
	case "run_detached":
		name, err := g.str(s, "name", "")
		if err != nil {
			return raised(err)
		}
		input, err := g.str(s, "input", "{}")
		if err != nil {
			return raised(err)
		}
		if err := h.RunDetached(name, input); err != nil {
			return raised(err)
		}
		return outcome{Kind: "ok"}
	case "start_detached":
		name, err := g.str(s, "name", "")
		if err != nil {
			return raised(err)
		}
		input, err := g.str(s, "input", "{}")
		if err != nil {
			return raised(err)
		}
		id, err := h.StartDetached(name, input)
		if err != nil {
			return raised(err)
		}
		return ok(id)
	case "cron_create":
		// The four arguments are the call's replay identity as well as its parameters (engine/schedules.go:87-95), so each is passed as the case
		// names it and none is defaulted here: a variant that changes one of them has to change the guest's call, not this arm.
		name, err := g.str(s, "name", "")
		if err != nil {
			return raised(err)
		}
		expr, err := g.str(s, "expr", "")
		if err != nil {
			return raised(err)
		}
		zone, err := g.str(s, "tz", "")
		if err != nil {
			return raised(err)
		}
		input, err := g.str(s, "input", "{}")
		if err != nil {
			return raised(err)
		}
		id, err := h.ScheduleCron(name, expr, zone, input)
		if err != nil {
			return raised(err)
		}
		return ok(id)
	case "cron_delete":
		id, err := g.str(s, "id", "")
		if err != nil {
			return raised(err)
		}
		if err := h.DeleteCron(id); err != nil {
			return raised(err)
		}
		return outcome{Kind: "ok"}
	case "cron_list":
		// ListCrons answers a JSON array as text; okDocument decodes it so both script guests carry the same value, not one array and one string.
		list, err := h.ListCrons()
		if err != nil {
			return raised(err)
		}
		return okDocument(list)
	case "plugin_call":
		plugin, err := g.str(s, "plugin", "")
		if err != nil {
			return raised(err)
		}
		function, err := g.str(s, "function", "")
		if err != nil {
			return raised(err)
		}
		input, err := g.str(s, "input", "")
		if err != nil {
			return raised(err)
		}
		response, err := h.PluginCall(plugin, function, input)
		if err != nil {
			return raised(err)
		}
		return okDocument(response)
	case "plugin_call_streaming":
		plugin, err := g.str(s, "plugin", "")
		if err != nil {
			return raised(err)
		}
		function, err := g.str(s, "function", "")
		if err != nil {
			return raised(err)
		}
		input, err := g.str(s, "input", "")
		if err != nil {
			return raised(err)
		}
		events, err := h.PluginCallStreaming(plugin, function, input)
		if err != nil {
			return raised(err)
		}
		// The adapter fills a buffered channel and closes it before returning (wasm/adapter_metadata.go), so this drain terminates. The frame is
		// the channel's own JSON form, which is what Python's single yield carries too: neither arm normalises the other's shape (design 3.4).
		chunks := make([]cleat.StreamEvent, 0, 2)
		for event := range events {
			chunks = append(chunks, event)
		}
		raw, err := json.Marshal(chunks)
		if err != nil {
			return raised(err)
		}
		return outcome{Kind: "ok", Value: raw}
	case "sleep":
		// DurableSleepMs, not DurableSleep: the Duration form only forwards to it, and the case states milliseconds as the WIT does.
		ms, err := g.int(s, "duration_ms", 0)
		if err != nil {
			return raised(err)
		}
		h.DurableSleepMs(ms)
		return outcome{Kind: "ok"}
	case "await_signals":
		// DurableAwaitSignals, not AwaitSignals: the latter refuses a timeout that rounds to 0 ms WITHOUT a host call (cleat#1331), which would make
		// the L.timeout.neg and .zero cases unreachable. This is the method that dispatches core:cleat_await_signals with the timeout as given.
		names, err := g.strings(s, "names")
		if err != nil {
			return raised(err)
		}
		timeoutMs, err := g.int(s, "timeout_ms", 0)
		if err != nil {
			return raised(err)
		}
		name, payload, timedOut, err := h.DurableAwaitSignals(names, timeoutMs)
		switch {
		case err != nil:
			return raised(err)
		case timedOut:
			return outcome{Kind: "timed_out"}
		}
		raw, _ := json.Marshal(documentOf(map[string]string{"name": name, "payload": payload}))
		return outcome{Kind: "ok", Value: raw}
	case "await_child":
		runID, err := g.str(s, "run_id", "")
		if err != nil {
			return raised(err)
		}
		result, err := h.AwaitChild(runID)
		if err != nil {
			return raised(err)
		}
		return ok(result)
	case "await_all_children":
		runIDs, err := g.strings(s, "run_ids")
		if err != nil {
			return raised(err)
		}
		results, err := h.AwaitAllChildren(runIDs)
		if err != nil {
			return raised(err)
		}
		docs := make([]map[string]string, 0, len(results))
		for _, r := range results {
			docs = append(docs, childDocument(r))
		}
		raw, _ := json.Marshal(docs)
		return outcome{Kind: "ok", Value: raw}
	case "await_any_child":
		runIDs, err := g.strings(s, "run_ids")
		if err != nil {
			return raised(err)
		}
		runID, result, err := h.AwaitAnyChild(runIDs)
		// cleat#5227: a failed WINNER is an answer, not a host error. The adapter returns it as (run id, "", err) with err the child's own error
		// text, and a host error as ("", "", err); the run id is what separates them, with no reading of the text.
		if err != nil && runID == "" {
			return raised(err)
		}
		winner := cleat.ChildResult{RunID: runID, Result: result}
		if err != nil {
			winner.Error = fmt.Sprint(err)
		}
		raw, _ := json.Marshal(childDocument(winner))
		return outcome{Kind: "ok", Value: raw}
	case "await_promise":
		// AwaitPromise takes a Duration, and time.Duration(ms) * time.Millisecond wraps for any ms above about 9.2e12, which the host would read as
		// "do not wait" (cleat#4144). The saturating conversion is the SDK's own AwaitPromiseMs one (cleat/runtime_promises.go:88-95), which is not an
		// adapter field a script can call, so the arm repeats it: a timeout the Duration cannot hold is the largest Duration, which is what a Go
		// workflow that wants "as long as possible" writes (cleat.WaitForever).
		id, err := g.str(s, "promise_id", "")
		if err != nil {
			return raised(err)
		}
		timeoutMs, err := g.int(s, "timeout_ms", 0)
		if err != nil {
			return raised(err)
		}
		timeout := cleat.WaitForever
		if timeoutMs <= math.MaxInt64/int64(time.Millisecond) {
			timeout = time.Duration(timeoutMs) * time.Millisecond
		}
		result, timedOut, err := h.AwaitPromise(id, timeout)
		switch {
		case err != nil:
			return raised(err)
		case timedOut:
			return outcome{Kind: "timed_out"}
		}
		raw, _ := json.Marshal(map[string]string{"result": result})
		return outcome{Kind: "ok", Value: raw}
	case "wait_for_event_resumable":
		// WaitForEvent is the public method, and it dispatches core:cleat_wait_for_event_resumable: the adapter sets both wait hooks and the resumable one
		// is taken first (cleat/runtime_signals.go; wasm.TestWaitForEventImportsBothWaitHooks, cleat#5181). It takes a Duration, so the timeout is the
		// saturating conversion the AwaitPromise arm uses: a timeout the Duration cannot hold is cleat.WaitForever (about 9.2e12 ms), not a wrapped negative.
		plugin, err := g.str(s, "plugin", "")
		if err != nil {
			return raised(err)
		}
		function, err := g.str(s, "function", "")
		if err != nil {
			return raised(err)
		}
		input, err := g.str(s, "input", "")
		if err != nil {
			return raised(err)
		}
		names, err := g.strings(s, "names")
		if err != nil {
			return raised(err)
		}
		timeoutMs, err := g.int(s, "timeout_ms", 0)
		if err != nil {
			return raised(err)
		}
		timeout := cleat.WaitForever
		if timeoutMs <= math.MaxInt64/int64(time.Millisecond) {
			timeout = time.Duration(timeoutMs) * time.Millisecond
		}
		event, err := h.WaitForEvent(plugin, function, input, names, timeout)
		if err != nil {
			return raised(err)
		}
		return okDocument(event)
	case "continue_as_new":
		// The K4 lifecycle calls. ContinueAsNew arms a suspension the host reports as `continue_as_new`: the guest's next host call is refused and the
		// run ends suspended, so this arm's `ok` is never written (the entry wrapper unwinds first). A Go error is the step's `raised`.
		input, err := g.str(s, "input", "{}")
		if err != nil {
			return raised(err)
		}
		if err := h.ContinueAsNew(input); err != nil {
			return raised(err)
		}
		return outcome{Kind: "ok"}
	case "continue_as_new_versioned":
		// The same call carrying a version. This arm exists since cleat#5190 aligned the generated import with the host's i32; before that a guest that
		// imported the call could not be instantiated. The SDK method takes an int64 and refuses a value outside 0..2147483647 itself.
		input, err := g.str(s, "input", "{}")
		if err != nil {
			return raised(err)
		}
		version, err := g.int(s, "new_version", 0)
		if err != nil {
			return raised(err)
		}
		if err := h.ContinueAsNewWithVersion(input, version); err != nil {
			return raised(err)
		}
		return outcome{Kind: "ok"}
	case "set_scope":
		// SetScope returns the previous scope in the host's own spelling and swallows a host refusal (cleat/runtime_workflow.go:165-181), so the
		// only outcome it states is the string. A contended scope is not a refusal: the host arms a suspension and answers an ordinary word outside a defer drain (inside one, the stop word, cleat#5191).
		objectType, err := g.str(s, "object_type", "")
		if err != nil {
			return raised(err)
		}
		instanceKey, err := g.str(s, "instance_key", "")
		if err != nil {
			return raised(err)
		}
		return ok(h.SetScope(objectType, instanceKey))
	case "acquire_lock":
		// AcquireLock, the Duration form, forwards to AcquireLockMs (cleat/runtime.go:1476-1478) -- which is not an adapter field a script can call --
		// so the arm converts the case's milliseconds and the host records the same ttl_ms.
		key, err := g.str(s, "key", "")
		if err != nil {
			return raised(err)
		}
		ttlMs, err := g.int(s, "ttl_ms", 60000)
		if err != nil {
			return raised(err)
		}
		acquired, err := h.AcquireLock(key, time.Duration(ttlMs)*time.Millisecond)
		if err != nil {
			return raised(err)
		}
		return outcome{Kind: "ok", Value: json.RawMessage(fmt.Sprint(acquired))}
	case "release_lock":
		key, err := g.str(s, "key", "")
		if err != nil {
			return raised(err)
		}
		if err := h.ReleaseLock(key); err != nil {
			return raised(err)
		}
		return outcome{Kind: "ok"}
	case "set_query_state":
		key, err := g.str(s, "key", "")
		if err != nil {
			return raised(err)
		}
		value, err := g.str(s, "value", "")
		if err != nil {
			return raised(err)
		}
		h.SetQueryState(key, value)
		return outcome{Kind: "ok"}
	case "defer_phase":
		on, err := g.bool(s, "on", false)
		if err != nil {
			return raised(err)
		}
		h.DeferPhase(on)
		return outcome{Kind: "ok"}
	case "register_update_handler":
		// The WIT import takes only the name; the handler is guest memory the host never sees. This one answers no result, which resolves a caller's
		// promise with null, and no K4 binding delivers an update, so it never runs.
		name, err := g.str(s, "name", "")
		if err != nil {
			return raised(err)
		}
		h.RegisterUpdateHandler(name, func(string) (cleat.JSONResult, error) { return cleat.JSONResult{}, nil }, nil)
		return outcome{Kind: "ok"}
	case "complete_update":
		requestID, err := g.str(s, "request_id", "")
		if err != nil {
			return raised(err)
		}
		result, err := g.str(s, "outcome", "")
		if err != nil {
			return raised(err)
		}
		message, err := g.str(s, "err", "")
		if err != nil {
			return raised(err)
		}
		if err := h.CompleteUpdate(requestID, result, message); err != nil {
			return raised(err)
		}
		return outcome{Kind: "ok"}
	case "defer":
		id, err := h.DurableDeferFunc(func() { g.runBody(s.Body, path+".") })
		if err != nil {
			return raised(err)
		}
		return ok(id)
	}
	if strings.TrimSpace(s.Op) == "" {
		return raised(errors.New("hostcallsscript: step has no op"))
	}
	return outcome{Kind: "unsupported"}
}
