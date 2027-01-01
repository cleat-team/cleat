using System;
using System.Collections.Generic;
using System.Text.Json;
using Cleat.Runtime;

namespace Cleat
{
    /// <summary>One child workflow's outcome (python-sdk <c>ChildResult</c>).</summary>
    /// <param name="RunId">The child's run id.</param>
    /// <param name="Result">The child's output JSON; empty if the child failed.</param>
    /// <param name="Error">The failure message, or <c>null</c> if the child succeeded.</param>
    public readonly record struct ChildResult(string RunId, string Result, string? Error);
}

namespace Cleat.Runtime
{
    /// <summary>
    /// Reads the JSON documents the host writes for the child calls, as python-sdk/cleat_sdk/host_calls.py does. Pure, so the quirks
    /// are unit-tested.
    /// </summary>
    /// <remarks>
    /// A pending child await is not an empty answer: the three awaits are <c>result&lt;string, call-failure&gt;</c> and a pending one is
    /// <c>err(suspended)</c>, which <c>HostCalls</c> throws before any document is read (cleat#5185). Until then WIT typed them
    /// <c>-&gt; string</c> and an empty answer reached a defer body, read as no children or as a raised error. An empty string here is
    /// now just a document that is not the host's, and fails like any other malformed one.
    /// </remarks>
    internal static class ChildDocuments
    {
        private static CleatCallException Failed(string call, string detail)
            => new("child", call, $"{call} failed: {detail}", 0);

        private static JsonElement Object(string call, string text, JsonDocument holder)
        {
            // The caller owns the JsonDocument; this only checks the shape. A host error can itself be plain text.
            return holder.RootElement.ValueKind == JsonValueKind.Object
                ? holder.RootElement
                : throw Failed(call, $"expected a JSON object, got {text}");
        }

        private static JsonDocument Parse(string call, string text)
        {
            try { return JsonDocument.Parse(text); }
            catch (JsonException) { throw Failed(call, text); }
        }

        private static string? Str(JsonElement obj, string name)
            => obj.TryGetProperty(name, out var v) && v.ValueKind == JsonValueKind.String ? v.GetString() : null;

        /// <summary><c>await_all_children</c>: the host's array of per-child documents. Anything else, an empty answer included, is refused.</summary>
        internal static IReadOnlyList<ChildResult> ParseAll(string json)
        {
            using var doc = Parse("await_all_children", json);
            if (doc.RootElement.ValueKind != JsonValueKind.Array)
                throw Failed("await_all_children", $"expected a JSON array, got {json}");
            var list = new List<ChildResult>();
            foreach (var item in doc.RootElement.EnumerateArray())
            {
                if (item.ValueKind != JsonValueKind.Object || Str(item, "run_id") is not { } id)
                    throw Failed("await_all_children", $"a result without a run_id: {item.GetRawText()}");
                list.Add(new ChildResult(id, Str(item, "result") ?? "", Str(item, "error")));
            }
            return list;
        }

        /// <summary>
        /// <c>await_any_child</c>: the winner's document. A document with an <c>error</c> and NO <c>run_id</c> is not a winner (a
        /// malformed <c>ok</c>; the host's refusal is <c>err(failed)</c> and never reaches here), while a WINNER that failed carries both.
        /// </summary>
        internal static ChildResult ParseAny(string json)
        {
            using var doc = Parse("await_any_child", json);
            var obj = Object("await_any_child", json, doc);
            var id = Str(obj, "run_id");
            if (id is null && Str(obj, "error") is { Length: > 0 } hostError)
                throw Failed("await_any_child", hostError);
            return new ChildResult(id ?? "", Str(obj, "result") ?? "", Str(obj, "error"));
        }

        /// <summary>
        /// <c>poll_child</c>: no answer, or a document whose status is <c>running</c>, is "not finished" (the host reports a running
        /// child as a status document, so "not finished" is read from the payload, not inferred from emptiness). A finished child's
        /// document is <c>{"status","result","error"}</c> with no run_id, so the id comes from the caller, and an empty error is none.
        /// </summary>
        internal static ChildResult? ParsePoll(string runId, string json)
        {
            if (json.Length == 0) return null;
            using var doc = Parse("poll_child", json);
            var obj = Object("poll_child", json, doc);
            if (Str(obj, "status") == "running") return null;
            var error = Str(obj, "error");
            return new ChildResult(runId, Str(obj, "result") ?? "", string.IsNullOrEmpty(error) ? null : error);
        }
    }
}
