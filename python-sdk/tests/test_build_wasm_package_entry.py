"""Exercise the checkout build script as a caller with no PYTHONPATH."""

import json
import os
import subprocess
import sys
from pathlib import Path

import pytest

SDK = Path(__file__).resolve().parents[1]
SCRIPT = SDK / "scripts" / "build_wasm.py"
sys.path.insert(0, str(SDK / "scripts"))
from stamp_metadata import read_metadata, scan_plugin_deps  # noqa: E402


@pytest.fixture
def package(tmp_path):
    root = tmp_path / "src"
    pkg = root / "cleat_first"
    entry = pkg / "wf" / "hello.py"
    entry.parent.mkdir(parents=True)
    (pkg / "__init__.py").write_text("from .init_dep import invoke\n")
    (pkg / "init_dep.py").write_text('def invoke(h):\n    h.plugin_call("init")\n')
    (root / "shared.py").write_text('def invoke(h):\n    h.plugin_call("absolute")\n')
    (pkg / "sibling.py").write_text(
        'from dataclasses import dataclass\n'
        '@dataclass\nclass Payload:\n    value: int\n'
        'def invoke(h):\n    h.plugin_call("relative")\n'
    )
    (pkg / "unused.py").write_text('def invoke(h):\n    h.plugin_call("unused")\n')
    entry.write_text(
        'from cleat_sdk import cleat_entry, HostCalls\n'
        'from ..sibling import Payload\n'
        'import shared\n'
        '@cleat_entry("o" + "k")\n'
        'def wf(h: HostCalls, payload: Payload) -> int:\n    return payload.value\n'
    )
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    pin = next(
        line.split("==", 1)[1].split()[0]
        for line in (SDK / "componentize-py-requirements.txt").read_text().splitlines()
        if line.startswith("componentize-py==")
    )
    compiler = bin_dir / "componentize-py"
    compiler.write_text(
        f"#!{sys.executable}\n"
        "import importlib, os, sys\nfrom pathlib import Path\n"
        f"if sys.argv[1:] == ['--version']:\n    print('componentize-py {pin}')\n    sys.exit()\n"
        "args = sys.argv[1:]\n"
        "module = args[args.index('componentize') + 1]\n"
        "assert module == 'cleat_first.wf.hello', args\n"
        "paths = [args[i+1] for i, arg in enumerate(args) if arg == '-p']\n"
        f"assert paths[-1] == {str(root.resolve())!r}, paths\n"
        "sys.path[:0] = paths\n"
        "if not os.getenv('SKIP_COMPILER_IMPORT'):\n    importlib.import_module(module)\n"
        "Path(args[args.index('-o') + 1]).write_bytes(b'\\x00asm\\x01\\x00\\x00\\x00')\n"
        "sys.exit(1 if os.getenv('FAIL_COMPILER') else 0)\n"
    )
    compiler.chmod(0o755)
    env = {key: value for key, value in os.environ.items()
           if not key.startswith("CLEAT_") and key not in {"PYTHONPATH", "SOURCE_DATE_EPOCH"}}
    env["PATH"] = str(bin_dir) + os.pathsep + env["PATH"]

    def run(*flags, entry_arg="cleat_first.wf.hello:wf", use_path=True, **env_overrides):
        args = ["--path", "src"] if use_path else []
        return subprocess.run(
            [sys.executable, str(SCRIPT), "--entry", entry_arg, *args, *flags],
            cwd=tmp_path, env={**env, **env_overrides}, capture_output=True, text=True, timeout=30,
        )

    return entry, run


def test_package_default_and_relative_output(tmp_path, package):
    _, run = package
    for output, flags in [("ok.wasm", ()), ("dist/chosen.wasm", ("-o", "dist/chosen.wasm"))]:
        result = run(*flags)
        assert result.returncode == 0, result.stderr
        artifact = tmp_path / output
        schema = json.loads(artifact.with_suffix(".wasm.schema.json").read_bytes())
        assert list(schema) == ["ok"]
        assert schema["ok"]["params"]["properties"]["payload"]["properties"]["value"]
        metadata = read_metadata(artifact.read_bytes())
        assert metadata["entry_points"] == ["ok"]
        assert metadata["plugin_deps"] == {"absolute": "*", "init": "*", "relative": "*"}
        if not flags:
            assert metadata["workflow_name"] == "wf"


def test_validation_and_no_schema_do_not_import_entry(tmp_path, package):
    entry, run = package
    entry.write_text('raise RuntimeError("schema should never import this")\n' + entry.read_text())
    validated = run("--validate-only")
    assert validated.returncode == 0, validated.stderr
    assert list(tmp_path.glob("*.wasm")) == []
    compiled = run("--no-schema", SKIP_COMPILER_IMPORT="1")
    assert compiled.returncode == 0, compiled.stderr
    assert "schema should never import" not in compiled.stderr
    assert (tmp_path / "wf.wasm").is_file()
    assert not (tmp_path / "wf.wasm.schema.json").exists()


def test_failed_compile_preserves_previous_artifacts(tmp_path, package):
    _, run = package
    artifact = tmp_path / "ok.wasm"
    sidecar = tmp_path / "ok.wasm.schema.json"
    artifact.write_bytes(b"old wasm")
    sidecar.write_bytes(b"old schema")
    assert run(FAIL_COMPILER="1").returncode != 0
    assert artifact.read_bytes() == b"old wasm"
    assert sidecar.read_bytes() == b"old schema"


def test_schema_write_failure_warns_after_successful_build(tmp_path, package):
    _, run = package
    (tmp_path / "ok.wasm.schema.json").mkdir()
    result = run()
    assert result.returncode == 0, result.stderr
    assert "could not write schema" in result.stderr
    assert (tmp_path / "ok.wasm").is_file()


def test_invalid_basename_and_schema_failure(tmp_path, package):
    entry, run = package
    source = entry.read_text()
    entry.write_text(source.replace('"o" + "k"', '"../escape"'))
    result = run()
    assert result.returncode != 0
    assert "use --output FILE" in result.stderr
    result = run("-o", "chosen.wasm")
    assert result.returncode == 0, result.stderr
    assert list(json.loads((tmp_path / "chosen.wasm.schema.json").read_bytes())) == ["../escape"]
    entry.write_text("import package_that_does_not_exist\n" + source)
    sidecar = tmp_path / "wf.wasm.schema.json"
    sidecar.write_bytes(b"old schema")
    result = run(SKIP_COMPILER_IMPORT="1")
    assert result.returncode == 0, result.stderr
    assert "wf.wasm" in result.stderr and "package_that_does_not_exist" in result.stderr
    assert (tmp_path / "wf.wasm").is_file()
    assert sidecar.read_bytes() == b"old schema"


@pytest.mark.parametrize(
    "entry_arg,use_path,diagnostic",
    [
        ("cleat_first.wf.hello:wf", False, "Dotted module entries require --path ROOT"),
        ("hello.py:wf", True, "--path requires a module inside a package"),
        ("some.missing:wf", True, "must resolve to a Python file"),
    ],
)
def test_entry_diagnostics(package, entry_arg, use_path, diagnostic):
    _, run = package
    result = run("--validate-only", entry_arg=entry_arg, use_path=use_path)
    assert result.returncode != 0
    assert diagnostic in result.stderr


def test_sdk_can_stamp_a_package_without_go(tmp_path, package):
    _, compile_script = package
    compiled = compile_script()
    assert compiled.returncode == 0, compiled.stderr
    wasm = tmp_path / "ok.wasm"
    expected = (tmp_path / "ok.wasm.schema.json").read_bytes()
    env = dict(os.environ, PATH=str(tmp_path / "bin"), PYTHONPATH=str(SDK), SOURCE_DATE_EPOCH="1700000000")
    argv = [sys.executable, "-m", "cleat_sdk.build", "--wasm", str(wasm),
            "--entry", "cleat_first.wf.hello:wf"]
    result = subprocess.run(
        [*argv, "--path", "src", "--schema-out", "explicit.json", "--name", "override"],
        cwd=tmp_path, env=env, capture_output=True, text=True, timeout=30,
    )
    assert result.returncode == 0, result.stderr
    assert (tmp_path / "explicit.json").read_bytes() == expected
    metadata = read_metadata(wasm.read_bytes())
    assert metadata["workflow_name"] == "override"
    assert metadata["entry_points"] == ["ok"]
    assert len(metadata["source_digest"]) == 64
    result = subprocess.run(
        [*argv, "--path", "src", "--no-schema", "--schema-out", "omitted.json"],
        cwd=tmp_path, env=env, capture_output=True, text=True, timeout=30,
    )
    assert result.returncode == 0, result.stderr
    assert not (tmp_path / "omitted.json").exists()
    assert read_metadata(wasm.read_bytes())["workflow_name"] == "wf"
    for flags, diagnostic in [
        ([], "Dotted module entries require --path ROOT"),
        (["--path", "src", "--entry", "hello.py:wf"], "--path requires a module inside a package"),
    ]:
        result = subprocess.run(
            [*argv, *flags], cwd=tmp_path, env=env, capture_output=True, text=True, timeout=30,
        )
        assert result.returncode != 0
        assert diagnostic in result.stderr


def test_emitter_checks_source_origin_and_accepts_root_alias(tmp_path, package):
    entry, _ = package
    alias = tmp_path / "alias"
    alias.symlink_to(tmp_path / "src", target_is_directory=True)
    env = dict(os.environ, PYTHONPATH=str(SDK))
    argv = [sys.executable, "-m", "cleat_sdk.jsonschema_emitter"]
    flags = ["wf", "--path", str(alias), "--module", "cleat_first.wf.hello"]
    result = subprocess.run(
        [*argv, str(alias / entry.relative_to(tmp_path / "src")), *flags],
        cwd=tmp_path, env=env, capture_output=True, text=True, timeout=30,
    )
    assert result.returncode == 0, result.stderr
    assert list(json.loads(result.stdout)) == ["ok"]
    result = subprocess.run(
        [*argv, str(tmp_path / "src" / "shared.py"), *flags],
        cwd=tmp_path, env=env, capture_output=True, text=True, timeout=30,
    )
    assert result.returncode != 0
    assert "did not resolve to" in result.stderr

    entry.write_text(entry.read_text() + '\n__file__ = "other.py"\n')
    result = subprocess.run(
        [*argv, str(entry), *flags],
        cwd=tmp_path, env=env, capture_output=True, text=True, timeout=30,
    )
    assert result.returncode != 0
    assert "did not resolve to" in result.stderr


def test_stamp_plugin_scan_refuses_entry_outside_source_root(tmp_path):
    root = tmp_path / "src"
    root.mkdir()
    entry = tmp_path / "outside.py"
    entry.write_text('def wf(h):\n    h.plugin_call("outside")\n')
    deps, unknown = scan_plugin_deps(str(entry), str(root))
    assert deps == {}
    assert unknown == ["outside.py: outside source root"]
