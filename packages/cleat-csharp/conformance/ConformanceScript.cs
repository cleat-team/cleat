using System.Text.Encodings.Web;
using System.Text.Json;
using System.Text.Json.Nodes;
using Cleat;
using Cleat.Runtime;

namespace Cleat.Conformance;

/// <summary>
/// The C# script guest of the cross-SDK host-call conformance suite (cleat#4193, docs/design/cross-sdk-conformance.md sections 5.2 and 5.4).
/// One entry, <c>conformance_script</c>, interprets a JSON step list: each step is looked up by its <c>op</c>, run through the SDK's real
/// PUBLIC <see cref="HostCalls"/> method, and mapped onto the closed outcome vocabulary of section 3.4. The input is the step list and nothing
/// else: no <c>want</c> crosses into the guest, so an outcome cannot be shaped to fit an expectation.
/// <code>
/// input:  {"nonce": "&lt;run nonce&gt;", "noBrackets": false, "steps": [{"op": "&lt;name&gt;", "args": {...}, "body": [...]}, ...]}
/// output: {"outcomes": [&lt;outcome&gt;, ...]}   one per top-level step, written only when the run completes
/// </code>
/// Every step is bracketed through the SDK's log binding with <c>cleat-hostcalls/&lt;nonce&gt;/open/&lt;path&gt;</c> and <c>.../close/&lt;path&gt;</c>, and
/// the script ends with <c>.../return</c>, so the runner can tell which host calls a step's own binding made (section 5.4). <c>noBrackets</c>
/// suppresses every bracket and is the bracket probe's known-negative only: the runner never sets it for a real case.
/// <para>
/// The arms call the SDK's public method names (<c>h.WorkflowId()</c>, <c>h.SideEffect(...)</c>), because the method surface
/// scripts/sdk-host-call-coverage.py computes for C# is the set of public methods of <see cref="HostCalls"/>; tests/hostcalls/runner's op
/// table records the same names and a test checks that each arm below calls the method its row names.
/// </para>
/// <para>
/// There is deliberately NO arm for the ops outside the C# (component) universe or without a tuple to drive one: the core-only K3 ops whose
/// call-table rows have no WIT identity (<c>interrupt_requested</c>, <c>json_parse</c>, <c>json_stringify</c>), the core-only K1
/// <c>start_detached</c>. An arm for any of them would be a fabricated
/// <c>ok</c> rather than a conformance result.
/// </para>
/// <para>
/// The guest never catches the SDK's stop (<see cref="CleatSuspendException"/>): the entry wrapper owns it, and a step that stops the run
/// unwinds through it, so no outcome list is written. JSON is <see cref="JsonNode"/>/<see cref="JsonElement"/> only, because the project is
/// <c>PublishTrimmed</c> and reflection-based serialisation throws under NativeAOT.
/// </para>
/// </summary>
public static partial class ConformanceScript
{
    /// <summary>The run's loop state: the bracket nonce, whether brackets are on, and the outcomes written so far (a <c>$from</c> reads them).</summary>
    private sealed class State
    {
        internal string Nonce = "";
        internal bool Brackets = true;
        internal readonly Dictionary<string, JsonObject> Outcomes = new();
    }

    private static readonly JsonSerializerOptions Compact = new() { Encoder = JavaScriptEncoder.UnsafeRelaxedJsonEscaping };

    [CleatEntry("conformance_script")]
    public static JsonNode Run(HostCalls h, JsonElement input)
    {
        var state = new State();
        if (input.TryGetProperty("nonce", out var nonce) && nonce.ValueKind == JsonValueKind.String)
            state.Nonce = nonce.GetString()!;
        if (input.TryGetProperty("noBrackets", out var no) && no.ValueKind == JsonValueKind.True)
            state.Brackets = false;
        var steps = input.TryGetProperty("steps", out var s) && s.ValueKind == JsonValueKind.Array
            ? (JsonArray)JsonNode.Parse(s.GetRawText())!
            : new JsonArray();
        // RunStep settles every step's outcome and both of its brackets; a stop unwinds through this loop to the entry wrapper, which reports the
        // suspension (section 5.4).
        var outcomes = new JsonArray();
        for (var i = 0; i < steps.Count; i++)
            outcomes.Add(RunStep(h, state, (JsonObject)steps[i]!, i.ToString()));
        Bracket(h, state, "return");
        return new JsonObject { ["outcomes"] = outcomes };
    }

    private static void Bracket(HostCalls h, State state, string what)
    {
        if (state.Brackets)
            h.Log("cleat-hostcalls/" + state.Nonce + "/" + what);
    }

    private static void RunBody(HostCalls h, State state, JsonArray? steps, string prefix)
    {
        if (steps is null)
            return;
        for (var i = 0; i < steps.Count; i++)
            RunStep(h, state, (JsonObject)steps[i]!, prefix + i);
    }

    /// <summary>
    /// One step: the open bracket, the arm, the outcome, and the close bracket (section 5.4). An exception from the arm is the step's
    /// <c>raised</c> outcome, not a failure of the run: an SDK-layer refusal dispatches nothing, so the raw trace has <c>open p</c> and
    /// <c>close p</c> with no dispatch between them. The stop is the one exception. It belongs to the entry wrapper and must unwind, so no
    /// outcome and no close is written for it.
    /// </summary>
    private static JsonObject RunStep(HostCalls h, State state, JsonObject step, string path)
    {
        Bracket(h, state, "open/" + path);
        JsonObject outcome;
        try
        {
            outcome = Dispatch(h, state, step, path);
        }
        catch (Exception e) when (!ExceptionInfo.IsSuspend(e))
        {
            outcome = Raised(e);
        }
        outcome["path"] = path;
        outcome["op"] = (string?)step["op"] ?? "";
        state.Outcomes[path] = outcome;
        Bracket(h, state, "close/" + path);
        return outcome;
    }

    // ---- arguments ----------------------------------------------------------------------------------------------------------------

    /// <summary>
    /// One argument: a literal, or the <c>value</c> of an earlier step's <c>ok</c> outcome for <c>{"$from": "&lt;path&gt;"}</c>. A reference to anything
    /// but an <c>ok</c> throws the design's text, which the runner turns into UNMEASURED (section 3.3).
    /// </summary>
    private static JsonNode? Arg(State state, JsonObject step, string name)
    {
        if (step["args"] is not JsonObject args || !args.TryGetPropertyValue(name, out var raw) || raw is null)
            return null;
        if (raw is JsonObject reference && reference.TryGetPropertyValue("$from", out var from))
        {
            var path = (string?)from ?? "";
            if (!state.Outcomes.TryGetValue(path, out var prior) || (string?)prior["kind"] != "ok")
                throw new InvalidOperationException("cleat-hostcalls: $from " + path + " is not ok");
            return prior["value"]?.DeepClone();
        }
        return raw;
    }

    private static string Str(State state, JsonObject step, string name, string fallback)
    {
        var raw = Arg(state, step, name);
        if (raw is null)
            return fallback;
        if (raw is JsonValue v && v.TryGetValue<string>(out var s))
            return s;
        return raw.ToJsonString(Compact);
    }

    /// <summary>A numeric argument, so a case can state an interval or a policy field as a JSON number.</summary>
    private static long Int(State state, JsonObject step, string name, long fallback)
    {
        var raw = Arg(state, step, name);
        if (raw is null)
            return fallback;
        if (raw is JsonValue v)
        {
            if (v.TryGetValue<long>(out var l))
                return l;
            if (v.TryGetValue<double>(out var d))
                return (long)d;
        }
        throw new InvalidOperationException("cleat-hostcalls: argument " + name + " is not a number: " + raw.ToJsonString(Compact));
    }

    /// <summary>
    /// A timeout argument for a binding that takes a <c>long</c> (<c>WaitForEventMs</c>), passed through unchanged. It is not <see cref="Ms"/>,
    /// which clamps a negative to 0 before the binding sees it, so the negative-timeout tuples would measure this guest and not the binding's
    /// own <c>&lt;= 0 → 0</c>. It is not <see cref="Int"/> either: a JSON integer above <c>long.MaxValue</c> (the wrapped-timeout cases send
    /// 2^63) would go through <c>(long)double</c>, whose result for an out-of-range value is not specified. C#'s public surface takes a
    /// <c>long</c>, so "a value above any long" has one spelling there, <c>long.MaxValue</c>, and the binding's 100-year cap refuses it as
    /// Python's refuses 2^63. An integer below <c>long.MinValue</c> saturates the other way. Anything that is not an integer is a guest error.
    /// </summary>
    private static long TimeoutMs(State state, JsonObject step, string name, long fallback)
    {
        var raw = Arg(state, step, name);
        if (raw is null)
            return fallback;
        if (raw is JsonValue v && v.TryGetValue<long>(out var l))
            return l;
        var text = raw is JsonValue ? raw.ToJsonString(Compact) : "";
        var digits = text.StartsWith('-') ? text[1..] : text;
        if (digits.Length > 0 && digits.All(char.IsAsciiDigit))
            return text.StartsWith('-') ? long.MinValue : long.MaxValue;
        throw new InvalidOperationException("cleat-hostcalls: argument " + name + " is not an integer: " + raw.ToJsonString(Compact));
    }

    /// <summary>A boolean argument (the <c>on</c> of <c>defer_phase</c>); a missing one is the fallback, and any other JSON type is a guest error.</summary>
    private static bool Bool(State state, JsonObject step, string name, bool fallback)
    {
        var raw = Arg(state, step, name);
        if (raw is null)
            return fallback;
        if (raw is JsonValue v && v.TryGetValue<bool>(out var b))
            return b;
        throw new InvalidOperationException("cleat-hostcalls: argument " + name + " is not a bool: " + raw.ToJsonString(Compact));
    }

    /// <summary>
    /// A millisecond count for a method that takes an unsigned one. The cases pass -1 for "do not wait" (durable-await-signals, durable-await-promise);
    /// an unchecked cast would wrap it to 2^64-1, so a count at or below zero is 0, as Python's <c>_host_timeout_ms</c> does. This is the guest's
    /// conversion, not the SDK's: <c>AwaitSignalsMs(names, ulong)</c> cannot be handed a negative.
    /// </summary>
    private static ulong Ms(State state, JsonObject step, string name, long fallback)
        => (ulong)Math.Max(0L, Int(state, step, name, fallback));

    /// <summary>An argument that is a JSON array of strings (a list parameter's ids or names). A missing argument is an empty list.</summary>
    private static List<string> Strs(State state, JsonObject step, string name)
    {
        var list = new List<string>();
        if (Arg(state, step, name) is JsonArray items)
        {
            foreach (var item in items)
                list.Add(item is JsonValue v && v.TryGetValue<string>(out var s) ? s : item?.ToJsonString(Compact) ?? "null");
        }
        return list;
    }

    // ---- outcomes -----------------------------------------------------------------------------------------------------------------

    private static JsonObject Ok() => new() { ["kind"] = "ok" };

    private static JsonObject Ok(string value) => new() { ["kind"] = "ok", ["value"] = value, ["empty"] = value.Length == 0 };

    private static JsonObject OkValue(JsonNode? value) => new() { ["kind"] = "ok", ["value"] = value };

    private static JsonObject NotFound() => new() { ["kind"] = "not_found" };

    /// <summary>
    /// <c>ok</c> for a result that is a JSON document: it is decoded, and a string that is not JSON is kept as a string (the Go guest's
    /// <c>okDocument</c>), so every script guest states the same value for the same answer.
    /// </summary>
    private static JsonObject OkDocument(string value)
    {
        if (value.Length != 0)
        {
            try
            {
                return OkValue(JsonNode.Parse(value));
            }
            catch (JsonException)
            {
                // not a document: kept as the string it is
            }
            catch (ArgumentException)
            {
                // a string that is not valid UTF-16 text is not a document either
            }
        }
        return Ok(value);
    }

    /// <summary>
    /// An SDK error as <c>raised</c>, with only the fields C#'s public error exposes: <c>code</c> from <see cref="CleatCallException.Code"/>,
    /// <c>retryable</c> from the exception's class (<see cref="CleatCallTransientException"/> is the retryable family, as the Python guest
    /// derives it from its classes), and <c>text</c> from the message. An exception that is not a call failure (an argument the SDK refused
    /// before dispatching, or the guest's own <c>$from</c> text) carries <c>text</c> only.
    /// </summary>
    private static JsonObject Raised(Exception e)
    {
        e = ExceptionInfo.Unwrap(e);
        var outcome = new JsonObject { ["kind"] = "raised", ["text"] = e.Message };
        if (e is CleatCallException call)
        {
            outcome["code"] = (int)call.Code;
            outcome["retryable"] = e is CleatCallTransientException;
        }
        return outcome;
    }

    /// <summary>A document with its empty fields omitted, so every script guest states the same JSON for a result the SDK leaves empty.</summary>
    private static JsonObject Document(params (string Key, string? Value)[] fields)
    {
        var o = new JsonObject();
        foreach (var (key, value) in fields)
        {
            if (!string.IsNullOrEmpty(value))
                o[key] = value;
        }
        return o;
    }

    private static JsonObject ChildDocument(ChildResult c) => Document(("run_id", c.RunId), ("result", c.Result), ("error", c.Error));
}
