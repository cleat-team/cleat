using System;
using System.Text.Json;
using System.Text.Json.Nodes;
using Cleat;

namespace Cleat.Conformance;

/// <summary>
/// Group E (cleat#4080, PR 5): update handlers and queryable state. python-sdk's dispatch_updates is the model. Updates are SERVED
/// at a program position the guest chooses, so an entry registers its handlers, serves, and then makes one service call so a Go test
/// can tell "the guest ran on" from "the guest stopped" (a handler that sleeps stops the whole run).
/// </summary>
/// <remarks>
/// As in the other groups, an entry catches <see cref="CleatCallException"/> and NEVER <see cref="CleatSuspendException"/>.
/// </remarks>
public static class GroupE
{
    private static string S(JsonElement input, string name) => input.GetProperty(name).GetString() ?? "";

    private static JsonObject Raised(CleatCallException e)
        => new() { ["raised"] = e.GetType().Name, ["message"] = e.Message, ["code"] = e.Code };

    /// <summary>The handlers every dispatch entry registers, one per ending the dispatcher has.</summary>
    private static void RegisterAll(HostCalls h)
    {
        h.RegisterUpdateHandler("echo", p => JsonResult.Of("echo:" + p)); // a handler's result is a JSON document (cleat#4611), and a JsonResult is one by construction (cleat#4615)
        h.RegisterUpdateHandler("empty", p => JsonResult.None); // an empty result is an outcome: it resolves the promise
        h.RegisterUpdateHandler("strict", p => JsonResult.Raw(p), p => p != "bad"); // only ever sent a payload the validator refuses, so Raw is never reached with text that is not JSON
        h.RegisterUpdateHandler("boom", p => throw new InvalidOperationException("boom!"));
        // A handler that waits: its sleep suspends the run, which must NOT complete the update.
        h.RegisterUpdateHandler("naps", p => { h.Sleep(TimeSpan.FromHours(1)); return JsonResult.Of("woke"); });
        // A handler that calls the service: its call lands between the update's received and completed events.
        h.RegisterUpdateHandler("calls", p => { h.Call("svc", "from_handler", "{}"); return JsonResult.Of("called"); });
    }

    [CleatEntry("e_dispatch")]
    public static JsonNode Dispatch(HostCalls h, JsonElement input)
    {
        try { RegisterAll(h); h.DispatchUpdates(); }
        catch (CleatCallException e) { return Raised(e); }
        h.Call("svc", "after_dispatch", "{}");
        return new JsonObject { ["ok"] = true };
    }

    /// <summary>
    /// <c>UpdateCaller()</c> read before a dispatch, inside a validator and a handler, and after the dispatch (cleat#4514). Each read is
    /// <c>{subject, document}</c> or null. Nothing suspends, so everything observable is in the returned value.
    /// </summary>
    [CleatEntry("e_update_caller")]
    public static JsonNode UpdateCaller(HostCalls h, JsonElement input)
    {
        static JsonNode? Show((string Subject, string Document)? c)
            => c is { } v ? new JsonObject { ["subject"] = v.Subject, ["document"] = v.Document } : null;
        var seen = new JsonArray();
        var outsideBefore = Show(h.UpdateCaller());
        h.RegisterUpdateHandler("who", p => { seen.Add(Show(h.UpdateCaller())); return JsonResult.Of("ok"); }, p => { seen.Add(Show(h.UpdateCaller())); return true; });
        h.DispatchUpdates();
        var outsideAfter = Show(h.UpdateCaller());
        return new JsonObject { ["seen"] = seen, ["outsideBefore"] = outsideBefore, ["outsideAfter"] = outsideAfter };
    }

    /// <summary>
    /// One handler, served once (cleat#4615). It exists so the history the SDK writes for an update can be recorded BEFORE the handler's
    /// result gets a type and compared AFTER: a result is a recorded value, not re-derived, so the history must not change.
    /// </summary>
    [CleatEntry("e_claim_update")]
    public static JsonNode ClaimUpdate(HostCalls h, JsonElement input)
    {
        h.RegisterUpdateHandler("claim", p => JsonResult.Raw("{\"claimed\":true}"));
        h.DispatchUpdates();
        return new JsonObject { ["ok"] = true };
    }

    /// <summary>
    /// JsonResult.Raw's rules evaluated INSIDE the guest (WebAssembly, NativeAOT), not on the managed runtime the unit tests use (cleat#4615). The unit
    /// tests measure the depth limit and the lone-surrogate refusal there; this is the same code on the stack and the string handling a guest has.
    /// </summary>
    [CleatEntry("e_raw_probe")]
    public static JsonNode RawProbe(HostCalls h, JsonElement input)
    {
        var kind = S(input, "kind");
        var n = input.TryGetProperty("n", out var nn) ? nn.GetInt32() : 0;
        var text = kind switch
        {
            "depth" => new string('[', n) + new string(']', n),
            "lone_high" => "\"" + '\ud800' + "\"",
            "lone_low" => "\"" + '\udc00' + "\"",
            "pair" => "\"" + "\ud83d\ude00" + "\"",
            _ => S(input, "text"),
        };
        try { var r = JsonResult.Raw(text); return new JsonObject { ["accepted"] = true, ["length"] = r.Document.Length }; }
        catch (ArgumentException e) { return new JsonObject { ["accepted"] = false, ["exception"] = e.GetType().Name, ["message"] = e.Message }; }
    }

    /// <summary>
    /// What reaches the host when a handler's result holds a lone surrogate (cleat#4615). Measured on the string-returning SDK first: the lowering
    /// replaces it with U+FFFD silently. With a JsonResult, Raw refuses it (the update is rejected with the rule's message) and Of writes the escape
    /// \uFFFD, which is ASCII and so cannot be altered on the way.
    /// </summary>
    [CleatEntry("e_lone_surrogate_handlers")]
    public static JsonNode LoneSurrogateHandlers(HostCalls h, JsonElement input)
    {
        h.RegisterUpdateHandler("of_lone", p => JsonResult.Of("a\ud800b"));
        h.RegisterUpdateHandler("raw_lone", p => JsonResult.Raw("\"a\ud800b\""));
        h.RegisterUpdateHandler("of_pair", p => JsonResult.Of("\ud83d\ude00"));
        h.DispatchUpdates();
        return new JsonObject { ["ok"] = true };
    }

    [CleatEntry("e_sleep_serves_updates")]
    public static JsonNode SleepServesUpdates(HostCalls h, JsonElement input)
    {
        RegisterAll(h);
        h.SleepMs(0); // sleep is a dispatch point: it serves pending updates before it waits
        h.Call("svc", "after_sleep", "{}");
        return new JsonObject { ["ok"] = true };
    }

    [CleatEntry("e_set_query_state")]
    public static JsonNode SetQueryState(HostCalls h, JsonElement input)
    {
        try { h.SetQueryState(S(input, "key"), S(input, "value")); }
        catch (CleatCallException e) { return Raised(e); }
        return new JsonObject { ["ok"] = true };
    }

    [CleatEntry("e_poll_update")]
    public static JsonNode PollUpdate(HostCalls h, JsonElement input)
        => new JsonObject { ["envelope"] = h.PollUpdate() };

    /// <summary>
    /// Polls inside a defer segment's body (cleat#5145). The host refuses the poll with the stop, which must unwind the guest (a
    /// <see cref="CleatSuspendException"/>, never caught here) so the defer body still runs. Before the change the refusal arrived as the
    /// empty string, which means "nothing pending", and the guest ran on. The defer body names what the guest had done in the OPERATION
    /// of its call (<c>saw-polled</c> only if the guest ran on past the poll), as b_create_promise_after_defer does.
    /// </summary>
    [CleatEntry("e_poll_update_after_defer")]
    public static JsonNode PollUpdateAfterDefer(HostCalls h, JsonElement input)
    {
        var effects = new System.Collections.Generic.List<string>();
        h.Defer("cleanup", () => { h.Call("svc", "saw-" + string.Join("-", effects), "{}"); });
        try
        {
            var envelope = h.PollUpdate();
            effects.Add("polled");  // unreachable in a segment: the poll is refused with a stop
            h.Call("svc", "after", "{}");
            return new JsonObject { ["envelope"] = envelope };
        }
        catch (CleatCallException e) { return Raised(e); }
    }

    [CleatEntry("e_complete_update")]
    public static JsonNode CompleteUpdate(HostCalls h, JsonElement input)
    {
        try { h.CompleteUpdate(S(input, "request_id"), S(input, "result"), S(input, "error")); }
        catch (CleatCallException e) { return Raised(e); }
        return new JsonObject { ["ok"] = true };
    }
}
