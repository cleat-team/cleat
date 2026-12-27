using System.Text.Json;
using System.Text.Json.Nodes;
using Cleat;

namespace Cleat.Conformance;

/// <summary>
/// Group W (cleat#4539, cleat#5202): <c>durable-wait-for-event</c> and its resumable form, through <c>HostCalls.WaitForEvent</c> and
/// <c>WaitForEventMs</c>. tests/csharp/wait_for_event_test.go drives these through the real engine against a claim-shaped plugin function.
/// Entry names are prefixed <c>w_</c>.
/// </summary>
/// <remarks>
/// A failure the host reports is DATA, not an escape: <c>{failed, code, retryable, text}</c>, the shape the hostcalls script guest raises.
/// A <see cref="CleatSuspendException"/> is never caught: it is how a wait that has to wait ends the segment. An argument the SDK refuses
/// before any host call is <c>{invalid: parameter}</c>.
/// </remarks>
public static class GroupW
{
    /// <summary>
    /// Input: <c>plugin</c>, <c>function</c>, <c>names</c> (array), <c>timeoutMs</c>, optional <c>span</c> (<c>"ms"</c> is the default,
    /// <c>"timespan"</c> goes through <c>WaitForEvent(TimeSpan)</c>, <c>"infinite"</c> passes <c>Timeout.InfiniteTimeSpan</c>). Registers an
    /// <c>echo</c> update handler first and reports how many updates it served, so a test can see that an update was handled while the wait
    /// was going.
    /// </summary>
    [CleatEntry("w_wait_for_event")]
    public static JsonNode WaitForEvent(HostCalls h, JsonElement input)
    {
        var served = 0;
        h.RegisterUpdateHandler("echo", p => { served++; return JsonResult.Of("echo:" + p); });
        var names = input.GetProperty("names").EnumerateArray().Select(x => x.GetString()!).ToList();
        var plugin = input.GetProperty("plugin").GetString()!;
        var function = input.GetProperty("function").GetString()!;
        var timeoutMs = input.GetProperty("timeoutMs").GetInt64();
        var span = input.TryGetProperty("span", out var sp) ? sp.GetString() : "ms";
        try
        {
            var evt = span switch
            {
                "timespan" => h.WaitForEvent(plugin, function, "{}", names, TimeSpan.FromMilliseconds(timeoutMs)),
                "infinite" => h.WaitForEvent(plugin, function, "{}", names, System.Threading.Timeout.InfiniteTimeSpan),
                _ => h.WaitForEventMs(plugin, function, "{}", names, timeoutMs),
            };
            return new JsonObject { ["event"] = evt, ["served"] = served };
        }
        catch (CleatCallException e)
        {
            return new JsonObject
            {
                ["failed"] = true,
                ["code"] = (int)e.Code,
                ["retryable"] = e is CleatCallTransientException,
                ["text"] = e.Message,
                ["served"] = served,
            };
        }
        catch (ArgumentOutOfRangeException e)
        {
            return new JsonObject { ["invalid"] = e.ParamName, ["served"] = served };
        }
    }
}
