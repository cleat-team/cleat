using System;
using System.Collections.Generic;
using CleatWorkflowWorld;
using Cleat.Runtime;
using CleatWorkflowWorld.wit.Imports.cleat.hostCalls;

namespace Cleat;

/// <summary>What happens to a running child when its parent closes (cleat#936).</summary>
/// <remarks>
/// An enum, not a string, on purpose. The engine matches the policy EXACTLY and in upper case, so a mis-cased value is refused at the
/// write boundary (engine/parent_close_policy.go); the Java SDK documents lower-case spellings that the engine would reject. Mapping
/// here means a caller cannot spell it wrong.
/// </remarks>
public enum ParentClosePolicy
{
    /// <summary>The engine's default, which is <c>ABANDON</c>.</summary>
    Default = 0,
    /// <summary>The child keeps running on its own.</summary>
    Abandon,
    /// <summary>The child is terminated when the parent closes.</summary>
    Terminate,
    /// <summary>The child is asked to cancel when the parent closes.</summary>
    RequestCancel,
}

/// <summary>Options for <see cref="HostCalls.ChildWorkflowWithOptions"/> (python-sdk <c>ChildWorkflowOptions</c>, plus the close policy).</summary>
/// <param name="Version">An explicit workflow definition version; 0 resolves the default (the parent's).</param>
/// <param name="Priority">Scheduling priority; 0 is highest, and a lower number is picked first.</param>
/// <param name="ParentClosePolicy">What happens to the child when the parent closes.</param>
public sealed record ChildWorkflowOptions(ulong Version = 0, ulong Priority = 0, ParentClosePolicy ParentClosePolicy = ParentClosePolicy.Default);

// Group C (cleat#4080): child workflows. python-sdk/cleat_sdk/host_calls.py is the reference.
//
// AwaitChild is a dispatch point, as Python's await_child is: a pending workflow update is delivered before the wait. AwaitAllChildren and
// AwaitAnyChild are not, in Python either. It was left out of group C because update handlers were group E, and no group PR may depend on
// another; cleat#4129 added it once all three were on develop.
public sealed partial class HostCalls
{
    private static string Spelling(ParentClosePolicy p) => p switch
    {
        ParentClosePolicy.Default => "",
        ParentClosePolicy.Abandon => "ABANDON",
        ParentClosePolicy.Terminate => "TERMINATE",
        ParentClosePolicy.RequestCancel => "REQUEST_CANCEL",
        _ => throw new ArgumentOutOfRangeException(nameof(p), p, "not a ParentClosePolicy"),
    };

    /// <summary>Starts a child workflow and returns its run id. <paramref name="inputJson"/> is the raw JSON the child will read.</summary>
    public string ChildWorkflow(string name, string inputJson)
    {
        try { return IDurableChildrenImports.DurableChildWorkflow(name, inputJson); }
        catch (WitException e) when (e.Value is IOutcomesImports.CallFailure f) { throw Translate("child-workflow", name, f); }
    }

    /// <summary>Starts a child workflow with a version, a priority and a parent-close policy.</summary>
    public string ChildWorkflowWithOptions(string name, string inputJson, ChildWorkflowOptions? options = null)
    {
        // Built per call, not as a default argument value: nothing shared between calls to mutate.
        options ??= new ChildWorkflowOptions();
        try
        {
            return IDurableChildrenImports.DurableChildWorkflowWithOptions(
                name, inputJson, options.Version, options.Priority, Spelling(options.ParentClosePolicy));
        }
        catch (WitException e) when (e.Value is IOutcomesImports.CallFailure f) { throw Translate("child-workflow", name, f); }
    }

    /// <summary>
    /// Waits for a child to finish and returns its result as text. The import is a <c>result&lt;string, call-failure&gt;</c>: a child that
    /// has not finished is <c>err(suspended)</c>, which throws <see cref="CleatSuspendException"/> in every context, so a drain this guest
    /// runs stops there (ABI.md R1) and a drain the host runs carries on (R2). It is never read as an empty result (cleat#5185).
    /// </summary>
    /// <exception cref="CleatSuspendException">The child has not finished and the run is suspending.</exception>
    /// <exception cref="CleatCallException">The child failed, the host refused or could not answer, the answer did not fit the
    /// response buffer, or the replay diverged.</exception>
    public string AwaitChild(string runId)
    {
        DispatchUpdates(); // a dispatch point: python's await_child serves pending updates before it waits
        try { return IDurableChildrenImports.DurableAwaitChild(runId); }
        catch (WitException e) when (e.Value is IOutcomesImports.CallFailure f) { throw Translate("child", "await_child", f); }
    }

    /// <summary>
    /// Waits for every child. A child still pending throws <see cref="CleatSuspendException"/> (cleat#5185); an empty answer is refused
    /// like any document that is not the host's array, and is no longer read as "no children".
    /// </summary>
    public IReadOnlyList<ChildResult> AwaitAllChildren(IReadOnlyList<string> runIds)
    {
        string json;
        try { json = IDurableChildrenImports.DurableAwaitAllChildren(EntryJson.StringArray(runIds)); }
        catch (WitException e) when (e.Value is IOutcomesImports.CallFailure f) { throw Translate("child", "await_all_children", f); }
        return ChildDocuments.ParseAll(json);
    }

    /// <summary>
    /// Waits for the first child to finish. No child finished yet throws <see cref="CleatSuspendException"/> (cleat#5185); an empty
    /// answer is refused like any document that is not the winner's.
    /// </summary>
    public ChildResult AwaitAnyChild(IReadOnlyList<string> runIds)
    {
        string json;
        try { json = IDurableChildrenImports.DurableAwaitAnyChild(EntryJson.StringArray(runIds)); }
        catch (WitException e) when (e.Value is IOutcomesImports.CallFailure f) { throw Translate("child", "await_any_child", f); }
        return ChildDocuments.ParseAny(json);
    }

    /// <summary>Checks a child without waiting: <c>null</c> while it is still running, otherwise its outcome.</summary>
    public ChildResult? PollChild(string runId)
        => ChildDocuments.ParsePoll(runId, IDurableChildrenImports.DurablePollChild(runId));
}
