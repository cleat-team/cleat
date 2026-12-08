using System;
using System.Text;
using System.Text.Json;
using System.Text.Json.Nodes;
using System.Text.Json.Serialization;
using Cleat.Runtime;

namespace Cleat;

/// <summary>
/// What an update handler returns: a JSON document, or nothing (cleat#4615).
/// </summary>
/// <remarks>
/// <para>
/// The host fails an update whose result is not a JSON document (cleat#4611), so this type makes that failure a compile error instead of
/// a message the author reads at run time. It is a class with a private constructor and NO implicit conversion from <see cref="string"/>,
/// on purpose: <c>p =&gt; "done"</c> does not compile against a handler of <c>Func&lt;string, JsonResult?&gt;</c> (CS0029, measured in the
/// repo's pinned container). It is not <see cref="JsonNode"/>, which HAS an implicit conversion from <see cref="string"/>: against a
/// <c>Func&lt;string, JsonNode&gt;</c> the same lambda compiles and answers the JSON string <c>"done"</c>, a different document from the one
/// the author wrote.
/// </para>
/// <para>
/// The honest spellings: <c>JsonResult.Of("done")</c> (the document <c>"done"</c>), <c>JsonResult.Of(node)</c> for a <see cref="JsonNode"/>,
/// <c>JsonResult.Of(value, context)</c> for a typed value through your <see cref="JsonSerializerContext"/>, <c>JsonResult.Raw(text)</c> for JSON
/// text you already have (checked, and never encoded a second time), and <see cref="None"/> or <see langword="null"/> for no result.
/// <c>Of("done")</c> and <c>Raw("done")</c> are different on purpose: the first is the JSON string <c>"done"</c>, the second throws, because
/// <c>done</c> is not JSON.
/// </para>
/// <para>
/// There is no <c>Of(object)</c>: NativeAOT has no reflection-based JSON, which is why <c>PluginCall&lt;TRequest, TResponse&gt;</c> takes a context too.
/// </para>
/// </remarks>
public sealed class JsonResult
{
    /// <summary>No result: the caller's promise resolves with <c>null</c>. A handler that returns <see langword="null"/> means the same.</summary>
    public static readonly JsonResult None = new("");

    // THE DEPTH LIMIT IS THE HOST'S, NOT System.Text.Json's. The host refuses a result with Go's json.Valid (engine/updater.go), which accepts nesting up
    // to 10,000 levels and refuses the 10,001st (measured, cleat#4615). JsonDocument's default MaxDepth is 64, so with the default this type would
    // refuse documents the host accepts. Raising it past 10,000 is the opposite error, and the dangerous one: this type would then accept a document
    // the host refuses, which is the failure it exists to move to the author's line. So 10,000 mirrors the host and must move only when the host's does.
    // (Parsing is not recursive; a document 10,000 levels deep parses without stack trouble: measured.)
    private static readonly JsonDocumentOptions HostDepth = new() { MaxDepth = 10_000 };

    private JsonResult(string document) { Document = document; }

    /// <summary>The document, or the empty string for no result. This is what the SDK hands the host.</summary>
    public string Document { get; }

    /// <inheritdoc/>
    public override string ToString() => Document;

    /// <summary>
    /// Encodes a string as the result, once: <c>Of("done")</c> is the document <c>"done"</c>, quotes included. The SDK's encoder writes a lone
    /// surrogate as the escape <c>\uFFFD</c> (measured, cleat#4615): the document is valid and ASCII, but it is not the string you passed. Only
    /// <see cref="Raw"/> refuses a lone surrogate, because only <see cref="Raw"/> hands text to the host that nothing has re-encoded.
    /// </summary>
    public static JsonResult Of(string? value) => Encoded(() => EntryJson.String(value));

    /// <summary>Encodes a <see cref="JsonNode"/> as the result, once. A <see langword="null"/> node is the document <c>null</c>, not "no result".</summary>
    /// <exception cref="ArgumentException">The node has no JSON form (a NaN or infinite number).</exception>
    public static JsonResult Of(JsonNode? value) => Encoded(() => EntryJson.Node(value));

    /// <summary>
    /// Encodes a typed value through <paramref name="context"/>, a <see cref="JsonSerializerContext"/> of yours that declares
    /// <c>[JsonSerializable(typeof(T))]</c>. Using a type the context does not declare is an <see cref="InvalidOperationException"/> that names the
    /// context and the type, before anything is encoded.
    /// </summary>
    /// <exception cref="ArgumentException">The value has no JSON form.</exception>
    public static JsonResult Of<T>(T value, JsonSerializerContext context)
    {
        ArgumentNullException.ThrowIfNull(context);
        EntryJson.Require<T>(context);
        return Encoded(() => EntryJson.Write(value, context));
    }

    /// <summary>
    /// Wraps text that is already a JSON document, after checking that it is one. The text is not encoded again: <c>Raw("\"a\"")</c> is the
    /// document <c>"a"</c>, where <c>Of("\"a\"")</c> is the document <c>"\"a\""</c>. The empty string is not a document: use <see cref="None"/>.
    /// </summary>
    /// <exception cref="ArgumentException">The text is not a JSON document by the host's rules (<see cref="Of(string?)"/> encodes a value).
    /// That includes a string holding a lone surrogate, which the host would otherwise receive as U+FFFD (measured, cleat#4615).</exception>
    public static JsonResult Raw(string json)
    {
        ArgumentNullException.ThrowIfNull(json);
        Check(json, out var why);
        if (why is not null)
        {
            throw new ArgumentException(
                $"cleat: JsonResult.Raw was given text that is not a JSON document ({why}): {Quote(json)} (use JsonResult.Of(value) to encode a value)", nameof(json));
        }
        return new JsonResult(json);
    }

    private static JsonResult Encoded(Func<string> encode)
    {
        string document;
        try { document = encode(); }
        catch (Exception e) when (e is ArgumentException or InvalidOperationException or NotSupportedException or JsonException)
        {
            throw new ArgumentException($"cleat: an update handler's result is not encodable as JSON: {e.Message}", e);
        }
        // The encoder's own output goes through the same check as text from a caller, so nothing it produces can be a document the host refuses.
        Check(document, out var why);
        return why is null
            ? new JsonResult(document)
            : throw new ArgumentException($"cleat: an update handler's result is not encodable as JSON ({why}): {Quote(document)}");
    }

    // JsonDocument.Parse(string) throws ArgumentException, NOT JsonException, for a string holding a lone surrogate, so both are caught.
    private static void Check(string text, out string? why)
    {
        try { using var _ = JsonDocument.Parse(text, HostDepth); why = null; }
        catch (JsonException e) { why = e.Message; }
        catch (ArgumentException e) { why = e.Message; }
    }

    // A quoted, bounded rendering for messages. It escapes control characters and EVERY surrogate as \uXXXX, so it can never throw on, or smuggle out, text that is not valid UTF-16.
    private static string Quote(string s)
    {
        const int Max = 200;
        var sb = new StringBuilder("\"");
        var n = 0;
        foreach (var c in s)
        {
            if (n++ == Max) { sb.Append("..."); break; }
            if (c == '"' || c == '\\') sb.Append('\\').Append(c);
            else if (c < 0x20 || (c >= 0xD800 && c <= 0xDFFF)) sb.Append("\\u").Append(((int)c).ToString("x4"));
            else sb.Append(c);
        }
        return sb.Append('"').ToString();
    }
}
