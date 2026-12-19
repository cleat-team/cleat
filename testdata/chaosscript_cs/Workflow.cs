using System;
using System.Collections.Generic;
using System.IO;
using System.Text;
using System.Text.Json;
using Cleat;

namespace ChaosScript;

/// <summary>
/// The C# script guest for the resident-run latency benchmark (cleat#4187): ONE entry point that interprets a list of operations given
/// as its input, exactly as testdata/chaosscript (Go) and testdata/chaosscript_py (Python) do, so a benchmark row is a language-neutral
/// script and the three dialects' rows are comparable across languages.
/// </summary>
/// <remarks>
/// <para>
/// Every effect on the outside world goes through the one service the harness records ("chaos"), under the operation name the script
/// gives, and every request carries the run label the guest received in <c>body.Run</c>: the recording service attributes a request to a
/// run by that field and takes the operation from the URL path (<c>tests/chaos/service_test.go</c>). A request that dropped the label
/// would be invisible to the harness's oracles and would make a row measure nothing.
/// </para>
/// <para>
/// OPERATIONS. The four named by this guest's contract (call, side_effect, await_signal, sleep). The benchmark's five rows drive the
/// first, third and fourth; <c>side_effect</c> is driven by no row, so
/// <c>tests/chaos/every_script_guest_runs_the_benchmark_ops_test.go</c> runs all four once and asserts the effects each one performs. This
/// guest is NOT interchangeable with the Go and Python script guests:
/// the seeded fault-injection suite drives the other ops those two implement (retries, promises, cron, send, signal, set_scope,
/// continue_as_new, await0, defer), and a script that sends one of them is refused here by name rather than silently ignored — see
/// tests/chaos/README.md.
/// </para>
/// <para>
/// A <see cref="CleatSuspendException"/> is deliberately NOT caught: the generated entry wrapper (<c>EntryHost.Run</c>) catches it and
/// reports <c>suspended</c>, which is how a durable sleep or a wait parks the run. Catching it here would report a parked run as a
/// finished one.
/// </para>
/// </remarks>
public static class Workflow
{
    [CleatEntry("chaos_script")]
    public static string ChaosScript(HostCalls h, JsonElement input)
    {
        string run = Required(input, "run");
        var seen = new Dictionary<string, string>(StringComparer.Ordinal);
        if (!input.TryGetProperty("ops", out var ops) || ops.ValueKind != JsonValueKind.Array)
        {
            throw new InvalidOperationException("chaosscript: input has no \"ops\" array");
        }
        foreach (var o in ops.EnumerateArray())
        {
            string kind = Required(o, "op");
            switch (kind)
            {
                case "call":
                {
                    string name = Required(o, "name");
                    seen[name] = h.Call("chaos", name, Request(run, name, ""));
                    break;
                }
                case "side_effect":
                {
                    // The value a non-reproducible clock read gave the FIRST time; the service sees the one the guest HELD, so a replay
                    // that re-read the clock reports a different one for the same step. The clock is the real one on purpose: h.Now() is
                    // the DURABLE clock, and a durable read inside a side effect would be recorded twice and replayed instead of computed,
                    // which is the opposite of what the op is about (the Go guest reads time.Now() here).
                    string name = Required(o, "name");
                    string held = h.SideEffect(() => DateTimeOffset.UtcNow.ToUnixTimeMilliseconds().ToString());
                    h.Call("chaos", name, Request(run, name, held));
                    seen[name] = held;
                    break;
                }
                case "await_signal":
                {
                    // A wait of up to `ms`, then a call named for the branch taken (hit or miss). A held wait and a suspended-and-replayed
                    // one both end in the same call, which is what makes the signal row measurable.
                    string name = Required(o, "name");
                    ulong ms = (ulong)Math.Max(0, OptionalLong(o, "ms"));
                    SignalResult result = h.AwaitSignalsMs(new[] { name }, ms);
                    string branch = result.TimedOut ? Required(o, "miss") : Required(o, "hit");
                    h.Call("chaos", branch, Request(run, branch, ""));
                    seen[branch] = "1";
                    break;
                }
                case "sleep":
                    // Durable: a fresh execution suspends here (the wrapper reports it) and the replay returns.
                    h.SleepMs((ulong)Math.Max(0, OptionalLong(o, "ms")));
                    break;
                default:
                    throw new InvalidOperationException(
                        $"chaosscript: unknown op '{kind}'; this guest implements call, side_effect, await_signal and sleep " +
                        "(the seeded fault-injection suite's other ops are not in the benchmark guest, see tests/chaos/README.md)");
            }
        }
        return Json(seen);
    }

    /// <summary>The request body the recording service reads: it keys a run on <c>run</c> and records <c>name</c> and <c>held</c>.</summary>
    private static string Request(string run, string name, string held)
    {
        using var buffer = new MemoryStream();
        using (var w = new Utf8JsonWriter(buffer))
        {
            w.WriteStartObject();
            w.WriteString("run", run);
            w.WriteString("name", name);
            w.WriteString("held", held);
            w.WriteEndObject();
        }
        return Encoding.UTF8.GetString(buffer.ToArray());
    }

    /// <summary>
    /// The guest's result. Written by hand with <see cref="Utf8JsonWriter"/> rather than <c>JsonSerializer.Serialize</c>: a trimmed
    /// NativeAOT component has no reflection-based serializer, and a run that failed on the last line of the entry would report the whole
    /// script as failed after every effect had happened.
    /// </summary>
    private static string Json(Dictionary<string, string> seen)
    {
        using var buffer = new MemoryStream();
        using (var w = new Utf8JsonWriter(buffer))
        {
            w.WriteStartObject();
            foreach (var kv in seen)
            {
                w.WriteString(kv.Key, kv.Value);
            }
            w.WriteEndObject();
        }
        return Encoding.UTF8.GetString(buffer.ToArray());
    }

    private static string Required(JsonElement e, string name)
    {
        if (!e.TryGetProperty(name, out var v) || v.ValueKind != JsonValueKind.String)
        {
            throw new InvalidOperationException($"chaosscript: an operation has no string \"{name}\"");
        }
        return v.GetString() ?? "";
    }

    private static long OptionalLong(JsonElement e, string name)
    {
        if (!e.TryGetProperty(name, out var v) || v.ValueKind != JsonValueKind.Number)
        {
            return 0;
        }
        return v.GetInt64();
    }
}
