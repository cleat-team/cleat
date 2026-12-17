"""Stamp cleat metadata and a source digest into an already-compiled Python WASM module.

``cleat build --target python`` does three post-compile things after componentize-py
produces the component: it stamps ``cleat.metadata``, appends a ``source_digest``
over the workflow's source, and writes a ``<wasm>.schema.json`` sidecar. This
module performs exactly those three steps from Python alone, so a Python project
needs no Go toolchain to finish a build (cleat#4549).

It does NOT compile. ``componentize-py`` stays in ``python-sdk/scripts/build_wasm.py``,
which writes the component this module stamps::

    python-sdk/scripts/build_wasm.py --entry hello_workflow.py:hello -o out/hello.wasm
    python -m cleat_sdk.build --wasm out/hello.wasm --entry hello_workflow.py:hello

The Go CLI and this module are kept in parity by
``cmd/cleat/a_python_build_and_the_python_sdk_stamp_the_same_artifacts_test.go``:
both run on one fixture and must produce byte-identical metadata and an identical
``<wasm>.schema.json``. Every function below names the Go counterpart it mirrors so
the two can be read side by side.

The byte comparison turns on one subtle rule. With a digest stamped, the CLI's
``wasm.SetMetadataField`` decodes the payload into ``map[string]json.RawMessage`` and
re-encodes it, which sorts the TOP-LEVEL keys and preserves each value SEMANTICALLY
rather than byte-for-byte: ``wasm/metadata.go`` says so itself, and the re-encode
compacts interior whitespace inside a value. The values survive here byte for byte
only because ``stamp_metadata.py`` writes compact JSON, so the top-level key order is
the one thing digest stamping changes. ``stamp_source_digest`` below therefore sorts
the top level only -- a recursive sort would re-order ``plugin_deps`` and drift.
"""

from __future__ import annotations

import argparse
import hashlib
import importlib.metadata
import importlib.util
import json
import os
import re
import subprocess
import sys
from pathlib import Path

from ._build_entry import resolve_package_entry

# The first line of the hashed text, so a future format change can never compare a
# new digest against an old one. Mirrors cmd/cleat/build_python.go's
# pythonSourceDigestVersion.
SOURCE_DIGEST_VERSION = "cleat-python-source-v1"

# Directories the source walk never descends into, and the file extension it reads.
# Mirrors pythonSourceFiles (cmd/cleat/build_python.go).
SKIP_DIRS = frozenset({"__pycache__", "venv", "node_modules"})

# How long a child process may run. The stamping steps are fast; this is a bound,
# not a schedule.
CHILD_TIMEOUT = 300


class Toolchain:
    """The three version strings the digest binds besides the source.

    Mirrors Go's pythonToolchain (cmd/cleat/build_python.go).
    """

    def __init__(self, sdk: str, python: str, componentize_py: str):
        self.sdk = sdk
        self.python = python
        self.componentize_py = componentize_py


def _package_dir() -> Path:
    """The directory this module's package lives in (``.../cleat_sdk``)."""
    return Path(__file__).resolve().parent


def import_root() -> Path:
    """The directory that must be on ``sys.path`` for ``import cleat_sdk`` to work.

    True in both layouts: a checkout's ``python-sdk/`` and an installed wheel's
    ``site-packages/`` are each the package directory's parent.
    """
    return _package_dir().parent


def stamp_script() -> tuple[Path, Path | None]:
    """Locate ``stamp_metadata.py`` and, in a checkout, the SDK root.

    Two layouts exist, as build_wasm.py's SdkLayout documents: an installed wheel
    ships the script at ``cleat_sdk/_build/stamp_metadata.py``; a checkout keeps it
    at ``<sdk>/scripts/stamp_metadata.py``. The SDK root is returned only for the
    checkout case, because that is the case in which the source tree -- not the
    installed distribution -- is what describes the build (mirrors
    execPythonToolchain's sdkDir: "" means "use the installed package").

    Neither layout present is exit status 2, not 1: this is a failure of the
    SETTING (no stamp script to run), not a finding about the module being stamped.
    """
    package = _package_dir()
    installed = package / "_build" / "stamp_metadata.py"
    if installed.is_file():
        return installed, None
    checkout = package.parent / "scripts" / "stamp_metadata.py"
    if checkout.is_file():
        return checkout, package.parent
    sys.stderr.write(
        "Error: cannot find stamp_metadata.py; looked at "
        f"{installed} (installed layout) and {checkout} (checkout layout).\n"
        "Reinstall cleat-sdk, or run this from a checkout's python-sdk directory.\n"
    )
    raise SystemExit(2)


def entry_point_schema(py_file: str, func_name: str, root: str = "", module: str = "") -> tuple[str, bytes]:
    """The entry point's logical name and the emitter's verbatim stdout.

    Mirrors computePythonEntryPointSchema (cmd/cleat/build_python.go): shell out to
    ``cleat_sdk.jsonschema_emitter`` and accept its stdout unmodified -- that is
    exactly what the Go CLI writes as the ``<wasm>.schema.json`` sidecar. The name is
    the single key of the emitted document; more than one is an error, as it is in Go.
    """
    env = dict(os.environ)
    # Last entry wins in the child's environment, which is how the Go CLI installs
    # its own PYTHONPATH (computePythonEntryPointSchema appends it to os.Environ).
    env["PYTHONPATH"] = str(import_root())
    argv = [sys.executable, "-m", "cleat_sdk.jsonschema_emitter", py_file, func_name]
    if root:
        argv.extend(["--path", root, "--module", module])
    result = subprocess.run(
        argv,
        capture_output=True,
        env=env,
        timeout=CHILD_TIMEOUT,
    )
    if result.returncode != 0:
        stderr = result.stderr.decode("utf-8", "replace").strip()
        raise RuntimeError(stderr or f"jsonschema_emitter exited {result.returncode}")
    try:
        schemas = json.loads(result.stdout)
    except ValueError as exc:
        raise RuntimeError(f"parsing cleat_sdk.jsonschema_emitter output: {exc}") from None
    # A JSON object is what Go's map[string]json.RawMessage demands; an array of one
    # would pass a bare len()==1 and then be keyed by an element rather than a name.
    if not isinstance(schemas, dict) or len(schemas) != 1:
        count = len(schemas) if hasattr(schemas, "__len__") else "no"
        raise RuntimeError(
            "cleat_sdk.jsonschema_emitter did not print exactly one entry point "
            f"(got {type(schemas).__name__} with {count} element(s))"
        )
    return next(iter(schemas)), result.stdout


def resolve_channel(flag_value: str, env) -> str:
    """Resolve ``--channel`` as the CLI does for the input a Python-only build has.

    Mirrors cmd/cleat/main.go:164-171: an empty ``--channel`` means ``stable`` when a
    database is configured and ``latest`` otherwise. That resolution happens AFTER
    flag parsing and BEFORE pythonStampEnv, so every real build stamps a non-empty
    ``child_binding_policy``. ``CLEAT_CHILD_BINDING_POLICY`` in the environment is
    NOT an input: the CLI only ever WRITES it, overwriting whatever the caller
    exported. build.py has no ``--db`` flag, so only the CLEAT_DATABASE_URL half of
    the rule applies -- which is the half a Python-only build runs under, and the
    reason this is not the whole rule.
    """
    if flag_value:
        return flag_value
    return "stable" if env.get("CLEAT_DATABASE_URL") else "latest"


def stamp_env(name: str, version: int, entry_points: str, channel: str) -> dict[str, str]:
    """The variables the stamp reads, exactly as pythonStampEnv builds them.

    Mirrors cmd/cleat/build_python.go's pythonStampEnv: the version is always
    present; the name, entry points and channel only when non-empty, because an empty
    value is not the same as an unset one to the stamping script.
    """
    env = {"CLEAT_WORKFLOW_VERSION": str(version)}
    if name:
        env["CLEAT_WORKFLOW_NAME"] = name
    if entry_points:
        env["CLEAT_ENTRY_POINTS"] = entry_points
    if channel:
        env["CLEAT_CHILD_BINDING_POLICY"] = channel
    return env


def stamp_metadata(wasm_path: str, env, source: str = "", source_root: str = "") -> None:
    """Run stamp_metadata.py in place, with ``env`` winning over the caller's.

    ``env`` must beat ``os.environ``: an exported CLEAT_CHILD_BINDING_POLICY has to
    lose to resolve_channel's answer, exactly as runBuildPython's os.Setenv
    overwrites it. The other direction would reintroduce a divergence only for users
    who happen to export the variable -- the case a developer hits last.

    DELIBERATE DIVERGENCE, documented in python-sdk/README.md: a stamping failure is
    fatal here (SystemExit, nothing stamped) and a non-fatal warning in
    build_wasm.py's own stamping. This module exists to stamp one artifact, so
    exiting 0 over an unstamped one would let a pipeline believe it was stamped;
    build_wasm.py treats stamping as an optional extra beside the compile it exists
    for.
    """
    script, _ = stamp_script()
    child_env = dict(os.environ)
    child_env.update(env)
    argv = [sys.executable, str(script), wasm_path, "--language", "python"]
    if source:
        # cleat#4526: the entry file, whose plugin calls the stamp reads.
        argv.extend(["--source", source])
    if source_root:
        argv.extend(["--source-root", source_root])
    result = subprocess.run(
        argv,
        capture_output=True,
        text=True,
        env=child_env,
        timeout=CHILD_TIMEOUT,
    )
    if result.returncode != 0:
        detail = result.stderr.strip() or result.stdout.strip()
        raise SystemExit(f"stamping metadata failed: {detail}")


def digest_entry_base(raw_file_arg: str) -> str:
    """The ``entry=`` base name: the raw argument's base name, never the resolved one.

    Mirrors pythonBuildDigest's ``filepath.Base(abs)`` where ``abs`` is
    ``filepath.Abs(pyFile)`` -- "the base name the USER gave, not the resolved
    target's". A symlinked entry file therefore records the name it was invoked under.
    """
    return os.path.basename(os.path.abspath(raw_file_arg))


def source_files(entry_dir: str) -> tuple[dict[str, bytes], Path]:
    """Every ``*.py`` under ``entry_dir``, recursively, keyed by slash-relative path.

    Mirrors pythonSourceFiles (cmd/cleat/build_python.go) field for field: the root is
    symlink-resolved; dot-prefixed entries and the SKIP_DIRS directories are pruned;
    symlinks and anything that is not a regular file are skipped rather than followed;
    only ``.py`` files are read.

    The resolved root is returned because the keys are relative to it. An empty set is
    an ERROR, not an empty map: a digest over no files would make two different
    sources compare equal, which is the one failure mode that silently keeps old code
    running.

    A directory that cannot be LISTED is an error too, for the same reason and one
    step earlier: ``os.walk``'s default ``onerror=None`` swallows the ``scandir``
    failure and omits the whole subtree, which would stamp a digest over a subset of
    the source. Go's ``WalkDir`` returns the error (the callback in
    ``pythonSourceFiles`` starts ``if walkErr != nil { return walkErr }``), so the
    walk here re-raises it and the caller treats a listing failure as a digest
    failure, exactly as the CLI warns and stamps none.
    """
    root = Path(entry_dir).resolve()
    if not root.is_dir():
        raise SystemExit(f"{root} is not a directory")
    files: dict[str, bytes] = {}

    def _raise(error: OSError) -> None:
        raise error

    # followlinks=False matches filepath.WalkDir, which does not follow a symlinked
    # directory; explicit pruning is the same on every supported Python.
    for dirpath, dirnames, filenames in os.walk(root, followlinks=False, onerror=_raise):
        dirnames[:] = [d for d in dirnames if not d.startswith(".") and d not in SKIP_DIRS]
        for name in filenames:
            if name.startswith("."):
                continue
            path = Path(dirpath) / name
            # is_symlink() first: is_file() follows the link and would admit a
            # symlink to a regular *.py, which the Go walk skips.
            if path.is_symlink() or not path.is_file():
                continue
            if path.suffix != ".py":
                continue
            files[path.relative_to(root).as_posix()] = path.read_bytes()
    if not files:
        raise SystemExit(f"no *.py files under {root}, so there is nothing to digest")
    return files, root


def _split_version(text: str, program: str) -> str:
    """Parse ``<program> <version>`` by fields, mirroring the Go parsers."""
    fields = text.split()
    if len(fields) >= 2 and fields[0] == program:
        return fields[1]
    raise SystemExit(f"cannot read a {program} version from {text.strip()!r}")


def _run_version(argv: list[str]) -> str:
    """Run a ``--version`` command and return its combined output."""
    try:
        result = subprocess.run(argv, capture_output=True, text=True, timeout=CHILD_TIMEOUT)
    except FileNotFoundError:
        raise SystemExit(f"{argv[0]} not found on PATH") from None
    if result.returncode != 0:
        raise SystemExit(f"{argv[0]} --version exited {result.returncode}")
    return result.stdout + result.stderr


def toolchain(sdk_root: Path | None) -> Toolchain:
    """The SDK, Python and componentize-py versions the digest records.

    Mirrors execPythonToolchain (cmd/cleat/build_python.go). ``sdk_root`` is the
    checkout the build resolved, or None when the installed package is authoritative;
    the version parses are the Go rules, not Python-shaped equivalents, so a rule the
    parity test never exercises cannot diverge.

    DELIBERATE DIVERGENCE, documented in python-sdk/README.md: the Go build records
    the ``python3`` on PATH (it shells through it); this module records the
    interpreter you ran it with (sys.executable). The documented form,
    ``python3 -m cleat_sdk.build``, makes them agree. In the installed layout ``sdk=``
    can differ too, for the same reason.
    """
    if sdk_root is not None:
        toml_path = Path(sdk_root) / "pyproject.toml"
        try:
            text = toml_path.read_text(encoding="utf-8")
        except OSError as exc:
            raise SystemExit(f"reading the SDK version from {toml_path}: {exc}") from None
        # Mirrors pythonSDKVersionFromPyproject: trim each line, require it to start
        # with `version`, then `=`, then a quoted non-empty value. `required-version`
        # is excluded because the trimmed line does not start with `version`.
        match = re.search(r'^\s*version\s*=\s*["\']([^"\']+)', text, re.MULTILINE)
        if not match:
            raise SystemExit(f"reading the SDK version from {toml_path}: no `version = ...` line")
        sdk = match.group(1)
    else:
        sdk = importlib.metadata.version("cleat-sdk")

    python = _split_version(_run_version([sys.executable, "--version"]), "Python")
    componentize_py = _split_version(
        _run_version(["componentize-py", "--version"]), "componentize-py"
    )
    return Toolchain(sdk=sdk, python=python, componentize_py=componentize_py)


def digest_runtime(runtime: str) -> str:
    """Canonicalise ``--runtime`` to the artifact KIND it selects.

    Mirrors pythonDigestRuntime: ``""`` and ``wasmtime`` name the same component,
    ``wazero`` a decomposed core module, and any other value is passed through so an
    unknown runtime cannot silently share a digest with a known one.
    """
    if runtime in ("", "wasmtime"):
        return "wasmtime"
    return runtime


def source_digest_text(
    entry_base: str,
    func_name: str,
    runtime: str,
    tc: Toolchain,
    files: dict[str, bytes],
) -> str:
    """The canonical text the digest hashes. Mirrors pythonSourceDigestText byte for byte.

    The path is length-prefixed -- ``file\\t<len>\\t<path>\\t<sha>`` -- so a path
    containing a tab or a newline cannot make one line ambiguous with another. The
    length is of the UTF-8 ENCODED path, because Go's ``%d`` on a string counts bytes.
    The text ends with a newline, after the last file line.
    """
    lines = [
        SOURCE_DIGEST_VERSION,
        f"sdk={tc.sdk}",
        f"python={tc.python}",
        f"componentize-py={tc.componentize_py}",
        f"runtime={digest_runtime(runtime)}",
        f"entry={entry_base}:{func_name}",
    ]
    for path in sorted(files):
        digest = hashlib.sha256(files[path]).hexdigest()
        lines.append(f"file\t{len(path.encode('utf-8'))}\t{path}\t{digest}")
    return "\n".join(lines) + "\n"


def source_digest(
    entry_base: str,
    func_name: str,
    runtime: str,
    tc: Toolchain,
    files: dict[str, bytes],
) -> str:
    """The sha256 of source_digest_text, lowercase hex. Mirrors pythonSourceDigest."""
    text = source_digest_text(entry_base, func_name, runtime, tc, files)
    return hashlib.sha256(text.encode("utf-8")).hexdigest()


_STAMP_MODULE = None


def _stamp_module():
    """Load stamp_metadata.py by path, so read/inject are the SAME code the CLI runs."""
    global _STAMP_MODULE
    if _STAMP_MODULE is None:
        script, _ = stamp_script()
        spec = importlib.util.spec_from_file_location("cleat_sdk_stamp_metadata", script)
        if spec is None or spec.loader is None:  # pragma: no cover - importlib contract
            raise SystemExit(f"cannot load {script}")
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        _STAMP_MODULE = module
    return _STAMP_MODULE


def stamp_source_digest(wasm_bytes: bytes, digest: str) -> bytes:
    """Set ``source_digest`` and leave every other key's bytes as built.

    Mirrors wasm.SetMetadataField, and reusing stamp_metadata's read/inject is
    deliberate: the re-encode is the same code the Go path's stamping already runs,
    not a second encoder. The sort is TOP-LEVEL ONLY -- Go holds each value as a
    json.RawMessage, so a recursive sort would re-order ``plugin_deps`` and drift.

    "As built" is byte for byte here, but that is the input's property, not the
    encoder's: Go preserves a value SEMANTICALLY and compacts interior whitespace
    (``wasm/metadata.go``'s comment), and it reproduces these bytes exactly only
    because ``stamp_metadata.py`` wrote compact JSON. One place this is not a mirror:
    Go's ``stripCustomSection`` removes EVERY ``cleat.metadata`` section before
    appending, while ``stamp_metadata.inject_metadata`` removes only the first. No
    caller of either reaches a module with two sections (each stamps a module it
    compiled or just stamped), so parity is unaffected; do not read this as the same
    rule.
    """
    sm = _stamp_module()
    meta = sm.read_metadata(wasm_bytes) or {}
    meta["source_digest"] = digest
    ordered = {key: meta[key] for key in sorted(meta)}
    return sm.inject_metadata(wasm_bytes, ordered)


def split_entry(entry: str) -> tuple[str, str]:
    """Split ``FILE.py:FUNC`` on the LAST colon.

    Mirrors build_wasm.parse_entry's ``rsplit(":", 1)``, not runBuildPython's
    SplitN(..., 2) on the first colon: the two layers already disagree, and the script
    layer is the one that names the compiled component. A missing colon is an error
    naming the FILE.py:FUNC form -- a deliberate divergence from runBuildPython, which
    auto-detects the function when none is given.
    """
    if ":" not in entry:
        raise SystemExit(f"Invalid entry format: {entry!r}. Expected 'file.py:func_name'")
    file_path, func_name = entry.rsplit(":", 1)
    file_path = file_path.strip()
    func_name = func_name.strip()
    if not file_path or not func_name:
        raise SystemExit(f"Invalid entry format: {entry!r}. Expected 'file.py:func_name'")
    return file_path, func_name


def compute_digest(raw_file: str, func_name: str, runtime: str, sdk_root: Path | None, source_root: str = "") -> str:
    """Compute the source digest, mirroring pythonBuildDigest's checks and order.

    The entry file must be one of the scanned files: a dot-prefixed entry, an entry
    inside a skipped directory, or a symlink whose resolved target is not ``*.py``
    would otherwise produce a digest over a tree that omits the workflow's own
    source. The scan starts at the package root or the resolved entry's parent.
    """
    entry = Path(os.path.abspath(raw_file)).resolve()
    files, root = source_files(source_root or str(entry.parent))
    rel = entry.relative_to(root).as_posix()
    if rel not in files:
        raise SystemExit(
            f"the entry file {raw_file} ({rel}) is not among the scanned files under "
            f"{root}, so the digest would omit the workflow's own source"
        )
    tc = toolchain(sdk_root)
    return source_digest(rel if source_root else digest_entry_base(raw_file), func_name, runtime, tc, files)


def _parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="python -m cleat_sdk.build",
        description=(
            "Stamp cleat metadata, a source digest and a schema sidecar into an "
            "already-compiled Python WASM module. It does not compile; use "
            "python-sdk/scripts/build_wasm.py for that."
        ),
    )
    parser.add_argument("--wasm", required=True, help="the compiled module, stamped IN PLACE")
    parser.add_argument("--entry", required=True, help="file.py:func_name or pkg.module:func_name with --path")
    parser.add_argument("--path", help="Python package import root")
    parser.add_argument(
        "--name", default=None, help="workflow name (default: FUNC with '-' replaced by '_')"
    )
    parser.add_argument("--version", type=int, default=1, help="workflow version (default: 1)")
    parser.add_argument(
        "--runtime",
        default="",
        help="WASM runtime the module was built for (default: the component)",
    )
    parser.add_argument(
        "--channel",
        default="",
        help="child version resolution channel; empty resolves as the CLI does "
        "('stable' when CLEAT_DATABASE_URL is set, else 'latest')",
    )
    parser.add_argument(
        "--schema-out", default=None, help="schema sidecar path (default: <wasm>.schema.json)"
    )
    parser.add_argument("--no-schema", action="store_true", help="do not write the sidecar")
    parser.add_argument("--verbose", "-v", action="store_true", help="verbose output")
    return parser


def main(argv: list[str] | None = None) -> int:
    """Entry point. Returns 0 on success, 1 on a real failure, 2 when it could not run."""
    parser = _parser()
    args = parser.parse_args(argv)
    try:
        source_root, package_source = resolve_package_entry(args.entry, args.path)
    except (OSError, ValueError, RuntimeError) as exc:
        parser.error(str(exc))
    # Resolve the stamp script first: if it is absent nothing below can succeed, and
    # the exit status has to say that this is the environment, not the module.
    script, sdk_root = stamp_script()
    if args.verbose:
        sys.stdout.write(f"  Using stamp script: {script}\n")

    raw_file, func_name = split_entry(args.entry)
    module = raw_file if source_root else ""
    raw_file = package_source or raw_file
    entry_abs = os.path.abspath(raw_file)
    name = args.name if args.name is not None else func_name.replace("-", "_")

    # Mirrors runBuildPython: a schema failure is non-fatal, and an empty entry
    # point name is then simply absent from the stamp.
    entry_points = ""
    schema_bytes = None
    try:
        entry_points, schema_bytes = entry_point_schema(entry_abs, func_name, source_root, module)
    except Exception as exc:  # noqa: BLE001 - non-fatal by design, like the CLI
        sys.stderr.write(f"  Warning: could not compute an entry point schema (non-fatal): {exc}\n")

    channel = resolve_channel(args.channel, os.environ)
    env = stamp_env(name, args.version, entry_points, channel)

    # The digest is computed BEFORE stamping, as runBuildPython does. Any failure here
    # is non-fatal: an unstamped artifact behaves as every build did before cleat#4545.
    digest = None
    try:
        digest = compute_digest(raw_file, func_name, args.runtime, sdk_root, source_root)
    except SystemExit as exc:
        sys.stderr.write(f"  Warning: not stamping a source digest (non-fatal): {exc}\n")
    except Exception as exc:  # noqa: BLE001 - non-fatal by design, like the CLI
        sys.stderr.write(f"  Warning: not stamping a source digest (non-fatal): {exc}\n")

    stamp_metadata(args.wasm, env, entry_abs, source_root)

    if digest is not None:
        wasm_path = Path(args.wasm)
        wasm_path.write_bytes(stamp_source_digest(wasm_path.read_bytes(), digest))
        sys.stdout.write(f"  Source digest: {digest}\n")

    if schema_bytes is not None and not args.no_schema:
        schema_out = args.schema_out or (args.wasm + ".schema.json")
        Path(schema_out).write_bytes(schema_bytes)
        sys.stdout.write(f"  Wrote {schema_out}\n")

    if args.verbose:
        sys.stdout.write(f"  Stamped {args.wasm}\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
