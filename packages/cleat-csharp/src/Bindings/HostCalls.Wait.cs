using System;
using System.Collections.Generic;
using System.Globalization;
using CleatWorkflowWorld;
using Cleat.Runtime;
using CleatWorkflowWorld.wit.Imports.cleat.hostCalls;

namespace Cleat;

// Group W (cleat#4539, the Python half; cleat#5202, this one): durable-wait-for-event and durable-wait-for-event-resumable.
// python-sdk/cleat_sdk/host_calls.py (wait_for_event_ms) is the reference.
public sealed partial class HostCalls
{
    /// <summary>
    /// The longest timeout a wait for an event may hand the host: 100 years in milliseconds (<c>_MAX_WAIT_TIMEOUT_MS</c> in the Python
    /// SDK, cleat#4539). There is no unlimited form, by policy: the host saturates the
    /// deadline it packs for a resume rather than wrapping it negative (cleat#5182), so the cap is not a guard against a wrapped deadline.
    /// </summary>
    public const long MaxWaitForEventTimeoutMs = 100L * 365 * 24 * 60 * 60 * 1000;

    /// <summary>The host's call-error code for a wait interrupted by a pending update (<c>callErrorUpdatePending</c>, engine/callerrors.go).</summary>
    private const uint CallErrorUpdatePending = 9;

    /// <summary>
    /// Waits for an event a plugin claims: calls <paramref name="functionName"/> on <paramref name="pluginName"/> with
    /// <paramref name="input"/>, and returns the event the plugin delivers for one of <paramref name="eventNames"/>. A timeout of zero
    /// or less does not wait. See <see cref="WaitForEventMs"/> for the behaviour, which is the same.
    /// </summary>
    /// <exception cref="ArgumentOutOfRangeException"><paramref name="timeout"/> is <see cref="System.Threading.Timeout.InfiniteTimeSpan"/>
    /// or above <see cref="MaxWaitForEventTimeoutMs"/>. There is no unlimited form. Refused before any update is served.</exception>
    /// <exception cref="CleatSuspendException">The workflow suspends at the wait, or the host stopped it.</exception>
    /// <exception cref="CleatCallException">The wait timed out (code 2, <see cref="CleatCallTransientException"/>), or the plugin or the
    /// host failed it.</exception>
    public string WaitForEvent(string pluginName, string functionName, string input, IReadOnlyList<string> eventNames, TimeSpan timeout)
    {
        if (timeout == System.Threading.Timeout.InfiniteTimeSpan)
            throw new ArgumentOutOfRangeException(nameof(timeout), timeout,
                "WaitForEvent has no unlimited form: pass a finite timeout (zero or less means do not wait)");
        // The cap is checked HERE, not left to WaitForEventMs, so the exception names the parameter the caller passed.
        var ms = WaitDuration.Ms(timeout);
        if (ms > (ulong)MaxWaitForEventTimeoutMs)
            throw new ArgumentOutOfRangeException(nameof(timeout), timeout,
                "WaitForEvent has no timeout above 100 years and no unlimited form (cleat#4539)");
        return WaitForEventMs(pluginName, functionName, input, eventNames, (long)ms);
    }

    /// <summary>
    /// <see cref="WaitForEvent"/> in milliseconds. A timeout of zero or less does not wait.
    /// </summary>
    /// <remarks>
    /// <para>
    /// This is a dispatch point: pending updates are served before the wait starts, and, because the host interrupts a resumable wait
    /// that has an update pending (ABI.md 2.61), at every interruption. The SDK then calls again with the host's own deadline and attempt,
    /// never a recomputed timeout, so the wait still ends at the deadline it first asked for. Inside an update handler the dispatch is
    /// inert, so there the wait is one plain call that the host never interrupts.
    /// </para>
    /// </remarks>
    /// <exception cref="ArgumentOutOfRangeException"><paramref name="timeoutMs"/> is above <see cref="MaxWaitForEventTimeoutMs"/>. Refused
    /// before any update is served.</exception>
    /// <exception cref="CleatSuspendException">The workflow suspends at the wait, or the host stopped it.</exception>
    /// <exception cref="CleatCallException">The wait timed out (code 2, <see cref="CleatCallTransientException"/>), or the plugin or the
    /// host failed it. An interruption whose payload is not two non-negative integers is also this, with code 9.</exception>
    public string WaitForEventMs(string pluginName, string functionName, string input, IReadOnlyList<string> eventNames, long timeoutMs)
        => WaitForEventMs(pluginName, functionName, input, eventNames, timeoutMs, inertDispatch: false);

    /// <summary>
    /// <see cref="WaitForEventMs(string, string, string, IReadOnlyList{string}, long)"/> with a choice of route, for the conformance guest
    /// (cleat#5424) and nothing else. With <paramref name="inertDispatch"/> set it reaches the plain <c>durable-wait-for-event</c> import
    /// with no handler running and no poll, as Python's <c>set_external_dispatch</c> flag and Rust's do: it serves no update and takes the
    /// branch a running update handler takes. With it clear this is the public method, unchanged. Internal because no workflow has a
    /// reason to choose the route, and the SDK is a source package, so the guest assembly compiles this member in.
    /// </summary>
    internal string WaitForEventMs(string pluginName, string functionName, string input, IReadOnlyList<string> eventNames, long timeoutMs,
        bool inertDispatch)
    {
        ArgumentNullException.ThrowIfNull(pluginName);
        ArgumentNullException.ThrowIfNull(functionName);
        ArgumentNullException.ThrowIfNull(input);
        ArgumentNullException.ThrowIfNull(eventNames);
        // Validate BEFORE the dispatch: a refused argument must not run an update handler as a side effect on its way to the exception.
        if (timeoutMs > MaxWaitForEventTimeoutMs)
            throw new ArgumentOutOfRangeException(nameof(timeoutMs), timeoutMs,
                "WaitForEventMs has no timeout above 100 years and no unlimited form (cleat#4539)");
        var timeout = timeoutMs <= 0 ? 0UL : (ulong)timeoutMs;
        if (!inertDispatch)
            DispatchUpdates(); // a dispatch point: python's wait_for_event_ms serves pending updates before it waits
        var names = EntryJson.StringArray(eventNames);
        if (inertDispatch || _updates.Dispatching)
        {
            // Inside an update handler this dispatch is inert, so a resumed call would be interrupted with no poll to answer it. The host
            // never interrupts the handler's own request (ABI.md 2.61, last paragraph).
            try
            {
                return IDurableWaitImports.DurableWaitForEvent(pluginName, functionName, input, names, timeout);
            }
            catch (WitException e) when (e.Value is IOutcomesImports.CallFailure f)
            {
                throw Translate("event", "wait_for_event", f);
            }
        }
        ulong deadlineMs = 0, attempt = 0;
        while (true)
        {
            try
            {
                return IDurableWaitImports.DurableWaitForEventResumable(pluginName, functionName, input, names, timeout, deadlineMs, attempt);
            }
            catch (WitException e) when (e.Value is IOutcomesImports.CallFailure f)
            {
                if (f.Tag == IOutcomesImports.CallFailure.Tags.Failed && f.AsFailed.code == CallErrorUpdatePending)
                {
                    // The interruption is a FAILURE case of the WIT result: recognised here, before it is a CleatCallException like any other.
                    (deadlineMs, attempt) = ParseInterruption(f.AsFailed.message);
                    DispatchUpdates();
                    // The host's D and K, never a recomputed timeout: the wait ends at the deadline the workflow first asked for.
                    continue;
                }
                throw Translate("event", "wait_for_event", f);
            }
        }
    }

    /// <summary>The <c>"D,K"</c> payload of an interrupted wait: two base-10 non-negative integers (python's <c>_parse_wait_interruption</c>).</summary>
    private static (ulong DeadlineMs, ulong Attempt) ParseInterruption(string text)
    {
        var parts = text.Split(',');
        if (parts.Length == 2
            && ulong.TryParse(parts[0], NumberStyles.None, CultureInfo.InvariantCulture, out var deadline)
            && ulong.TryParse(parts[1], NumberStyles.None, CultureInfo.InvariantCulture, out var attempt))
            return (deadline, attempt);
        throw new CleatCallException("event", "wait_for_event",
            "the host interrupted the wait for a pending update, but its \"D,K\" payload '" + text + "' is not two non-negative integers",
            CallErrorUpdatePending);
    }
}
