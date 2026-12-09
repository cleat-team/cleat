#!/usr/bin/env python3
"""Report a tracked package-lock.json whose recorded copy of a `file:`-linked
local npm package has drifted from that package's own package.json.

cleat#2455 / cleat#2506: `examples/widget-store-as/package-lock.json` pinned
`@cleat/sdk@0.1.0` with `peerDependencies.assemblyscript ^0.27.0` while
`packages/cleat-as/package.json` had moved to `0.3.2` / `^0.28.19`, and
`npm ci` refused. Nothing in CI ran `npm ci` there, so nothing noticed. (Both directories were removed
with the AssemblyScript SDK, cleat#4023.) As of ff2007d6 no tracked package.json with a
package-lock.json beside it declared a `file:` dependency, so a run compared nothing. Until
cleat#4086 it still printed `OK:` over those zero inputs, which a CI log cannot tell from a guard
that looked and found nothing wrong; it now prints an `UNMEASURED: compared 0` line instead, and it
prints the number of pairs it compared whenever it prints `OK:`. The guard stays so the next
`file:` dependency is checked.

Two guards existed before this one and neither reaches the case above:
`.github/workflows/plugin-harness-ci.yml`'s "Tests did not rewrite their own
fixtures" step diffs `tests/plugin-harness/testdata` for files a TEST RUN
changed -- it only sees drift a job's own steps introduce, in a job that
never touches `examples/` or `packages/cleat-as` in the first place (both
since removed with the AssemblyScript SDK, cleat#4023; the mechanism below
is unchanged and is exercised by `--self-test`'s synthetic trees). And
nothing else reads a lockfile's `file:` entries at all.

This script needs no npm and no network: it parses package.json/
package-lock.json directly and compares the two copies. The mapping from
consumer to source is DERIVED from every tracked package.json's own `file:`
dependencies, per cleat#2455's rule -- "any tracked lock that pins a local
package" -- rather than a hardcoded list of directories, so a new example or
package acquires the check by using the same `file:` convention everything
else here already uses.

    scripts/check-local-package-mirrors.py              # check the tree
    scripts/check-local-package-mirrors.py --self-test   # known-positive/negative

Exit codes:
  0  clean, OR no `file:` pair was compared (see ZERO_INPUT_EXIT below). The
     second case prints a stdout line starting `UNMEASURED: compared 0` and
     never `OK:`.
  1  a lock has drifted.
  2  could not establish what to check (a package.json, a lock or a `file:`
     source does not exist or does not parse -- a defect in the check itself,
     not a finding about the tree; see CLAUDE.md's "give 'I could not look' its
     own exit status").

The `UNMEASURED:` prefix therefore appears with two exit codes. On STDERR it
goes with exit 2 (something could not be read). On STDOUT, as
`UNMEASURED: compared 0`, it goes with exit ZERO_INPUT_EXIT (0 as shipped).
Match the stream, or the `compared 0` text, not the prefix alone.

The zero-input exit status is a departure from CLAUDE.md's rule that "0" and
"2" must not be the same status: a run that compared nothing is the
could-not-establish case, and by that rule it would exit 2. It exits 0 because
cleat#4086 option 2 ("exit 2 when there are zero `file:` entries") is correct
only once either the guard is deleted or the CI step tolerates exit 2, and
neither was in scope there. The ci.yml Lint step reads this script's exit
status only, so exit 2 would have turned Lint red on develop until a tracked
lock carries a `file:` entry. Set ZERO_INPUT_EXIT to 2 to take that decision.
In GitHub Actions the zero-input state also raises a `::warning::`
annotation, the one machine-visible difference between a run that compared
nothing and one that compared something.
"""

import io
import json
import os
import pathlib
import subprocess
import sys
import tempfile

REPO_ROOT = pathlib.Path(__file__).resolve().parent.parent

# The exit status of a run that compared zero `file:` pairs. 0 as shipped
# (cleat#4086): the ci.yml Lint step failed on any non-zero exit when this was
# written, and zero pairs was the tree's state, so 2 would have made every
# Lint run red from the merge onward. The module docstring has the full
# reasoning. `--self-test` asserts against this constant, so changing it to 2
# is a one-line change that the self-test follows.
ZERO_INPUT_EXIT = 0

ANNOTATION_TITLE = "Local package lockfile mirror guard"

# Fields compared between a source package.json and a consumer lock's copy of
# it. Both are things that have drifted here before: the version (cleat#2506's
# stale 0.1.0) and the peer range (cleat#2506: "the peerDependencies part is
# the half a version-mirror check would miss, and it is the half that has
# drifted furthest here").
COMPARED_FIELDS = ("version", "peerDependencies")


def tracked_files(pattern):
    out = subprocess.run(
        ["git", "ls-files", "--full-name", pattern],
        cwd=REPO_ROOT, capture_output=True, text=True, check=True,
    )
    return [REPO_ROOT / line for line in out.stdout.splitlines() if line]


def load_json(path):
    with open(path, encoding="utf-8") as f:
        return json.load(f)


def find_local_dependencies(package_json_path):
    """Yield (dep_name, source_package_json_path) for each file: dependency."""
    try:
        data = load_json(package_json_path)
    except (OSError, json.JSONDecodeError) as exc:
        raise CheckError(f"{package_json_path}: {exc}") from exc

    deps = {}
    deps.update(data.get("dependencies", {}) or {})
    deps.update(data.get("devDependencies", {}) or {})
    for name, spec in deps.items():
        if not isinstance(spec, str) or not spec.startswith("file:"):
            continue
        rel = spec[len("file:"):]
        source = (package_json_path.parent / rel / "package.json").resolve()
        yield name, source


def lockfile_entry(lock_data, dep_name):
    """Find dep_name's own recorded copy inside a v2/v3 lockfile's "packages" map.

    Two shapes exist in this repo's tracked locks for a `file:`-linked
    package, and this has to read both. The newer, workspace-`link: true`
    shape carries the package at its own relative-path key (with an explicit
    "name" field) and a separate `"node_modules/<name>": {"link": true}`
    pointer with no version of its own. The older shape -- what
    `examples/widget-store-as/package-lock.json` carried before cleat#2457 --
    has only `"node_modules/<name>"`, with the real "version" and
    "peerDependencies" right there and no "name" field at all (npm infers the
    name from the key in that shape). So identify the entry by name where one
    is given, and by the key's own `node_modules/<name>` suffix otherwise --
    never by the key alone, which is a filesystem path in the newer shape.
    """
    for key, entry in (lock_data.get("packages") or {}).items():
        if not isinstance(entry, dict) or "version" not in entry:
            continue
        name = entry.get("name")
        if name is None and key.startswith("node_modules/"):
            name = key[len("node_modules/"):]
        if name == dep_name:
            return entry
    return None


class CheckError(Exception):
    """The check could not establish what it was measuring."""


def check_repo():
    """Return (findings, unmeasured, scan).

    findings and unmeasured are lists of strings. scan is a dict of how much
    the run looked at, so that a run that compared nothing can say so:
      package_json   tracked package.json files visited
      with_lock      of those, with a package-lock.json beside them
      with_file_dep  of those, declaring at least one `file:` dependency
      compared       (consumer, dependency) pairs that reached the lock
                     comparison; a pair whose source is missing or does not
                     parse is NOT counted
    A package.json with no lock beside it is not parsed, so a `file:`
    dependency there is not counted in with_file_dep either.
    """
    findings = []
    unmeasured = []
    scan = {"package_json": 0, "with_lock": 0, "with_file_dep": 0, "compared": 0}

    source_cache = {}

    for consumer in tracked_files("*/package.json") + tracked_files("package.json"):
        scan["package_json"] += 1
        lock = consumer.parent / "package-lock.json"
        if not lock.exists():
            continue
        scan["with_lock"] += 1
        try:
            local_deps = list(find_local_dependencies(consumer))
        except CheckError as exc:
            unmeasured.append(str(exc))
            continue
        if not local_deps:
            continue
        scan["with_file_dep"] += 1

        try:
            lock_data = load_json(lock)
        except (OSError, json.JSONDecodeError) as exc:
            unmeasured.append(f"{lock}: {exc}")
            continue

        for dep_name, source_path in local_deps:
            if not source_path.exists():
                unmeasured.append(
                    f"{consumer.relative_to(REPO_ROOT)}: {dep_name} points at "
                    f"{source_path}, which does not exist"
                )
                continue

            if source_path not in source_cache:
                try:
                    source_cache[source_path] = load_json(source_path)
                except (OSError, json.JSONDecodeError) as exc:
                    unmeasured.append(f"{source_path}: {exc}")
                    source_cache[source_path] = None
            source_data = source_cache[source_path]
            if source_data is None:
                continue

            scan["compared"] += 1
            entry = lockfile_entry(lock_data, dep_name)
            if entry is None:
                findings.append(
                    f"{lock.relative_to(REPO_ROOT)}: no entry for {dep_name} "
                    f"carrying a version -- npm ci will refuse here"
                )
                continue

            for field in COMPARED_FIELDS:
                want = source_data.get(field)
                got = entry.get(field)
                if field == "peerDependencies":
                    # Only compare the peer this dependency itself declares a
                    # range for; an unrelated peer in one or the other is not
                    # this check's business.
                    want = {k: v for k, v in (want or {}).items()}
                    got = {k: v for k, v in (got or {}).items()}
                    common = set(want) & set(got)
                    want = {k: want[k] for k in common}
                    got = {k: got[k] for k in common}
                if want and want != got:
                    findings.append(
                        f"{lock.relative_to(REPO_ROOT)}: {dep_name}.{field} is "
                        f"{got!r}, but {source_path.relative_to(REPO_ROOT)} says {want!r}"
                    )

    return findings, unmeasured, scan


def summarize(findings, unmeasured, scan, github_actions):
    """Turn a check_repo() result into (exit_code, stdout_lines, stderr_lines).

    Pure, so --self-test can pin every outcome. The first matching branch wins:
    drift (1), then could-not-read (2), then compared-nothing
    (ZERO_INPUT_EXIT), then clean (0). Could-not-read must precede
    compared-nothing: a run whose only consumer points at a missing source has
    compared == 0 too, and must stay exit 2.
    """
    out = []
    err = [f"UNMEASURED: {u}" for u in unmeasured]

    if findings:
        out.extend(f"DRIFT: {f}" for f in findings)
        out.append("")
        out.append(f"{len(findings)} local package lock(s) have drifted from the "
                   f"package.json they mirror. Regenerate with "
                   f"`npm install --package-lock-only --ignore-scripts` in the "
                   f"listed directory.")
        return 1, out, err

    if unmeasured:
        return 2, out, err

    if scan["compared"] == 0:
        out.extend([
            "UNMEASURED: compared 0 file: dependencies -- this guard checked "
            "nothing, and this is NOT a pass.",
            f"  Scanned {scan['package_json']} tracked package.json: "
            f"{scan['with_lock']} with a package-lock.json beside them, and "
            f"{scan['with_file_dep']} of those {scan['with_lock']} declare a "
            f'"file:" dependency.',
            '  (A package.json with no package-lock.json beside it is not read, '
            'so a "file:" dependency there is not counted.)',
            '  This clears itself when a tracked package.json that has a '
            'package-lock.json beside it declares',
            '  "<name>": "file:<path>" in dependencies or devDependencies; npm '
            'then records that package in the lock.',
            f"  Exit status for this state is ZERO_INPUT_EXIT = {ZERO_INPUT_EXIT} "
            f"in this script (cleat#4086); its comment says why.",
        ])
        if github_actions:
            out.append(
                f"::warning title={ANNOTATION_TITLE}::UNMEASURED: compared 0 "
                f"file: dependencies -- this guard checked nothing (cleat#4086)"
            )
        return ZERO_INPUT_EXIT, out, err

    out.append(f"OK: compared {scan['compared']} file: dependency pair(s); every "
               f"tracked lock's copy matches its source package.json.")
    return 0, out, err


def run_check(out, err, github_actions):
    """Run the check on the current tree, write the report to the two streams,
    and return (exit_code, (findings, unmeasured, scan))."""
    result = check_repo()
    code, out_lines, err_lines = summarize(*result, github_actions)
    for line in err_lines:
        print(line, file=err)
    for line in out_lines:
        print(line, file=out)
    return code, result


def _on_tree(tmp, fn):
    """Call fn() with REPO_ROOT and tracked_files pointed at the tree in tmp."""
    global REPO_ROOT, tracked_files
    real_repo_root, real_tracked = REPO_ROOT, tracked_files
    REPO_ROOT = tmp
    tracked_files = lambda pattern: list(tmp.glob(pattern))  # noqa: E731
    try:
        return fn()
    finally:
        REPO_ROOT, tracked_files = real_repo_root, real_tracked


def _write(root, rel, data):
    path = root / rel
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(data))


class _Case:
    """One self-test case: runs run_check over a tree, records failures, and
    prints what the guard said so a reader of the log sees the text."""

    def __init__(self, name, tmp, github_actions):
        self.name = name
        self.failures = []
        out, err = io.StringIO(), io.StringIO()
        self.code, (self.findings, self.unmeasured, self.scan) = _on_tree(
            tmp, lambda: run_check(out, err, github_actions))
        self.out = out.getvalue().splitlines()
        self.err = err.getvalue().splitlines()

    def expect(self, cond, why):
        if not cond:
            self.failures.append(why)

    def expect_code(self, want):
        self.expect(self.code == want, f"exit {self.code}, expected {want}")

    def expect_scan(self, **want):
        for k, v in want.items():
            self.expect(self.scan[k] == v, f"scan[{k!r}] == {self.scan[k]}, expected {v}")

    def no_line_starts(self, lines, prefix, stream):
        bad = [l for l in lines if l.startswith(prefix)]
        self.expect(not bad, f"{stream} has a line starting {prefix!r}: {bad[:1]}")

    def report(self):
        """Print `<NAME> passed:` or `<NAME> FAILED: ...`, then the captured
        lines. A workflow command is echoed with its `::` removed, or
        --self-test would raise a real annotation in CI."""
        if self.failures:
            print(f"{self.name} FAILED: " + "; ".join(self.failures))
        else:
            print(f"{self.name} passed:")
        print(f"  exit={self.code} scan={self.scan}")
        for stream, lines in (("stdout", self.out), ("stderr", self.err)):
            for line in lines:
                if line.startswith("::"):
                    line = "(annotation) " + line[2:]
                print(f"  {stream}| {line}")
        return not self.failures


def _drift_tree(tmp):
    """The two-consumer tree: new and old lock shapes, both drifted."""
    _write(tmp, "source/package.json", {
        "name": "@acme/sdk", "version": "2.0.0",
        "peerDependencies": {"widget": "^9.0.0"},
    })
    _write(tmp, "consumer/package.json", {
        "name": "consumer-app",
        "devDependencies": {"@acme/sdk": "file:../source"},
    })
    # New (workspace link:true) shape -- the entry carries an explicit "name".
    _write(tmp, "consumer/package-lock.json", {
        "packages": {
            "../source": {
                "name": "@acme/sdk", "version": "1.0.0",
                "peerDependencies": {"widget": "^8.0.0"},
            },
            "node_modules/@acme/sdk": {"resolved": "../source", "link": True},
        }
    })
    # Old shape -- exactly what examples/widget-store-as/package-lock.json
    # carried before cleat#2457/#2506: only "node_modules/<name>", no "name"
    # field, name inferred from the key.
    _write(tmp, "consumer-old-shape/package.json", {
        "name": "consumer-old-shape-app",
        "devDependencies": {"@acme/sdk": "file:../source"},
    })
    _write(tmp, "consumer-old-shape/package-lock.json", {
        "packages": {
            "node_modules/@acme/sdk": {
                "version": "1.0.0", "resolved": "file:../source",
                "peerDependencies": {"widget": "^8.0.0"},
            },
        }
    })


def run_self_test():
    """Named cases, each driving run_check() so that every exit code the
    script can return, and the text that goes with it, is pinned:

      KNOWN-NEGATIVE           the real tree: clean, and its output agrees with its own count
      ZERO-INPUTS              a lock with no file: dependency: compared 0 is not an OK
      FILE-DEP-WITHOUT-LOCK    a file: dependency with no lock beside it counts as zero
      FILE-DEP-MISSING-SOURCE  a file: dependency whose source is gone: exit 2, not the zero state
      DRIFT-AND-MISSING-SOURCE drift and an unreadable source together: drift wins, exit 1
      MATCHING-PIN             one pair that matches: OK, counted
      DRIFTED-COPIES           the manufactured mismatches: all four caught

    The known-positive cases need no database, npm or network. The script's
    exit status is asserted against ZERO_INPUT_EXIT, not a literal 0, so the
    constant can be changed without this reporting a broken check.
    """
    ok = True

    # KNOWN-NEGATIVE: the real tree. Must NOT require compared > 0 -- that is
    # exactly the zero state this guard now reports instead of passing.
    out, err = io.StringIO(), io.StringIO()
    code, (findings, unmeasured, scan) = run_check(out, err, False)
    out_lines = out.getvalue().splitlines()
    first = out_lines[0] if out_lines else ""
    want_code = ZERO_INPUT_EXIT if scan["compared"] == 0 else 0
    want_prefix = ("UNMEASURED: compared 0" if scan["compared"] == 0
                   else f"OK: compared {scan['compared']} ")
    problems = []
    if unmeasured:
        problems.append("check_repo() could not measure the real tree: " + "; ".join(unmeasured))
    if findings:
        problems.append("the real tree should be clean right now and is not: " + "; ".join(findings))
    if not problems and code != want_code:
        problems.append(f"exit {code}, expected {want_code}")
    if not problems and not first.startswith(want_prefix):
        problems.append(f"first stdout line {first!r} does not start {want_prefix!r}")
    if problems:
        print("KNOWN-NEGATIVE FAILED: " + "; ".join(problems))
        ok = False
    else:
        print(f"KNOWN-NEGATIVE passed: the real tree reports clean. exit={code} scan={scan}")
        print(f"  stdout| {first}")

    def case(name, build, github_actions, checks):
        nonlocal ok
        with tempfile.TemporaryDirectory() as tmp:
            tmp = pathlib.Path(tmp).resolve()
            build(tmp)
            c = _Case(name, tmp, github_actions)
        checks(c)
        ok = c.report() and ok

    def annotation_lines(c):
        return [l for l in c.out if l.startswith("::")]

    # ZERO-INPUTS: the lock exists, no file: dependency.
    def build_zero(tmp):
        _write(tmp, "app/package.json", {"name": "app", "dependencies": {"left-pad": "^1.3.0"}})
        _write(tmp, "app/package-lock.json", {"packages": {}})

    def check_zero(c):
        c.expect_scan(package_json=1, with_lock=1, with_file_dep=0, compared=0)
        c.expect_code(ZERO_INPUT_EXIT)
        c.expect(bool(c.out) and c.out[0].startswith("UNMEASURED: compared 0"),
                 "first stdout line does not start 'UNMEASURED: compared 0'")
        c.no_line_starts(c.out, "OK:", "stdout")
        text = "\n".join(c.out)
        c.expect('"file:<path>"' in text, "message does not say what clears it")
        c.expect("ZERO_INPUT_EXIT" in text, "message does not name ZERO_INPUT_EXIT")
        c.no_line_starts(c.out, "::", "stdout")
        c.expect(not c.err, "stderr is not empty")

    case("ZERO-INPUTS (github_actions=False)", build_zero, False, check_zero)

    def check_zero_ga(c):
        check_zero_ga_base(c)
        lines = annotation_lines(c)
        c.expect(len(lines) == 1 and lines[0].startswith(
            f"::warning title={ANNOTATION_TITLE}::UNMEASURED: compared 0"),
            f"expected exactly one ::warning annotation, got {lines}")

    def check_zero_ga_base(c):
        c.expect_scan(package_json=1, with_lock=1, with_file_dep=0, compared=0)
        c.expect_code(ZERO_INPUT_EXIT)
        c.expect(bool(c.out) and c.out[0].startswith("UNMEASURED: compared 0"),
                 "first stdout line does not start 'UNMEASURED: compared 0'")
        c.no_line_starts(c.out, "OK:", "stdout")

    case("ZERO-INPUTS (github_actions=True)", build_zero, True, check_zero_ga)

    # FILE-DEP-WITHOUT-LOCK: a package.json with no lock is not read, so its
    # file: dependency is not counted.
    def build_nolock(tmp):
        _write(tmp, "source/package.json", {"name": "@acme/sdk", "version": "2.0.0"})
        _write(tmp, "consumer/package.json",
               {"name": "consumer-app", "dependencies": {"@acme/sdk": "file:../source"}})

    def check_nolock(c):
        c.expect_scan(package_json=2, with_lock=0, with_file_dep=0, compared=0)
        c.expect_code(ZERO_INPUT_EXIT)
        c.expect(bool(c.out) and c.out[0].startswith("UNMEASURED: compared 0"),
                 "first stdout line does not start 'UNMEASURED: compared 0'")
        c.expect("is not read" in "\n".join(c.out),
                 "message does not say a lockless package.json is not read")
        c.no_line_starts(c.out, "OK:", "stdout")

    case("FILE-DEP-WITHOUT-LOCK", build_nolock, False, check_nolock)

    # FILE-DEP-MISSING-SOURCE: the only case where with_file_dep and compared
    # differ, and where exit 2 and the zero state compete. Run with
    # github_actions=True so a leaked annotation would show.
    def build_missing(tmp):
        _write(tmp, "consumer/package.json",
               {"name": "consumer-app", "dependencies": {"@acme/sdk": "file:../missing"}})
        _write(tmp, "consumer/package-lock.json", {"packages": {}})

    def check_missing(c):
        c.expect_scan(with_lock=1, with_file_dep=1, compared=0)
        c.expect(len(c.unmeasured) == 1 and "does not exist" in c.unmeasured[0],
                 f"expected one 'does not exist' unmeasured entry, got {c.unmeasured}")
        c.expect_code(2)
        c.expect(bool(c.err) and c.err[0].startswith(
            "UNMEASURED: consumer/package.json: @acme/sdk points at"),
            f"first stderr line is {c.err[:1]}")
        c.expect(not c.out, f"stdout is not empty: {c.out}")

    case("FILE-DEP-MISSING-SOURCE", build_missing, True, check_missing)

    # DRIFT-AND-MISSING-SOURCE: both lists non-empty; drift (1) wins and its
    # regenerate hint prints, with the unmeasured line still on stderr.
    def build_both(tmp):
        _drift_tree(tmp)
        _write(tmp, "gone/package.json",
               {"name": "gone-app", "dependencies": {"@acme/nope": "file:../nope"}})
        _write(tmp, "gone/package-lock.json", {"packages": {}})

    def check_both(c):
        c.expect_code(1)
        c.expect(len(c.findings) == 4, f"expected 4 findings, got {len(c.findings)}")
        c.expect(len(c.unmeasured) == 1, f"expected 1 unmeasured, got {len(c.unmeasured)}")
        c.expect(sum(l.startswith("DRIFT:") for l in c.out) == 4, "stdout lacks 4 DRIFT lines")
        c.expect("npm install --package-lock-only" in "\n".join(c.out), "no regenerate hint")
        c.expect(len(c.err) == 1 and c.err[0].startswith("UNMEASURED: "),
                 f"stderr is {c.err}")

    case("DRIFT-AND-MISSING-SOURCE", build_both, True, check_both)

    # MATCHING-PIN: one pair, in sync. github_actions=True: no annotation here.
    def build_match(tmp):
        _write(tmp, "source/package.json", {
            "name": "@acme/sdk", "version": "2.0.0",
            "peerDependencies": {"widget": "^9.0.0"},
        })
        _write(tmp, "consumer/package.json", {
            "name": "consumer-app", "devDependencies": {"@acme/sdk": "file:../source"},
        })
        _write(tmp, "consumer/package-lock.json", {"packages": {
            "node_modules/@acme/sdk": {
                "version": "2.0.0", "resolved": "file:../source",
                "peerDependencies": {"widget": "^9.0.0"},
            },
        }})

    def check_match(c):
        c.expect_scan(with_lock=1, with_file_dep=1, compared=1)
        c.expect(not c.findings and not c.unmeasured, "findings or unmeasured is non-empty")
        c.expect_code(0)
        c.expect(len(c.out) == 1 and c.out[0].startswith("OK: compared 1 "),
                 f"stdout is {c.out}, expected one line starting 'OK: compared 1 '")
        c.no_line_starts(c.out, "::", "stdout")
        c.expect(not c.err, f"stderr is {c.err}")
        c.expect("UNMEASURED" not in "\n".join(c.out), "stdout mentions UNMEASURED")

    case("MATCHING-PIN", build_match, True, check_match)

    # DRIFTED-COPIES: the known-positive. github_actions=True: no annotation.
    def check_drift(c):
        c.expect_scan(compared=2)
        c.expect_code(1)
        c.expect(len(c.findings) == 4,
                 f"expected 4 findings (version+peerDeps, new shape and old shape), "
                 f"got {len(c.findings)}")
        c.expect(not c.unmeasured, f"unmeasured is {c.unmeasured}")
        c.expect(sum(l.startswith("DRIFT:") for l in c.out) == 4, "stdout lacks 4 DRIFT lines")
        c.expect("npm install --package-lock-only" in "\n".join(c.out), "no regenerate hint")
        c.no_line_starts(c.out, "OK:", "stdout")
        c.no_line_starts(c.out, "UNMEASURED: compared 0", "stdout")
        c.no_line_starts(c.out, "::", "stdout")

    case("DRIFTED-COPIES", _drift_tree, True, check_drift)

    return ok


def main():
    if "--self-test" in sys.argv[1:]:
        sys.exit(0 if run_self_test() else 1)

    code, _ = run_check(sys.stdout, sys.stderr, os.environ.get("GITHUB_ACTIONS") == "true")
    sys.exit(code)


if __name__ == "__main__":
    main()
