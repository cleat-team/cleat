using System.Text.Json.Nodes;
using Cleat;
using Cleat.Runtime;

namespace Cleat.Conformance;

// The dispatch table of the conformance script guest (see ConformanceScript.cs). One `case "<op>":` per op the C# SDK binds, each calling the
// PUBLIC HostCalls method the op table (tests/hostcalls/runner/optable.go) names for it, spelled `h.<Method>(` so the coverage script and the
// op-table test can read the call. An op the SDK does not bind is `unsupported`, never a fabricated `ok`.
public static partial class ConformanceScript
{
    private static JsonObject Dispatch(HostCalls h, State state, JsonObject step, string path)
    {
        var op = (string?)step["op"] ?? "";
        switch (op)
        {
            case "log":
                h.Log(Str(state, step, "message", ""));
                return Ok();
            case "now":
                return OkValue(h.Now().ToUnixTimeMilliseconds());
            case "random":
                return OkValue(h.Random());
            case "version":
                return OkValue(h.Version());
            case "min_version":
                return OkValue(h.MinVersion());
            case "workflow_id":
                return Ok(h.WorkflowId());
            case "run_id":
                return Ok(h.RunId());
            case "get_scope":
            {
                var (objectType, instanceKey) = h.GetScope();
                return OkValue(new JsonObject { ["object_type"] = objectType, ["instance_key"] = instanceKey });
            }
            case "fetch":
            {
                // HostCalls.Fetch decodes the reply into a FetchResponse, so the arm re-serialises it into the worker's {status, headers, body}
                // document (cleat#5223). The case's headers are a JSON object of strings; JsonNode only, because the project is NativeAOT.
                var headers = new Dictionary<string, string>();
                if (JsonNode.Parse(Str(state, step, "headers", "{}")) is JsonObject given)
                {
                    foreach (var (name, value) in given)
                    {
                        headers[name] = (string?)value ?? "";
                    }
                }
                var reply = h.Fetch(Str(state, step, "url", ""), Str(state, step, "method", ""), headers, Str(state, step, "body", ""));
                var replyHeaders = new JsonObject();
                foreach (var (name, value) in reply.Headers)
                {
                    replyHeaders[name] = value;
                }
                return OkValue(new JsonObject { ["status"] = reply.Status, ["headers"] = replyHeaders, ["body"] = reply.Body });
            }
            case "uuid":
                return Ok(h.Uuid(Str(state, step, "seed", "")));
            case "poll_cancellation":
            {
                // The host answers one string and "" means nothing is pending, so not-cancelled is `not_found` on every ABI.
                var reason = h.PollCancellation();
                return reason.Length == 0 ? NotFound() : Ok(reason);
            }
            case "poll_signal":
            {
                var (payload, found) = h.PollSignal(Str(state, step, "name", ""));
                return found ? OkDocument(payload) : NotFound();
            }
            case "poll_update":
            {
                // A poll refused in a defer segment throws the stop out of the SDK, which RunStep lets through, so the only string this arm sees
                // is an envelope or "" (nothing pending).
                var envelope = h.PollUpdate();
                return envelope.Length == 0 ? NotFound() : OkDocument(envelope);
            }
            case "poll_child":
            {
                // ChildResult carries no status, so the guest reconstructs it from what the SDK does expose: null is running, an error is failed.
                var result = h.PollChild(Str(state, step, "run_id", ""));
                var value = new JsonObject();
                if (result is null)
                {
                    value["status"] = "running";
                }
                else
                {
                    value["status"] = string.IsNullOrEmpty(result.Value.Error) ? "completed" : "failed";
                    if (result.Value.Result.Length != 0)
                        value["result"] = result.Value.Result;
                    // cleat#5227: a failed child is an answer with the child's error beside the status, as every guest states it.
                    if (!string.IsNullOrEmpty(result.Value.Error))
                        value["error"] = result.Value.Error;
                }
                return OkValue(value);
            }
            case "side_effect":
                // The direct write, the string overload and never the Func<string> one (that is side_effect_recorded): the value was
                // computed before the host was asked, and the host answers the recorded one on replay (cleat#5243).
                return Ok(h.SideEffect(Str(state, step, "value", "v")));
            case "defer_phase":
                // The public binding, which tells the host only (cleat#5206). The drain's own bracket lands after the return, outside every step.
                h.DeferPhase(Bool(state, step, "on", false));
                return Ok();
            case "side_effect_recorded":
            {
                // The op under test is the lookup SideEffect makes first (cleat#4113); the closure's value is only what a fresh run records.
                var recorded = Str(state, step, "value", "v");
                return Ok(h.SideEffect(() => recorded));
            }
            case "call":
                return OkDocument(h.Call(Str(state, step, "svc", "svc"), Str(state, step, "operation", "op"), Str(state, step, "request", "{}")));
            case "service":
                return OkDocument(h.Call(Str(state, step, "svc", "svc"), Str(state, step, "operation", "op"), Str(state, step, "request", "{}")));
            case "call_retry":
            {
                var nonRetryable = Str(state, step, "non_retryable_errors", "");
                var policy = new RetryPolicy
                {
                    MaxAttempts = (int)Int(state, step, "max_attempts", 3),
                    InitialInterval = TimeSpan.FromMilliseconds(Int(state, step, "initial_interval_ms", 1000)),
                    BackoffCoefficient = Int(state, step, "backoff_coefficient_100x", 200) / 100.0,
                    MaxInterval = TimeSpan.FromMilliseconds(Int(state, step, "max_interval_ms", 30000)),
                    NonRetryableErrors = nonRetryable.Length == 0 ? Array.Empty<string>() : nonRetryable.Split(','),
                };
                return OkDocument(h.CallWithRetry(Str(state, step, "svc", "svc"), Str(state, step, "operation", "op"), Str(state, step, "request", "{}"), policy));
            }
            case "call_heartbeat":
                return OkDocument(h.CallWithHeartbeat(Str(state, step, "svc", "svc"), Str(state, step, "operation", "op"), Str(state, step, "request", "{}"),
                    TimeSpan.FromMilliseconds(Int(state, step, "heartbeat_interval_ms", 1000))));
            case "send":
                h.Send(Str(state, step, "svc", "svc"), Str(state, step, "operation", "op"), Str(state, step, "request", "{}"));
                return Ok();
            case "schedule_invoke":
                h.ScheduleInvoke(Str(state, step, "svc", "svc"), Str(state, step, "operation", "op"), Str(state, step, "request", "{}"),
                    TimeSpan.FromMilliseconds(Int(state, step, "delay_ms", 0)));
                return Ok();
            case "signal":
                h.SignalWorkflow(Str(state, step, "target", ""), Str(state, step, "signal_name", ""), Str(state, step, "payload", "{}"));
                return Ok();
            case "child_workflow":
                return Ok(h.ChildWorkflow(Str(state, step, "name", ""), Str(state, step, "input", "{}")));
            case "child_workflow_with_options":
            {
                var options = new ChildWorkflowOptions((ulong)Math.Max(0L, Int(state, step, "version", 0)), (ulong)Math.Max(0L, Int(state, step, "priority", 0)));
                return Ok(h.ChildWorkflowWithOptions(Str(state, step, "name", ""), Str(state, step, "input", "{}"), options));
            }
            case "create_promise":
                return Ok(h.CreatePromise(Str(state, step, "name", ""), Ms(state, step, "ttl_ms", 0)));
            case "resolve_promise":
                h.ResolvePromise(Str(state, step, "id", ""), Str(state, step, "value", ""));
                return Ok();
            case "reject_promise":
                h.RejectPromise(Str(state, step, "id", ""), Str(state, step, "error", ""));
                return Ok();
            case "run_detached":
                h.RunDetached(Str(state, step, "name", ""), Str(state, step, "input", "{}"));
                return Ok();
            case "cron_create":
                // The four arguments are the call's replay identity as well as its parameters, so each is passed as the case names it and none is
                // defaulted here: a variant that changes one of them has to change the guest's call, not this arm.
                return Ok(h.ScheduleCron(Str(state, step, "name", ""), Str(state, step, "expr", ""), Str(state, step, "tz", ""), Str(state, step, "input", "{}")));
            case "cron_delete":
                h.DeleteCron(Str(state, step, "id", ""));
                return Ok();
            case "cron_list":
            {
                // The SDK decodes the host's JSON array itself; the value is the array, with the host's own field names, as on the other guests.
                var list = new JsonArray();
                foreach (var c in h.ListCrons())
                {
                    list.Add(new JsonObject
                    {
                        ["schedule_id"] = c.ScheduleId,
                        ["workflow_name"] = c.WorkflowName,
                        ["cron_expr"] = c.CronExpr,
                        ["timezone"] = c.Timezone,
                        ["input"] = c.Input,
                        ["enabled"] = c.Enabled,
                    });
                }
                return OkValue(list);
            }
            case "plugin_call":
                return OkDocument(h.PluginCall(Str(state, step, "plugin", ""), Str(state, step, "function", ""), Str(state, step, "input", "")));
            case "plugin_call_streaming":
            {
                // One call, the whole stream as a list: the SDK decodes the chunks itself, which is the Go arm's channel drained into a list.
                var chunks = new JsonArray();
                foreach (var chunk in h.PluginCallStreaming(Str(state, step, "plugin", ""), Str(state, step, "function", ""), Str(state, step, "input", "")))
                    chunks.Add(new JsonObject { ["i"] = chunk.Index, ["c"] = chunk.Content, ["f"] = chunk.Finish });
                return OkValue(chunks);
            }
            case "sleep":
                // SleepMs, the millisecond form: Sleep(TimeSpan) only converts and dispatches the same WIT function.
                h.SleepMs(Ms(state, step, "duration_ms", 0));
                return Ok();
            case "await_signals":
            {
                var result = h.AwaitSignalsMs(Strs(state, step, "names"), Ms(state, step, "timeout_ms", 0));
                if (result.TimedOut)
                    return new JsonObject { ["kind"] = "timed_out" };
                return OkValue(Document(("name", result.Name), ("payload", result.Payload)));
            }
            case "wait_for_event_resumable":
                // Outside any handler, so the binding takes its resumable loop: the import that the host may interrupt for a pending update.
                // The timeout is passed through TimeoutMs, not Ms, so the binding's own `<= 0 -> 0` and 100-year cap are what is measured.
                return OkDocument(h.WaitForEventMs(Str(state, step, "plugin", ""), Str(state, step, "function", ""), Str(state, step, "input", ""),
                    Strs(state, step, "names"), TimeoutMs(state, step, "timeout_ms", 0)));
            case "wait_for_event":
                // The plain import with no handler and no poll (cleat#5424): the internal overload's inertDispatch flag skips the dispatch and
                // takes the branch a running handler takes, as Python's flag and Rust's set_external_dispatch do. The same method as above.
                return OkDocument(h.WaitForEventMs(Str(state, step, "plugin", ""), Str(state, step, "function", ""), Str(state, step, "input", ""),
                    Strs(state, step, "names"), TimeoutMs(state, step, "timeout_ms", 0), inertDispatch: true));
            case "wait_for_event_in_handler":
            {
                // The route a real workflow takes to the plain import: an update handler that waits, served by DispatchUpdates. The handler's own
                // return completes the update and is not the step's outcome, so the answer or the failure is kept in these locals. A stop is not
                // caught here: UpdateHandlers.RunCore rethrows it and completes nothing, and RunStep lets it through to the entry wrapper.
                string? value = null;
                Exception? error = null;
                h.RegisterUpdateHandler(Str(state, step, "update", "wfe"), _ =>
                {
                    try
                    {
                        value = h.WaitForEventMs(Str(state, step, "plugin", ""), Str(state, step, "function", ""), Str(state, step, "input", ""),
                            Strs(state, step, "names"), TimeoutMs(state, step, "timeout_ms", 0));
                    }
                    catch (Exception e) when (!ExceptionInfo.IsSuspend(e))
                    {
                        error = e;
                    }
                    return null;
                });
                h.DispatchUpdates();
                if (error is not null)
                    return Raised(error);
                if (value is null)
                    throw new InvalidOperationException("cleat-hostcalls: the update handler never ran, so the wait was never reached");
                return OkDocument(value);
            }
            case "await_child":
                return Ok(h.AwaitChild(Str(state, step, "run_id", "")));
            case "await_all_children":
            {
                var list = new JsonArray();
                foreach (var child in h.AwaitAllChildren(Strs(state, step, "run_ids")))
                    list.Add(ChildDocument(child));
                return OkValue(list);
            }
            case "await_any_child":
                return OkValue(ChildDocument(h.AwaitAnyChild(Strs(state, step, "run_ids"))));
            case "await_promise":
            {
                var result = h.AwaitPromiseMs(Str(state, step, "promise_id", ""), Ms(state, step, "timeout_ms", 0));
                if (result.TimedOut)
                    return new JsonObject { ["kind"] = "timed_out" };
                // cleat#5227: a rejected promise is a raise with the reason in the text, as on every guest. On the core ABI the result word
                // cannot carry a rejection (both a rejection and a host error pack errCode 1), so the raise is the one answer all six can give;
                // PromiseResult.Rejected is the native field this maps from. Built directly and not through Raised(): the SDK raised nothing here,
                // so there is no CleatCallException whose code and retryable this guest could state.
                if (result.Rejected)
                    return new JsonObject { ["kind"] = "raised", ["text"] = result.Result };
                return OkValue(new JsonObject { ["result"] = result.Result });
            }
            case "continue_as_new":
                // The call RETURNS once the host accepts (cleat#5203, as Go and Python do): the run ends at the next host call that starts new work, which the host
                // refuses with the stop, or at the script's own end. So this arm's `ok` is written, and RunStep lets the later stop through.
                h.ContinueAsNew(Str(state, step, "input", "{}"));
                return Ok();
            case "continue_as_new_versioned":
                h.ContinueAsNew(Str(state, step, "input", "{}"), (uint)Math.Max(0L, Int(state, step, "new_version", 0)));
                return Ok();
            case "set_scope":
                return Ok(h.SetScope(Str(state, step, "object_type", ""), Str(state, step, "instance_key", "")));
            case "acquire_lock":
                return OkValue(h.AcquireLock(Str(state, step, "key", ""), TimeSpan.FromMilliseconds(Int(state, step, "ttl_ms", 60000))));
            case "release_lock":
                h.ReleaseLock(Str(state, step, "key", ""));
                return Ok();
            case "set_query_state":
                h.SetQueryState(Str(state, step, "key", ""), Str(state, step, "value", ""));
                return Ok();
            case "register_update_handler":
                // The WIT import takes only the name; the handler is guest memory the host never sees. This one answers no result.
                h.RegisterUpdateHandler(Str(state, step, "name", ""), _ => null);
                return Ok();
            case "complete_update":
                h.CompleteUpdate(Str(state, step, "request_id", ""), Str(state, step, "outcome", ""), Str(state, step, "err", ""));
                return Ok();
            case "defer":
            {
                // The body is the step's own list, run on whichever drain reaches it with the SAME state: it captures only the step's immutable data.
                var body = step["body"] as JsonArray;
                // The value is the id the host minted (cleat#5204), the same text Go and Python state: a label, `defer-<step>`.
                return Ok(h.Defer("cleanup", () => RunBody(h, state, body, path + ".")));
            }
        }
        if (op.Trim().Length == 0)
            throw new InvalidOperationException("hostcallsscript: step has no op");
        return new JsonObject { ["kind"] = "unsupported" };
    }
}
