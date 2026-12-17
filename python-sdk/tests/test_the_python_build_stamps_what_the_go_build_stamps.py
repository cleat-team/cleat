"""The rules `python -m cleat_sdk.build` mirrors from the Go CLI, pinned directly.

The parity test (cmd/cleat/a_python_build_and_the_python_sdk_stamp_the_same_artifacts_test.go)
compares the two paths on one fixture, but several rules it depends on are
invisible to it BY CONSTRUCTION: its fixture directory always holds
``workflow.py`` (so the empty-set error never fires), it passes a real absolute
path (so the ``entry=`` base never differs from the resolved name), and its
paths are ASCII. Those rules are pinned here instead, so a drift names the rule
rather than a byte offset. (``plugin_deps`` ordering is NOT one of them: subtest
2 exports ``CLEAT_PLUGIN_DEPS={"z":"1","a":"2"}`` and asserts the document
order, which is what the M3/M4 mutants red.)
"""

from __future__ import annotations

import hashlib
import os
import sys
import types
from pathlib import Path

import pytest

from cleat_sdk import build

SEED = b"\x00asm\x01\x00\x00\x00"


def _import_stamp_metadata():
    script, _ = build.stamp_script()
    sys.path.insert(0, str(script.parent))
    try:
        import stamp_metadata

        return stamp_metadata
    finally:
        sys.path.remove(str(script.parent))


def test_the_digest_text_matches_the_go_format():
    tc = build.Toolchain(sdk="0.6.1", python="3.12.15", componentize_py="0.25.1")
    files = {"workflow.py": b"print('hi')\n"}
    text = build.source_digest_text("workflow.py", "place_order", "", tc, files)

    sha = hashlib.sha256(files["workflow.py"]).hexdigest()
    expected = (
        "cleat-python-source-v1\n"
        "sdk=0.6.1\n"
        "python=3.12.15\n"
        "componentize-py=0.25.1\n"
        "runtime=wasmtime\n"
        "entry=workflow.py:place_order\n"
        f"file\t{len('workflow.py')}\tworkflow.py\t{sha}\n"
    )
    assert text == expected


@pytest.mark.parametrize(
    ("runtime", "want"),
    [("", "wasmtime"), ("wasmtime", "wasmtime"), ("wazero", "wazero"), ("wasmer", "wasmer")],
)
def test_the_runtime_is_canonicalised_like_go(runtime, want):
    assert build.digest_runtime(runtime) == want


def test_the_path_length_is_counted_in_bytes(tmp_path):
    # Go's `%d` on a string counts BYTES; len(str) in Python counts characters.
    name = "wörkflow.py"
    path = tmp_path / name
    path.write_text("x = 1\n", encoding="utf-8")
    files, _root = build.source_files(str(tmp_path))

    tc = build.Toolchain(sdk="1", python="3", componentize_py="4")
    text = build.source_digest_text(name, "f", "", tc, files)
    line = next(ln for ln in text.split("\n") if ln.startswith("file\t"))
    encoded_len = len(name.encode("utf-8"))
    assert line.split("\t")[1] == str(encoded_len)
    assert encoded_len != len(name)


def test_the_walk_skips_what_the_go_walk_skips(tmp_path):
    (tmp_path / "keep.py").write_text("x = 1\n")
    (tmp_path / "sub").mkdir()
    (tmp_path / "sub" / "nested.py").write_text("y = 2\n")
    (tmp_path / ".hidden").mkdir()
    (tmp_path / ".hidden" / "secret.py").write_text("no\n")
    (tmp_path / "__pycache__").mkdir()
    (tmp_path / "__pycache__" / "cached.py").write_text("no\n")
    (tmp_path / "venv").mkdir()
    (tmp_path / "venv" / "vendored.py").write_text("no\n")
    (tmp_path / "node_modules").mkdir()
    (tmp_path / "node_modules" / "mod.py").write_text("no\n")
    (tmp_path / ".dotfile.py").write_text("no\n")
    (tmp_path / "notpython.pyc").write_text("no\n")
    (tmp_path / "real.py").symlink_to(tmp_path / "keep.py")
    fifo = tmp_path / "pipe.py"
    if hasattr(os, "mkfifo"):
        os.mkfifo(fifo)

    files, root = build.source_files(str(tmp_path))

    assert root == tmp_path.resolve()
    # real.py is a symlink (skipped rather than followed) and pipe.py is a FIFO
    # (not a regular file), so neither is in the set.
    assert set(files) == {"keep.py", "sub/nested.py"}


def test_an_empty_directory_is_an_error(tmp_path):
    with pytest.raises(SystemExit, match="no \\*\\.py files"):
        build.source_files(str(tmp_path))


def test_an_unlistable_directory_fails_the_walk(tmp_path, monkeypatch):
    """A subtree that cannot be LISTED must fail the walk, not vanish from it.

    ``os.walk``'s default ``onerror=None`` swallows the ``scandir`` failure and
    omits the subtree, so the digest would cover only part of the source -- and a
    matching digest makes engine/workflow_def_replacement.go keep the deployed
    module, so changed code would not run. Go's ``WalkDir`` returns the error.
    The failure is injected rather than made with chmod 000, so the test means the
    same thing when the suite happens to run as root.
    """
    (tmp_path / "workflow.py").write_text("x = 1\n", encoding="utf-8")
    vendor = tmp_path / "vendor"
    vendor.mkdir()
    (vendor / "helper.py").write_text("y = 2\n", encoding="utf-8")

    # Positive control: unpatched, the subtree IS in the walk, so a pass below is
    # the re-raise firing and not a tree that never held the file.
    files, _root = build.source_files(str(tmp_path))
    assert set(files) == {"workflow.py", "vendor/helper.py"}

    real_scandir = os.scandir

    def scandir(path="."):
        if Path(path) == vendor:
            raise PermissionError(13, "Permission denied", str(path))
        return real_scandir(path)

    monkeypatch.setattr(os, "scandir", scandir)

    with pytest.raises(PermissionError):
        build.source_files(str(tmp_path))


def test_the_installed_layout_finds_the_shipped_stamp_script(tmp_path, monkeypatch):
    """The layout a ``pip install cleat-sdk`` user has, which the parity test cannot reach.

    The parity test runs the module from a checkout, so it only ever takes the
    checkout branch. The installed branch returns ``sdk_root=None``, which decides
    whether ``sdk=`` comes from ``pyproject.toml`` or ``importlib.metadata``.
    """
    package = tmp_path / "site-packages" / "cleat_sdk"
    installed = package / "_build" / "stamp_metadata.py"
    installed.parent.mkdir(parents=True)
    installed.write_text("# installed stamp script\n", encoding="utf-8")
    # A checkout sibling exists too, where stamp_script() looks for one (the
    # package directory's parent), so precedence is pinned rather than inferred.
    checkout = package.parent / "scripts" / "stamp_metadata.py"
    checkout.parent.mkdir()
    checkout.write_text("# checkout stamp script\n", encoding="utf-8")

    monkeypatch.setattr(build, "_package_dir", lambda: package)

    script, sdk_root = build.stamp_script()

    assert script == installed
    assert sdk_root is None


def test_no_stamp_script_anywhere_is_exit_2(tmp_path, monkeypatch):
    """Exit 2, not 1: nothing to run is the environment, not a finding about the module."""
    package = tmp_path / "cleat_sdk"
    package.mkdir()
    monkeypatch.setattr(build, "_package_dir", lambda: package)

    with pytest.raises(SystemExit) as excinfo:
        build.stamp_script()

    assert excinfo.value.code == 2


def test_the_installed_layout_reads_the_sdk_version_from_metadata(monkeypatch):
    """``sdk_root=None`` means the distribution, not a source tree, describes the build."""
    monkeypatch.setattr(build.importlib.metadata, "version", lambda name: "9.9.9")
    monkeypatch.setattr(
        build,
        "_run_version",
        lambda argv: "Python 3.12.1" if argv[0] == sys.executable else "componentize-py 0.25.1",
    )

    tc = build.toolchain(None)

    assert (tc.sdk, tc.python, tc.componentize_py) == ("9.9.9", "3.12.1", "0.25.1")


def test_stamp_env_omits_empty_values():
    assert build.stamp_env("", 1, "", "") == {"CLEAT_WORKFLOW_VERSION": "1"}

    full = build.stamp_env("place_order", 3, "PlaceOrder", "latest")
    assert full == {
        "CLEAT_WORKFLOW_VERSION": "3",
        "CLEAT_WORKFLOW_NAME": "place_order",
        "CLEAT_ENTRY_POINTS": "PlaceOrder",
        "CLEAT_CHILD_BINDING_POLICY": "latest",
    }


def test_stamp_source_digest_sorts_the_top_level_only():
    sm = _import_stamp_metadata()
    meta = {
        "workflow_name": "w",
        "plugin_deps": {"z": "1", "a": "2"},
        "abi_version": 1,
        "child_binding_policy": "stable",
    }
    module = sm.inject_metadata(SEED, meta)

    stamped = build.stamp_source_digest(module, "abc")

    payload, _start, _end = sm.find_custom_section(stamped, "cleat.metadata")
    expected = (
        '{"abi_version":1,"child_binding_policy":"stable",'
        '"plugin_deps":{"z":"1","a":"2"},"source_digest":"abc","workflow_name":"w"}'
    )
    assert payload.decode("utf-8") == expected


def test_the_sidecar_is_the_emitters_verbatim_stdout(monkeypatch):
    emitted = b'{"PlaceOrder": {"params": {"type": "object"}, "result": {}}}'

    def fake_run(argv, **kwargs):
        assert argv[:3] == [sys.executable, "-m", "cleat_sdk.jsonschema_emitter"]
        return types.SimpleNamespace(returncode=0, stdout=emitted, stderr=b"")

    monkeypatch.setattr(build.subprocess, "run", fake_run)

    name, raw = build.entry_point_schema("/tmp/wf.py", "place_order")
    assert name == "PlaceOrder"
    assert raw == emitted


@pytest.mark.parametrize(
    ("flag", "env", "want"),
    [
        ("", {}, "latest"),
        ("", {"CLEAT_DATABASE_URL": "postgres://x"}, "stable"),
        ("canary", {}, "canary"),
        # The known-positive: an exported CLEAT_CHILD_BINDING_POLICY is NOT an
        # input. The CLI only ever writes it, and overwrites what the caller set.
        ("", {"CLEAT_CHILD_BINDING_POLICY": "canary"}, "latest"),
    ],
)
def test_the_channel_is_resolved_like_the_cli(flag, env, want):
    assert build.resolve_channel(flag, env) == want


def test_the_entry_base_is_the_raw_arguments_base_name(tmp_path):
    (tmp_path / "workflow.py").write_text("x = 1\n")
    (tmp_path / "alias.py").symlink_to(tmp_path / "workflow.py")

    assert build.digest_entry_base(str(tmp_path / "alias.py")) == "alias.py"
    assert build.digest_entry_base(str(tmp_path / "sub" / ".." / "workflow.py")) == "workflow.py"


def _write_entry_check_tree(tmp_path):
    # An ordinary .py beside the entry, so the walk yields a non-empty set and the
    # entry-among-the-scanned-files check is the rule that fires -- not the
    # empty-set rule, which pythonBuildDigest reaches first.
    (tmp_path / "other.py").write_text("x = 1\n")


def test_an_entry_the_walk_skips_is_an_error(tmp_path, monkeypatch):
    _write_entry_check_tree(tmp_path)
    (tmp_path / "notes.txt").write_text("python content, wrong extension\n")
    # A fabricated toolchain, so the only thing that can refuse the digest is the
    # entry-among-the-scanned-files check. Without this the test would pass or fail
    # on whether cleat-sdk happens to be installed where the suite runs.
    monkeypatch.setattr(
        build,
        "toolchain",
        lambda _sdk_root: build.Toolchain(sdk="1", python="2", componentize_py="3"),
    )

    # A dot-prefixed entry: the walk skips dot-files. The match names the entry, so
    # a red proves THIS check refused it rather than some later failure.
    dot_entry = tmp_path / ".workflow.py"
    dot_entry.write_text("x = 1\n")
    with pytest.raises(SystemExit, match=r"\.workflow\.py.*is not among the scanned files"):
        build.compute_digest(str(dot_entry), "place_order", "", None)

    # A symlink whose resolved target is not *.py: the walk drops the target.
    alias = tmp_path / "alias.py"
    alias.symlink_to(tmp_path / "notes.txt")
    with pytest.raises(SystemExit, match=r"notes\.txt.*is not among the scanned files"):
        build.compute_digest(str(alias), "place_order", "", None)


def test_a_colonless_entry_is_an_error():
    with pytest.raises(SystemExit, match=r"Expected 'file\.py:func_name'"):
        build.split_entry("workflow.py")


def test_package_digest_tracks_root_and_root_relative_entry(tmp_path, monkeypatch):
    monkeypatch.setattr(build, "toolchain", lambda _: build.Toolchain("0.7.1", "3.12.0", "0.25.1"))
    left = tmp_path / "a" / "hello.py"
    right = tmp_path / "b" / "hello.py"
    sibling = tmp_path / "shared.py"
    for path in (left, right, sibling):
        path.parent.mkdir(exist_ok=True)
        path.write_text("answer = 1\n")
    left_digest = build.compute_digest(str(left), "wf", "", None, str(tmp_path))
    right_digest = build.compute_digest(str(right), "wf", "", None, str(tmp_path))
    assert left_digest != right_digest
    sibling.write_text("answer = 2\n")
    assert build.compute_digest(str(left), "wf", "", None, str(tmp_path)) != left_digest
