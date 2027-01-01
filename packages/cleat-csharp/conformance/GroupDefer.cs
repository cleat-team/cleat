using System.Text.Json;
using System.Text.Json.Nodes;
using Cleat;

namespace Cleat.Conformance;

/// <summary>
/// The defer registration against a KILLED run (cleat#4079; tests/csharp/defer_test.go drives these through the real engine). Entry
/// names are prefixed <c>defer_</c>.
/// </summary>
public static class GroupDefer
{
    /// <summary>
    /// One call, a defer whose body makes a call of its own, then a call after. The Go test replays the history cut after the defer
    /// registration as a defer segment: the registration is the run's last stoppable event, so the host answers it with a stop.
    /// </summary>
    [CleatEntry("defer_cleanup_after_kill")]
    public static JsonNode CleanupAfterKill(HostCalls h, JsonElement input)
    {
        h.Call("svc", "before", "{}");
        h.Defer("cleanup", () => { h.Call("svc", "cleanup", "{}"); });
        h.Call("svc", "after", "{}");
        return new JsonObject { ["ok"] = true };
    }

    /// <summary>
    /// A defer, a call, a SLEEP, a call after. The sleep suspends the run, which is still alive and waiting: the registered cleanup must NOT
    /// run then (cleat#4194), and a resumed run must make the call after the sleep, not find the cleanup in its place in the history.
    /// </summary>
    [CleatEntry("defer_then_sleep")]
    public static JsonNode DeferThenSleep(HostCalls h, JsonElement input)
    {
        h.Defer("cleanup", () => { h.Call("svc", "cleanup", "{}"); });
        h.Call("svc", "before", "{}");
        h.Sleep(TimeSpan.FromSeconds(5));
        h.Call("svc", "after", "{}");
        return new JsonObject { ["ok"] = true };
    }

    /// <summary>
    /// The defer-suspension rule's fixture (ABI.md section 2.10c, cleat#4183), identical in every SDK. OLDER calls cleanup/older; NEWER calls
    /// cleanup/newer_before, sleeps 60 s, then calls cleanup/newer_after; the body calls work/body and returns {"result":"done"}. Nothing
    /// catches: a suspension unwinds the body that saw it. tests/csharp/defer_suspension_rule_test.go runs it as a host drain (H), a guest
    /// drain (G1) and the wake (G2).
    /// </summary>
    [CleatEntry("defer_suspends_in_drain")]
    public static JsonNode DeferSuspendsInDrain(HostCalls h, JsonElement input)
    {
        h.Defer("older", () => { h.Call("cleanup", "older", "{}"); });
        h.Defer("newer", () =>
        {
            h.Call("cleanup", "newer_before", "{}");
            h.Sleep(TimeSpan.FromMilliseconds(60000));
            h.Call("cleanup", "newer_after", "{}");
        });
        h.Call("work", "body", "{}");
        return new JsonObject { ["result"] = "done" };
    }

    /// <summary>
    /// The error path of the rule's fixture (ABI.md section 2.10c, R1, cleat#4183): the same OLDER and NEWER as
    /// <c>defer_suspends_in_drain</c>, but the body THROWS after its call. EntryHost.Run's generic catch then runs the guest drain, which
    /// must stop at NEWER's sleep exactly as the success path does. tests/csharp/defer_suspension_arms_test.go
    /// (TestCSharpDeferSuspensionRuleErrorPath) runs it as G1 and the wake G2. The method ends with the throw and has no return.
    /// </summary>
    [CleatEntry("defer_suspends_in_drain_then_throws")]
    public static JsonNode DeferSuspendsInDrainThenThrows(HostCalls h, JsonElement input)
    {
        h.Defer("older", () => { h.Call("cleanup", "older", "{}"); });
        h.Defer("newer", () =>
        {
            h.Call("cleanup", "newer_before", "{}");
            h.Sleep(TimeSpan.FromMilliseconds(60000));
            h.Call("cleanup", "newer_after", "{}");
        });
        h.Call("work", "body", "{}");
        throw new InvalidOperationException("defer-suspension-rule: the body throws after its call, on purpose");
    }

    /// <summary>
    /// The rule's fixture with a SIGNAL wait in NEWER in place of the sleep (a second suspension kind, cleat#4183). The wait's outcome
    /// travels in newer_after's request, so a delivered signal and a timeout are told apart by what the host saw, not by the run having
    /// finished. tests/csharp/defer_suspension_arms_test.go (TestCSharpDeferSuspensionRuleAwaitSignals) runs it. The request is built
    /// with JsonObject: an exception in a defer body is swallowed by the drain, and a reflection-based serializer throws under AOT.
    /// </summary>
    [CleatEntry("defer_awaits_signal_in_drain")]
    public static JsonNode DeferAwaitsSignalInDrain(HostCalls h, JsonElement input)
    {
        h.Defer("older", () => { h.Call("cleanup", "older", "{}"); });
        h.Defer("newer", () =>
        {
            h.Call("cleanup", "newer_before", "{}");
            var r = h.AwaitSignalsMs(new[] { "approve" }, 3_600_000);
            h.Call("cleanup", "newer_after", new JsonObject { ["name"] = r.Name, ["timed_out"] = r.TimedOut }.ToJsonString());
        });
        h.Call("work", "body", "{}");
        return new JsonObject { ["result"] = "done" };
    }

    /// <summary>
    /// O2 (ABI.md section 2.10c): NEWER catches the suspension its own sleep raised and calls again. The SDK keeps no latch, so what is
    /// measured is what the engine does with that later call. tests/csharp/defer_suspension_arms_test.go runs it as G1 and H.
    /// </summary>
    [CleatEntry("defer_body_catches_its_suspension")]
    public static JsonNode DeferBodyCatchesItsSuspension(HostCalls h, JsonElement input)
    {
        h.Defer("older", () => { h.Call("cleanup", "older", "{}"); });
        h.Defer("newer", () =>
        {
            h.Call("cleanup", "newer_before", "{}");
            try
            {
                h.Sleep(TimeSpan.FromMilliseconds(60000));
            }
            catch (CleatSuspendException)
            {
                h.Call("cleanup", "after_catch", "{}");
            }
            h.Call("cleanup", "newer_after", "{}");
        });
        h.Call("work", "body", "{}");
        return new JsonObject { ["result"] = "done" };
    }

    /// <summary>
    /// R1 (ABI.md section 2.10c): the guest's own drain, whose defer B awaits a child that has not finished, then calls. The await answers
    /// err(suspended) (cleat#5185), so B throws CleatSuspendException and the drain STOPS: neither B's call nor A runs on that segment. The
    /// body throws so the guest drains itself (the shape of python-sdk/examples/pending_child_await_workflow.py's
    /// defer_drain_stops_at_a_pending_await). Input {"pending": "<run id>"}. The method ends with the throw.
    /// </summary>
    [CleatEntry("defer_drain_awaits_a_pending_child")]
    public static JsonNode DeferDrainAwaitsAPendingChild(HostCalls h, JsonElement input)
    {
        var pending = input.GetProperty("pending").GetString() ?? "";
        h.Defer("A", () => { h.Call("cleanup", "A", "{}"); });
        h.Defer("B", () =>
        {
            h.AwaitChild(pending);
            h.Call("cleanup", "B", "{}");
        });
        h.Call("work", "body", "{}");
        throw new InvalidOperationException("defer-suspension-rule: the body throws after its call, on purpose");
    }

    /// <summary>
    /// The positive control for <c>defer_drain_awaits_a_pending_child</c> (the cleat#4537 test's <c>await_child_pending</c>): the same
    /// wait in the BODY, no defer, then a side effect. The ordinary wake must answer the pending row and run the side effect.
    /// Input {"pending": "<run id>"}.
    /// </summary>
    [CleatEntry("defer_await_child_pending_control")]
    public static JsonNode DeferAwaitChildPendingControl(HostCalls h, JsonElement input)
    {
        h.AwaitChild(input.GetProperty("pending").GetString() ?? "");
        h.Call("cleanup", "side_effect", "{}");
        return new JsonObject { ["result"] = "done" };
    }

    /// <summary>
    /// A defer, a call, then continue-as-new. That ENDS the run, so the cleanup belongs to it and must run exactly once (cleat#4197).
    /// ContinueAsNew returns since cleat#5203, so the guest finishes normally and its own drain (<c>EntryHost.Run</c>) runs the cleanup; the
    /// host's drain runs on the Suspended path only, so it does not run it a second time.
    /// </summary>
    [CleatEntry("defer_then_continue_as_new")]
    public static JsonNode DeferThenContinueAsNew(HostCalls h, JsonElement input)
    {
        h.Defer("cleanup", () => { h.Call("svc", "cleanup", "{}"); });
        h.Call("svc", "before", "{}");
        h.ContinueAsNew("{}");
        return new JsonObject { ["unreachable"] = true };
    }

    /// <summary>
    /// Registers two defers and returns the ids the host minted (cleat#5204), in registration order. The bodies make no call, so nothing
    /// in the run but the return value shows the ids. The Go test reads them against the history's own defer ids.
    /// </summary>
    [CleatEntry("defer_returns_the_minted_id")]
    public static JsonNode DeferReturnsTheMintedId(HostCalls h, JsonElement input)
    {
        var first = h.Defer("first", () => { });
        var second = h.Defer("second", () => Task.CompletedTask);
        return new JsonObject { ["first"] = first, ["second"] = second };
    }
}
