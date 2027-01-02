package com.cleat.hostcalls;

import cleat.CleatEntry;
import cleat.CleatResult;
import cleat.HostCalls;
import cleat.JsonHelper;
import cleat.JsonResult;
import cleat.SuspendSignal;

import java.util.ArrayList;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/**
 * The Java script guest of the cross-SDK host-call conformance suite (cleat#4193, docs/design/cross-sdk-conformance.md
 * sections 5.2 and 5.4). One entry, {@code run}, interprets a JSON step list; each step is looked up in {@link #dispatch}, a
 * table of the SDK's real public bindings, run, and mapped onto the closed outcome vocabulary of section 3.4. The input is
 * the step list and nothing else: no {@code want} crosses into the guest, so an outcome cannot be shaped to fit an expectation.
 *
 * <pre>
 *   input:  {"nonce": "&lt;run nonce&gt;", "noBrackets": false, "steps": [{"op": "&lt;name&gt;", "args": {...}, "body": [...]}, ...]}
 *   output: {"outcomes": [&lt;outcome&gt;, ...]}   one per top-level step, written only when the run completes
 * </pre>
 *
 * Every step is bracketed through the SDK's log binding with {@code cleat-hostcalls/<nonce>/open/<path>} and
 * {@code .../close/<path>}, and the script ends with {@code .../return}, so the runner can tell which host calls a step's own
 * binding made (section 5.4). {@code noBrackets} suppresses every bracket and is the self-test's known-negative only.
 *
 * <p>The arms call the SDK's public method names on a variable named {@code h}, because the method surface
 * scripts/sdk-host-call-coverage.py computes for Java is the set of public methods of {@code HostCalls} and its call
 * pattern is {@code \bh\.<method>\s*\(}; the op table records the same names and section 6.6 checks them.
 *
 * <p>{@code interrupt_requested} calls the public {@code HostCalls.interruptRequested} (cleat#5210), which binds
 * {@code cleat_interrupt_requested}; it is no longer an unsupported step. {@code defer_phase}
 * calls the public {@code HostCalls.deferPhase}, never the static {@code HostCalls.setDeferPhase} that the SDK's own drain makes
 * (cleat#5242), and {@code side_effect} calls the direct write {@code HostCalls.sideEffect(String)} (cleat#5243). {@code wait_for_event_resumable} calls
 * the public {@code HostCalls.waitForEventMs}, which dispatches pending updates before its first call and after each
 * "still waiting" answer (code 9). {@code wait_for_event} has no arm: the binding never dispatches the plain import
 * (cleat#4539), so that identity is a permanent departure.
 *
 * <p>The guest matches error text in exactly one place: {@code poll_signal}. The binding reports "no such signal pending" as a
 * {@link CleatResult} error whose text is {@code "signal not found: " + name}, so that one error is the step's {@code not_found}
 * outcome, a function of the SDK's native result (section 3.4). Every other error, in that arm and in every other, is the step's
 * {@code raised} outcome whatever the message says, so a binding that reports an absence as an error reports it as
 * {@code raised} here. Nor does the guest catch the SDK's
 * stop, {@link SuspendSignal}: the generated entry wrapper owns that exception, and a step that stops the run unwinds through
 * it, so no outcome list is written. It never catches {@code Error} or {@code Throwable} either.
 */
public final class ScriptGuest {

    private ScriptGuest() {
    }

    /** The run's loop state: the bracket nonce, whether brackets are on, and the outcomes written so far, by path. */
    private static final class State {
        final String nonce;
        final boolean brackets;
        final Map<String, Map<String, Object>> outcomes = new HashMap<>();

        State(String nonce, boolean brackets) {
            this.nonce = nonce;
            this.brackets = brackets;
        }
    }

    @CleatEntry(name = "run")
    @SuppressWarnings("unchecked")
    public static Map<String, Object> run(HostCalls h, Map<String, Object> input) {
        Object nonce = input.get("nonce");
        State st = new State(nonce == null ? "" : String.valueOf(nonce), !Boolean.TRUE.equals(input.get("noBrackets")));
        Object steps = input.get("steps");
        List<Object> list = new ArrayList<>();
        if (steps instanceof List) {
            int i = 0;
            for (Object s : (List<Object>) steps) {
                list.add(runStep(h, st, (Map<String, Object>) s, String.valueOf(i)));
                i++;
            }
        }
        bracket(h, st, "return");
        Map<String, Object> out = new LinkedHashMap<>();
        out.put("outcomes", list);
        return out;
    }

    private static void bracket(HostCalls h, State st, String what) {
        if (st.brackets) {
            h.cleatLog("cleat-hostcalls/" + st.nonce + "/" + what);
        }
    }

    @SuppressWarnings("unchecked")
    private static void runBody(HostCalls h, State st, Object steps, String prefix) {
        if (!(steps instanceof List)) {
            return;
        }
        int i = 0;
        for (Object s : (List<Object>) steps) {
            runStep(h, st, (Map<String, Object>) s, prefix + i);
            i++;
        }
    }

    /**
     * One step: the open bracket, the arm, the outcome, and the close bracket (section 5.4). An exception from the arm is the
     * step's {@code raised} outcome, not a failure of the run: an SDK-layer refusal dispatches nothing, so the raw trace has
     * {@code open p} and {@code close p} with no dispatch between them. The stop is the one exception that is not caught.
     */
    private static Map<String, Object> runStep(HostCalls h, State st, Map<String, Object> step, String path) {
        bracket(h, st, "open/" + path);
        Map<String, Object> outcome;
        try {
            outcome = dispatch(h, st, step, path);
        } catch (RuntimeException e) {
            if (e instanceof SuspendSignal) {
                throw e;
            }
            outcome = raised(e.getMessage() == null ? e.toString() : e.getMessage());
        }
        Object op = step.get("op");
        outcome.put("path", path);
        outcome.put("op", op == null ? "" : String.valueOf(op));
        st.outcomes.put(path, outcome);
        bracket(h, st, "close/" + path);
        return outcome;
    }

    // ---- arguments ----

    /**
     * One argument: a literal, or the {@code value} of an earlier step's {@code ok} outcome for {@code {"$from": "<path>"}}. A
     * reference to anything but an {@code ok} raises the design's text; the runner turns that text into UNMEASURED (section 3.3).
     */
    @SuppressWarnings("unchecked")
    private static Object arg(State st, Map<String, Object> step, String name) {
        Object args = step.get("args");
        if (!(args instanceof Map)) {
            return null;
        }
        Object raw = ((Map<String, Object>) args).get(name);
        if (raw instanceof Map && ((Map<String, Object>) raw).containsKey("$from")) {
            String from = String.valueOf(((Map<String, Object>) raw).get("$from"));
            Map<String, Object> prior = st.outcomes.get(from);
            if (prior == null || !"ok".equals(prior.get("kind"))) {
                throw new IllegalArgumentException("cleat-hostcalls: $from " + from + " is not ok");
            }
            return prior.get("value");
        }
        return raw;
    }

    /** A text argument: a string as it is, anything else as its JSON text. A missing argument is {@code def}. */
    private static String str(State st, Map<String, Object> step, String name, String def) {
        Object raw = arg(st, step, name);
        if (raw == null) {
            return def;
        }
        if (raw instanceof String) {
            return (String) raw;
        }
        return JsonHelper.stringify(raw);
    }

    /** A boolean argument. A JSON non-bool is refused, the way {@code num} refuses a non-number. A missing argument is {@code def}. */
    private static boolean bool(State st, Map<String, Object> step, String name, boolean def) {
        Object raw = arg(st, step, name);
        if (raw == null) {
            return def;
        }
        if (raw instanceof Boolean) {
            return (Boolean) raw;
        }
        throw new IllegalArgumentException("cleat-hostcalls: argument " + name + " is not a boolean: " + JsonHelper.stringify(raw));
    }

    /** A numeric argument, so a case can state an interval or a policy field as a JSON number. */
    private static long num(State st, Map<String, Object> step, String name, long def) {
        Object raw = arg(st, step, name);
        if (raw == null) {
            return def;
        }
        if (raw instanceof Number) {
            return ((Number) raw).longValue();
        }
        throw new IllegalArgumentException("cleat-hostcalls: argument " + name + " is not a number: " + JsonHelper.stringify(raw));
    }

    /** An argument that is a JSON array of strings (a list parameter's ids or names). A missing argument is an empty list. */
    @SuppressWarnings("unchecked")
    private static String[] strings(State st, Map<String, Object> step, String name) {
        Object raw = arg(st, step, name);
        if (raw == null) {
            return new String[0];
        }
        if (!(raw instanceof List)) {
            throw new IllegalArgumentException("cleat-hostcalls: argument " + name + " is not a list of strings: " + JsonHelper.stringify(raw));
        }
        List<Object> items = (List<Object>) raw;
        String[] out = new String[items.size()];
        for (int i = 0; i < out.length; i++) {
            if (!(items.get(i) instanceof String)) {
                throw new IllegalArgumentException("cleat-hostcalls: argument " + name + " is not a list of strings: " + JsonHelper.stringify(raw));
            }
            out[i] = (String) items.get(i);
        }
        return out;
    }

    // ---- outcomes (section 3.4): a field the SDK does not expose is absent, never filled in ----

    private static Map<String, Object> outcome(String kind) {
        Map<String, Object> o = new LinkedHashMap<>();
        o.put("kind", kind);
        return o;
    }

    private static Map<String, Object> ok() {
        return outcome("ok");
    }

    private static Map<String, Object> okValue(Object value) {
        Map<String, Object> o = ok();
        o.put("value", value);
        return o;
    }

    private static Map<String, Object> okText(String value) {
        Map<String, Object> o = okValue(value);
        if (value.isEmpty()) {
            o.put("empty", Boolean.TRUE);
        }
        return o;
    }

    /**
     * {@code ok} for a result that is a JSON document: it is decoded, and a string that is not exactly one JSON value is kept as
     * a string. The acceptance is {@link StrictJson}'s, not {@code JsonHelper.parse}'s, which stops after the first value
     * ("12 apples" is 12, "1e999" is Infinity); the Go guest's {@code json.Valid} and the Python guest's {@code json.loads} refuse both.
     */
    private static Map<String, Object> okDocument(String value) {
        if (StrictJson.isDocument(value)) {
            try {
                return okValue(JsonHelper.parse(value, Object.class));
            } catch (RuntimeException e) {
                // StrictJson's accepted set is a subset of what the SDK can decode, so this is not expected; the text is the honest answer.
            }
        }
        return okText(value);
    }

    private static Map<String, Object> raised(String text) {
        Map<String, Object> o = outcome("raised");
        o.put("text", text);
        return o;
    }

    /**
     * {@code raised} for a failed SDK result: the text is ALWAYS the message, as in the C#, Python and Go guests, and {@code code} and
     * {@code retryable} are added only when the failure carries the host's call-error code (cleat#5208). A failure with no code (a
     * guest-side one, or a call whose result layout has none) states the text alone, and the leg's per-field check then reads only
     * what the case asks for.
     */
    private static Map<String, Object> raised(CleatResult<?> r) {
        Map<String, Object> o = raised(r.getError());
        if (r.getErrorCode() != null) {
            o.put("code", r.getErrorCode());
            o.put("retryable", r.isRetryable());
        }
        return o;
    }

    private static Map<String, Object> done(CleatResult<?> r) {
        return r.isOk() ? ok() : raised(r);
    }

    private static Map<String, Object> text(CleatResult<String> r) {
        return r.isOk() ? okText(r.getValue()) : raised(r);
    }

    private static Map<String, Object> document(CleatResult<String> r) {
        return r.isOk() ? okDocument(r.getValue()) : raised(r);
    }

    // ---- the dispatch table: one arm per op the shared call table has on this SDK's ABI ----

    private static Map<String, Object> dispatch(HostCalls h, State st, Map<String, Object> step, String path) {
        Object opValue = step.get("op");
        String op = opValue == null ? "" : String.valueOf(opValue);
        switch (op) {
            case "log":
                h.cleatLog(str(st, step, "message", ""));
                return ok();
            case "now":
                return okValue(h.now());
            case "random":
                return okValue(h.random());
            case "version":
                return okValue(h.version());
            case "min_version":
                return okValue(h.minVersion());
            case "workflow_id":
                return okText(h.currentWorkflowId());
            case "run_id":
                return okText(h.currentRunId());
            case "get_scope": {
                String[] scope = h.getScope();
                Map<String, Object> value = new LinkedHashMap<>();
                value.put("object_type", scope[0]);
                value.put("instance_key", scope[1]);
                return okValue(value);
            }
            case "uuid":
                return okText(h.uuid(str(st, step, "seed", "")));
            case "json_parse":
                return document(h.jsonParse(str(st, step, "input", "")));
            case "json_stringify":
                return document(h.jsonStringify(str(st, step, "input", "")));
            case "fetch": {
                // cleatFetch decodes the reply into a FetchResult (statusCode, headers, body), so the arm re-serialises it into the worker's
                // {status, headers, body} document (cleat#5233). JsonHelper.parseObject answers an empty map for an empty string, and its values are
                // Objects, so they are copied into the Map<String, String> cleatFetch takes.
                Map<String, String> headers = new LinkedHashMap<>();
                for (Map.Entry<String, Object> e : JsonHelper.parseObject(str(st, step, "headers", "")).entrySet()) {
                    headers.put(e.getKey(), String.valueOf(e.getValue()));
                }
                CleatResult<HostCalls.FetchResult> r = h.cleatFetch(
                    str(st, step, "method", ""), str(st, step, "url", ""), headers, str(st, step, "body", ""));
                if (r.isErr()) {
                    return raised(r);
                }
                Map<String, Object> reply = new LinkedHashMap<>();
                reply.put("status", r.getValue().statusCode);
                reply.put("headers", r.getValue().headers);
                reply.put("body", r.getValue().body);
                return okValue(reply);
            }
            case "poll_cancellation": {
                // The reason the host wrote is the answer when cancelled, as the Go guest states it (cleat#5209).
                CleatResult<HostCalls.Cancellation> r = h.pollCancellationWithReason();
                if (r.isErr()) {
                    return raised(r);
                }
                return r.getValue().isCancelled() ? okText(r.getValue().getReason()) : outcome("not_found");
            }
            case "interrupt_requested":
                return okValue(h.interruptRequested() ? 1 : 0);
            case "poll_signal": {
                // The binding reports "no such signal pending" as an error whose text is exactly this (HostCalls.pollSignal), the same answer
                // Go and Python give as not-found, so it is the one error this arm states as `not_found` rather than `raised`.
                String name = str(st, step, "name", "");
                CleatResult<String> r = h.pollSignal(name);
                if (r.isErr() && r.getError().equals("signal not found: " + name)) {
                    return outcome("not_found");
                }
                return document(r);
            }
            case "poll_update": {
                CleatResult<String> r = h.pollUpdate();
                if (r.isErr()) {
                    return raised(r);
                }
                return r.getValue().isEmpty() ? outcome("not_found") : okDocument(r.getValue());
            }
            case "poll_child":
                return document(h.pollChild(str(st, step, "run_id", "")));
            case "side_effect":
                // The direct write: the value was computed before the host was asked, and the host answers the recorded one on replay (cleat#5243).
                return text(h.sideEffect(str(st, step, "value", "v")));
            case "defer_phase":
                // The public binding, which tells the host only (cleat#5242). The drain's own bracket lands after the return, outside every step.
                h.deferPhase(bool(st, step, "on", false));
                return ok();
            case "side_effect_recorded": {
                // The op under test is the lookup sideEffectOnce makes first (cleat#4113); the closure's value is only what a fresh run records.
                String value = str(st, step, "value", "v");
                return text(h.sideEffectOnce(() -> value));
            }
            case "call":
            case "service":
                return document(h.call(str(st, step, "svc", "svc"), str(st, step, "operation", "op"), str(st, step, "request", "{}")));
            case "call_retry": {
                String nonRetryable = str(st, step, "non_retryable_errors", "");
                HostCalls.RetryPolicy policy = new HostCalls.RetryPolicy(
                    (int) num(st, step, "max_attempts", 3),
                    num(st, step, "initial_interval_ms", 1000),
                    num(st, step, "backoff_coefficient_100x", 200) / 100.0,
                    num(st, step, "max_interval_ms", 30000),
                    nonRetryable.isEmpty() ? new String[0] : nonRetryable.split(","));
                // The raw overload sends the request text as given, as the call arm does, so a payload-limit case reaches the host
                // (cleat#5232); a response that is not JSON then reads `ok` with the text, as Go's and Python's okDocument report it.
                return document(h.cleatCallWithRetry(str(st, step, "svc", "svc"), str(st, step, "operation", "op"), str(st, step, "request", "{}"), policy));
            }
            case "call_heartbeat":
                return document(h.cleatCallHeartbeat(str(st, step, "svc", "svc"), str(st, step, "operation", "op"), str(st, step, "request", "{}"),
                    num(st, step, "heartbeat_interval_ms", 1000)));
            case "send":
                return done(h.cleatSend(str(st, step, "svc", "svc"), str(st, step, "operation", "op"), str(st, step, "request", "{}")));
            case "schedule_invoke":
                return done(h.scheduleInvokeMs(str(st, step, "svc", "svc"), str(st, step, "operation", "op"), str(st, step, "request", "{}"),
                    num(st, step, "delay_ms", 0)));
            case "signal":
                return done(h.signalWorkflow(str(st, step, "target", ""), str(st, step, "signal_name", ""), str(st, step, "payload", "{}")));
            case "child_workflow":
                return text(h.childWorkflow(str(st, step, "name", ""), str(st, step, "input", "{}")));
            case "child_workflow_with_options":
                // The binding takes a version and a parent-close policy and no priority, so a case that states a priority states one this arm cannot pass.
                return text(h.childWorkflowWithOptions(str(st, step, "name", ""), str(st, step, "input", "{}"), num(st, step, "version", 0),
                    str(st, step, "parent_close_policy", "")));
            case "create_promise":
                // The WIT carries ttl-ms; the Java surface takes only the name, so a case that states a ttl states one this arm ignores on purpose.
                return text(h.createPromise(str(st, step, "name", "")));
            case "resolve_promise":
                return done(h.resolvePromise(str(st, step, "id", ""), str(st, step, "value", "")));
            case "reject_promise":
                return done(h.rejectPromise(str(st, step, "id", ""), str(st, step, "error", "")));
            case "run_detached":
                return done(h.runDetached(str(st, step, "name", ""), str(st, step, "input", "{}")));
            case "start_detached":
                return text(h.startDetached(str(st, step, "name", ""), str(st, step, "input", "{}")));
            case "cron_create":
                // The four arguments are the call's replay identity as well as its parameters, so each is passed as the case names it and none is defaulted.
                return text(h.scheduleCron(str(st, step, "name", ""), str(st, step, "expr", ""), str(st, step, "tz", ""), str(st, step, "input", "{}")));
            case "cron_delete":
                return done(h.deleteCron(str(st, step, "id", "")));
            case "cron_list":
                return document(h.listCrons());
            case "plugin_call":
                return document(h.pluginCall(str(st, step, "plugin", ""), str(st, step, "function", ""), str(st, step, "input", "")));
            case "wait_for_event_resumable":
                return document(h.waitForEventMs(str(st, step, "plugin", ""), str(st, step, "function", ""), str(st, step, "input", ""),
                        strings(st, step, "names"), num(st, step, "timeout_ms", 0)));
            case "plugin_call_streaming":
                return document(h.pluginCallStreaming(str(st, step, "plugin", ""), str(st, step, "function", ""), str(st, step, "input", "")));
            case "sleep":
                // cleatSleepMs, the millisecond form: cleatSleep only converts seconds. A suspending sleep throws, so only a replayed one returns.
                h.cleatSleepMs(num(st, step, "duration_ms", 0));
                return ok();
            case "await_signals": {
                CleatResult<HostCalls.AwaitSignalsResult> r = h.awaitSignalsMs(strings(st, step, "names"), num(st, step, "timeout_ms", 0));
                if (r.isErr()) {
                    return raised(r);
                }
                if (r.getValue().timedOut) {
                    return outcome("timed_out");
                }
                Map<String, Object> value = new LinkedHashMap<>();
                if (!r.getValue().signalName.isEmpty()) {
                    value.put("name", r.getValue().signalName);
                }
                if (!r.getValue().payload.isEmpty()) {
                    value.put("payload", r.getValue().payload);
                }
                return okValue(value);
            }
            case "await_child":
                return text(h.awaitChild(str(st, step, "run_id", "")));
            case "await_all_children":
                return document(h.awaitAllChildren(strings(st, step, "run_ids")));
            case "await_any_child":
                return document(h.awaitAnyChild(strings(st, step, "run_ids")));
            case "await_promise": {
                // awaitPromiseMs, the millisecond form: awaitPromise takes seconds and dispatches the same host call.
                CleatResult<HostCalls.AwaitPromiseResult> r = h.awaitPromiseMs(str(st, step, "promise_id", ""), num(st, step, "timeout_ms", 0));
                if (r.isErr()) {
                    return raised(r);
                }
                if (r.getValue().timedOut) {
                    return outcome("timed_out");
                }
                Map<String, Object> value = new LinkedHashMap<>();
                value.put("result", r.getValue().result);
                return okValue(value);
            }
            case "continue_as_new":
                // The run suspends with `continue_as_new` on the host's next call, so this arm's `ok` is never written.
                return done(h.continueAsNew(str(st, step, "input", "{}")));
            case "continue_as_new_versioned":
                return done(h.continueAsNewVersioned(str(st, step, "input", "{}"), (int) num(st, step, "new_version", 0)));
            case "set_scope":
                return okText(h.setScope(str(st, step, "object_type", ""), str(st, step, "instance_key", "")));
            case "acquire_lock": {
                // acquireLockMs, the millisecond form: acquireLock takes seconds and dispatches the same host call.
                CleatResult<Boolean> r = h.acquireLockMs(str(st, step, "key", ""), num(st, step, "ttl_ms", 60000));
                return r.isOk() ? okValue(r.getValue()) : raised(r);
            }
            case "release_lock":
                return done(h.releaseLock(str(st, step, "key", "")));
            case "set_query_state":
                h.setQueryState(str(st, step, "key", ""), str(st, step, "value", ""));
                return ok();
            case "register_update_handler":
                // The host sees only the name; the handler is guest memory. This one answers no result, and no case delivers an update, so it never runs.
                h.registerUpdateHandler(str(st, step, "name", ""), payload -> JsonResult.NONE, null);
                return ok();
            case "complete_update":
                return done(h.completeUpdate(str(st, step, "request_id", ""), str(st, step, "outcome", ""), str(st, step, "err", "")));
            case "defer": {
                Object body = step.get("body");
                return text(h.deferFunc(() -> runBody(h, st, body, path + ".")));
            }
            default:
                break;
        }
        if (op.trim().isEmpty()) {
            return raised("hostcallsscript: step has no op");
        }
        return outcome("unsupported");
    }
}
