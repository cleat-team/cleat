using System;
using System.Collections.Generic;
using System.Linq;
using System.Text;
using System.Threading;
using Microsoft.CodeAnalysis;

namespace Cleat.Generator;

/// <summary>
/// The params schema of one entry point (cleat#5320): the strongest JSON Schema this build can PROVE from the entry's input
/// type and the System.Text.Json rules the decoder applies to it, and <c>{}</c> (accept anything) for every part it cannot
/// read exactly. The rule is the direction rule: a schema may be looser than the decoder, never stricter, because a schema
/// that refuses an input the decoder accepts turns a working start into a 400.
///
/// Only the keywords the worker's validator enforces are written (<c>type</c>, <c>properties</c>, <c>required</c>,
/// <c>items</c>; internal/jsonschema/validate.go). A <c>format</c>, an <c>enum</c> or a range would be ignored there, so a
/// <c>Guid</c> is <c>{"type":"string"}</c> and says nothing more.
///
/// The JSON is built by hand: this generator runs inside the compiler and references no System.Text.Json.
/// </summary>
internal static class EntrySchema
{
    /// <summary>The deploy refuses a stored document deeper than 100 (definition_upload_fields.go, maxStoredJSONDepth). A DTO descent
    /// costs 2 (properties + the member's own object), an items descent 1; past this cost a node is <c>{}</c>. Two wrapper levels and
    /// the root add 3, so the deepest cut member sits at 69.</summary>
    internal const int MaxCost = 64;
    /// <summary>Member and item schemas per entry before the rest is <c>{}</c>.</summary>
    internal const int MaxNodes = 2048;
    /// <summary>An entry's schema text longer than this uses its shallow form.</summary>
    internal const int MaxEntryBytes = 1 << 20;
    /// <summary>A names longer than this (UTF-8) is dropped: the deploy refuses a longer JSON key (mysqlMaxKeyBytes).</summary>
    internal const int MaxNameBytes = 65535;

    private const string Any = "{}";

    internal static (string Full, string Shallow) ForEntry(EntryGenerator.Kind input, ITypeSymbol? inputType, INamedTypeSymbol? ctx, CancellationToken ct)
    {
        try
        {
            return (Root(input, inputType, ctx, shallow: false, ct), Root(input, inputType, ctx, shallow: true, ct));
        }
        catch (Exception ex) when (ex is not OperationCanceledException)
        {
            return (Any, Any);
        }
    }

    private static string Root(EntryGenerator.Kind input, ITypeSymbol? type, INamedTypeSymbol? ctx, bool shallow, CancellationToken ct)
    {
        switch (input)
        {
            // None, a JsonElement, a JsonNode, and a string (the raw text of whatever JSON arrived) all read any JSON value.
            case EntryGenerator.Kind.Bool: return "{\"type\":\"boolean\"}";
            case EntryGenerator.Kind.Int:
            case EntryGenerator.Kind.Long: return "{\"type\":\"integer\"}";
            case EntryGenerator.Kind.Double: return "{\"type\":\"number\"}";
            case EntryGenerator.Kind.Typed: break;
            default: return Any;
        }
        if (type is null || ctx is null) return Any;
        // EntryJson.Read throws for a type the context does not declare, so the entry can never decode anything.
        if (!Declares(ctx, type)) return Any;
        var opts = Options.Read(ctx);
        if (opts is null) return Any;
        return new Walker(opts, shallow, ct).Run(type);
    }

    private static bool Declares(INamedTypeSymbol ctx, ITypeSymbol type)
    {
        var want = type.WithNullableAnnotation(NullableAnnotation.NotAnnotated);
        foreach (var a in ctx.GetAttributes())
        {
            if (a.AttributeClass?.ToDisplayString() != "System.Text.Json.Serialization.JsonSerializableAttribute") continue;
            if (a.ConstructorArguments.Length > 0 && a.ConstructorArguments[0].Value is ITypeSymbol t
                && SymbolEqualityComparer.Default.Equals(t.WithNullableAnnotation(NullableAnnotation.NotAnnotated), want))
                return true;
        }
        return false;
    }

    // ---- the context's [JsonSourceGenerationOptions] ------------------------------------------------------------

    private sealed class Options
    {
        /// <summary>Every DTO is object-only (names or case rules this build does not model).</summary>
        public bool ObjectOnly;
        public bool CamelCase;
        /// <summary>Every numeric and enum node is <c>{}</c> (strings may be read as numbers).</summary>
        public bool NumbersWide;
        public bool EnumsWide;
        public bool IncludeFields;

        /// <summary>Null when the options cannot be read exactly, and the whole root is then <c>{}</c>.</summary>
        public static Options? Read(INamedTypeSymbol ctx)
        {
            var o = new Options();
            foreach (var a in ctx.GetAttributes())
            {
                if (a.AttributeClass?.ToDisplayString() != "System.Text.Json.Serialization.JsonSourceGenerationOptionsAttribute") continue;
                foreach (var c in a.ConstructorArguments)
                {
                    // JsonSerializerDefaults: General 0 and Strict 2 add nothing the decoder can accept more of; Web is
                    // camelCase, case-insensitive and reads numbers from strings.
                    var d = EnumName(c);
                    if (d == "General" || d == "Strict") continue;
                    if (d == "Web") { o.ObjectOnly = true; o.NumbersWide = true; o.EnumsWide = true; continue; }
                    return null;
                }
                foreach (var n in a.NamedArguments)
                {
                    var v = n.Value;
                    switch (n.Key)
                    {
                        case "PropertyNamingPolicy":
                            var p = EnumName(v);
                            if (p == "CamelCase") o.CamelCase = true;
                            else if (p != "Unspecified") o.ObjectOnly = true;
                            break;
                        case "PropertyNameCaseInsensitive":
                            if (v.Value is true) o.ObjectOnly = true;
                            break;
                        case "NumberHandling":
                            if (EnumName(v) != "Strict") { o.NumbersWide = true; o.EnumsWide = true; }
                            break;
                        case "IncludeFields":
                            if (v.Value is true) o.IncludeFields = true;
                            break;
                        case "UseStringEnumConverter":
                            if (v.Value is true) o.EnumsWide = true;
                            break;
                        case "Converters":
                            if (!v.IsNull && v.Values.Length > 0) return null;
                            break;
                        // Never read from this text (SplitInput parses with the defaults), or writing-only, or only stricter.
                        case "AllowTrailingCommas": case "ReadCommentHandling": case "MaxDepth":
                        case "DefaultBufferSize": case "WriteIndented": case "IndentCharacter": case "IndentSize": case "NewLine":
                        case "DefaultIgnoreCondition": case "IgnoreReadOnlyFields": case "IgnoreReadOnlyProperties":
                        case "GenerationMode": case "UnmappedMemberHandling": case "DictionaryKeyPolicy":
                        case "RespectNullableAnnotations": case "RespectRequiredConstructorParameters":
                        case "PreferredObjectCreationHandling": case "AllowOutOfOrderMetadataProperties":
                        case "AllowDuplicateProperties": case "Encoder":
                            break;
                        default:
                            return null;   // ReferenceHandler, UnknownTypeHandling and anything newer: not modelled
                    }
                }
            }
            return o;
        }

        private static string EnumName(TypedConstant c)
        {
            if (c.Kind != TypedConstantKind.Enum || c.Type is not INamedTypeSymbol et || c.Value is null) return "?";
            foreach (var m in et.GetMembers().OfType<IFieldSymbol>())
                if (m.HasConstantValue && Equals(m.ConstantValue, c.Value)) return m.Name;
            return "?";
        }
    }

    // ---- names ------------------------------------------------------------------------------------------------

    /// <summary>A port of System.Text.Json's JsonCamelCaseNamingPolicy.ConvertName (the test compares it with STJ itself).</summary>
    internal static string CamelCase(string name)
    {
        if (string.IsNullOrEmpty(name) || !char.IsUpper(name[0])) return name;
        var chars = name.ToCharArray();
        for (var i = 0; i < chars.Length; i++)
        {
            if (i == 1 && !char.IsUpper(chars[i])) break;
            var hasNext = i + 1 < chars.Length;
            if (i > 0 && hasNext && !char.IsUpper(chars[i + 1]))
            {
                if (chars[i + 1] == ' ') chars[i] = char.ToLowerInvariant(chars[i]);
                break;
            }
            chars[i] = char.ToLowerInvariant(chars[i]);
        }
        return new string(chars);
    }

    /// <summary>A JSON name the sidecar can carry: no NUL (the deploy refuses \u0000), no unpaired surrogate (UTF-8 cannot hold
    /// one), not longer than the deploy's key limit, and not a key the worker rewrites before the guest sees it.</summary>
    internal static bool Keepable(string name)
    {
        if (name == "__cleat_entry__" || name == "__entry_point") return false;
        for (var i = 0; i < name.Length; i++)
        {
            var c = name[i];
            if (c == '\0') return false;
            if (char.IsHighSurrogate(c))
            {
                if (i + 1 >= name.Length || !char.IsLowSurrogate(name[i + 1])) return false;
                i++;
            }
            else if (char.IsLowSurrogate(c)) return false;
        }
        return Encoding.UTF8.GetByteCount(name) <= MaxNameBytes;
    }

    internal static string Quote(string s)
    {
        var sb = new StringBuilder(s.Length + 2).Append('"');
        foreach (var c in s)
        {
            switch (c)
            {
                case '"': sb.Append("\\\""); break;
                case '\\': sb.Append("\\\\"); break;
                case '\n': sb.Append("\\n"); break;
                case '\r': sb.Append("\\r"); break;
                case '\t': sb.Append("\\t"); break;
                default:
                    if (c < 0x20) sb.Append("\\u").Append(((int)c).ToString("x4"));
                    else sb.Append(c);
                    break;
            }
        }
        return sb.Append('"').ToString();
    }

    // ---- the walker -------------------------------------------------------------------------------------------

    private sealed class Walker
    {
        private readonly Options _o;
        private readonly bool _shallow;
        private readonly CancellationToken _ct;
        private readonly HashSet<ITypeSymbol> _path = new(SymbolEqualityComparer.Default);
        private int _nodes;

        public Walker(Options o, bool shallow, CancellationToken ct) { _o = o; _shallow = shallow; _ct = ct; }

        public string Run(ITypeSymbol root) => S(root, 0);

        private static string Typ(string t, bool nullable) => nullable ? "{\"type\":[\"" + t + "\",\"null\"]}" : "{\"type\":\"" + t + "\"}";

        private string S(ITypeSymbol t, int cost)
        {
            _ct.ThrowIfCancellationRequested();
            if (cost > MaxCost) return Any;
            if (cost > 0 && ++_nodes > MaxNodes) return Any;

            if (t is INamedTypeSymbol { OriginalDefinition.SpecialType: SpecialType.System_Nullable_T } nul)
                return S0(nul.TypeArguments[0], cost, nullable: true);
            return S0(t, cost, nullable: t.IsReferenceType);
        }

        private string S0(ITypeSymbol t, int cost, bool nullable)
        {
            switch (t.SpecialType)
            {
                case SpecialType.System_Boolean: return Typ("boolean", nullable);
                case SpecialType.System_SByte: case SpecialType.System_Byte: case SpecialType.System_Int16: case SpecialType.System_UInt16:
                case SpecialType.System_Int32: case SpecialType.System_UInt32: case SpecialType.System_Int64: case SpecialType.System_UInt64:
                    return _o.NumbersWide ? Any : Typ("integer", nullable);
                case SpecialType.System_Single: case SpecialType.System_Double: case SpecialType.System_Decimal:
                    return _o.NumbersWide ? Any : Typ("number", nullable);
                case SpecialType.System_String: case SpecialType.System_Char: case SpecialType.System_DateTime:
                    return Typ("string", nullable);
                case SpecialType.System_Object: return Any;
            }
            if (t.TypeKind == TypeKind.Enum)
                return _o.EnumsWide || HasConverter(t.GetAttributes()) || HasUnknownJsonAttribute(t) ? Any : Typ("integer", nullable);
            if (t is IArrayTypeSymbol arr)
            {
                if (arr.Rank != 1) return Any;
                if (arr.ElementType.SpecialType == SpecialType.System_Byte) return Any;   // base64 string
                return Array(arr.ElementType, cost);
            }
            if (t is not INamedTypeSymbol n) return Any;

            var orig = n.OriginalDefinition.ToDisplayString();
            switch (orig)
            {
                case "System.Guid": case "System.DateTimeOffset": case "System.TimeSpan": case "System.DateOnly": case "System.TimeOnly": case "System.Uri":
                    return Typ("string", nullable);
                case "System.Collections.Generic.List<T>": case "System.Collections.Generic.IList<T>": case "System.Collections.Generic.ICollection<T>":
                case "System.Collections.Generic.IEnumerable<T>": case "System.Collections.Generic.IReadOnlyList<T>":
                case "System.Collections.Generic.IReadOnlyCollection<T>": case "System.Collections.Generic.HashSet<T>":
                    return Array(n.TypeArguments[0], cost);
                case "System.Collections.Generic.Dictionary<TKey, TValue>": case "System.Collections.Generic.IDictionary<TKey, TValue>":
                case "System.Collections.Generic.IReadOnlyDictionary<TKey, TValue>":
                    return "{\"type\":[\"object\",\"null\"]}";   // the validator never checks a map's values
            }
            // JsonElement, JsonNode and every other BCL type: STJ's built-in converters read non-object JSON (a Version from a
            // string, a Memory<T> from base64), so nothing is provable about them.
            if (InSystem(n.ContainingNamespace)) return Any;
            if (n.IsAbstract || n.TypeKind == TypeKind.Interface) return Any;
            if (n.TypeKind is not (TypeKind.Class or TypeKind.Struct)) return Any;
            if (n.AllInterfaces.Any(i => i.SpecialType == SpecialType.System_Collections_IEnumerable)) return Any;
            return Dto(n, cost, nullable);
        }

        private static bool InSystem(INamespaceSymbol? ns)
        {
            while (ns is not null && !ns.IsGlobalNamespace)
            {
                if (ns.ContainingNamespace is { IsGlobalNamespace: true } && ns.Name is "System" or "Microsoft") return true;
                ns = ns.ContainingNamespace;
            }
            return false;
        }

        private string Array(ITypeSymbol element, int cost)
        {
            if (_shallow && cost == 0) return "{\"type\":[\"array\",\"null\"]}";
            return "{\"type\":[\"array\",\"null\"],\"items\":" + S(element, cost + 1) + "}";
        }

        // ---- a DTO ----

        private static readonly HashSet<string> KnownAttributes = new()
        {
            "JsonPropertyNameAttribute", "JsonIgnoreAttribute", "JsonRequiredAttribute", "JsonIncludeAttribute", "JsonExtensionDataAttribute",
            "JsonPropertyOrderAttribute", "JsonConstructorAttribute", "JsonUnmappedMemberHandlingAttribute",
            "JsonObjectCreationHandlingAttribute", "JsonStringEnumMemberNameAttribute", "JsonSerializableAttribute",
            "JsonSourceGenerationOptionsAttribute",
        };

        private static bool IsStj(INamedTypeSymbol? a)
        {
            var ns = a?.ContainingNamespace?.ToDisplayString();
            return ns is not null && (ns == "System.Text.Json" || ns.StartsWith("System.Text.Json.", StringComparison.Ordinal));
        }

        private static bool Is(AttributeData a, string name)
            => a.AttributeClass?.Name == name && IsStj(a.AttributeClass);

        private static bool HasConverter(IEnumerable<AttributeData> attrs)
        {
            foreach (var a in attrs)
                for (var c = a.AttributeClass; c is not null; c = c.BaseType)
                    if (c.Name == "JsonConverterAttribute" && IsStj(c)) return true;
            return false;
        }

        /// <summary>A System.Text.Json attribute this build does not know: it may change how the type or member is read.</summary>
        private static bool HasUnknownJsonAttribute(ISymbol s)
            => s.GetAttributes().Any(a => IsStj(a.AttributeClass) && !KnownAttributes.Contains(a.AttributeClass!.Name)
                                          && a.AttributeClass.Name is not ("JsonConverterAttribute" or "JsonNumberHandlingAttribute"
                                              or "JsonPolymorphicAttribute" or "JsonDerivedTypeAttribute"));

        private static string ObjectOnly(bool nullable) => nullable ? "{\"type\":[\"object\",\"null\"]}" : "{\"type\":\"object\"}";

        private sealed class Member
        {
            public string Json = "", ClrName = "";
            public ITypeSymbol Type = null!;
            public ISymbol Symbol = null!;
            public bool Required, WideType;
            public int Level;   // 0 = the type itself, 1 = its base, ...
        }

        private static readonly Member Unreadable = new();

        private string Dto(INamedTypeSymbol n, int cost, bool nullable)
        {
            if (_path.Contains(n)) return Any;   // a type reachable from itself: the Go walker does the same
            var all = n.GetAttributes();
            if (HasConverter(all)) return Any;
            var typeLevelNumbers = false;
            foreach (var a in all)
            {
                var cls = a.AttributeClass;
                if (!IsStj(cls)) continue;
                if (cls!.Name is "JsonPolymorphicAttribute" or "JsonDerivedTypeAttribute") return Any;
                if (cls.Name == "JsonNumberHandlingAttribute") typeLevelNumbers = true;
                else if (!KnownAttributes.Contains(cls.Name)) return Any;
            }
            // STJ's constructor: [JsonConstructor], else a public parameterless one, else the only public one.
            var ctor = PickConstructor(n, out var usable);
            if (!usable) return Any;
            if (_o.ObjectOnly || typeLevelNumbers) return ObjectOnly(nullable);
            if (_shallow && cost == 0) return ObjectOnly(nullable);

            // The type and its bases, most-derived first; a CLR name declared more derived hides the base's, and on one JSON name the
            // more-derived member wins. Two members of ONE type on one JSON name is a conflict STJ refuses: not modelled.
            var byClr = new HashSet<string>();
            var byJson = new Dictionary<string, Member>();
            var found = new List<Member>();
            var objectOnly = false;
            var level = 0;
            for (var b = n; b is not null && b.SpecialType is not (SpecialType.System_Object or SpecialType.System_ValueType); b = b.BaseType, level++)
            {
                var names = new List<string>();
                foreach (var sym in b.GetMembers())
                {
                    if (sym.IsStatic || sym is not (IPropertySymbol or IFieldSymbol) || sym.IsImplicitlyDeclared) continue;
                    if (byClr.Contains(sym.Name)) continue;
                    names.Add(sym.Name);
                    var m = ReadMember(sym, ctor);
                    if (m is null) continue;
                    if (ReferenceEquals(m, Unreadable)) { objectOnly = true; continue; }
                    m.Level = level;
                    if (byJson.TryGetValue(m.Json, out var prev))
                    {
                        if (prev.Level == level) objectOnly = true;
                        continue;
                    }
                    byJson[m.Json] = m;
                    found.Add(m);
                }
                foreach (var nm in names) byClr.Add(nm);
            }
            if (objectOnly) return ObjectOnly(nullable);

            var setsRequired = ctor is not null && ctor.GetAttributes().Any(a => a.AttributeClass?.ToDisplayString() == "System.Diagnostics.CodeAnalysis.SetsRequiredMembersAttribute");
            _path.Add(n);
            try
            {
                var props = new List<string>();
                var req = new List<string>();
                // Base members first, in declaration order within a type.
                foreach (var m in found.OrderByDescending(x => x.Level))
                {
                    props.Add(Quote(m.Json) + ":" + (m.WideType ? Any : S(m.Type, cost + 2)));
                    var viaModifier = IsModifierRequired(m.Symbol) && !HasAttr(m.Symbol, "JsonRequiredAttribute");
                    if (m.Required && !(setsRequired && viaModifier)) req.Add(Quote(m.Json));
                }
                var sb = new StringBuilder("{\"type\":").Append(nullable ? "[\"object\",\"null\"]" : "\"object\"");
                if (props.Count > 0) sb.Append(",\"properties\":{").Append(string.Join(",", props)).Append('}');
                if (req.Count > 0) sb.Append(",\"required\":[").Append(string.Join(",", req)).Append(']');
                return sb.Append('}').ToString();
            }
            finally { _path.Remove(n); }
        }

        private static bool HasAttr(ISymbol s, string name) => s.GetAttributes().Any(a => Is(a, name));
        private static bool IsModifierRequired(ISymbol s) => s is IPropertySymbol { IsRequired: true } or IFieldSymbol { IsRequired: true };

        /// <summary>The member STJ sets when it reads, or null if it does not (leaving a member out is always permissive), or
        /// <see cref="Unreadable"/> if STJ would read it in a way this build does not model.</summary>
        private Member? ReadMember(ISymbol sym, IMethodSymbol? ctor)
        {
            var attrs = sym.GetAttributes();
            var include = attrs.Any(a => Is(a, "JsonIncludeAttribute"));
            ITypeSymbol type;
            if (sym is IPropertySymbol p)
            {
                if (p.IsIndexer) return null;
                type = p.Type;
                if (p.DeclaredAccessibility != Accessibility.Public) return include ? Unreadable : null;
                var viaCtor = p.GetMethod is { DeclaredAccessibility: Accessibility.Public }
                              && ctor is not null && ctor.Parameters.Any(x => string.Equals(x.Name, p.Name, StringComparison.OrdinalIgnoreCase));
                if (p.SetMethod is null) { if (!viaCtor) return null; }
                else if (p.SetMethod.DeclaredAccessibility != Accessibility.Public) { if (include) return Unreadable; if (!viaCtor) return null; }
            }
            else if (sym is IFieldSymbol f)
            {
                type = f.Type;
                if (f.DeclaredAccessibility != Accessibility.Public) return include ? Unreadable : null;
                var viaCtor = ctor is not null && ctor.Parameters.Any(x => string.Equals(x.Name, f.Name, StringComparison.OrdinalIgnoreCase));
                if (!(_o.IncludeFields || include) || (f.IsReadOnly && !viaCtor)) return null;
            }
            else return null;
            // A constructor parameter of this name is what STJ binds, and it reads the PARAMETER's type, not the member's: if they differ, what
            // is read is not what this member says.
            if (ctor is not null && ctor.Parameters.Any(x => string.Equals(x.Name, sym.Name, StringComparison.OrdinalIgnoreCase)
                    && !SymbolEqualityComparer.Default.Equals(x.Type, type)))
                return Unreadable;
            if (attrs.Any(a => Is(a, "JsonExtensionDataAttribute"))) return null;
            var ignore = attrs.FirstOrDefault(a => Is(a, "JsonIgnoreAttribute"));
            if (ignore is not null)
            {
                var cond = ignore.NamedArguments.FirstOrDefault(x => x.Key == "Condition").Value;
                // No Condition means Always. Never keeps the member; the write-side conditions still read it.
                var name = cond.Type is INamedTypeSymbol et && cond.Value is not null
                    ? et.GetMembers().OfType<IFieldSymbol>().FirstOrDefault(x => x.HasConstantValue && Equals(x.ConstantValue, cond.Value))?.Name
                    : "Always";
                if (name == "Always") return null;
            }
            var jsonName = sym.Name;
            var pn = attrs.FirstOrDefault(a => Is(a, "JsonPropertyNameAttribute"));
            if (pn is not null && pn.ConstructorArguments.Length == 1 && pn.ConstructorArguments[0].Value is string s) jsonName = s;
            else if (_o.CamelCase) jsonName = EntrySchema.CamelCase(jsonName);
            if (!Keepable(jsonName)) return null;
            return new Member
            {
                Json = jsonName, ClrName = sym.Name, Type = type, Symbol = sym,
                Required = IsModifierRequired(sym) || attrs.Any(a => Is(a, "JsonRequiredAttribute")),
                WideType = HasConverter(attrs) || attrs.Any(a => Is(a, "JsonNumberHandlingAttribute")) || HasUnknownJsonAttribute(sym),
            };
        }

        private static IMethodSymbol? PickConstructor(INamedTypeSymbol n, out bool usable)
        {
            var ctors = n.InstanceConstructors.Where(c => !c.IsStatic).ToList();
            var marked = ctors.Where(c => c.GetAttributes().Any(a => Is(a, "JsonConstructorAttribute"))).ToList();
            if (marked.Count == 1) { usable = true; return marked[0]; }
            if (marked.Count > 1) { usable = false; return null; }
            var pub = ctors.Where(c => c.DeclaredAccessibility == Accessibility.Public).ToList();
            // A struct always has a parameterless constructor, declared or not (do not filter IsImplicitlyDeclared).
            var parameterless = pub.FirstOrDefault(c => c.Parameters.Length == 0);
            if (parameterless is not null) { usable = true; return parameterless; }
            if (n.TypeKind == TypeKind.Struct) { usable = true; return null; }
            if (pub.Count == 1) { usable = true; return pub[0]; }
            usable = false;
            return null;
        }
    }
}
