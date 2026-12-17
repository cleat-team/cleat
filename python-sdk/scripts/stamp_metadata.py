#!/usr/bin/env python3
"""Post-compile metadata stamping for cleat Python WASM workflows.

Reads a compiled WASM binary and injects (or replaces) the "cleat.metadata"
custom section with workflow identity information. The host can read this
metadata without instantiating the module, enabling tools like "cleat deploy"
to validate and insert into workflow_defs.

Usage:
    python stamp_metadata.py <wasm_file> \\
        --name PlaceOrder \\
        --version 3 \\
        --min-version 1 \\
        --abi-version 1 \\
        --plugin-deps '{"llm": ">=1.2.0"}' \\
        [--output <output.wasm>]

Environment variable alternative:
    CLEAT_WORKFLOW_NAME=PlaceOrder \\
    CLEAT_WORKFLOW_VERSION=3 \\
    CLEAT_MIN_COMPATIBLE_VERSION=1 \\
    CLEAT_ABI_VERSION=1 \\
    CLEAT_PLUGIN_DEPS='{"llm": ">=1.2.0"}' \\
    python stamp_metadata.py <wasm_file>

Reproducible timestamps:
    SOURCE_DATE_EPOCH=1700000000 python stamp_metadata.py <wasm_file>

    SOURCE_DATE_EPOCH pins `created_at` to an integer number of seconds since
    the Unix epoch (https://reproducible-builds.org/specs/source-date-epoch/).
    Without it `created_at` is the current time, so two runs of the same input
    never produce the same bytes; with it the metadata -- and therefore the
    whole stamped module -- is reproducible.

This script does NOT require componentize-py. It is run AFTER the WASM
compilation step as a post-processing stage.
"""

import argparse
import ast
import json
import os
import sys
from datetime import datetime, timezone

# WASM constants
SECTION_ID_CUSTOM = 0x00
SECTION_NAME = "cleat.metadata"
WASM_MAGIC = b"\x00asm"
WASM_VERSION = b"\x01\x00\x00\x00"

# cleat#2936. A Component Model binary (componentize-py's actual output for
# this SDK) shares the core module's 4-byte magic above, but encodes what
# follows differently: a u16 LE version (bytes 4-5) and a u16 LE "layer"
# field (bytes 6-7), fixed at 1 for a component. A core module's version 1
# fits entirely in the low u16, which is why WASM_VERSION above reads 0x0000
# in that same high half -- it is reading a core module's zero layer, not a
# byte the spec leaves unused. See
# https://github.com/WebAssembly/component-model/blob/main/design/mvp/Binary.md.
# The version field itself is deliberately not pinned to one value: it read
# 13 (0x0d 0x00) in a real componentize-py artifact
# (tests/plugin-harness/testdata/pythonworkflow/call_all_plugins.wasm), and
# nothing promises it will not move again. find_custom_section below only
# ever inspects custom sections (id 0), which this format and the core
# module format frame identically -- verified by hand-walking all 642
# top-level sections of that same artifact and landing exactly at EOF -- so
# accepting either header is sufficient there.
COMPONENT_LAYER = b"\x01\x00"


def encode_uleb128(value: int) -> bytes:
    """Encode an integer as unsigned LEB128 varint."""
    result = bytearray()
    while True:
        b = value & 0x7F
        value >>= 7
        if value != 0:
            b |= 0x80
        result.append(b)
        if value == 0:
            break
    return bytes(result)


def decode_uleb128(data: bytes, offset: int) -> tuple[int, int]:
    """Decode an unsigned LEB128 varint starting at offset.
    Returns (value, bytes_consumed).
    """
    result = 0
    shift = 0
    consumed = 0

    # SIM113 suggests enumerate() for `consumed`. Suppressed on the increment
    # below: `consumed` is not a loop index, it is a byte count this function
    # returns, and the loop exits early via `return result, consumed`.
    # enumerate(..., start=1) yields the same numbers while making the returned
    # value look incidental to the iteration rather than the point of it.
    for i in range(offset, len(data)):
        b = data[i]
        consumed += 1  # noqa: SIM113
        result |= (b & 0x7F) << shift
        if b & 0x80 == 0:
            return result, consumed
        shift += 7
        if shift > 63:
            raise ValueError(
                f"invalid WASM binary at offset {offset}: corrupted section length encoding"
            )

    raise ValueError(f"invalid WASM binary at offset {offset}: truncated section length encoding")


def build_custom_section(name: str, payload: bytes) -> bytes:
    """Build a complete WASM custom section (section ID 0x00)."""
    name_bytes = name.encode("utf-8")
    name_len = encode_uleb128(len(name_bytes))
    full_payload = name_len + name_bytes + payload
    payload_len = encode_uleb128(len(full_payload))
    return bytes([SECTION_ID_CUSTOM]) + payload_len + full_payload


def find_custom_section(wasm_bytes: bytes, name: str) -> tuple[bytes | None, int, int]:
    """Find a custom section in a WASM binary.

    Returns (payload, section_start, section_end) or (None, 0, 0) if not found.
    section_start and section_end are the byte offsets of the entire section
    (including section ID and length).
    """
    if len(wasm_bytes) < 8:
        return None, 0, 0

    if wasm_bytes[:4] != WASM_MAGIC:
        raise ValueError("not a valid WASM file (bad magic number)")

    if wasm_bytes[4:8] != WASM_VERSION and wasm_bytes[6:8] != COMPONENT_LAYER:
        raise ValueError(
            "unsupported WASM header (not a core module v1 or a Component Model layer-1 binary)"
        )

    offset = 8
    name_bytes = name.encode("utf-8")

    while offset < len(wasm_bytes):
        section_id = wasm_bytes[offset]
        section_start = offset
        offset += 1

        if offset >= len(wasm_bytes):
            break

        payload_len, consumed = decode_uleb128(wasm_bytes, offset)
        if consumed == 0:
            raise ValueError("Invalid LEB128 section length")
        offset += consumed

        section_end = offset + payload_len

        if offset + payload_len > len(wasm_bytes):
            raise ValueError("Section extends beyond end of WASM binary")

        if section_id == SECTION_ID_CUSTOM:
            # Try to read the section name
            name_len, nc = decode_uleb128(wasm_bytes, offset)
            if nc > 0:
                name_start = offset + nc
                name_end = name_start + name_len
                if name_end <= offset + payload_len:
                    section_name = wasm_bytes[name_start:name_end]
                    if section_name == name_bytes:
                        return wasm_bytes[name_end:section_end], section_start, section_end

        offset += payload_len

    return None, 0, 0


def inject_metadata(wasm_bytes: bytes, meta: dict) -> bytes:
    """Inject (or replace) a cleat.metadata custom section in a WASM binary."""
    json_payload = json.dumps(meta, ensure_ascii=False, separators=(",", ":")).encode("utf-8")

    # For simplicity: if section exists, reconstruct without it.
    existing_payload, s_start, s_end = find_custom_section(wasm_bytes, SECTION_NAME)
    if existing_payload is not None:
        wasm_bytes = wasm_bytes[:s_start] + wasm_bytes[s_end:]

    new_section = build_custom_section(SECTION_NAME, json_payload)
    return wasm_bytes + new_section


def read_metadata(wasm_bytes: bytes) -> dict | None:
    """Read cleat.metadata from a WASM binary, returning the parsed JSON dict."""
    payload, _, _ = find_custom_section(wasm_bytes, SECTION_NAME)
    if payload is None:
        return None
    return json.loads(payload.decode("utf-8"))


# cleat#4526 -- which plugins does the workflow call?
#
# A Python workflow's plugin names are read from its source with ``ast``, never with text matching, so a call in a
# comment or a docstring costs nothing. The result is the names passed as string literals (a hard dependency the
# deploy gate can check) and the call sites whose plugin could not be read (``plugin_deps_unknown``, which no gate
# checks and deploy says so).
#
# This file is stdlib-only and imports nothing from cleat_sdk, and that is load-bearing: build_wasm.py runs it with
# no PYTHONPATH, and a failure here is non-fatal, so an import of cleat_sdk would ship a module with NO
# cleat.metadata at all while the build exits 0. PLUGIN_METHODS is therefore a literal, read off
# cleat_sdk/host_calls.py by its author, and python-sdk/tests/test_plugin_deps_scan.py keeps it honest.

# HostCalls methods whose FIRST parameter is the plugin's name. wait_for_event is here because the engine routes
# every attempt of a wait through the same plugin call a plugin_call makes (engine/wait_for_event.go).
PLUGIN_METHODS = (
    "plugin_call",
    "plugin_call_streaming",
    "plugin_call_typed",
    "wait_for_event",
    "wait_for_event_ms",
)

_PLUGIN_NAME_KEYWORDS = ("plugin_name", "plugin")
_MAX_UNKNOWN_BYTES = 80


def _clip(text: str) -> str:
    return text if len(text) <= _MAX_UNKNOWN_BYTES else text[:_MAX_UNKNOWN_BYTES] + "..."


def _local_modules(tree: ast.AST, here: str, root: str, package_mode: bool = False) -> list:
    """Paths of the local modules ``tree`` imports, resolved against ``here`` and kept inside ``root``."""
    found = []
    root_prefix = root.rstrip(os.sep) + os.sep

    def add(base: str, parts: list) -> None:
        if not parts:
            return
        # Importing a.b.c runs a/__init__.py and a/b/__init__.py first, so a plugin call there is part of the module.
        for i in range(1, len(parts)):
            init = os.path.realpath(os.path.join(base, *parts[:i], "__init__.py"))
            if os.path.isfile(init) and init.startswith(root_prefix):
                found.append(init)
        stem = os.path.join(base, *parts)
        for cand in (stem + ".py", os.path.join(stem, "__init__.py")):
            real = os.path.realpath(cand)
            if os.path.isfile(real) and real.startswith(root_prefix):
                found.append(real)
                return

    absolute_base = root if package_mode else here
    for node in ast.walk(tree):
        if isinstance(node, ast.Import):
            for alias in node.names:
                add(absolute_base, alias.name.split("."))
        elif isinstance(node, ast.ImportFrom):
            base = here if node.level else absolute_base
            for _ in range(max(node.level - 1, 0)):
                base = os.path.dirname(base)
            mod = node.module.split(".") if node.module else []
            add(base, mod)
            for alias in node.names:  # `from pkg import submodule`
                add(base, [*mod, alias.name])
    return found


class _PluginScan(ast.NodeVisitor):
    """Reads one module: literal names, unread call sites, and the second reading."""

    def __init__(self, base: str):
        self.base = base
        self.names = {}
        self.unknown = []
        self._matched_funcs = set()
        self._classes = []  # stack of sets of method names each enclosing class defines

    def _own_method(self, func: ast.Attribute) -> bool:
        # A call self.<m>(...) / cls.<m>(...) inside a class that itself defines <m> is the user's own method,
        # not the SDK's. Any other receiver is still counted: a stated limit.
        return (
            isinstance(func.value, ast.Name)
            and func.value.id in ("self", "cls")
            and any(func.attr in methods for methods in self._classes)
        )

    def visit_ClassDef(self, node: ast.ClassDef) -> None:
        defined = {
            n.name for n in node.body if isinstance(n, (ast.FunctionDef, ast.AsyncFunctionDef))
        }
        self._classes.append(defined)
        self.generic_visit(node)
        self._classes.pop()

    def visit_Call(self, node: ast.Call) -> None:
        func = node.func
        if isinstance(func, ast.Attribute) and func.attr in PLUGIN_METHODS:
            self._matched_funcs.add(id(func))
            if not self._own_method(func):
                arg = node.args[0] if node.args else None
                if arg is None:
                    for kw in node.keywords:
                        if kw.arg in _PLUGIN_NAME_KEYWORDS:
                            arg = kw.value
                if isinstance(arg, ast.Constant) and isinstance(arg.value, str) and arg.value:
                    self.names[arg.value] = True
                else:
                    shown = ast.unparse(arg) if arg is not None else ""
                    self.unknown.append(
                        f"{self.base}: {_clip(ast.unparse(func) + '(' + shown)})"
                    )
        self.generic_visit(node)

    def second_reading(self, tree: ast.AST) -> None:
        """Any other mention of a plugin-call method: ``pc = h.plugin_call``, passing it on. Over-reports on purpose."""
        seen = set()
        for node in ast.walk(tree):
            name = None
            if isinstance(node, ast.Attribute) and node.attr in PLUGIN_METHODS and id(node) not in self._matched_funcs:
                if self._own_method(node):
                    continue
                name = node.attr
            elif isinstance(node, ast.Name) and node.id in PLUGIN_METHODS:
                name = node.id
            if name and name not in seen:
                seen.add(name)
                self.unknown.append(f"{self.base}: {name} referenced but not read as a call")


def scan_plugin_deps(entry: str, source_root: str | None = None):
    """Return ``(names, unknown)`` for ``entry`` and the local modules it imports, transitively.

    Never raises: a module that cannot be read or parsed becomes one unknown entry carrying only the exception's
    TYPE (an OSError's text carries a machine path, which would put one in the artifact).
    """
    names = {}
    unknown = []
    root = os.path.realpath(source_root or os.path.dirname(os.path.abspath(entry)))
    entry = os.path.realpath(entry)
    todo = [entry]
    if source_root:
        root_prefix = root.rstrip(os.sep) + os.sep
        if not entry.startswith(root_prefix):
            return names, [f"{os.path.basename(entry)}: outside source root"]
        parent = os.path.dirname(entry)
        while parent != root:
            init = os.path.realpath(os.path.join(parent, "__init__.py"))
            if init.startswith(root_prefix) and os.path.isfile(init):
                todo.append(init)
            parent = os.path.dirname(parent)
    visited = set()
    while todo:
        path = todo.pop()
        if path in visited:
            continue
        visited.add(path)
        base = os.path.basename(path)
        try:
            with open(path, "rb") as fh:
                tree = ast.parse(fh.read(), filename=base)
        except Exception as exc:  # noqa: BLE001 -- the scan must never fail the stamp
            unknown.append(f"{base}: not scanned ({type(exc).__name__})")
            continue
        scan = _PluginScan(base)
        scan.visit(tree)
        scan.second_reading(tree)
        names.update(scan.names)
        unknown.extend(scan.unknown)
        for node in ast.walk(tree):
            wrapper = (
                isinstance(node, ast.ImportFrom)
                and (node.module or "").split(".")[0] == "cleat_sdk"
                and any(a.name == "Plugins" for a in node.names)
            ) or (isinstance(node, ast.Attribute) and node.attr == "Plugins")
            if wrapper:
                unknown.append(f"{base}: uses the SDK's Plugins wrapper; its plugin names are not extracted")
                break
        todo.extend(_local_modules(tree, os.path.dirname(path), root, bool(source_root)))
    return names, sorted(set(unknown))


def build_metadata(args: argparse.Namespace) -> dict:
    """Build the metadata dict from command-line args or environment variables."""

    # Environment variable fallbacks.
    def env_or_arg(env_var: str, arg_value):
        return arg_value if arg_value is not None else os.environ.get(env_var)

    name = env_or_arg("CLEAT_WORKFLOW_NAME", args.name) or "unknown"
    version = env_or_arg("CLEAT_WORKFLOW_VERSION", args.version)
    min_version = env_or_arg("CLEAT_MIN_COMPATIBLE_VERSION", args.min_version)
    abi_version = env_or_arg("CLEAT_ABI_VERSION", args.abi_version)
    plugin_deps_str = env_or_arg("CLEAT_PLUGIN_DEPS", args.plugin_deps)
    child_binding_policy = env_or_arg("CLEAT_CHILD_BINDING_POLICY", args.child_binding_policy) or ""
    language = env_or_arg("CLEAT_LANGUAGE", args.language)
    entry_points_str = env_or_arg("CLEAT_ENTRY_POINTS", args.entry_points)

    # Parse numeric values from env (they come as strings).
    version = int(version) if version is not None else 0
    min_version = int(min_version) if min_version is not None else 1
    abi_version = int(abi_version) if abi_version is not None else 1

    plugin_deps = {}
    if plugin_deps_str:
        try:
            plugin_deps = json.loads(plugin_deps_str)
            if not isinstance(plugin_deps, dict):
                plugin_deps = {}
        except (json.JSONDecodeError, TypeError):
            plugin_deps = {}

    # cleat#4526. Names the source passes as literals join the declared ones; a DECLARED constraint wins over the
    # scan's "*", and declared keys keep their document order. A caller that passes no --source (an older
    # build_wasm.py, a test building a Namespace by hand) gets exactly the metadata it always did.
    source = getattr(args, "source", None)
    plugin_deps_unknown = []
    if source:
        scanned, plugin_deps_unknown = scan_plugin_deps(source, getattr(args, "source_root", None))
        for scanned_name in sorted(scanned):
            plugin_deps.setdefault(scanned_name, "*")

    # SOURCE_DATE_EPOCH is the reproducible-builds convention
    # (https://reproducible-builds.org/specs/source-date-epoch/). Without it two
    # runs can never produce the same bytes, and a parity test comparing two
    # build paths (cleat#4549) would have to mask this field rather than compare
    # it. A bad value is a readable SystemExit, not a traceback: a bad
    # environment is not a finding about the workflow being stamped.
    when = datetime.now(timezone.utc)
    epoch = os.environ.get("SOURCE_DATE_EPOCH")
    if epoch:
        try:
            when = datetime.fromtimestamp(int(epoch), timezone.utc)
        except (ValueError, OverflowError, OSError) as exc:
            # fromtimestamp raises OverflowError/OSError as well as ValueError
            # for an out-of-range value; all three are the same user error.
            raise SystemExit(
                f"SOURCE_DATE_EPOCH must be an integer number of seconds, not {epoch!r} ({exc})"
            ) from None

    meta = {
        "workflow_name": name,
        "workflow_version": version,
        "min_compatible_version": min_version,
        "abi_version": abi_version,
        "plugin_deps": plugin_deps,
        "child_binding_policy": child_binding_policy,
        "sdk_language": "python",
        "sdk_version": "0.7.1",
        "created_at": when.strftime("%Y-%m-%dT%H:%M:%SZ"),
        "language": language or "python",
    }

    # cleat#2914. wasm.Metadata.EntryPoints ("entry_points" below -- the Go
    # field's json tag) exists so a worker can resolve which schema applies
    # without the caller naming it (cmd/cleat-worker/setup.go's
    # determineEntryPoint, case 2: exactly one declared entry point resolves
    # on its own). Until this, Python never stamped it at all, so a deployed
    # Python workflow fell through to determineEntryPoint's THIRD case --
    # firstHandleExport, which scans the WASM export section for a name
    # prefixed "handle_". componentize-py's Component Model output exports
    # exactly "run" and "run-deferred" (wit/cleat.wit's cleat-workflow
    # world), neither prefixed that way, so the scan always came back empty
    # and entry-point resolution failed outright for every Python
    # deployment unless a caller supplied __entry_point explicitly -- which
    # meant cleat#2914's own schema, however accurate, could never be looked
    # up by cleat-worker's validation path (server.go's
    # def.EntryPointSchemas[entryPoint] lookup needs a resolved entryPoint
    # first). This stamps the single name cleat_sdk.jsonschema_emitter
    # already uses as that schema's map key, so the two can never disagree.
    #
    # The Go doc comment on EntryPoints describes it as naming "the WASM
    # exports a caller may start this workflow at" -- true for a core-module
    # build (Go/Rust/Java/AssemblyScript), where each entry point really is
    # its own export. It is not literally true of a Component Model binary,
    # which exports one "run" regardless of how many `@cleat_entry`
    # functions exist in source; the value here is the entry's LOGICAL name
    # (`@cleat_entry("X")`'s X, or the Python function name with no
    # explicit one), used only to key a schema and to disambiguate --
    # exactly what determineEntryPoint actually needs, never a literal WASM
    # export name lookup. cmd/cleat build --target python only ever builds
    # one entry function per artifact today, so there is exactly one name to
    # stamp; a future multi-entry Python build would need its own resolution
    # story (the __cleat_entry__ dispatch key entry.py's _select already
    # supports is a different field name from __entry_point, and nothing
    # currently reconciles the two) -- out of scope here, filed as cleat#2937
    # rather than guessed at. cleat#2936 (this stamp did not survive on a
    # real Component Model binary at all) is fixed -- see COMPONENT_LAYER
    # above -- so this now reaches a real componentize-py artifact.
    if entry_points_str:
        meta["entry_points"] = [p for p in entry_points_str.split(",") if p]

    # Only when non-empty, so the keys of a source with no unreadable plugin call are unchanged.
    if plugin_deps_unknown:
        meta["plugin_deps_unknown"] = plugin_deps_unknown

    return meta


def main():
    parser = argparse.ArgumentParser(
        description="Stamp cleat metadata into a compiled WASM workflow binary",
        epilog="SOURCE_DATE_EPOCH pins created_at to a reproducible Unix timestamp.",
    )
    parser.add_argument("wasm_file", help="Path to compiled WASM file")
    parser.add_argument("--name", help="Workflow name (or CLEAT_WORKFLOW_NAME env var)")
    parser.add_argument(
        "--version", type=int, help="Workflow version (or CLEAT_WORKFLOW_VERSION env var)"
    )
    parser.add_argument(
        "--min-version",
        type=int,
        help="Min compatible version (or CLEAT_MIN_COMPATIBLE_VERSION env var)",
    )
    parser.add_argument(
        "--abi-version", type=int, help="ABI version (or CLEAT_ABI_VERSION env var)"
    )
    parser.add_argument(
        "--plugin-deps", help="Plugin dependencies JSON (or CLEAT_PLUGIN_DEPS env var)"
    )
    parser.add_argument(
        "--child-binding-policy",
        default=None,
        dest="child_binding_policy",
        help="Child binding policy (or CLEAT_CHILD_BINDING_POLICY env var)",
    )
    parser.add_argument(
        "--entry-points",
        dest="entry_points",
        help="Comma-separated entry point names (or CLEAT_ENTRY_POINTS env var); cleat#2914",
    )
    parser.add_argument(
        "--source",
        help="The workflow's entry .py file. Its plugin calls (and those of the local modules it imports) are "
        "read and recorded in plugin_deps / plugin_deps_unknown (cleat#4526). There is no environment fallback.",
    )
    parser.add_argument("--source-root", help="Import root for plugin scanning in package builds")
    parser.add_argument("--output", "-o", help="Output WASM path (default: overwrite input)")
    parser.add_argument(
        "--language",
        help="Source language for the WASM binary (or CLEAT_LANGUAGE env var)",
    )
    parser.add_argument(
        "--read", action="store_true", help="Read and display metadata instead of writing"
    )
    parser.add_argument("--verbose", "-v", action="store_true", help="Verbose output")

    args = parser.parse_args()

    with open(args.wasm_file, "rb") as f:
        wasm_bytes = f.read()

    # Read-only mode.
    if args.read:
        try:
            meta = read_metadata(wasm_bytes)
        except ValueError as e:
            print(f"Error reading {args.wasm_file}: {e}", file=sys.stderr)
            sys.exit(1)
        if meta is None:
            print(f"No '{SECTION_NAME}' section found in {args.wasm_file}")
            sys.exit(1)
        print(json.dumps(meta, indent=2))
        return

    # Build and inject metadata.
    meta = build_metadata(args)
    try:
        modified = inject_metadata(wasm_bytes, meta)
    except ValueError as e:
        print(f"Error processing {args.wasm_file}: {e}", file=sys.stderr)
        sys.exit(1)

    output = args.output or args.wasm_file

    with open(output, "wb") as f:
        f.write(modified)

    if args.verbose:
        print(f"Stamped metadata into {output}")
        print(f"  workflow_name:        {meta['workflow_name']}")
        print(f"  workflow_version:     {meta['workflow_version']}")
        print(f"  min_compatible_version: {meta['min_compatible_version']}")
        print(f"  abi_version:          {meta['abi_version']}")
        if meta["child_binding_policy"]:
            print(f"  child_binding_policy: {meta['child_binding_policy']}")
        if meta["plugin_deps"]:
            print(f"  plugin_deps:          {meta['plugin_deps']}")
        original_size = len(wasm_bytes)
        new_size = len(modified)
        print(f"  Size: {original_size} bytes -> {new_size} bytes (+{new_size - original_size})")
    else:
        print(f"Stamped cleat metadata into {output}")


if __name__ == "__main__":
    main()
