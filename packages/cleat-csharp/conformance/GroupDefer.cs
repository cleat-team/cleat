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
    /// A defer, a call, then continue-as-new. That ENDS the run, so the cleanup belongs to it and must run exactly once (cleat#4197). The SDK
    /// turns the continuation into a suspension that does not drain by itself, so the host's drain is the only thing that runs it.
    /// </summary>
    [CleatEntry("defer_then_continue_as_new")]
    public static JsonNode DeferThenContinueAsNew(HostCalls h, JsonElement input)
    {
        h.Defer("cleanup", () => { h.Call("svc", "cleanup", "{}"); });
        h.Call("svc", "before", "{}");
        h.ContinueAsNew("{}");
        return new JsonObject { ["unreachable"] = true };
    }
}
