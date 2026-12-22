using System;
using CleatWorkflowWorld;
using Cleat.Runtime;
using CleatWorkflowWorld.wit.Imports.cleat.hostCalls;

namespace Cleat;

// Group E (cleat#4080): workflow updates and queryable state. python-sdk/cleat_sdk/host_calls.py is the reference.
//
// NOT HERE, ON PURPOSE: durable-register-query-handler. Every SDK had a register_query_handler until 2026-08-09; it recorded a
// handler name with the host and no worker code ever routed an external query back to it. docs/determinism.md, "Why there is no
// RegisterQueryHandler", and docs/contributor/SDK_README_TEMPLATE.md say a new SDK should not have one: use SetQueryState.
// The function stays listed in tests/csharp/unbound.d/e.txt with that reason.
public sealed partial class HostCalls
{
    private readonly UpdateHandlers _updates = new();

    /// <summary>
    /// Sets a key in the workflow's queryable state, readable by any caller while the workflow runs and after it completes
    /// (<c>GET /api/workflows/:id/query?key=X</c>).
    /// </summary>
    public void SetQueryState(string key, string value)
        => Packed.CheckHostResult(IDurableStateImports.SetQueryState(key, value), "state", "set_query_state", $"set_query_state(key='{key}')");

    /// <summary>
    /// Registers a handler for update calls on this workflow. The handler takes the caller's payload (usually JSON) and returns the
    /// result as a <see cref="JsonResult"/>, or <see langword="null"/> for no result; an exception it throws rejects the update with the
    /// exception's message. The optional <paramref name="validator"/> runs first and returns false to refuse the payload.
    /// </summary>
    /// <remarks>
    /// <para><b>A handler that returns bare text does not compile</b> (cleat#4615): the host fails an update whose result is not a JSON document
    /// (cleat#4611), and <see cref="JsonResult"/> is a JSON document by construction. Before this change the handler was a
    /// <c>Func&lt;string, string&gt;</c>; a handler that returned JSON text now returns <c>JsonResult.Raw(text)</c>, one that built its text with
    /// <c>JsonValue.Create(x)!.ToJsonString()</c> returns <c>JsonResult.Of(x)</c>, and one that returned <c>""</c> returns
    /// <see cref="JsonResult.None"/> or <see langword="null"/>.</para>
    /// <para>
    /// Registration is local first and the host is told second, as Python does it, so a replay that re-runs registration rebuilds
    /// the same table whatever the host answers. An update is served at the next dispatch point, not the instant it arrives: see
    /// <see cref="DispatchUpdates"/>.
    /// </para>
    /// </remarks>
    public void RegisterUpdateHandler(string name, Func<string, JsonResult?> handler, Func<string, bool>? validator = null)
    {
        _updates.Register(name, handler, validator);
        Packed.CheckHostResult(
            IDurableHandlersImports.DurableRegisterUpdateHandler(name), "handlers", "register_update_handler", $"register_update_handler(name='{name}')");
    }

    /// <summary>
    /// Who sent the update whose validator or handler is running: <c>(Subject, Document)</c>, or <see langword="null"/> when the update has
    /// no caller or none is running. Mirrors Go's <c>UpdateCaller</c> (cleat#4514).
    /// </summary>
    /// <remarks>
    /// The subject is a name the edge attributed to the sender, NOT a verified end user; it is "" when the caller document has no string
    /// <c>sub</c>. The document is the caller's JSON text exactly as delivered, never re-encoded. It is read from the delivery on a
    /// live update and from the recorded history event on replay, so it is the same on both. It is set for the validator and the handler
    /// and cleared on every exit. The low-level <see cref="PollUpdate"/> never sets it.
    /// </remarks>
    public (string Subject, string Document)? UpdateCaller() => _updates.Caller;

    /// <summary>
    /// The next pending update as the host's JSON envelope (<c>{"name", "payload", "request_id"}</c>), or the empty string when
    /// there is none. Low level: prefer <see cref="DispatchUpdates"/>. Delivery is durable, so an update returned here is recorded
    /// as delivered whether or not it is completed.
    /// </summary>
    /// <remarks>
    /// The import returns <c>result&lt;string, call-failure&gt;</c> since 0.8.0 (cleat#5145). Typed <c>-&gt; string</c>, a poll refused in a
    /// defer segment arrived as the empty string, which means "nothing pending", so the guest ran on past it; and a raw
    /// <c>WitException</c> would have killed a defer segment's cleanup rather than unwinding it.
    /// </remarks>
    /// <exception cref="CleatSuspendException">The engine stopped the workflow (a poll refused in a defer segment, or after the run
    /// suspended). Nothing was delivered.</exception>
    /// <exception cref="CleatCallException">The host refused the poll. It does not produce this today.</exception>
    public string PollUpdate()
    {
        try
        {
            return IDurableHandlersImports.DurablePollUpdate();
        }
        catch (WitException e) when (e.Value is IOutcomesImports.CallFailure f)
        {
            throw Translate("handlers", "poll_update", f);
        }
    }

    /// <summary>
    /// Records an update handler's outcome and settles the caller's promise. A non-empty <paramref name="error"/> rejects; an empty
    /// one resolves, and an empty <paramref name="result"/> with an empty error resolves (an empty result is an outcome, not a
    /// missing one). Low level: prefer <see cref="DispatchUpdates"/>, which cannot forget to call this. <paramref name="requestId"/>
    /// is the opaque value <see cref="PollUpdate"/> returned, passed back unchanged.
    /// </summary>
    public void CompleteUpdate(string requestId, string result, string error)
        => Packed.CheckHostResult(
            IDurableHandlersImports.DurableCompleteUpdate(requestId, result, error), "handlers", "complete_update", $"complete_update(request_id='{requestId}')");

    /// <summary>
    /// Serves every update currently pending for this workflow. The SDK already calls this before each suspension point that has
    /// one wired, so an ordinary workflow needs no update-specific code; it is public for a workflow that wants to serve updates at
    /// more points.
    /// </summary>
    /// <remarks>
    /// An update handler is code held in the guest, so only the guest can run it: an arriving update cannot interrupt the workflow,
    /// and it is asked for at a fixed program position because replay matches host calls against history in order. The consequence,
    /// stated rather than hidden: an update is handled at the next dispatch point, not the instant it arrives. A handler may sleep or
    /// await; a nested dispatch from inside one returns at once.
    /// </remarks>
    public void DispatchUpdates() => _updates.Dispatch(PollUpdate, CompleteUpdate);
}
