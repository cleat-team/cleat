"""cleat#4526: the Python stamp reads which plugins a workflow calls.

Every deploy used to print ``plugins: map[]``. The stamp now reads the entry file and the local modules it imports
with ``ast`` and records the plugin names passed as string literals, plus an ``unknown`` entry for each call whose
plugin name it could not read.
"""

from __future__ import annotations

import ast
import json
import os
import subprocess
import sys
import textwrap
from pathlib import Path

import pytest


def _scripts_dir() -> Path:
    return Path(__file__).resolve().parent.parent / "scripts"


def _stamp():
    sys.path.insert(0, str(_scripts_dir()))
    try:
        import stamp_metadata

        return stamp_metadata
    finally:
        sys.path.remove(str(_scripts_dir()))


def _write(tmp: Path, files: dict) -> Path:
    for rel, body in files.items():
        p = tmp / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(textwrap.dedent(body))
    return tmp


def _scan(tmp: Path, entry: str = "workflow.py"):
    return _stamp().scan_plugin_deps(str(tmp / entry))


def test_a_literal_name_is_recorded(tmp_path):
    _write(tmp_path, {"workflow.py": 'def f(h):\n    h.plugin_call("audit-log", "record", {})\n'})
    names, unknown = _scan(tmp_path)
    assert names == {"audit-log": True} and unknown == []


def test_a_keyword_name_is_recorded(tmp_path):
    _write(tmp_path, {"workflow.py": 'def f(h):\n    h.plugin_call(plugin_name="notifications", function_name="x", input={})\n'})
    names, _ = _scan(tmp_path)
    assert list(names) == ["notifications"]


@pytest.mark.parametrize(
    "arg",
    ['name', 'f"a-{n}"', '"a" + b', "pick(x)"],
)
def test_a_name_that_is_not_a_literal_is_unknown_not_empty(tmp_path, arg):
    _write(tmp_path, {"workflow.py": f'def f(h, name, n, b, x):\n    h.plugin_call({arg}, "run", {{}})\n'})
    names, unknown = _scan(tmp_path)
    assert names == {}
    assert len(unknown) == 1 and unknown[0].startswith("workflow.py: h.plugin_call(")


def test_wait_for_event_names_a_plugin_too(tmp_path):
    _write(tmp_path, {"workflow.py": 'def f(h):\n    h.wait_for_event("webhook-ingest", "await", "{}", ["e"])\n'})
    names, _ = _scan(tmp_path)
    assert list(names) == ["webhook-ingest"]


def test_a_comment_or_docstring_names_nothing(tmp_path):
    _write(
        tmp_path,
        {
            "workflow.py": '''
            """Calls h.plugin_call("in-docstring", "x", {})."""
            # h.plugin_call("in-comment", "x", {})
            def f(h):
                return 1
            '''
        },
    )
    assert _scan(tmp_path) == ({}, [])


def test_a_local_import_is_followed_and_a_sibling_is_not(tmp_path):
    _write(
        tmp_path,
        {
            "workflow.py": "import helper\nfrom . import rel\n\ndef f(h):\n    helper.go(h)\n",
            "helper.py": 'def go(h):\n    h.plugin_call("notifications", "send", {})\n',
            "rel.py": 'def go(h):\n    h.plugin_call("via-relative", "x", {})\n',
            "sibling.py": 'def go(h):\n    h.plugin_call("other", "x", {})\n',
        },
    )
    names, _ = _scan(tmp_path)
    assert sorted(names) == ["notifications", "via-relative"], "the unimported sibling must not be scanned"


def test_a_package_init_the_import_runs_is_scanned(tmp_path):
    _write(
        tmp_path,
        {
            "workflow.py": "import pkg.sub\n",
            "pkg/__init__.py": 'def boot(h):\n    h.plugin_call("from-init", "x", {})\n',
            "pkg/sub.py": "X = 1\n",
        },
    )
    names, _ = _scan(tmp_path)
    assert list(names) == ["from-init"]


def test_a_path_outside_the_entry_directory_is_not_followed(tmp_path):
    _write(tmp_path, {"outside.py": 'def go(h):\n    h.plugin_call("outside", "x", {})\n'})
    sub = _write(tmp_path / "pkg", {"workflow.py": "from .. import outside\n"})
    names, _ = _scan(sub)
    assert names == {}


def test_an_unparseable_module_is_unknown_and_never_raises(tmp_path):
    _write(tmp_path, {"workflow.py": "import broken\n", "broken.py": "def (:\n"})
    names, unknown = _scan(tmp_path)
    assert names == {}
    assert unknown == ["broken.py: not scanned (SyntaxError)"]
    assert all("/" not in u for u in unknown), "an exception's text must not put a machine path in the artifact"


def test_an_unreadable_entry_is_unknown_with_only_the_error_type(tmp_path):
    names, unknown = _scan(tmp_path, "missing.py")
    assert names == {} and unknown == ["missing.py: not scanned (FileNotFoundError)"]


def test_an_alias_of_the_method_is_unknown(tmp_path):
    _write(tmp_path, {"workflow.py": 'def f(h):\n    pc = h.plugin_call\n    pc("x", "y", {})\n'})
    names, unknown = _scan(tmp_path)
    assert names == {}
    assert unknown == ["workflow.py: plugin_call referenced but not read as a call"]


def test_the_plugins_wrapper_is_unknown(tmp_path):
    _write(tmp_path, {"workflow.py": "from cleat_sdk import Plugins\n\ndef f(h):\n    Plugins(h)\n"})
    _, unknown = _scan(tmp_path)
    assert any("Plugins wrapper" in u for u in unknown)


def test_a_workflows_own_method_of_the_same_name_is_not_counted(tmp_path):
    _write(
        tmp_path,
        {
            "workflow.py": '''
            class Mock:
                def plugin_call(self, plugin_name, function_name, input):
                    return ""
                def run(self):
                    return self.plugin_call("mocked", "x", {})
            '''
        },
    )
    assert _scan(tmp_path) == ({}, [])


def _args(**kw):
    import argparse

    base = {"name": "w", "version": 1, "min_version": None, "abi_version": None,
            "plugin_deps": None, "child_binding_policy": None, "language": None,
            "entry_points": None, "source": None}
    base.update(kw)
    return argparse.Namespace(**base)


def test_a_declared_constraint_wins_over_the_scan_and_keeps_its_order(tmp_path):
    _write(tmp_path, {"workflow.py": 'def f(h):\n    h.plugin_call("audit-log", "x", {})\n    h.plugin_call("zeta", "x", {})\n'})
    meta = _stamp().build_metadata(
        _args(plugin_deps='{"audit-log": ">=1.2.0", "alpha": "*"}', source=str(tmp_path / "workflow.py"))
    )
    assert list(meta["plugin_deps"].items()) == [("audit-log", ">=1.2.0"), ("alpha", "*"), ("zeta", "*")]


def test_no_source_means_the_metadata_it_always_was():
    meta = _stamp().build_metadata(_args())
    assert meta["plugin_deps"] == {} and "plugin_deps_unknown" not in meta


def test_unknown_sites_are_stamped_only_when_there_are_some(tmp_path):
    _write(tmp_path, {"workflow.py": 'def f(h, n):\n    h.plugin_call(n, "x", {})\n'})
    meta = _stamp().build_metadata(_args(source=str(tmp_path / "workflow.py")))
    assert meta["plugin_deps"] == {}
    assert len(meta["plugin_deps_unknown"]) == 1


def test_the_stamp_runs_with_no_pythonpath(tmp_path):
    """build_wasm.py runs the stamp with no PYTHONPATH, and a stamp failure there is non-fatal: an import of
    cleat_sdk would ship a module with NO metadata while the build exits 0. The parity test cannot see that, because
    it exports PYTHONPATH to both children."""
    alone = tmp_path / "alone"
    alone.mkdir()
    (alone / "stamp_metadata.py").write_text((_scripts_dir() / "stamp_metadata.py").read_text())
    src = _write(tmp_path / "src", {"workflow.py": 'def f(h):\n    h.plugin_call("notifications", "send", {})\n'})
    wasm = tmp_path / "m.wasm"
    wasm.write_bytes(b"\x00asm\x01\x00\x00\x00")
    env = {"PATH": os.environ["PATH"]}
    run = subprocess.run(
        [sys.executable, "-I", str(alone / "stamp_metadata.py"), str(wasm), "--name", "w", "--version", "1",
         "--source", str(src / "workflow.py")],
        capture_output=True, text=True, env=env,
    )
    assert run.returncode == 0, run.stderr
    read = subprocess.run(
        [sys.executable, "-I", str(alone / "stamp_metadata.py"), str(wasm), "--read"],
        capture_output=True, text=True, env=env,
    )
    meta = json.loads(read.stdout)
    assert meta["workflow_name"] == "w" and meta["workflow_version"] == 1
    assert meta["plugin_deps"] == {"notifications": "*"}


def test_the_stamp_imports_only_the_standard_library():
    tree = ast.parse((_scripts_dir() / "stamp_metadata.py").read_text())
    tops = set()
    for node in ast.walk(tree):
        if isinstance(node, ast.Import):
            tops.update(a.name.split(".")[0] for a in node.names)
        elif isinstance(node, ast.ImportFrom) and node.level == 0 and node.module:
            tops.add(node.module.split(".")[0])
    assert "cleat_sdk" not in tops, "stamp_metadata.py must not import cleat_sdk"
    std = getattr(sys, "stdlib_module_names", None)
    if std is not None:  # Python 3.10+
        assert tops <= set(std), f"non-stdlib imports: {sorted(tops - set(std))}"


def test_plugin_methods_match_host_calls():
    """PLUGIN_METHODS is a literal in the stamp; host_calls.py is where the SDK declares them. Read host_calls.py
    with ast (never imported) and compare as sets."""
    src = (Path(__file__).resolve().parent.parent / "cleat_sdk" / "host_calls.py").read_text()
    tree = ast.parse(src)
    declared = set()
    for cls in (n for n in ast.walk(tree) if isinstance(n, ast.ClassDef) and n.name == "HostCalls"):
        for fn in cls.body:
            if isinstance(fn, (ast.FunctionDef, ast.AsyncFunctionDef)):
                params = [a.arg for a in fn.args.args if a.arg != "self"]
                # A leading underscore is the SDK's own helper (_wait_for_event_resumable_ms is what wait_for_event
                # calls); a workflow reaches the plugin through the public method.
                if params and params[0] in ("plugin", "plugin_name") and not fn.name.startswith("_"):
                    declared.add(fn.name)
    minimum = {"plugin_call", "plugin_call_streaming", "wait_for_event"}
    assert minimum <= declared, f"the reading is broken: it did not find {sorted(minimum - declared)} in {sorted(declared)}"
    assert declared == set(_stamp().PLUGIN_METHODS)


def test_plugin_methods_match_what_reaches_the_raw_import():
    """The second reading of the same SDK: the HostCalls methods whose body reaches a raw plugin import, or another
    method already in the set, to a fixpoint. The first reading (above) reads signatures; this reads bodies, so a
    method with an unusual first-parameter name, or one that only forwards to plugin_call, is caught by one of the two."""
    src = (Path(__file__).resolve().parent.parent / "cleat_sdk" / "host_calls.py").read_text()
    tree = ast.parse(src)
    raw = {"_import_plugin_call", "_import_plugin_call_streaming", "_import_cleat_wait_for_event",
           "_import_cleat_wait_for_event_resumable"}
    methods = {}
    for cls in (n for n in ast.walk(tree) if isinstance(n, ast.ClassDef) and n.name == "HostCalls"):
        for fn in cls.body:
            if isinstance(fn, (ast.FunctionDef, ast.AsyncFunctionDef)):
                names = {n.id for n in ast.walk(fn) if isinstance(n, ast.Name)}
                self_calls = {
                    n.func.attr for n in ast.walk(fn)
                    if isinstance(n, ast.Call) and isinstance(n.func, ast.Attribute)
                    and isinstance(n.func.value, ast.Name) and n.func.value.id == "self"
                }
                methods[fn.name] = (names, self_calls)
    reached = {m for m, (names, _) in methods.items() if names & raw}
    changed = True
    while changed:
        changed = False
        for m, (_, calls) in methods.items():
            if m not in reached and calls & reached:
                reached.add(m)
                changed = True
    public = {m for m in reached if not m.startswith("_")}
    assert {"plugin_call", "plugin_call_streaming", "wait_for_event"} <= public, (
        f"the reading is broken: found only {sorted(public)}"
    )
    assert public == set(_stamp().PLUGIN_METHODS), (
        f"reaches the raw import but not in PLUGIN_METHODS: {sorted(public - set(_stamp().PLUGIN_METHODS))}; "
        f"in PLUGIN_METHODS but does not reach it: {sorted(set(_stamp().PLUGIN_METHODS) - public)}"
    )
