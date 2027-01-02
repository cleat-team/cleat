#!/usr/bin/env bash
# Build a TypeScript workflow module: workflow.ts -> static check -> esbuild -> javy (static, cleat-js plugin) -> link -> stamp.
#
#   usage: [OUT_DIR=<dir>] [OUT_NAME=<name>] [SOURCEMAP=0] [REBUILD_PLUGIN=1] packages/cleat-ts/build.sh <path/to/workflow.ts> <abi_entry>[,<abi_entry>...]
#
# The source may live anywhere, and may `import { workflow } from "@cleat/ts"`. Each ABI entry is snake_case; the
# module's export for it is the camelCase form (place_order -> placeOrder) and its WIT name the kebab-case form
# (place-order). The language label stamped into the module is "javascript" (engine.WasmtimeLanguages).
#
# Run packages/cleat-ts/bootstrap.sh first: it installs the pinned javy, esbuild and typescript, verified against toolchain.lock.
#
# Exit: 0 built; 1 the static check or the entry-export check refused the source (the latter: an ABI entry's camelCase export is
# missing or is not a function, cleat#3911); 2 UNMEASURED (a tool or input is missing, or a build step failed): a failure of the
# setup, not a finding about the workflow.
#
# Build-time switches for determinism red controls, all empty in a shipped build: SUSPEND_MODE, RESULT_CANONICAL,
# NAN_POLICY (read by index.ts), CLEAT_TS_BUILTINS_OFF (read by builtins.ts: a comma list of its fix-/loud- blocks to compile
# out, cleat#4184) and CLEAT_SHIMS_OFF / CLEAT_FAULT (read by the plugin crate). CLEAT_SHIMS_OFF=nativepoll
# compiles the native-work counting out of QuickJS (cleat#4182): the control build, which is plain QuickJS. A build that sets either
# of those two compiles its own plugin into `.work/cleat-plugin.control-<k>.wasm` and never touches the shipped `.work/cleat-plugin.wasm`
# (cleat#3897).
set -euo pipefail
unmeasured() { echo "UNMEASURED: $*" >&2; echo "  (this is a failure of the setup, not a finding about the workflow)" >&2; exit 2; }

[ "$#" -eq 2 ] || { echo "usage: build.sh <path/to/workflow.ts> <abi_entry>[,<abi_entry>...]" >&2; exit 2; }
# The source path is resolved BEFORE the cd below, against the caller's directory.
[ -f "$1" ] || unmeasured "no such workflow source: $1"
SRC_ABS="$(cd "$(dirname "$1")" && pwd)/$(basename "$1")"
case "$SRC_ABS" in *.ts) ;; *) unmeasured "the workflow source must be a .ts file, got $1" ;; esac
entries=$2
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
cd "$HERE"
name=$(basename "$SRC_ABS" .ts)
export SRC_ROOT=${SRC_ROOT:-$(dirname "$SRC_ABS")}
export NODE_PATH="$HERE/node_modules${NODE_PATH:+:$NODE_PATH}"
out=${OUT_NAME:-$name}
J=.tools/javy; W=.work
PLUGIN_DIR=$ROOT/crates/cleat-js-plugin; LINK_DIR=$ROOT/crates/cleat-js-link
mkdir -p "$W"
[ -x "$J" ] || unmeasured "$HERE/$J is missing: run packages/cleat-ts/bootstrap.sh"
[ -x node_modules/.bin/esbuild ] || unmeasured "esbuild is missing: run packages/cleat-ts/bootstrap.sh"
[ -f node_modules/typescript/package.json ] || unmeasured "typescript is missing: run packages/cleat-ts/bootstrap.sh"

# Static determinism check. Built and run directly, not through `go run`, because `go run` reports every non-zero exit
# as 1 and this check has three outcomes: 0 clean, 1 finding, 2 UNMEASURED. Both 1 and 2 stop the build.
( cd "$ROOT" && go build -o "$HERE/$W/cleat-ts-check" ./cmd/cleat-ts-check ) || unmeasured "building cmd/cleat-ts-check failed"
"$W/cleat-ts-check" "$SRC_ABS" || { rc=$?; echo "build refused by cleat-ts-check (exit $rc: 1 = finding, 2 = UNMEASURED)" >&2; exit "$rc"; }

# Javy finds a module's exports SYNTACTICALLY: `export function f()` and `export { f }` where f is a function
# DECLARATION with no parameters. `export const f = workflow(...)` is not seen. So the bundle's entry is a generated
# file that wraps each workflow in a parameterless function declaration and exports that.
entry="$W/$out.entry.ts"
exports_file="$W/$out.exports"   # `abi_entry<TAB>camelName`, one per line: the schema emitter reads it, so the camelCase rule lives in ONE place
# builtins.ts is imported FIRST (cleat#4184): it captures the intrinsics it calls and patches the built-ins before the SDK or any
# workflow code has run.
python3 - "$entries" "$entry" "$SRC_ABS" "$HERE/builtins.ts" "$exports_file" <<'PY' || unmeasured "generating the entry file failed"
import sys
entries, path, src_abs, builtins, exports_path = sys.argv[1:6]
camel = lambda e: (lambda p: p[0] + "".join(x.title() for x in p[1:]))(e.split("_"))
lines = [f'import "{builtins[:-3]}";', f'import * as m from "{src_abs[:-3]}";']
for e in entries.split(","):
    c = camel(e)
    lines.append(f"function {c}() {{ return m.{c}(); }}")
lines.append("export { " + ", ".join(camel(e) for e in entries.split(",")) + " };")
open(path, "w").write("\n".join(lines) + "\n")
open(exports_path, "w").write("".join(f"{e}\t{camel(e)}\n" for e in entries.split(",")))
PY
# Entry-export check (cleat#3911). The entry above calls `m.<camel>()` for every ABI entry, and nothing else looks at whether the source
# provides it: esbuild only WARNS about a missing export, so a source exporting `late_scope` instead of `lateScope` used to build and
# fail at run time with `Error: not a function`. This reads the type checker (never executes the source) and refuses, before the plugin,
# esbuild and javy are spent, an entry whose camelCase export is missing or cannot be called. It reads the camelCase names from
# $exports_file, so the naming rule stays in the generator above. Whatever it cannot decide it accepts (`any`, a union, an unresolved
# `export *`): a refusal is a claim about the source, so it is made only when the type is known.
# Its own exit status 8 means "a finding": node uses 1 for an uncaught exception, which must read as UNMEASURED, not as a finding.
rc=0
node --input-type=module - "$SRC_ABS" "$exports_file" "$HERE/index.ts" <<'JS' || rc=$?
import fs from "node:fs";
import path from "node:path";
const cannotRun = (why) => { process.stderr.write("entry-export check: " + why + "\n"); process.exit(2); };
const [srcPath, exportsPath, sdkIndex] = process.argv.slice(2); // argv[1] is "-", the script on stdin
if (!exportsPath || !sdkIndex) cannotRun("usage: <abs workflow.ts> <exports file> <sdk index.ts>");
let ts;
try { ts = (await import("typescript")).default; } catch (e) { cannotRun("cannot load typescript: " + e.message); }
const real = (p) => { try { return fs.realpathSync(p); } catch { return path.resolve(p); } };
let lines;
try {
  for (const p of [srcPath, sdkIndex]) if (!fs.statSync(p).isFile()) throw new Error(p + " is not a file");
  lines = fs.readFileSync(exportsPath, "utf8").split("\n").filter((l) => l !== "").map((l) => l.split("\t"));
} catch (e) { cannotRun("cannot read an input: " + e.message); }
if (!lines.length || lines.some((l) => !l[0] || !l[1])) cannotRun("no usable lines in " + exportsPath);
// The emitter's options (schema-emitter.mjs), so both read the source the same way.
const program = ts.createProgram({
  rootNames: [srcPath, sdkIndex],
  options: {
    strict: true, noEmit: true, skipLibCheck: true, types: [], lib: ["lib.es2020.d.ts"], target: ts.ScriptTarget.ES2020,
    module: ts.ModuleKind.ESNext, moduleResolution: ts.ModuleResolutionKind.Bundler, allowImportingTsExtensions: true,
    paths: { "@cleat/ts": [sdkIndex] },
  },
});
const checker = program.getTypeChecker();
const sf = program.getSourceFile(srcPath) ?? program.getSourceFile(real(srcPath));
if (!sf) cannotRun(srcPath + " is not in the program");
const modSym = checker.getSymbolAtLocation(sf);
const exported = new Map();
if (modSym) for (const s of checker.getExportsOfModule(modSym)) exported.set(s.name, s);
// getExportsOfModule follows a RESOLVED `export *` and drops one it cannot resolve (an untyped .js, a package reached only through
// NODE_PATH), at any depth. So when any star in the closure is unresolved a missing name is undecidable, not missing.
const unresolvedStars = [];
const seen = new Set();
const queue = [sf];
while (queue.length) {
  const f = queue.pop();
  if (seen.has(f.fileName)) continue;
  seen.add(f.fileName);
  for (const st of f.statements) {
    if (!ts.isExportDeclaration(st) || st.exportClause || !st.moduleSpecifier) continue;
    const target = checker.getSymbolAtLocation(st.moduleSpecifier);
    const decl = target && target.flags !== 0 ? (target.declarations || []).find((d) => ts.isSourceFile(d)) : undefined;
    const file = decl && program.getSourceFile(decl.fileName);
    if (file) queue.push(file); else unresolvedStars.push(st.moduleSpecifier.text);
  }
}
const base = path.basename(srcPath);
const found = [];
for (const [abi, camel] of lines) {
  const head = 'ABI entry "' + abi + '" calls the export "' + camel + '"';
  let sym = exported.get(camel);
  if (!sym) {
    if (unresolvedStars.length) {
      process.stderr.write("entry-export check: " + head + ", which is not visible here: `export * from \"" + unresolvedStars[0] + "\"` has no types, so the check accepts it\n");
    } else if (exported.has(abi)) {
      found.push(head + ", but " + base + ' exports "' + abi + '" (snake_case); rename it to "' + camel + '"');
    } else {
      const names = [...exported.keys()];
      found.push(head + ", but " + base + " does not have it (" + (names.length ? "it exports " + names.slice(0, 10).join(", ") + (names.length > 10 ? ", ..." : "") : "it has no exports") + ")");
    }
    continue;
  }
  if (sym.flags & ts.SymbolFlags.Alias) sym = checker.getAliasedSymbol(sym); // `export { impl as lateScope }`: the alias has no Value flag
  if (!(sym.flags & ts.SymbolFlags.Value)) { found.push(head + ", but " + base + ' exports "' + camel + '" only as a type'); continue; }
  const type = checker.getTypeOfSymbol(sym);
  if (type.getCallSignatures().length) continue;
  if (type.flags & (ts.TypeFlags.Any | ts.TypeFlags.Unknown | ts.TypeFlags.Instantiable) || type.isUnionOrIntersection()) continue;
  found.push(head + ", but " + base + ' exports "' + camel + '" and it is not a function (its type is ' + checker.typeToString(type) + ")");
}
if (found.length) { for (const f of found) process.stderr.write(f + "\n"); process.exit(8); }
JS
case "$rc" in
  0) ;;
  8) echo "build refused by the entry-export check (exit 1: the workflow source does not export what its ABI entries call)" >&2; exit 1 ;;
  *) unmeasured "the entry-export check could not run (exit $rc, see above)" ;;
esac

# The plugin, and WHICH plugin (cleat#3897). CLEAT_SHIMS_OFF and CLEAT_FAULT are the two the plugin crate reads with option_env!, so they are what
# this script keys the plugin on; the other switches below are esbuild defines (RUSTFLAGS and build.rs inputs are not part of the key). A build that sets either is a red control, and its plugin must never be
# the file an ordinary build reuses: a shipped build keeps `$W/cleat-plugin.wasm`, a control build gets `$W/cleat-plugin.control-<k>.wasm`,
# <k> naming the variant. Beside each managed file, `<file>.variant` records which variant it was built as, and the file is rebuilt when
# that is not the variant asked for, so a file left by a build before this existed (no stamp), or by an interrupted one, is never trusted.
# A supplied PLUGIN is used as is: this script neither builds nor stamps it, so a plugin switch beside it could not reach it: exit 2.
variant_id=shipped
vk=""
if [ -n "${CLEAT_SHIMS_OFF:-}${CLEAT_FAULT:-}" ]; then
  vout=$(python3 - "${CLEAT_SHIMS_OFF:-}" "${CLEAT_FAULT:-}" <<'PY'
import hashlib, json, sys
vid = json.dumps([sys.argv[1], sys.argv[2]])   # one JSON string per value, so two different pairs never share an id
print(hashlib.sha256(vid.encode()).hexdigest()[:16], vid)
PY
  ) || unmeasured "naming the plugin variant failed"
  vk=${vout%% *}; variant_id=${vout#* }
fi
plugin_state=supplied
variant_shown=$variant_id
if [ -n "${PLUGIN:-}" ]; then
  [ -z "$vk" ] || unmeasured "PLUGIN is set, so it is used as is and CLEAT_SHIMS_OFF / CLEAT_FAULT cannot reach it: unset PLUGIN, or the switch"
  [ -f "$PLUGIN" ] || unmeasured "PLUGIN=$PLUGIN is not a file"
  variant_shown=unknown   # this script did not build it and cannot tell which variant it is
else
  PLUGIN=$W/cleat-plugin.wasm
  [ -z "$vk" ] || PLUGIN=$W/cleat-plugin.control-$vk.wasm
  stamp="$PLUGIN.variant"
  # Rebuilt when its sources are newer than the initialised module, when it is not the variant asked for, or on request.
  newer=""
  if [ -f "$PLUGIN" ]; then
    newer=$(find "$PLUGIN_DIR/src" "$PLUGIN_DIR/Cargo.toml" "$PLUGIN_DIR/Cargo.lock" "$PLUGIN_DIR/vendor/rquickjs-sys" "$ROOT/crates/cleat-sdk/src" -newer "$PLUGIN" -type f -print -quit)
  fi
  have=$(cat "$stamp" 2>/dev/null || true)
  plugin_state=reused
  if [ -n "${REBUILD_PLUGIN:-}" ] || [ ! -f "$PLUGIN" ] || [ "$have" != "$variant_id" ] || [ -n "$newer" ]; then
    plugin_state=rebuilt
    rm -f "$stamp"   # before the build, written after it: a build that stops half way leaves a file nothing will trust
    # --remap-path-prefix keeps the cargo home directory (a user's name) out of the module's panic-location strings.
    # No `|| true`: a failed compile must stop the build, not fall through to a stale artefact.
    ( cd "$PLUGIN_DIR" && RUSTFLAGS="${RUSTFLAGS:-} --remap-path-prefix=${CARGO_HOME:-$HOME/.cargo}=/cargo" \
        cargo build --locked --target wasm32-wasip1 --release ) || unmeasured "building crates/cleat-js-plugin failed"
    "$J" init-plugin --deterministic "$PLUGIN_DIR/target/wasm32-wasip1/release/cleat_js_plugin.wasm" -o "$PLUGIN" \
      || unmeasured "javy init-plugin failed"
    printf '%s\n' "$variant_id" > "$stamp"
  fi
fi
echo "plugin: $PLUGIN ($variant_shown; $plugin_state)"
if [ ! -x "$LINK_DIR/target/release/cleat-js-link" ]; then
  ( cd "$LINK_DIR" && cargo build --locked --release ) || unmeasured "building crates/cleat-js-link failed"
fi

define=()
[ -z "${SUSPEND_MODE:-}" ] || define+=(--define:SUSPEND_MODE="\"$SUSPEND_MODE\"")
[ -z "${RESULT_CANONICAL:-}" ] || define+=(--define:RESULT_CANONICAL="$RESULT_CANONICAL")
[ -z "${NAN_POLICY:-}" ] || define+=(--define:NAN_POLICY="\"$NAN_POLICY\"")
# builtins.ts's block switch. The value is a comma list of block names ([a-z0-9-]); anything else is refused rather than spliced
# into a define.
if [ -n "${CLEAT_TS_BUILTINS_OFF:-}" ]; then
  [[ "$CLEAT_TS_BUILTINS_OFF" =~ ^[a-z0-9,-]+$ ]] || unmeasured "CLEAT_TS_BUILTINS_OFF must be a comma list of block names ([a-z0-9-]), got '$CLEAT_TS_BUILTINS_OFF'"
  define+=(--define:CLEAT_TS_BUILTINS_OFF="\"$CLEAT_TS_BUILTINS_OFF\"")
fi
# Source maps (SOURCEMAP=0 turns them off): esbuild writes an external map; it is trimmed to {sources, mappings} and
# APPENDED to the bundle as a global, after everything else, so no line number of the bundle moves. The SDK uses it to
# turn `function.mjs:L:C` into `src.ts:L:C`.
smflag=(--sourcemap=external --sources-content=false)
[ "${SOURCEMAP:-1}" != "0" ] || smflag=()
npx esbuild "$entry" --bundle --format=esm --target=es2020 ${define[@]+"${define[@]}"} ${smflag[@]+"${smflag[@]}"} \
  --alias:@cleat/ts="$HERE/index.ts" --outfile="$W/$out.js" --log-level=warning || unmeasured "esbuild failed"
# Path hygiene (cleat#3833), ALWAYS: esbuild writes a `// <path>` comment above each file it bundles, relative to this
# directory, and Javy embeds the whole bundle in the module as `javy_source`. For a source outside this repository that
# comment is a run of `../` whose length is the distance between the two, so the same source built in two places was two
# different modules. Every file is relabelled by ONE function, used for those comments and for the source map alike, so a
# label never depends on where the file lives:
#   under the source root        -> relative to it           (src/orders.ts)
#   under this toolchain dir     -> relative to this dir     (index.ts, node_modules/...)
#   reached through node_modules -> from that segment on     (node_modules/zod/lib/index.js, wherever it is hoisted)
#   anything else                -> external/<file name>
#     (that last label keeps only the file NAME, so two such files of one name in different directories carry the same label.
#     Measured: the bundle is still correct, since each module is its own `__commonJS` call with its own variable and
#     its own code. What is lost is telling the two apart in a `// <label>` comment or a source-map `sources` entry.)
# REAL paths on every side: on macOS /var is a symlink to /private/var, the source root comes from `pwd` (logical) and
# esbuild reports the real path, so comparing them as written never matches.
SOURCEMAP=${SOURCEMAP:-1} python3 - "$W/$out.js" "$W/$out.js.map" <<'PY' || unmeasured "relabelling the bundle's paths failed"
import json, os, re, sys
js, mp = sys.argv[1:3]
here = os.path.realpath(os.getcwd())
root = os.path.realpath(os.environ.get("SRC_ROOT", here))
def under(a, d):
    r = os.path.relpath(a, d)
    return None if r == ".." or r.startswith(".." + os.sep) else r
def label(a):
    a = os.path.realpath(a)
    r = under(a, root)
    if r is not None:
        return r
    r = under(a, here)
    if r is not None:
        return r
    parts = a.split(os.sep)
    if "node_modules" in parts:
        return "/".join(parts[parts.index("node_modules"):])
    return "external/" + os.path.basename(a)
src = open(js).read()
# esbuild resolves these against its working directory, which is this one.
def comment(m):
    p = os.path.join(here, m.group(1))
    return "// " + label(p) if os.path.isfile(p) else m.group(0)
src = re.sub(r"(?m)^// (\S.*)$", comment, src)
# A CommonJS (or lazily initialised ESM) dependency is wrapped as `__commonJS({ "<path>"(exports, module) { ... } })`: the
# module's KEY is the same relative path, so it needs the same label.
def wrapped(m):
    p = os.path.join(here, m.group(2))
    return m.group(1) + '"' + label(p) + '"' + m.group(3) if os.path.isfile(p) else m.group(0)
src = re.sub(r'(?m)^(\s*)"([^"\n]+\.(?:[cm]?[jt]sx?|json))"(\()', wrapped, src)
if os.environ.get("SOURCEMAP", "1") != "0":
    m = json.load(open(mp))
    base = os.path.dirname(mp)
    srcs = [label(os.path.join(base, x)) for x in m["sources"]]
    # esbuild's own comment: the map is carried in-bundle instead, APPENDED after everything else so no line number of the
    # bundle moves. The SDK uses it to turn `function.mjs:L:C` into `src.ts:L:C`.
    src = re.sub(r"\n?//# sourceMappingURL=.*\n?$", "\n", src)
    payload = json.dumps({"s": srcs, "m": m["mappings"]}, separators=(",", ":"))
    src = src + "globalThis.__cleat_sm = " + json.dumps(payload) + ";\n"
    print(f"source map embedded: {len(payload):,} bytes for {len(srcs)} source file(s)")
open(js, "w").write(src)
PY

# WIT world and link pairs from the ABI entry names.
wit="$W/$out.wit"; pairs=()
{ echo "package cleat:ts;"; echo "world w {"; } > "$wit"
IFS=',' read -ra E <<< "$entries"
for e in "${E[@]}"; do k=${e//_/-}; echo "  export $k: func();" >> "$wit"; pairs+=("$e=$k"); done
echo "}" >> "$wit"

# -C deterministic: fixed clocks and a zero RNG during Wizer pre-initialisation, so identical source gives identical
# bytes (without it two builds of one bundle differ in 3 bytes of a pre-initialised data segment).
"$J" build "$W/$out.js" -C plugin="$PLUGIN" -C deterministic="${JAVY_DETERMINISTIC:-y}" -C wit="$wit" -C wit-world=w \
  -o "$W/$out.javy.wasm" || unmeasured "javy build failed"
"$LINK_DIR/target/release/cleat-js-link" "$W/$out.javy.wasm" "$W/$out.linked.wasm" "${pairs[@]}" || unmeasured "cleat-js-link failed"
# The engine pin: what this module carries, computed from the real artefacts (nothing typed). QuickJS comes from the
# plugin's lockfile, the plugin and SDK by content hash. A rebuild with any of them changed is a different pin. The SDK is
# index.ts followed by builtins.ts (cleat#4184): the prelude is part of what every module carries, so a change to it is a
# different pin. pin_version stays 1: the field is an opaque string to its readers.
python3 - "$J" "$PLUGIN" "$W/$out.pin.json" "${JAVY_DETERMINISTIC:-y}" "$PLUGIN_DIR/Cargo.lock" "$HERE/index.ts" "$HERE/builtins.ts" <<'PY' || unmeasured "computing the engine pin failed"
import hashlib, json, re, subprocess, sys
javy, plugin, out, det, lockfile, sdk, builtins = sys.argv[1:8]
sha = lambda p: hashlib.sha256(open(p, "rb").read()).hexdigest()
sha_sdk = lambda: hashlib.sha256(open(sdk, "rb").read() + open(builtins, "rb").read()).hexdigest()
lock = open(lockfile).read()
qjs = re.search(r'name = "rquickjs-core"\nversion = "([^"]+)"', lock).group(1)
json.dump({"pin_version": 1, "javy": subprocess.check_output([javy, "--version"], text=True).strip(), "rquickjs_core": qjs,
           "plugin_sha256": sha(plugin), "sdk_sha256": sha_sdk(), "deterministic_build": det == "y"},
          open(out, "w"), sort_keys=True, indent=1)
PY
( cd "$ROOT" && go run ./cmd/cleat-ts-meta -in "$HERE/$W/$out.linked.wasm" -out "$HERE/$W/$out.wasm" -name "$out" \
    -entries "$entries" -language javascript -source "$SRC_ABS" -pin "$HERE/$W/$out.pin.json" ) || unmeasured "cmd/cleat-ts-meta failed"
# The start-input schema (cleat#5320): `<wasm>.schema.json`, keyed by ABI entry, the file Go and Python builds write beside their
# module and the deploy reads (`cleat deploy`, `cleatctl deploy workflow`). An entry whose input type the emitter cannot read
# EXACTLY is left out of it, and the entry starts untyped. The sidecar is removed first so a build that writes none cannot leave
# an earlier build's behind, here or in OUT_DIR. Exit 2 is "could not run" and stops the build; any other failure is a warning:
# the module is complete and merely unvalidated, which is what every build before this one produced.
schema="$W/$out.wasm.schema.json"
rm -f "$schema"
rc=0
node schema-emitter.mjs "$SRC_ABS" "$exports_file" "$schema" "$HERE/index.ts" || rc=$?
case "$rc" in
  0) ;;
  2) unmeasured "the entry-point schema emitter could not run (see above)" ;;
  *) echo "warning: the entry-point schema emitter failed (exit $rc); building without a schema" >&2; rm -f "$schema" ;;
esac
if [ -n "${OUT_DIR:-}" ]; then
  mkdir -p "$OUT_DIR" && rm -f "$OUT_DIR/$out.wasm.schema.json" && cp "$W/$out.wasm" "$OUT_DIR/$out.wasm"
  if [ -f "$schema" ]; then cp "$schema" "$OUT_DIR/$out.wasm.schema.json"; fi
fi
echo "built $W/$out.wasm $(wc -c < "$W/$out.wasm" | tr -d ' ') bytes"
if [ -f "$schema" ]; then echo "schema $schema"; fi
