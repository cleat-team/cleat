//! The Rust script guest of the cross-SDK host-call conformance suite (cleat#4193,
//! docs/design/cross-sdk-conformance.md sections 5.2 and 5.4). One entry, `run`, interprets a JSON step
//! list; each step is looked up in `dispatch`, a table of the SDK's real public bindings, run, and mapped
//! onto the closed outcome vocabulary of section 3.4. The input is the step list and nothing else: no
//! `want` crosses into the guest, so an outcome cannot be shaped to fit an expectation.
//!
//!     input:  {"nonce": "<run nonce>", "noBrackets": false, "steps": [{"op": "<name>", "args": {...}, "body": [...]}, ...]}
//!     output: {"outcomes": [<outcome>, ...]}   one per top-level step, written only when the run completes
//!
//! Every step is bracketed through the SDK's log binding with `cleat-hostcalls/<nonce>/open/<path>` and
//! `.../close/<path>`, and the script ends with `.../return`, so the runner can tell which host calls a
//! step's own binding made (section 5.4). `noBrackets` suppresses every bracket and is the self-test's
//! known-negative only: the runner never sets it for a real case.
//!
//! The arms call the SDK's public method names (`h.cleat_sleep_ms(...)`, `h.signal_workflow(...)`, ...) as
//! `h.<method>(`, because the method surface scripts/sdk-host-call-coverage.py computes for Rust is the set
//! of public methods of `HostCalls`; the op table records the same names and section 6.6 checks them. A
//! generic method's type goes on the `let` binding, never as a turbofish, which that scan cannot read.
//!
//! The stop. Go and Python never catch the stop: it unwinds through the entry wrapper, so no outcome and no
//! close bracket are written for the stopped step. Rust has no unwinding (`panic=abort`), so a stop is
//! `Err(CallError::Suspended)` plus the thread-local flag `cleat_sdk::mark_suspended` sets, and several
//! bindings (`poll_signal`, `poll_child`, the `(String, Option<String>)` family) cannot show it in their
//! return value at all. After every arm `run_step` therefore asks `is_suspended()` BEFORE it records the
//! outcome or the close bracket, and returns `Err(Suspended)` up through `?` to `#[cleat_entry]`, which reads
//! the flag and reports the suspension. That is the route this SDK has to the same observable behaviour:
//! no outcome, no close bracket, no later step.
//!
//! A defer body clears the flag first. The entry returns `SUSPEND_SENTINEL` with the flag still set, and in
//! a defer segment the host then runs `__cleat_run_deferred` on the same instance; a stale flag would make
//! the first step of the drain read as stopped and drop its outcome and its close bracket.

use std::cell::RefCell;
use std::collections::BTreeMap;
use std::rc::Rc;

use cleat_macro::cleat_entry;
use cleat_sdk::{
    clear_suspended, is_suspended, CallError, ChildWorkflowOptions, HostCalls, Json, RetryPolicy,
};
use serde::Deserialize;
use serde_json::{json, Map, Value};

#[derive(Deserialize)]
struct Input {
    nonce: String,
    #[serde(rename = "noBrackets", default)]
    no_brackets: bool,
    steps: Vec<Value>,
}

/// The run's loop state: the bracket nonce, whether brackets are on, and the outcomes written so far (a map
/// only for `$from` lookup; it is never iterated for output, which keeps step order).
struct State {
    nonce: String,
    brackets: bool,
    outcomes: BTreeMap<String, Value>,
}

type Shared = Rc<RefCell<State>>;

/// How a step ends other than with an outcome: the stop (which must unwind) or a `raised` outcome.
enum Fail {
    Stop,
    Raised(Value),
}

impl From<String> for Fail {
    fn from(text: String) -> Fail {
        Fail::Raised(raised(text))
    }
}

impl From<CallError> for Fail {
    /// A failure that carries a wire call-error code (`CallError::code`) is `raised` with that code, `retryable` from
    /// `CallError::retryable` and the SDK's own text, so a case that states any of the three is checked against what the binding
    /// returns (cleat#5197). A failure with no code (`Failed`) is text only.
    fn from(err: CallError) -> Fail {
        match err {
            CallError::Suspended => Fail::Stop,
            CallError::Failed(text) => Fail::Raised(raised(text)),
            err => Fail::Raised(json!({
                "kind": "raised",
                "code": err.code(),
                "retryable": err.retryable(),
                "text": err.to_string(),
            })),
        }
    }
}

fn raised(text: impl Into<String>) -> Value {
    json!({"kind": "raised", "text": text.into()})
}

fn bare() -> Value {
    json!({"kind": "ok"})
}

fn ok(value: Value) -> Value {
    let empty = value == Value::String(String::new());
    json!({"kind": "ok", "value": value, "empty": empty})
}

fn number(value: i64) -> Value {
    json!({"kind": "ok", "value": value})
}

fn valued(value: Value) -> Value {
    json!({"kind": "ok", "value": value})
}

fn not_found() -> Value {
    json!({"kind": "not_found"})
}

fn timed_out() -> Value {
    json!({"kind": "timed_out"})
}

/// `ok` for a result that is a JSON document: it is decoded, and a string that is not JSON is kept as a string.
fn ok_document(text: String) -> Value {
    if !text.is_empty() {
        if let Ok(doc) = serde_json::from_str::<Value>(&text) {
            return ok(doc);
        }
    }
    ok(Value::String(text))
}

/// A `(result, error)` binding's pair: an error is the step's `raised`.
fn tuple(pair: (String, Option<String>)) -> Result<String, Fail> {
    match pair.1 {
        Some(text) => Err(Fail::Raised(raised(text))),
        None => Ok(pair.0),
    }
}

fn bracket(h: &HostCalls, st: &Shared, what: &str) {
    // The borrow ends before the host call.
    let message = {
        let s = st.borrow();
        if !s.brackets {
            return;
        }
        format!("cleat-hostcalls/{}/{}", s.nonce, what)
    };
    h.cleat_log(&message);
}

/// One step's arguments. A literal, or the `value` of an earlier step's `ok` outcome for {"$from": "<path>"}; a
/// reference to anything but an `ok` raises the design's text, which the runner turns into UNMEASURED (section 3.3).
struct Args<'a> {
    st: &'a Shared,
    step: &'a Value,
}

impl Args<'_> {
    fn get(&self, name: &str) -> Result<Option<Value>, String> {
        let raw = match self.step.get("args").and_then(|a| a.get(name)) {
            Some(raw) if !raw.is_null() => raw,
            _ => return Ok(None),
        };
        if let Some(from) = raw.as_object().and_then(|o| o.get("$from")) {
            let path = from
                .as_str()
                .map(str::to_string)
                .unwrap_or_else(|| from.to_string());
            let s = self.st.borrow();
            return match s.outcomes.get(&path) {
                Some(prior) if prior.get("kind").and_then(Value::as_str) == Some("ok") => {
                    Ok(prior.get("value").filter(|v| !v.is_null()).cloned())
                }
                _ => Err(format!("cleat-hostcalls: $from {} is not ok", path)),
            };
        }
        Ok(Some(raw.clone()))
    }

    fn string(&self, name: &str, default: &str) -> Result<String, String> {
        Ok(match self.get(name)? {
            None => default.to_string(),
            Some(Value::String(s)) => s,
            Some(other) => other.to_string(),
        })
    }

    /// A boolean argument. A JSON non-bool is refused, the way `int` refuses a non-number, so a case cannot pass the wrong type unnoticed.
    fn bool(&self, name: &str, default: bool) -> Result<bool, String> {
        Ok(match self.get(name)? {
            None => default,
            Some(Value::Bool(b)) => b,
            Some(other) => {
                return Err(format!(
                    "cleat-hostcalls: argument {} is not a boolean: {}",
                    name, other
                ))
            }
        })
    }

    /// A numeric argument, so a case can state an interval or a policy field as a JSON number.
    fn int(&self, name: &str, default: i64) -> Result<i64, String> {
        Ok(match self.get(name)? {
            None => default,
            Some(Value::Number(n)) => n
                .as_i64()
                .or_else(|| n.as_f64().map(|f| f as i64))
                .unwrap_or(default),
            Some(Value::String(s)) => s.trim().parse::<i64>().map_err(|e| {
                format!("cleat-hostcalls: argument {} is not a number: {}", name, e)
            })?,
            Some(other) => {
                return Err(format!(
                    "cleat-hostcalls: argument {} is not a number: {}",
                    name, other
                ))
            }
        })
    }

    /// An argument that is a JSON array of strings; a missing one is an empty list.
    fn strings(&self, name: &str) -> Result<Vec<String>, String> {
        Ok(match self.get(name)? {
            None => Vec::new(),
            Some(Value::Array(items)) => items
                .into_iter()
                .map(|item| match item {
                    Value::String(s) => s,
                    other => other.to_string(),
                })
                .collect(),
            Some(other) => {
                return Err(format!(
                    "cleat-hostcalls: argument {} is not a list of strings: {}",
                    name, other
                ))
            }
        })
    }
}

fn run_body(h: &HostCalls, st: &Shared, steps: &[Value], prefix: &str) -> Result<(), CallError> {
    for (i, step) in steps.iter().enumerate() {
        run_step(h, st, step, &format!("{}{}", prefix, i))?;
    }
    Ok(())
}

/// One step: the open bracket, the arm, the stop check, the outcome, and the close bracket (section 5.4).
///
/// A failure from the arm is the step's `raised` outcome, not a failure of the run: an SDK-layer refusal dispatches
/// nothing, so the raw trace has `open p` and `close p` with no dispatch between them. The stop is the one thing that
/// is not an outcome, and it is read from the flag rather than from the arm's return value (see the module comment).
fn run_step(h: &HostCalls, st: &Shared, step: &Value, path: &str) -> Result<Value, CallError> {
    bracket(h, st, &format!("open/{}", path));
    let result = dispatch(h, st, step, path);
    if is_suspended() {
        return Err(CallError::Suspended);
    }
    let mut outcome = match result {
        Ok(outcome) => outcome,
        Err(Fail::Raised(outcome)) => outcome,
        Err(Fail::Stop) => return Err(CallError::Suspended),
    };
    outcome["path"] = Value::String(path.to_string());
    outcome["op"] = Value::String(
        step.get("op")
            .and_then(Value::as_str)
            .unwrap_or("")
            .to_string(),
    );
    st.borrow_mut()
        .outcomes
        .insert(path.to_string(), outcome.clone());
    bracket(h, st, &format!("close/{}", path));
    Ok(outcome)
}

/// The host's child document `{run_id, status, result, error}` as the document the cases state: the three fields the
/// Go and Python guests state from their typed results, empty ones omitted, `status` dropped. It never adds a field.
fn child_document(raw: &Value) -> Value {
    let mut doc = Map::new();
    for field in ["run_id", "result", "error"] {
        match raw.get(field) {
            None | Some(Value::Null) => {}
            Some(Value::String(s)) if s.is_empty() => {}
            Some(other) => {
                doc.insert(field.to_string(), other.clone());
            }
        }
    }
    Value::Object(doc)
}

fn parse_children(text: &str) -> Result<Value, String> {
    serde_json::from_str::<Value>(text).map_err(|e| {
        format!(
            "cleat-hostcalls: the host's child result is not JSON: {}",
            e
        )
    })
}

fn dispatch(h: &HostCalls, st: &Shared, step: &Value, path: &str) -> Result<Value, Fail> {
    let op = step
        .get("op")
        .and_then(Value::as_str)
        .unwrap_or("")
        .to_string();
    if op.trim().is_empty() {
        return Err(Fail::from("hostcallsscript: step has no op".to_string()));
    }
    let a = Args { st, step };
    match op.as_str() {
        "log" => {
            h.cleat_log(&a.string("message", "")?);
            Ok(bare())
        }
        "now" => Ok(number(h.now())),
        // A read of the host's cooperative-stop request (ABI.md 2.10b, cleat#5199). The runner's runs are fenced by neither the epoch nor the fuel margin, so the case wants 0.
        "interrupt_requested" => Ok(number(i64::from(h.interrupt_requested()))),
        "random" => Ok(number(h.random())),
        "version" => Ok(number(i64::from(h.version()))),
        "min_version" => Ok(number(i64::from(h.min_version()))),
        "workflow_id" => Ok(ok(Value::String(h.workflow_id()))),
        "run_id" => Ok(ok(Value::String(h.run_id()))),
        "get_scope" => {
            let (object_type, instance_key) = h.get_scope();
            Ok(valued(
                json!({"object_type": object_type, "instance_key": instance_key}),
            ))
        }
        "uuid" => Ok(ok(Value::String(h.uuid(&a.string("seed", "")?)))),
        "json_parse" => match h.json_parse(&a.string("input", "")?) {
            Some(text) => Ok(ok_document(text)),
            None => Err(Fail::from(
                "json_parse: the host refused the input".to_string(),
            )),
        },
        "json_stringify" => match h.json_stringify(&a.string("input", "")?) {
            Some(text) => Ok(ok_document(text)),
            None => Err(Fail::from(
                "json_stringify: the host refused the input".to_string(),
            )),
        },
        "fetch" => {
            // cleat_fetch decodes the host's reply into a typed FetchResult, so the arm re-serialises it: {status, headers, body} is the worker's own
            // document (cleat#5233), and a binding that dropped a member would show as a missing one. A failure, or the refusal of a defer segment,
            // is the `Err(String)` the `?` turns into `raised`.
            let method = a.string("method", "")?;
            let url = a.string("url", "")?;
            let headers = a.string("headers", "")?;
            let body = a.string("body", "")?;
            let reply = h.cleat_fetch(&method, &url, &headers, &body)?;
            Ok(valued(json!({
                "status": reply.status,
                "headers": reply.headers,
                "body": reply.body,
            })))
        }
        "poll_cancellation" => {
            // The host answers one string and "" means nothing is pending, so not-cancelled is `not_found` on every SDK.
            let (cancelled, reason) = h.poll_cancellation();
            if !cancelled {
                return Ok(not_found());
            }
            Ok(ok(Value::String(reason)))
        }
        "poll_signal" => {
            let (payload, found, err) = h.poll_signal(&a.string("name", "")?);
            if let Some(text) = err {
                return Err(Fail::from(text));
            }
            if !found {
                return Ok(not_found());
            }
            Ok(ok_document(payload))
        }
        "poll_update" => {
            let (envelope, found, err) = h.poll_update();
            if let Some(text) = err {
                return Err(Fail::from(text));
            }
            if !found {
                return Ok(not_found());
            }
            Ok(ok_document(envelope))
        }
        "poll_child" => {
            // The host document {"status", "result"?, "error"?} is already the document the cases state.
            let raw = tuple(h.poll_child(&a.string("run_id", "")?))?;
            Ok(ok_document(raw))
        }
        "side_effect" => {
            // The direct write: the value was computed before the host was asked, and the host answers the recorded one on replay (cleat#5243).
            Ok(ok(Value::String(h.side_effect(&a.string("value", "v")?)?)))
        }
        "defer_phase" => {
            // The public binding, which tells the host only (cleat#5242). The drain's own bracket lands after the return, outside every step.
            h.defer_phase(a.bool("on", false)?);
            Ok(bare())
        }
        "side_effect_recorded" => {
            // The op under test is the lookup `side_effect_with` makes first (cleat#4113); the closure's value is only what a fresh run records.
            let value = a.string("value", "v")?;
            Ok(ok(Value::String(h.side_effect_with(move || value)?)))
        }
        "call" => {
            let response = h.call(
                &a.string("svc", "svc")?,
                &a.string("operation", "op")?,
                &a.string("request", "{}")?,
            )?;
            Ok(ok_document(response))
        }
        "service" => {
            let response = h.call(
                &a.string("svc", "svc")?,
                &a.string("operation", "op")?,
                &a.string("request", "{}")?,
            )?;
            Ok(ok_document(response))
        }
        "call_retry" => {
            let non_retryable = a.string("non_retryable_errors", "")?;
            let policy = RetryPolicy {
                max_attempts: a.int("max_attempts", 3)? as u32,
                initial_interval_ms: a.int("initial_interval_ms", 1000)? as u64,
                backoff_multiplier: a.int("backoff_coefficient_100x", 200)? as f64 / 100.0,
                maximum_interval_ms: a.int("max_interval_ms", 30000)? as u64,
                non_retryable_errors: if non_retryable.is_empty() {
                    Vec::new()
                } else {
                    non_retryable.split(',').map(str::to_string).collect()
                },
            };
            // The request STRING goes to the host as it is (cleat#5235), as Go and Python send it: the serde form would parse it and
            // serialise it again, which is not the same bytes.
            let response = h.cleat_call_with_host_retry_json(
                &a.string("svc", "svc")?,
                &a.string("operation", "op")?,
                &a.string("request", "{}")?,
                &policy,
            )?;
            Ok(ok_document(response))
        }
        "call_heartbeat" => {
            let response = h.cleat_call_heartbeat(
                &a.string("svc", "svc")?,
                &a.string("operation", "op")?,
                &a.string("request", "{}")?,
                a.int("heartbeat_interval_ms", 1000)?,
            )?;
            Ok(ok_document(response))
        }
        "send" => {
            h.cleat_send(
                &a.string("svc", "svc")?,
                &a.string("operation", "op")?,
                &a.string("request", "{}")?,
            )?;
            Ok(bare())
        }
        "schedule_invoke" => {
            h.schedule_invoke_ms(
                &a.string("svc", "svc")?,
                &a.string("operation", "op")?,
                &a.string("request", "{}")?,
                a.int("delay_ms", 0)?,
            )?;
            Ok(bare())
        }
        "signal" => {
            h.signal_workflow(
                &a.string("target", "")?,
                &a.string("signal_name", "")?,
                &a.string("payload", "{}")?,
            )?;
            Ok(bare())
        }
        "child_workflow" => {
            let id = tuple(h.child_workflow(&a.string("name", "")?, &a.string("input", "{}")?))?;
            Ok(ok(Value::String(id)))
        }
        "child_workflow_with_options" => {
            let options = ChildWorkflowOptions {
                version: a.int("version", 0)?,
                parent_close_policy: a.string("parent_close_policy", "")?,
                priority: a.int("priority", 0)? as i32,
            };
            let id = tuple(h.child_workflow_with_options(
                &a.string("name", "")?,
                &a.string("input", "{}")?,
                &options,
            ))?;
            Ok(ok(Value::String(id)))
        }
        "create_promise" => {
            // The core import takes no TTL (four i32s), so a case's `ttl_ms` is ignored on purpose, as Go's arm ignores it.
            let id = tuple(h.create_promise(&a.string("name", "")?))?;
            Ok(ok(Value::String(id)))
        }
        "resolve_promise" => {
            h.resolve_promise(&a.string("id", "")?, &a.string("value", "")?)?;
            Ok(bare())
        }
        "reject_promise" => {
            h.reject_promise(&a.string("id", "")?, &a.string("error", "")?)?;
            Ok(bare())
        }
        "run_detached" => {
            h.run_detached(&a.string("name", "")?, &a.string("input", "{}")?)?;
            Ok(bare())
        }
        "start_detached" => {
            let id = h.start_detached(&a.string("name", "")?, &a.string("input", "{}")?)?;
            Ok(ok(Value::String(id)))
        }
        "cron_create" => {
            // The four arguments are the call's replay identity as well as its parameters, so each is passed as the case names it and none is defaulted here.
            let id = h.schedule_cron(
                &a.string("name", "")?,
                &a.string("expr", "")?,
                &a.string("tz", "")?,
                &a.string("input", "{}")?,
            )?;
            Ok(ok(Value::String(id)))
        }
        "cron_delete" => {
            h.delete_cron(&a.string("id", "")?)?;
            Ok(bare())
        }
        "cron_list" => Ok(ok_document(h.list_crons()?)),
        "plugin_call" => {
            let response = h.plugin_call(
                &a.string("plugin", "")?,
                &a.string("function", "")?,
                &a.string("input", "")?,
            )?;
            Ok(ok_document(response))
        }
        "plugin_call_streaming" => {
            let response = h.plugin_call_streaming(
                &a.string("plugin", "")?,
                &a.string("function", "")?,
                &a.string("input", "")?,
            )?;
            Ok(ok_document(response))
        }
        "defer" => {
            // The body is data: it is cloned into the closure with its path prefix, and the closure runs it through the same `run_body`.
            let body: Vec<Value> = step
                .get("body")
                .and_then(Value::as_array)
                .cloned()
                .unwrap_or_default();
            let prefix = format!("{}.", path);
            let shared = Rc::clone(st);
            let id = tuple(h.defer_func(move || {
                clear_suspended();
                let h = HostCalls;
                run_body(&h, &shared, &body, &prefix)
            }))?;
            Ok(ok(Value::String(id)))
        }
        "sleep" => {
            // cleat_sleep_ms, the millisecond form: cleat_sleep only converts a Duration and dispatches the same host call.
            h.cleat_sleep_ms(a.int("duration_ms", 0)?)?;
            Ok(bare())
        }
        "await_signals" => {
            let names = a.strings("names")?;
            let refs: Vec<&str> = names.iter().map(String::as_str).collect();
            let awaited = h.await_signals_ms(&refs, a.int("timeout_ms", 0)?)?;
            if awaited.timed_out {
                return Ok(timed_out());
            }
            let mut doc = Map::new();
            if !awaited.name.is_empty() {
                doc.insert("name".to_string(), Value::String(awaited.name));
            }
            if !awaited.payload.is_empty() {
                doc.insert("payload".to_string(), Value::String(awaited.payload));
            }
            Ok(valued(Value::Object(doc)))
        }
        "wait_for_event_resumable" => {
            // wait_for_event_ms at the top level: outside an update handler it runs the resumable loop and dispatches
            // cleat_wait_for_event_resumable (host_calls.rs:1571-1592), the import this op names.
            let (plugin, function, input) = (
                a.string("plugin", "")?,
                a.string("function", "")?,
                a.string("input", "")?,
            );
            let names = a.strings("names")?;
            let refs: Vec<&str> = names.iter().map(String::as_str).collect();
            let event =
                h.wait_for_event_ms(&plugin, &function, &input, &refs, a.int("timeout_ms", 0)?)?;
            Ok(ok_document(event))
        }
        "wait_for_event" => {
            // The plain import, reached the way a running update handler reaches it but with no handler and no poll (cleat#5424). The binding takes
            // its plain branch only when dispatch is inert (updates::dispatch_is_inert, host_calls.rs:1593-1620), and a running handler is the one thing
            // that makes it so in a script. This arm sets the bridge switch around the one public call instead. It is documented "for a language bridge
            // only" (updates.rs:175-181) and is used here as a bridge uses it: this arm dispatches nothing itself, inside one step, and it is switched
            // off before the result is looked at, so no stop or failure leaves it on (Rust has no unwinding, see the module comment) and no
            // registered handler is silenced outside the step. Every argument is read first, so no `?` can skip the restore.
            let (plugin, function, input) = (
                a.string("plugin", "")?,
                a.string("function", "")?,
                a.string("input", "")?,
            );
            let names = a.strings("names")?;
            let refs: Vec<&str> = names.iter().map(String::as_str).collect();
            let timeout_ms = a.int("timeout_ms", 0)?;
            cleat_sdk::updates::set_external_dispatch(true);
            let event = h.wait_for_event_ms(&plugin, &function, &input, &refs, timeout_ms);
            cleat_sdk::updates::set_external_dispatch(false);
            Ok(ok_document(event?))
        }
        "wait_for_event_in_handler" => {
            // The real-world route: register an update handler that waits, then dispatch the pending updates. The handler's body calls the public
            // millisecond wait and keeps its answer or failure in `slot`, because the handler's own return value completes the update and is not the
            // step's outcome. A stop raised inside the handler is kept too and is the step's stop below. The handler has to be 'static, so every
            // argument is read first.
            let (plugin, function, input) = (
                a.string("plugin", "")?,
                a.string("function", "")?,
                a.string("input", "")?,
            );
            let names = a.strings("names")?;
            let timeout_ms = a.int("timeout_ms", 0)?;
            let update = a.string("update", "wfe")?;
            let slot: Rc<RefCell<Option<Result<String, CallError>>>> = Rc::new(RefCell::new(None));
            let sink = Rc::clone(&slot);
            h.register_update_handler_fn(
                &update,
                move |_payload| {
                    let refs: Vec<&str> = names.iter().map(String::as_str).collect();
                    let h = HostCalls;
                    let waited = h.wait_for_event_ms(&plugin, &function, &input, &refs, timeout_ms);
                    *sink.borrow_mut() = Some(waited);
                    Ok(Json::none())
                },
                None::<fn(&str) -> Result<(), String>>,
            );
            h.dispatch_updates();
            let waited = slot.borrow_mut().take();
            match waited {
                Some(Ok(event)) => Ok(ok_document(event)),
                Some(Err(err)) => Err(Fail::from(err)),
                None => Err(Fail::from(
                    "hostcallsscript: the update handler never ran, so the wait was never reached"
                        .to_string(),
                )),
            }
        }
        "await_child" => Ok(ok(Value::String(h.await_child(&a.string("run_id", "")?)?))),
        "await_all_children" => {
            let ids = a.strings("run_ids")?;
            let refs: Vec<&str> = ids.iter().map(String::as_str).collect();
            let raw = parse_children(&h.await_all_children(&refs)?)?;
            let docs: Vec<Value> = raw
                .as_array()
                .map(|items| items.iter().map(child_document).collect())
                .unwrap_or_default();
            Ok(valued(Value::Array(docs)))
        }
        "await_any_child" => {
            let ids = a.strings("run_ids")?;
            let refs: Vec<&str> = ids.iter().map(String::as_str).collect();
            let raw = parse_children(&h.await_any_child(&refs)?)?;
            Ok(valued(child_document(&raw)))
        }
        "await_promise" => {
            // await_promise_ms, the millisecond form: await_promise converts a Duration and dispatches the same host call.
            let (result, expired, err) =
                h.await_promise_ms(&a.string("promise_id", "")?, a.int("timeout_ms", 0)?);
            if let Some(text) = err {
                return Err(Fail::from(text));
            }
            if expired {
                return Ok(timed_out());
            }
            Ok(valued(json!({"result": result})))
        }
        "continue_as_new" => {
            // The run suspends with `continue_as_new` on the host's next call, so this arm's `ok` is not written when that stop is seen.
            h.continue_as_new(&a.string("input", "{}")?)?;
            Ok(bare())
        }
        "continue_as_new_versioned" => {
            h.continue_as_new_versioned(
                &a.string("input", "{}")?,
                a.int("new_version", 0)? as i32,
            )?;
            Ok(bare())
        }
        "set_scope" => {
            // SetScope answers the previous scope; a refusal arrives only as the stop flag, so the one outcome it states is the string.
            let previous = h.set_scope(
                &a.string("object_type", "")?,
                &a.string("instance_key", "")?,
            );
            Ok(ok(Value::String(previous)))
        }
        "acquire_lock" => {
            // acquire_lock_ms, the millisecond form: acquire_lock takes a Duration and dispatches the same host call.
            let (acquired, err) = h.acquire_lock_ms(&a.string("key", "")?, a.int("ttl_ms", 60000)?);
            if let Some(text) = err {
                return Err(Fail::from(text));
            }
            Ok(valued(Value::Bool(acquired)))
        }
        "release_lock" => {
            if let Some(text) = h.release_lock(&a.string("key", "")?) {
                return Err(Fail::from(text));
            }
            Ok(bare())
        }
        "set_query_state" => {
            h.set_query_state(&a.string("key", "")?, &a.string("value", "")?);
            Ok(bare())
        }
        "register_update_handler" => {
            // The WIT import takes only the name; the handler is guest memory the host never sees.
            h.register_update_handler(&a.string("name", "")?);
            Ok(bare())
        }
        "complete_update" => {
            h.complete_update(
                &a.string("request_id", "")?,
                &a.string("outcome", "")?,
                &a.string("err", "")?,
            )?;
            Ok(bare())
        }
        _ => Ok(json!({"kind": "unsupported"})),
    }
}

#[cleat_entry]
fn run(h: &HostCalls, input: Input) -> Result<Value, String> {
    let st: Shared = Rc::new(RefCell::new(State {
        nonce: input.nonce,
        brackets: !input.no_brackets,
        outcomes: BTreeMap::new(),
    }));
    let mut outcomes = Vec::new();
    for (i, step) in input.steps.iter().enumerate() {
        // run_step settles every step's outcome and both of its brackets; a stop returns up through here to the entry wrapper (section 5.4).
        outcomes.push(run_step(h, &st, step, &i.to_string())?);
    }
    bracket(h, &st, "return");
    Ok(json!({"outcomes": outcomes}))
}
