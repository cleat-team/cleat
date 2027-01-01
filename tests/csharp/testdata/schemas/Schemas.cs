using System.Diagnostics.CodeAnalysis;
using System.Text;
using System.Text.Json;
using System.Text.Json.Nodes;
using System.Text.Json.Serialization;
using Cleat;

// An attribute System.Text.Json does not define (yet): the known-positive for "a System.Text.Json attribute the emitter does not know".
namespace System.Text.Json.Serialization
{
    [AttributeUsage(AttributeTargets.All)]
    public sealed class JsonFutureAttribute : Attribute { }
}

namespace Cleat.SchemaFixture
{
    public enum Status { Active, Inactive }
    public enum SomeEnum { A, B }

    public sealed class Address { public string City { get; set; } = ""; public string[]? Lines { get; set; } }

    public sealed class Person
    {
        public string Name { get; set; } = "";
        public int Age { get; set; }
        public List<string>? Tags { get; set; }
        public Address? Home { get; set; }
        public double? Score { get; set; }
        public Guid Id { get; set; }
        public Status State { get; set; }
        public Dictionary<string, int>? Map { get; set; }
        public JsonElement Raw { get; set; }
        public JsonNode? Node { get; set; }
        public object? Obj { get; set; }
        public bool Flag { get; set; }
        public DateTime When { get; set; }
    }

    public sealed class UrlNames { public int URLValue { get; set; } public int IOStream { get; set; } public int X { get; set; } public int _Under { get; set; } public int ÉCole { get; set; } public int A1B { get; set; } }
    public sealed class Renamed { [JsonPropertyName("full_name")] public string Name { get; set; } = ""; [JsonPropertyName("n")] public int Count { get; set; } }
    public sealed class Ignores
    {
        public string Keep { get; set; } = "";
        [JsonIgnore] public required string Skip { get; set; }
        [JsonIgnore(Condition = JsonIgnoreCondition.WhenWritingNull)] public string? Maybe { get; set; }
        [JsonExtensionData] public Dictionary<string, JsonElement>? Extra { get; set; }
    }
    public sealed class Req { public required string A { get; set; } [JsonRequired] public int B { get; set; } public string? C { get; set; } }
    public sealed class SetsReq { public required string A { get; set; } [JsonRequired] public int B { get; set; } [SetsRequiredMembers] public SetsReq() { A = ""; } }
    public sealed class GetOnly
    {
        public GetOnly() { }
        public GetOnly(string name, int extra) { Name = name; Extra = extra; }
        public string Name { get; } = "";
        public int Extra { get; }
        public string Real { get; set; } = "";
    }
    public sealed class PrivSet { public string A { get; private set; } = ""; public string B { get; internal set; } = ""; public string C { get; set; } = ""; }
    public struct SP { public SP(string name) { Name = name; V = 0; } public string Name { get; } public int V { get; set; } }
    public class BaseH { public string A { get; set; } = ""; public int B { get; set; } }
    public sealed class DerivedH : BaseH { public new int A { get; set; } public string D { get; set; } = ""; }
    public class Base2 { public int P { get; set; } }
    public sealed class Derived2 : Base2 { public string Q { get; set; } = ""; }
    // A constructor parameter whose type differs from the property it feeds: STJ reads the parameter's type, so the property's is not what is read.
    public sealed class CtorTypeMismatch { [JsonConstructor] public CtorTypeMismatch(string age) { Age = age.Length; } public int Age { get; } public string Other { get; set; } = ""; }
    // Members bound through a PARAMETERIZED constructor the decoder uses (cleat#5320 review): a positional record, a readonly record struct, a class whose only
    // public constructor binds get-only properties, and a [JsonConstructor] one beside a parameterless one. Each is typed only if the emitter models the binding.
    public sealed record Order(string Id, int Qty);
    public readonly record struct Pt(int X, string? Label);
    public sealed class CtorOnly { public CtorOnly(string name, int count) { Name = name; Count = count; } public string Name { get; } public int Count { get; } }
    public sealed class Marked
    {
        public Marked() { }
        [JsonConstructor] public Marked(string name, int extra) { Name = name; Extra = extra; }
        public string Name { get; } = "";
        public int Extra { get; }
        public string Free { get; set; } = "";
    }
    public sealed class FieldsDto { public int F; public readonly int RO; public string P { get; set; } = ""; }
    public struct StructRoot { public int A { get; set; } public string? B { get; set; } }
    public sealed class JeMember { public JsonElement? J { get; set; } public JsonNode? N { get; set; } }
    public sealed class Dropped
    {
        [JsonPropertyName("__cleat_entry__")] public int A { get; set; }
        [JsonPropertyName("__entry_point")] public int B { get; set; }
        [JsonPropertyName("a\u0000b")] public int C { get; set; }
        public int Keep { get; set; }
    }
    // STJ's source generator accepts a lone surrogate in a name when compiling, and the context then throws on first use (JsonEncodedText.Encode), so
    // this entry can never decode anything. The emitter must still leave the name out of the sidecar, which UTF-8 cannot hold.
    public sealed class DroppedSurrogate { [JsonPropertyName("lone\uD800")] public int D { get; set; } public int Keep { get; set; } }
    public sealed class Bcl { public Version? V { get; set; } public ReadOnlyMemory<byte> M { get; set; } public Memory<int> N { get; set; } public UInt128 U { get; set; } public int Ok { get; set; } }

    public sealed class IntConv : JsonConverter<int>
    {
        public override int Read(ref Utf8JsonReader r, Type t, JsonSerializerOptions o) => r.TokenType == JsonTokenType.String ? int.Parse(r.GetString()!) : r.GetInt32();
        public override void Write(Utf8JsonWriter w, int v, JsonSerializerOptions o) => w.WriteNumberValue(v);
    }
    public sealed class ConvTypeConv : JsonConverter<ConvType>
    {
        public override ConvType Read(ref Utf8JsonReader r, Type t, JsonSerializerOptions o) { r.Skip(); return new ConvType(); }
        public override void Write(Utf8JsonWriter w, ConvType v, JsonSerializerOptions o) => w.WriteStringValue("x");
    }
    public sealed class WMember { [JsonConverter(typeof(IntConv))] public int X { get; set; } public int Y { get; set; } }
    [JsonConverter(typeof(ConvTypeConv))] public sealed class ConvType { public int A { get; set; } }
    [JsonPolymorphic(TypeDiscriminatorPropertyName = "$t")] [JsonDerivedType(typeof(PDerived), "d")] public class PBase { public int A { get; set; } }
    public sealed class PDerived : PBase { public int B { get; set; } }
    [JsonFuture] public sealed class FutureDto { public int A { get; set; } }
    public sealed class MyList : List<int> { }
    public sealed class Undeclared { public int A { get; set; } }
    public sealed class Ordered { [JsonPropertyOrder(2)] public int A { get; set; } [JsonPropertyOrder(1)] public string B { get; set; } = ""; }
    public sealed class Tree { public string Name { get; set; } = ""; public Tree? Next { get; set; } public List<Tree>? Kids { get; set; } }
    public sealed class DupName { [JsonPropertyName("x")] public int A { get; set; } public int x { get; set; } }
    [JsonNumberHandling(JsonNumberHandling.AllowReadingFromString)] public sealed class NH { public int A { get; set; } }
    public sealed class Nums { public List<int>? Xs { get; set; } public int[]? Arr { get; set; } public int? N { get; set; } public List<SomeEnum>? Es { get; set; } public int Plain { get; set; } }
    public sealed class EnumDto { public Status S { get; set; } public List<Status>? L { get; set; } }

    // ---- the contexts: one per set of options the emitter reads --------------------------------------------------

    [JsonSerializable(typeof(Person))] [JsonSerializable(typeof(UrlNames))] [JsonSerializable(typeof(Order))] [JsonSerializable(typeof(CtorOnly))]
    [JsonSourceGenerationOptions(PropertyNamingPolicy = JsonKnownNamingPolicy.CamelCase)]
    public partial class Camel : JsonSerializerContext { }

    [JsonSerializable(typeof(Person))] [JsonSerializable(typeof(Renamed))] [JsonSerializable(typeof(Ignores))] [JsonSerializable(typeof(Req))]
    [JsonSerializable(typeof(SetsReq))] [JsonSerializable(typeof(GetOnly))] [JsonSerializable(typeof(PrivSet))] [JsonSerializable(typeof(SP))]
    [JsonSerializable(typeof(DerivedH))] [JsonSerializable(typeof(Derived2))] [JsonSerializable(typeof(StructRoot))] [JsonSerializable(typeof(StructRoot?))]
    [JsonSerializable(typeof(JeMember))] [JsonSerializable(typeof(Bcl))] [JsonSerializable(typeof(WMember))]
    [JsonSerializable(typeof(ConvType))] [JsonSerializable(typeof(PBase))] [JsonSerializable(typeof(FutureDto))] [JsonSerializable(typeof(MyList))]
    [JsonSerializable(typeof(byte[]))] [JsonSerializable(typeof(Ordered))] [JsonSerializable(typeof(Tree))] 
    [JsonSerializable(typeof(NH))] [JsonSerializable(typeof(D0))] [JsonSerializable(typeof(W0))] [JsonSerializable(typeof(List<Person>))]
    [JsonSerializable(typeof(Dictionary<string, int>))]
    [JsonSerializable(typeof(Order))] [JsonSerializable(typeof(Pt))] [JsonSerializable(typeof(CtorOnly))] [JsonSerializable(typeof(Marked))]
    public partial class Plain : JsonSerializerContext { }

    // Each of these makes its context fail at its first use, so each has a context of its own and costs the others nothing.
    [JsonSerializable(typeof(Dropped))] public partial class DroppedCtx : JsonSerializerContext { }
    [JsonSerializable(typeof(DroppedSurrogate))] public partial class SurrogateCtx : JsonSerializerContext { }
    [JsonSerializable(typeof(CtorTypeMismatch))] public partial class CtorCtx : JsonSerializerContext { }
    [JsonSerializable(typeof(DupName))] public partial class DupCtx : JsonSerializerContext { }

    [JsonSerializable(typeof(FieldsDto))] [JsonSourceGenerationOptions(IncludeFields = true)]
    public partial class Fields : JsonSerializerContext { }

    [JsonSerializable(typeof(Person))] [JsonSourceGenerationOptions(PropertyNamingPolicy = JsonKnownNamingPolicy.SnakeCaseLower)]
    public partial class Snake : JsonSerializerContext { }

    [JsonSerializable(typeof(Person))] [JsonSourceGenerationOptions(PropertyNameCaseInsensitive = true)]
    public partial class Insensitive : JsonSerializerContext { }

    [JsonSerializable(typeof(Person))] [JsonSerializable(typeof(Nums))] [JsonSourceGenerationOptions(JsonSerializerDefaults.Web)]
    public partial class Web : JsonSerializerContext { }

    [JsonSerializable(typeof(Nums))] [JsonSourceGenerationOptions(NumberHandling = JsonNumberHandling.AllowReadingFromString)]
    public partial class NumStr : JsonSerializerContext { }

    [JsonSerializable(typeof(EnumDto))] [JsonSourceGenerationOptions(UseStringEnumConverter = true)]
    public partial class StrEnum : JsonSerializerContext { }

    [JsonSerializable(typeof(Person))] [JsonSourceGenerationOptions(Converters = new[] { typeof(IntConv) })]
    public partial class Conv : JsonSerializerContext { }

    [JsonSerializable(typeof(Person))] [JsonSourceGenerationOptions(UnmappedMemberHandling = JsonUnmappedMemberHandling.Disallow)]
    public partial class Disallow : JsonSerializerContext { }

    [JsonSerializable(typeof(Person))] [JsonSourceGenerationOptions(AllowTrailingCommas = true, ReadCommentHandling = JsonCommentHandling.Skip, MaxDepth = 200)]
    public partial class Lenient : JsonSerializerContext { }

    // ---- the entries: every one returns "ok" and calls no host function --------------------------------------------

    public static class Entries
    {
        // Scalars and the any-JSON roots.
        [CleatEntry("none")] public static string None(HostCalls h) => "ok";
        [CleatEntry("element")] public static string Element(HostCalls h, JsonElement v) => "ok";
        [CleatEntry("node")] public static string Node(HostCalls h, JsonNode? v) => "ok";
        [CleatEntry("string_rule")] public static string Str(HostCalls h, string v) => "ok";
        [CleatEntry("scalar_bool")] public static string Bool(HostCalls h, bool v) => "ok";
        [CleatEntry("scalar_int")] public static string Int(HostCalls h, int v) => "ok";
        [CleatEntry("scalar_long")] public static string Long(HostCalls h, long v) => "ok";
        [CleatEntry("scalar_double")] public static string Double(HostCalls h, double v) => "ok";

        // The same four read the way a scalar entry is read (GetX() on the input), from a field of an object: scalar roots cannot start
        // a workflow with several entries, because the engine adds a key to an object input, so the decoder is exercised on an object.
        [CleatEntry("probe_bool")] public static string ProbeBool(HostCalls h, JsonElement v) { v.GetProperty("v").GetBoolean(); return "ok"; }
        [CleatEntry("probe_int")] public static string ProbeInt(HostCalls h, JsonElement v) { v.GetProperty("v").GetInt32(); return "ok"; }
        [CleatEntry("probe_long")] public static string ProbeLong(HostCalls h, JsonElement v) { v.GetProperty("v").GetInt64(); return "ok"; }
        [CleatEntry("probe_double")] public static string ProbeDouble(HostCalls h, JsonElement v) { v.GetProperty("v").GetDouble(); return "ok"; }

        [CleatEntry("dto_camel", JsonContext = typeof(Camel))] public static string DtoCamel(HostCalls h, Person v) => "ok";
        [CleatEntry("camel_names", JsonContext = typeof(Camel))] public static string CamelNames(HostCalls h, UrlNames v) => "ok";
        [CleatEntry("dto_plain", JsonContext = typeof(Plain))] public static string DtoPlain(HostCalls h, Person v) => "ok";
        [CleatEntry("dto_property_name", JsonContext = typeof(Plain))] public static string DtoPropertyName(HostCalls h, Renamed v) => "ok";
        [CleatEntry("dto_ignore", JsonContext = typeof(Plain))] public static string DtoIgnore(HostCalls h, Ignores v) => "ok";
        [CleatEntry("dto_required", JsonContext = typeof(Plain))] public static string DtoRequired(HostCalls h, Req v) => "ok";
        [CleatEntry("dto_sets_required_members", JsonContext = typeof(Plain))] public static string DtoSetsRequired(HostCalls h, SetsReq v) => "ok";
        [CleatEntry("getonly_unused_ctor", JsonContext = typeof(Plain))] public static string GetOnlyUnusedCtor(HostCalls h, GetOnly v) => "ok";
        [CleatEntry("ctor_record", JsonContext = typeof(Plain))] public static string CtorRecord(HostCalls h, Order v) => "ok";
        [CleatEntry("ctor_record_struct", JsonContext = typeof(Plain))] public static string CtorRecordStruct(HostCalls h, Pt v) => "ok";
        [CleatEntry("ctor_only_class", JsonContext = typeof(Plain))] public static string CtorOnlyClass(HostCalls h, CtorOnly v) => "ok";
        [CleatEntry("ctor_json_constructor", JsonContext = typeof(Plain))] public static string CtorJsonConstructor(HostCalls h, Marked v) => "ok";
        [CleatEntry("ctor_record_camel", JsonContext = typeof(Camel))] public static string CtorRecordCamel(HostCalls h, Order v) => "ok";
        [CleatEntry("ctor_only_class_camel", JsonContext = typeof(Camel))] public static string CtorOnlyClassCamel(HostCalls h, CtorOnly v) => "ok";
        [CleatEntry("private_setter", JsonContext = typeof(Plain))] public static string PrivateSetter(HostCalls h, PrivSet v) => "ok";
        [CleatEntry("struct_param_ctor", JsonContext = typeof(Plain))] public static string StructParamCtor(HostCalls h, SP v) => "ok";
        [CleatEntry("new_hiding", JsonContext = typeof(Plain))] public static string NewHiding(HostCalls h, DerivedH v) => "ok";
        [CleatEntry("inheritance", JsonContext = typeof(Plain))] public static string Inheritance(HostCalls h, Derived2 v) => "ok";
        [CleatEntry("fields", JsonContext = typeof(Fields))] public static string FieldsEntry(HostCalls h, FieldsDto v) => "ok";
        [CleatEntry("struct_root", JsonContext = typeof(Plain))] public static string StructRootEntry(HostCalls h, StructRoot v) => "ok";
        [CleatEntry("nullable_struct_root", JsonContext = typeof(Plain))] public static string NullableStructRoot(HostCalls h, StructRoot? v) => "ok";
        [CleatEntry("jsonelement_member", JsonContext = typeof(Plain))] public static string JsonElementMember(HostCalls h, JeMember v) => "ok";
        [CleatEntry("dropped_names", JsonContext = typeof(DroppedCtx))] public static string DroppedNames(HostCalls h, Dropped v) => "ok";
        [CleatEntry("bcl", JsonContext = typeof(Plain))] public static string BclEntry(HostCalls h, Bcl v) => "ok";
        [CleatEntry("property_order", JsonContext = typeof(Plain))] public static string PropertyOrder(HostCalls h, Ordered v) => "ok";
        [CleatEntry("recursive", JsonContext = typeof(Plain))] public static string Recursive(HostCalls h, Tree v) => "ok";
        [CleatEntry("list_root", JsonContext = typeof(Plain))] public static string ListRoot(HostCalls h, List<Person> v) => "ok";
        [CleatEntry("dict_root", JsonContext = typeof(Plain))] public static string DictRoot(HostCalls h, Dictionary<string, int> v) => "ok";
        [CleatEntry("deep_chain", JsonContext = typeof(Plain))] public static string DeepChain(HostCalls h, D0 v) => "ok";
        [CleatEntry("wide_dag", JsonContext = typeof(Plain))] public static string WideDag(HostCalls h, W0 v) => "ok";

        // Widened.
        [CleatEntry("w_member_converter", JsonContext = typeof(Plain))] public static string WMemberConverter(HostCalls h, WMember v) => "ok";
        [CleatEntry("w_type_converter", JsonContext = typeof(Plain))] public static string WTypeConverter(HostCalls h, ConvType v) => "ok";
        [CleatEntry("w_polymorphic", JsonContext = typeof(Plain))] public static string WPolymorphic(HostCalls h, PBase v) => "ok";
        [CleatEntry("w_future", JsonContext = typeof(Plain))] public static string WFuture(HostCalls h, FutureDto v) => "ok";
        [CleatEntry("w_custom_enumerable", JsonContext = typeof(Plain))] public static string WCustomEnumerable(HostCalls h, MyList v) => "ok";
        [CleatEntry("w_bytes", JsonContext = typeof(Plain))] public static string WBytes(HostCalls h, byte[] v) => "ok";
        [CleatEntry("w_undeclared", JsonContext = typeof(Plain))] public static string WUndeclared(HostCalls h, Undeclared v) => "ok";
        [CleatEntry("w_conv_context", JsonContext = typeof(Conv))] public static string WConvContext(HostCalls h, Person v) => "ok";

        // Object-only.
        [CleatEntry("o_snake", JsonContext = typeof(Snake))] public static string OSnake(HostCalls h, Person v) => "ok";
        [CleatEntry("o_insensitive", JsonContext = typeof(Insensitive))] public static string OInsensitive(HostCalls h, Person v) => "ok";
        [CleatEntry("o_web", JsonContext = typeof(Web))] public static string OWeb(HostCalls h, Person v) => "ok";
        [CleatEntry("dropped_surrogate", JsonContext = typeof(SurrogateCtx))] public static string DroppedSurrogateEntry(HostCalls h, DroppedSurrogate v) => "ok";
        [CleatEntry("o_ctor_type_mismatch", JsonContext = typeof(CtorCtx))] public static string OCtorTypeMismatch(HostCalls h, CtorTypeMismatch v) => "ok";
        [CleatEntry("o_dup_name", JsonContext = typeof(DupCtx))] public static string ODupName(HostCalls h, DupName v) => "ok";
        [CleatEntry("o_type_number_handling", JsonContext = typeof(Plain))] public static string OTypeNumberHandling(HostCalls h, NH v) => "ok";

        // Number handling.
        [CleatEntry("numstr", JsonContext = typeof(NumStr))] public static string NumStrEntry(HostCalls h, Nums v) => "ok";
        [CleatEntry("web_nums", JsonContext = typeof(Web))] public static string WebNums(HostCalls h, Nums v) => "ok";
        [CleatEntry("str_enum", JsonContext = typeof(StrEnum))] public static string StrEnumEntry(HostCalls h, EnumDto v) => "ok";

        // Options the emitter treats as inert, and one that refuses what STJ accepts.
        [CleatEntry("lenient", JsonContext = typeof(Lenient))] public static string LenientEntry(HostCalls h, Person v) => "ok";
        [CleatEntry("disallow", JsonContext = typeof(Disallow))] public static string DisallowEntry(HostCalls h, Person v) => "ok";

        /// <summary>
        /// The decoder, through the REAL dispatch. Input <c>{"cases":[{"args":"&lt;the document the guest is handed&gt;"}]}</c>; each
        /// case is run by the generated <c>Run</c> (EntryHost.SplitInput, the table, the generated Read), nested in this entry, and the
        /// answer is <c>ok</c> or the outcome's text (an exception's type and message). Nothing here mirrors the generated code.
        /// </summary>
        [CleatEntry("probe_decode")]
        public static JsonNode ProbeDecode(HostCalls h, JsonElement input)
        {
            var results = new JsonArray();
            foreach (var c in input.GetProperty("cases").EnumerateArray())
            {
                var o = global::CleatWorkflowWorld.CleatWorkflowWorldExportsImpl.Run(c.GetProperty("args").GetString()!);
                results.Add(JsonValue.Create(o.Tag switch
                {
                    global::CleatWorkflowWorld.ICleatWorkflowWorldImports.RunOutcome.Tags.Completed => "ok",
                    global::CleatWorkflowWorld.ICleatWorkflowWorldImports.RunOutcome.Tags.Failed => o.AsFailed,
                    _ => "suspended",
                }));
            }
            return results;
        }

        /// <summary>STJ's own camelCase of each name in <c>{"names":[...]}</c>: the second derivation of the emitter's port of it.</summary>
        [CleatEntry("probe_camel")]
        public static JsonNode ProbeCamel(HostCalls h, JsonElement input)
        {
            var results = new JsonArray();
            foreach (var n in input.GetProperty("names").EnumerateArray())
                results.Add(JsonValue.Create(JsonNamingPolicy.CamelCase.ConvertName(n.GetString()!)));
            return results;
        }
    }
}
