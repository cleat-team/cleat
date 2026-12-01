using System.Reflection;
using System.Text.Json;
using System.Text.Json.Nodes;
using System.Text.Json.Serialization;
using Microsoft.CodeAnalysis;
using Microsoft.CodeAnalysis.CSharp;
using Xunit;

namespace Cleat.Tests;

public sealed record Claim(bool Claimed);

[JsonSerializable(typeof(Claim))]
internal sealed partial class ClaimJson : JsonSerializerContext { }

/// <summary>cleat#4615: an update handler's result is a JSON document by construction.</summary>
public class JsonResultTests
{
    // ---- Of encodes a value once ---------------------------------------------------------------------------------------------------

    [Fact]
    public void OfEncodesAStringOnceAndNeverAsText()
    {
        Assert.Equal("\"done\"", JsonResult.Of("done").Document);
        Assert.Equal("\"echo:hello\"", JsonResult.Of("echo:hello").Document);
        // Text that looks like JSON is still a string here, not a second document.
        Assert.Equal("\"{\\\"a\\\":1}\"", JsonResult.Of("{\"a\":1}").Document);
        Assert.Equal("null", JsonResult.Of((string?)null).Document);
    }

    [Fact]
    public void OfGivesTheSameTextAsTheEncoderTheFixturesUsedForAnAsciiString()
    {
        // The conformance handlers used JsonValue.Create(s)!.ToJsonString(); the Go tests pin "echo:hello", so the move must not change it.
        Assert.Equal(JsonValue.Create("echo:hello")!.ToJsonString(), JsonResult.Of("echo:hello").Document);
    }

    [Fact]
    public void OfEncodesNodesAndTheValuesThatConvertToNodes()
    {
        Assert.Equal("{\"approved\":true}", JsonResult.Of(new JsonObject { ["approved"] = true }).Document);
        Assert.Equal("[1,2]", JsonResult.Of(new JsonArray(1, 2)).Document);
        Assert.Equal("true", JsonResult.Of(true).Document);   // bool converts to JsonNode implicitly
        Assert.Equal("42", JsonResult.Of(42).Document);
        Assert.Equal("1.5", JsonResult.Of(1.5).Document);
        // A null NODE is the document null; it is not "no result".
        Assert.Equal("null", JsonResult.Of((JsonNode?)null).Document);
    }

    [Fact]
    public void OfEncodesATypedValueThroughAContextAndRefusesAnUndeclaredType()
    {
        Assert.Equal("{\"Claimed\":true}", JsonResult.Of(new Claim(true), ClaimJson.Default).Document);
        var e = Assert.Throws<InvalidOperationException>(() => JsonResult.Of(new Uri("http://x"), ClaimJson.Default));
        Assert.Contains("Uri", e.Message);
        Assert.Throws<ArgumentNullException>(() => JsonResult.Of(new Claim(true), null!));
    }

    [Theory]
    [InlineData(double.NaN)]
    [InlineData(double.PositiveInfinity)]
    [InlineData(double.NegativeInfinity)]
    public void OfRefusesWhatJsonCannotSay(double bad)
    {
        var e = Assert.Throws<ArgumentException>(() => JsonResult.Of(bad));
        Assert.Contains("not encodable as JSON", e.Message);
    }

    [Fact]
    public void OfWritesALoneSurrogateAsAnEscapedReplacementCharacterAsTheSdksEncoderDoes()
    {
        // MEASURED, not assumed (cleat#4615): the SDK's encoder does not refuse a lone surrogate, it writes the escape \uFFFD. The document is valid
        // and ASCII, so the lowering cannot alter it, but it is not the string the author passed. (A real U+FFFD character is written as itself, not as the
        // escape, so the two documents differ; that is an observation about the encoder, not a guarantee this type makes.) Only Raw, which takes text that
        // nothing has re-encoded, refuses. This test pins the behaviour so a change is a decision.
        Assert.Equal("\"a\\uFFFDb\"", JsonResult.Of("a\ud800b").Document);
        Assert.Equal("\"\\uFFFD\"", JsonResult.Of("\udc00").Document);
        Assert.NotEqual(JsonResult.Of("\ud800").Document, JsonResult.Of("\ufffd").Document);   // the escape, versus the character itself
        Assert.True(JsonResult.Of("\ud800").Document.All(c => c < 128), "the document must be ASCII, so the lowering cannot change it");
        // A valid pair is kept as the character it spells.
        Assert.Equal(new System.Text.Rune(0x1F600).ToString(), JsonDocument.Parse(JsonResult.Of("\ud83d\ude00").Document).RootElement.GetString());
    }

    // ---- Raw checks and never encodes again ----------------------------------------------------------------------------------------

    [Theory]
    [InlineData("{\"approved\":true}")]
    [InlineData("\"done\"")]
    [InlineData("42")]
    [InlineData("null")]
    [InlineData("[1,2]")]
    [InlineData(" {\"a\" : 1} ")]
    [InlineData("{\"a\":1,\"a\":2}")]      // duplicate keys: the host accepts them
    [InlineData("1e999")]                    // a number the host accepts
    [InlineData("123456789012345678901234567890123456789")]
    [InlineData("\"\\ud800\"")]              // an ESCAPED lone surrogate is ASCII, the host accepts it, and nothing is lowered wrongly
    public void RawPassesADocumentThroughUnchanged(string ok) => Assert.Equal(ok, JsonResult.Raw(ok).Document);

    [Theory]
    [InlineData("done")]
    [InlineData("")]
    [InlineData("   ")]
    [InlineData("{\"a\":")]
    [InlineData("{'a':1}")]
    [InlineData("01")]
    [InlineData("+1")]
    [InlineData(".5")]
    [InlineData("1.")]
    [InlineData("NaN")]
    [InlineData("Infinity")]
    [InlineData("-Infinity")]
    [InlineData("{} x")]                      // trailing text
    [InlineData("1 2")]
    [InlineData("[1,]")]                      // trailing comma
    [InlineData("{\"a\":1,}")]
    [InlineData("/*x*/1")]                    // comments
    [InlineData("1 // x\n")]
    [InlineData("\"a\tb\"")]                  // a raw control character in a string
    [InlineData("\"\\x\"")]                   // a bad escape
    [InlineData("\u00a07")]                   // a no-break space is not JSON whitespace
    public void RawRefusesTextThatIsNotADocument(string bad)
    {
        var e = Assert.Throws<ArgumentException>(() => JsonResult.Raw(bad));
        Assert.Contains("not a JSON document", e.Message);
        Assert.Contains("JsonResult.Of(value)", e.Message);   // says what to use instead
    }

    [Fact]
    public void RawRefusesALoneSurrogateWithTheSameException()
    {
        // JsonDocument.Parse(string) throws ArgumentException, not JsonException, for this input (measured); Raw must not let that escape as another type's message.
        foreach (var bad in new[] { "\"\ud800\"", "\"\udc00\"", "\ud800" })
        {
            var e = Assert.Throws<ArgumentException>(() => JsonResult.Raw(bad));
            Assert.Contains("not a JSON document", e.Message);
            Assert.DoesNotContain("\ud800", e.Message);   // the message quotes the text with every surrogate escaped
        }
        Assert.Equal("\"\ud83d\ude00\"", JsonResult.Raw("\"\ud83d\ude00\"").Document);   // a valid pair is fine
    }

    [Fact]
    public void RawRefusesNullAndNamesWhatToUseForNoResult()
    {
        Assert.Throws<ArgumentNullException>(() => JsonResult.Raw(null!));
        Assert.Throws<ArgumentException>(() => JsonResult.Raw(""));
        Assert.Equal("", JsonResult.None.Document);
    }

    [Fact]
    public void OfAndRawAreDifferentOnPurposeForTheSameText()
    {
        Assert.NotEqual(JsonResult.Raw("\"a\"").Document, JsonResult.Of("\"a\"").Document);
        Assert.Throws<ArgumentException>(() => JsonResult.Raw("done"));
        Assert.Equal("\"done\"", JsonResult.Of("done").Document);
    }

    [Fact]
    public void TheMessageQuotesBoundedTextAndNeverThrows()
    {
        var e = Assert.Throws<ArgumentException>(() => JsonResult.Raw(new string('x', 5000)));
        Assert.True(e.Message.Length < 1000, "the quoted text is bounded");
        Assert.Contains("...", e.Message);
    }

    // ---- the depth limit mirrors the host's -----------------------------------------------------------------------------------------

    private static string Nested(int n) => new string('[', n) + new string(']', n);

    [Theory]
    [InlineData(63)]
    [InlineData(64)]
    [InlineData(65)]
    [InlineData(100)]
    [InlineData(1000)]
    [InlineData(10000)]
    public void RawAcceptsNestingUpToTheHostsLimit(int depth) => Assert.Equal(Nested(depth), JsonResult.Raw(Nested(depth)).Document);

    [Fact]
    public void RawRefusesNestingPastTheHostsLimit() => Assert.Throws<ArgumentException>(() => JsonResult.Raw(Nested(10001)));

    [Theory]
    [InlineData(65)]
    [InlineData(10000)]
    public void TheDefaultDepthWouldRefuseWhatTheHostAcceptsWhichIsWhyRawRaisesIt(int depth)
    {
        // The known-positive for the test above: the SAME input, parsed with System.Text.Json's default options (MaxDepth 64), is refused. If Raw ever
        // went back to the default, the 65 and 10000 cases above would fail and this one would still pass, which is how the difference is seen.
        Assert.ThrowsAny<JsonException>(() => JsonDocument.Parse(Nested(depth)));
        Assert.Equal(Nested(depth), JsonResult.Raw(Nested(depth)).Document);
    }

    // ---- the compile-time half -----------------------------------------------------------------------------------------------------

    private static IReadOnlyList<Diagnostic> Errors(string snippet)
    {
        var refs = ((string)AppContext.GetData("TRUSTED_PLATFORM_ASSEMBLIES")!).Split(Path.PathSeparator)
            .Select(p => (MetadataReference)MetadataReference.CreateFromFile(p)).ToList();
        refs.Add(MetadataReference.CreateFromFile(typeof(JsonResult).Assembly.Location));
        var tree = CSharpSyntaxTree.ParseText("using System; using System.Text.Json.Nodes; using Cleat; public static class P { public static void M() { " + snippet + " } }");
        var comp = CSharpCompilation.Create("probe", new[] { tree }, refs,
            new CSharpCompilationOptions(OutputKind.DynamicallyLinkedLibrary, nullableContextOptions: NullableContextOptions.Enable));
        return comp.GetDiagnostics().Where(d => d.Severity == DiagnosticSeverity.Error).ToList();
    }

    [Fact]
    public void ABareStringHandlerDoesNotCompileButTheHonestOnesDo()
    {
        // The control first: the same shape with a JsonResult compiles, so the refusal below is about the line and not about the harness.
        Assert.Empty(Errors("Func<string, JsonResult?> f = p => JsonResult.Of(p);"));
        Assert.Empty(Errors("Func<string, JsonResult?> f = p => JsonResult.Raw(p);"));
        Assert.Empty(Errors("Func<string, JsonResult?> f = p => JsonResult.None;"));
        Assert.Empty(Errors("Func<string, JsonResult?> f = p => null;"));

        var bare = Errors("Func<string, JsonResult?> f = p => \"done\";");
        Assert.Contains(bare, d => d.Id == "CS0029" || d.Id == "CS1662");
        // JSON text as a plain string is the same mistake and is refused the same way.
        Assert.NotEmpty(Errors("Func<string, JsonResult?> f = p => \"{\\\"ok\\\":true}\";"));
        // And a method group returning string, the other way to hand text in.
        Assert.NotEmpty(Errors("static string G(string p) => \"done\"; Func<string, JsonResult?> f = G;"));
    }

    [Fact]
    public void JsonNodeWouldHaveAcceptedBareTextAsADifferentDocumentWhichIsWhyItIsNotTheResultType()
    {
        // The contrast, measured: JsonNode has an implicit conversion from string, so the same lambda compiles against it and answers the JSON string "done".
        Assert.Empty(Errors("Func<string, JsonNode> f = p => \"done\";"));
    }

    [Fact]
    public void ThereIsNoPublicConstructorOrFactoryThatTakesUncheckedText()
    {
        // The public static methods returning JsonResult are exactly the overloads of Of and Raw, and the constructor is not public.
        var names = typeof(JsonResult).GetMethods(BindingFlags.Public | BindingFlags.Static | BindingFlags.DeclaredOnly)
            .Where(m => m.ReturnType == typeof(JsonResult)).Select(m => m.Name).Distinct().OrderBy(n => n).ToArray();
        Assert.Equal(new[] { "Of", "Raw" }, names);
        Assert.Empty(typeof(JsonResult).GetConstructors());
        Assert.Empty(typeof(JsonResult).GetMethods(BindingFlags.Public | BindingFlags.Static).Where(m => m.Name.StartsWith("op_")));   // no implicit conversion in
    }
}
