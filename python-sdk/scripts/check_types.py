#!/usr/bin/env python3
"""Type-check the SDK and pin what mypy says about update-handler results (cleat#4671).

Two checks, both always run:

1. ``mypy`` over ``cleat_sdk`` with ``[tool.mypy]`` from ``pyproject.toml``.
2. ``mypy`` over ``tests/typecheck/update_handler_types.py``, compared with the
   ``# expect:`` / ``# good:`` markers in that file. ``JsonText`` is a
   ``NewType``, erased at run time, so this is the only thing that says a
   bare-text handler is rejected and a ``json_text(...)`` one is not.

Exit status, which CLAUDE.md's three-status rule asks for:

    0   both checks passed
    1   a finding: mypy reported something, or the fixture disagrees with its markers
    2   UNMEASURED: the check could not establish what it measures. This is a
        failure of the check, not a finding about the tree.

Each run gets its own temporary ``--cache-dir``: a read-only cache directory
crashed mypy 2.4.1 with INTERNAL ERROR.
"""

from __future__ import annotations

import importlib.util
import json
import re
import subprocess
import sys
import tempfile
from collections import Counter
from pathlib import Path

SDK_ROOT = Path(__file__).resolve().parent.parent
FIXTURE = Path("tests/typecheck/update_handler_types.py")

# The forms the guarantee is about. A fixture that lost one of these has stopped
# proving what it is named for, whatever mypy says about the rest.
REQUIRED_GOOD = {"json_text", "raw_json", "none", "jsontext_return"}

EXPECT_RE = re.compile(r"#\s*expect:\s*([a-z0-9_,\s-]+?)\s*(?:#|$)")
GOOD_RE = re.compile(r"#\s*good:\s*([A-Za-z0-9_]+)\s*(?:#|$)")
UNRESOLVED = {"import-not-found", "import-untyped"}


class Unmeasured(Exception):
    """The check could not establish what it measures."""


def run_mypy(args: list[str]) -> subprocess.CompletedProcess[str]:
    with tempfile.TemporaryDirectory(prefix="mypy-cache-") as cache:
        proc = subprocess.run(
            [sys.executable, "-m", "mypy", "--cache-dir", cache, *args],
            cwd=SDK_ROOT,
            capture_output=True,
            text=True,
            check=False,
        )
    if proc.returncode not in (0, 1):
        raise Unmeasured(f"mypy exited {proc.returncode}, not 0 or 1:\n{proc.stdout}{proc.stderr}")
    return proc


def check_sdk() -> tuple[bool, str]:
    proc = run_mypy([])
    out = (proc.stdout + proc.stderr).strip()
    last = out.splitlines()[-1] if out else ""
    return proc.returncode == 0, f"{out}\nsdk: rc={proc.returncode} ({last})"


def parse_markers(text: str) -> tuple[dict[int, Counter[str]], dict[int, str]]:
    expect: dict[int, Counter[str]] = {}
    good: dict[int, str] = {}
    for n, line in enumerate(text.splitlines(), start=1):
        m = EXPECT_RE.search(line)
        if m:
            expect[n] = Counter(c.strip() for c in m.group(1).split(",") if c.strip())
        g = GOOD_RE.search(line)
        if g:
            good[n] = g.group(1)
    return expect, good


def check_fixture() -> tuple[bool, str]:
    expect, good = parse_markers((SDK_ROOT / FIXTURE).read_text())
    if not expect:
        raise Unmeasured(f"{FIXTURE} has no '# expect:' markers, so it pins nothing")
    missing = REQUIRED_GOOD - set(good.values())
    if missing:
        raise Unmeasured(f"{FIXTURE} lost its '# good:' forms: {sorted(missing)}")

    proc = run_mypy(["--follow-imports=silent", "-O", "json", str(FIXTURE)])
    actual: dict[int, Counter[str]] = {}
    messages: dict[int, list[str]] = {}
    for raw in proc.stdout.splitlines():
        if not raw.strip():
            continue
        try:
            rec = json.loads(raw)
        except json.JSONDecodeError as exc:
            raise Unmeasured(f"mypy output line is not JSON ({exc}): {raw!r}") from exc
        if rec.get("severity") != "error":
            continue
        if rec["code"] in UNRESOLVED:
            raise Unmeasured(
                f"mypy could not resolve an import ({rec['message']}); every expected "
                "error would be reported as Any"
            )
        actual.setdefault(rec["line"], Counter())[rec["code"]] += 1
        messages.setdefault(rec["line"], []).append(f"{rec['code']}: {rec['message']}")

    lines: list[str] = []
    ok = True
    for n in sorted(set(expect) | set(actual)):
        want, got = expect.get(n, Counter()), actual.get(n, Counter())
        if want != got:
            ok = False
            tag = f" [good: {good[n]}]" if n in good else ""
            lines.append(
                f"  {FIXTURE}:{n}{tag}: expected {sorted(want.elements())}, got {sorted(got.elements())}"
            )
            lines.extend(f"      {m}" for m in messages.get(n, []))
    n_exp, n_got = sum(sum(c.values()) for c in expect.values()), sum(sum(c.values()) for c in actual.values())
    lines.append(
        f"fixture: expected {n_exp} errors on {len(expect)} lines, got {n_got}; "
        f"good forms {len(set(good.values()) & REQUIRED_GOOD)}/{len(REQUIRED_GOOD)} required "
        f"({len(good)} marked)"
    )
    return ok, "\n".join(lines)


def main() -> int:
    if importlib.util.find_spec("mypy") is None:
        print(f"UNMEASURED: mypy is not importable by {sys.executable}")
        print("this is a failure of the check, not a finding about the tree")
        return 2
    import mypy.version

    print(f"mypy {mypy.version.__version__} python {sys.version_info.major}.{sys.version_info.minor} cwd={SDK_ROOT}")

    findings = False
    unmeasured = False
    for name, check in (("sdk", check_sdk), ("fixture", check_fixture)):
        try:
            ok, report = check()
        except Unmeasured as exc:
            unmeasured = True
            print(f"UNMEASURED ({name}): {exc}")
            continue
        print(report)
        if not ok:
            findings = True
            print(f"FAIL ({name})")
        else:
            print(f"ok ({name})")

    if unmeasured:
        print("this is a failure of the check, not a finding about the tree")
        return 2
    return 1 if findings else 0


if __name__ == "__main__":
    sys.exit(main())
