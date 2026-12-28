// The TypeScript entry-point JSON Schema emitter (cleat#5320).
//
//   usage: node schema-emitter.mjs <abs workflow.ts> <exports file> <out .schema.json> <sdk index.ts>
//
// For each entry point build.sh was asked to build, this reads the TYPE of the workflow function's `input` parameter with the
// TypeScript compiler's own type checker (`typescript`, pinned in package.json and toolchain.lock) and writes the JSON Schema the
// worker validates a start input against: `<out>` is a map keyed by the snake_case ABI entry name, each value
// `{"params": <schema of the input value>, "result": {}}`, which is engine.EntryPointSchema. It is the same file Go and Python
// builds write beside the module, and the worker reads it unchanged (cmd/cleat-worker/server.go, internal/jsonschema/validate.go).
//
// A type this cannot read, or cannot read EXACTLY, omits that entry: the entry starts untyped, the same tolerance as Go's emitter.
// A schema is never approximated. The supported subset and each unsupported case are rows of
// tests/typescript/typescript_entry_point_schema_test.go.
//
// The source is parsed and type-checked, never executed, and no diagnostic is read: an error in the user's code is the static
// check's and esbuild's to report. An unresolvable type shows up here as the checker's error type, which is unsupported.
//
// Exit: 0 done (also when every entry was omitted); 2 could not run (bad arguments, an unreadable input, an unwritable output).
// Any other non-zero is a crash, which build.sh reports as a warning and builds without a schema.
import fs from "node:fs";
import path from "node:path";
import ts from "typescript";

const MAX_DEPTH = 32; // a design constant for a type nested this deep, not a measurement

// `path` is the chain of property names from the input down to the type that could not be read, innermost last.
class Unsupported extends Error {
  path = [];
  describe() {
    if (!this.path.length) return this.message;
    const shown = this.path.length > 6 ? [...this.path.slice(0, 3), "...", ...this.path.slice(-2)] : this.path;
    return `property ${JSON.stringify(shown.join("."))}: ${this.message}`;
  }
}
const unsupported = (why) => {
  throw new Unsupported(why);
};
const cannotRun = (why) => {
  process.stderr.write(`schema-emitter: ${why}\n`);
  process.exit(2);
};

if (process.argv.length !== 6) cannotRun("usage: schema-emitter.mjs <abs workflow.ts> <exports file> <out json> <sdk index.ts>");
const [srcPath, exportsPath, outPath, sdkIndex] = process.argv.slice(2);
const real = (p) => {
  try {
    return fs.realpathSync(p);
  } catch {
    return path.resolve(p);
  }
};
let exportLines;
try {
  for (const p of [srcPath, sdkIndex]) if (!fs.statSync(p).isFile()) throw new Error(`${p} is not a file`);
  exportLines = fs.readFileSync(exportsPath, "utf8").split("\n").filter((l) => l !== "");
} catch (e) {
  cannotRun(`cannot read an input: ${e.message}`);
}
const wanted = exportLines.map((l) => {
  const [entry, camel] = l.split("\t");
  if (!entry || !camel) cannotRun(`malformed line in ${exportsPath}: ${JSON.stringify(l)}`);
  return { entry, camel };
});

const program = ts.createProgram({
  rootNames: [srcPath, sdkIndex],
  options: {
    strict: true,
    noEmit: true,
    skipLibCheck: true,
    types: [], // no ambient @types: the guest's surface is the SDK's
    // QuickJS's surface, and no DOM: a forgotten import cannot resolve to a DOM type and yield a confident schema.
    lib: ["lib.es2020.d.ts"],
    target: ts.ScriptTarget.ES2020,
    module: ts.ModuleKind.ESNext,
    moduleResolution: ts.ModuleResolutionKind.Bundler,
    allowImportingTsExtensions: true,
    paths: { "@cleat/ts": [sdkIndex] },
  },
});
const checker = program.getTypeChecker();
const F = ts.TypeFlags;
const sdkReal = real(sdkIndex);

// ---------------------------------------------------------------------------------------------------------------------
// Type -> JSON Schema. Every branch either returns a schema that admits exactly the values the type admits (a JSON value
// can be neither `undefined` nor a function, so those are never in the way), or throws Unsupported.

const isUndefinedLike = (t) => (t.flags & (F.Undefined | F.Void)) !== 0;
// `T | void` is optional like `T | undefined`: a value of type void is undefined at run time, and JSON carries neither.
const hasUndefined = (t) => t.isUnion() && t.types.some((m) => m.flags & (F.Undefined | F.Void));

function toSchema(type, depth, inProgress) {
  if (depth > MAX_DEPTH) unsupported(`the type is nested deeper than ${MAX_DEPTH} levels`);
  const f = type.flags;
  if (f & F.Any) {
    // The checker's error type (an unresolved import or name) is an `any` whose intrinsic name is "error". It is NOT the user's
    // `any`: it means the type could not be read.
    if (type.intrinsicName === "error") unsupported("a type could not be resolved (an unresolved import or name)");
    return {};
  }
  if (f & F.Unknown) return {};
  if (f & F.EnumLike) unsupported("a TypeScript enum");
  if (f & F.Boolean) return { type: "boolean" };
  if (f & F.String) return { type: "string" };
  if (f & F.Number) return { type: "number" };
  if (f & F.Never) unsupported("the type never");
  if (f & F.BigIntLike) unsupported("bigint");
  if (f & F.ESSymbolLike) unsupported("symbol");
  if (f & F.NonPrimitive) unsupported("the keyword type object");
  if (f & (F.Undefined | F.Void | F.Null)) unsupported("a standalone null, undefined or void type");
  if (f & F.BooleanLiteral) unsupported("a boolean literal type");
  if (f & (F.StringLiteral | F.NumberLiteral)) return literalUnion([type]);
  if (f & F.Union) return unionSchema(type, depth, inProgress);
  if (f & F.Intersection) unsupported("an intersection type");
  if (f & F.TypeParameter) unsupported("an open type parameter");
  if (f & F.Object) return objectSchema(type, depth, inProgress);
  unsupported("a type this emitter does not read (template literal, conditional, indexed access or similar)");
}

function literalUnion(members) {
  const strings = members.filter((m) => m.flags & F.StringLiteral);
  const numbers = members.filter((m) => m.flags & F.NumberLiteral);
  if (strings.length && numbers.length) unsupported("a union of string and number literals");
  if (strings.length) return { type: "string", enum: strings.map((m) => m.value).sort() };
  return { type: "number", enum: numbers.map((m) => m.value).sort((a, b) => a - b) };
}

function unionSchema(type, depth, inProgress) {
  let members = [];
  let nullable = false;
  for (const m of type.types) {
    if (isUndefinedLike(m)) continue; // JSON carries no undefined
    if (m.flags & F.Null) {
      nullable = true;
      continue;
    }
    members.push(m);
  }
  if (members.length === 0) unsupported("a union of only null and undefined");
  let schema;
  const bools = members.filter((m) => m.flags & F.BooleanLiteral);
  if (bools.length) {
    // `boolean` is `true | false`; one literal beside other members is a type this does not read.
    if (bools.length !== 2 || members.length !== 2) unsupported("a boolean literal in a union");
    schema = { type: "boolean" };
  } else if (members.every((m) => m.flags & (F.StringLiteral | F.NumberLiteral) && !(m.flags & F.EnumLike))) {
    schema = literalUnion(members);
  } else if (members.length === 1) {
    schema = toSchema(members[0], depth + 1, inProgress);
  } else {
    unsupported("a union that is not a set of string literals, a set of number literals, or one type with null");
  }
  if (!nullable) return schema;
  if (typeof schema.type !== "string") unsupported("a nullable type whose schema has no single type");
  schema = { ...schema, type: [schema.type, "null"] };
  if (schema.enum) schema.enum = [...schema.enum, null];
  return schema;
}

function objectSchema(type, depth, inProgress) {
  if (checker.isTupleType(type)) unsupported("a tuple type");
  if (checker.isArrayType(type)) {
    const [el] = checker.getTypeArguments(type);
    return { type: "array", items: toSchema(el, depth + 1, inProgress) };
  }
  if (type.getCallSignatures().length || type.getConstructSignatures().length) unsupported("a function or constructor type");
  if (inProgress.has(type)) unsupported("a recursive type");
  inProgress.add(type);
  try {
    const props = checker.getPropertiesOfType(type);
    const indexes = checker.getIndexInfosOfType(type);
    if (indexes.length) {
      const stringIndex = indexes.length === 1 && indexes[0].keyType.flags & F.String;
      if (!stringIndex) unsupported("a number or symbol index signature");
      if (props.length) unsupported("a string index signature beside named properties");
      return { type: "object", additionalProperties: toSchema(indexes[0].type, depth + 1, inProgress) };
    }
    // `{}` and an interface with no members admit every non-nullish value, wider than "an object": no constraint is stated.
    if (props.length === 0) return {};
    // No prototype: a property named `__proto__` must be a key of this map, not the setter that replaces its prototype.
    const properties = Object.create(null);
    const required = [];
    for (const p of props) {
      if (p.escapedName.startsWith("__@")) unsupported("a symbol-keyed property");
      // A class instance's private, protected and #private members are not part of what JSON carries, and getPropertiesOfType returns
      // them. Their accessibility is on the declaration (the symbol's flags do not carry it), so read it there. Omitting the entry is
      // the conservative reading: listing them as required would refuse every start.
      if (p.declarations?.some((d) => (ts.getCombinedModifierFlags(d) & (ts.ModifierFlags.Private | ts.ModifierFlags.Protected)) !== 0 || (d.name && ts.isPrivateIdentifier(d.name)))) {
        unsupported(`the property ${JSON.stringify(p.name)} is private or protected (a class instance)`);
      }
      const pt = checker.getTypeOfSymbol(p);
      if (pt.getCallSignatures().length) unsupported(`the property ${JSON.stringify(p.name)} is a function (a method, or a type like Date or Map)`);
      let optional = (p.flags & ts.SymbolFlags.Optional) !== 0 || hasUndefined(pt) || (pt.flags & (F.Any | F.Unknown)) !== 0;
      if (pt.flags & F.Undefined) unsupported(`the property ${JSON.stringify(p.name)} has the type undefined`);
      try {
        properties[p.name] = toSchema(pt, depth + 1, inProgress);
      } catch (e) {
        if (e instanceof Unsupported) e.path.unshift(p.name);
        throw e;
      }
      if (!optional) required.push(p.name);
    }
    const out = { type: "object", properties, additionalProperties: true };
    if (required.length) out.required = required.sort();
    return out;
  } finally {
    inProgress.delete(type);
  }
}

// ---------------------------------------------------------------------------------------------------------------------
// Entry points.

function workflowCall(sym) {
  // The export must be `export const x = workflow(...)`, where `workflow` is the SDK's (a local function of the same name
  // would not give the function's second parameter the meaning "the input").
  if (sym.flags & ts.SymbolFlags.Alias) sym = checker.getAliasedSymbol(sym);
  const decl = sym.valueDeclaration ?? sym.declarations?.[0];
  if (!decl || !ts.isVariableDeclaration(decl) || !decl.initializer) unsupported("the export is not `const x = workflow(...)`");
  const call = decl.initializer;
  if (!ts.isCallExpression(call)) unsupported("the export is not `const x = workflow(...)`");
  let callee = checker.getSymbolAtLocation(call.expression);
  if (callee && callee.flags & ts.SymbolFlags.Alias) callee = checker.getAliasedSymbol(callee);
  const cd = callee?.declarations?.[0];
  if (!cd || callee.name !== "workflow" || real(cd.getSourceFile().fileName) !== sdkReal) {
    unsupported("the export's initializer is not a call of workflow from @cleat/ts");
  }
  if (call.arguments.length !== 1) unsupported("workflow is not called with exactly one function");
  return call;
}

function entryParams(call) {
  const arg = call.arguments[0];
  const sigs = checker.getTypeAtLocation(arg).getCallSignatures();
  if (sigs.length !== 1) unsupported("the workflow function has no single call signature");
  const sig = sigs[0];
  const params = sig.getParameters();
  // A rest parameter at index 0 or 1 reads as an array of the type the guest passes one of: not the type of the input.
  for (const p of params.slice(0, 2)) {
    const d = p.valueDeclaration;
    if (d && ts.isParameter(d) && d.dotDotDotToken) unsupported("a rest parameter in the first two positions");
  }
  if (params.length < 2) return {}; // no input: Go's no-parameter schema, anySchema
  const p = params[1];
  const decl = p.valueDeclaration;
  const type = checker.getTypeOfSymbolAtLocation(p, decl ?? arg);
  if (type.flags & F.Void) return {};
  const optionalDecl = !!decl && ts.isParameter(decl) && (!!decl.questionToken || !!decl.initializer);
  const optional = optionalDecl || hasUndefined(type);
  if (type.flags & (F.Any | F.Unknown)) {
    if (type.intrinsicName === "error") unsupported("the input type could not be resolved (an unresolved import or name)");
    unsupported("the input is typed any or unknown");
  }
  // toSchema drops `undefined` from a union: a JSON value cannot be undefined.
  const schema = toSchema(type, 0, new Set());
  if (!optional) return schema;
  // An omitted input reaches the guest as `{}` (cmd/cleat-worker/server.go), and the validator runs on that. A schema for T
  // is exact only if `{}` satisfies it; otherwise it would refuse a start the type allows.
  const types = Array.isArray(schema.type) ? schema.type : schema.type ? [schema.type] : null;
  const admitsEmptyObject = types === null || (types.includes("object") && !(schema.required && schema.required.length));
  if (!admitsEmptyObject) unsupported("an optional input whose schema would refuse the {} an omitted input is sent as");
  return schema;
}

// ---------------------------------------------------------------------------------------------------------------------

const sf = program.getSourceFile(srcPath) ?? program.getSourceFile(real(srcPath));
if (!sf) cannotRun(`${srcPath} is not in the program`);
const modSym = checker.getSymbolAtLocation(sf);
const exported = new Map();
if (modSym) for (const s of checker.getExportsOfModule(modSym)) exported.set(s.name, s);

const result = {};
for (const { entry, camel } of wanted) {
  try {
    const sym = exported.get(camel);
    if (!sym) unsupported(`the module has no export ${JSON.stringify(camel)}`);
    result[entry] = { params: entryParams(workflowCall(sym)), result: {} };
  } catch (e) {
    if (!(e instanceof Unsupported)) throw e;
    process.stderr.write(`schema: ${entry}: ${e.describe()}\n`);
  }
}

// Keys sorted at every level, except that JS enumerates integer-like keys ("2", "10") numerically first whatever the insertion order;
// the output is still one fixed order for one input, which is what the deploy needs.
const sortKeys = (v) => {
  if (Array.isArray(v)) return v.map(sortKeys);
  if (v && typeof v === "object") return Object.fromEntries(Object.keys(v).sort().map((k) => [k, sortKeys(v[k])]));
  return v;
};
if (Object.keys(result).length) {
  try {
    fs.writeFileSync(outPath, JSON.stringify(sortKeys(result), null, 1) + "\n");
  } catch (e) {
    cannotRun(`cannot write ${outPath}: ${e.message}`);
  }
}
