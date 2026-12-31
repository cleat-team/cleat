#!/usr/bin/env python3
"""Fail when a nested go.mod pins the root module at a stale version (cleat#5368).

cleat's nested modules (cleat/, cleat/backendkit/, tests/*, examples/) require
github.com/cleat-team/cleat and resolve it through a `replace ... => ../..`, so inside the
repository the version in the require line is a label that nothing reads. It is not a label to
anyone outside: the require line a nested module is TAGGED with is the minimum root version that
an external consumer's module resolution selects, and the release process owns bumping it ("UPDATE
THIS at each release", cleat/go.mod). Nothing checked that it was bumped, and it sat at v0.6.1
while the release was 0.8.1.

  (1) every tracked go.mod other than the root that requires github.com/cleat-team/cleat pins a
      version that is not a major or minor behind the release version (python-sdk/pyproject.toml,
      the same source check-app-design-docs.py rule (d) reads). A patch behind passes; a newer pin
      passes; a v0.0.0 or other pseudo-version older by major.minor is a hit;
  (2) the root go.mod does not require an in-repo nested module (a tracked go.mod whose module path
      is github.com/cleat-team/cleat/<dir>) at a pseudo-version. A pseudo-version is a commit, not
      a release, and the root go.mod has no `replace`, so it is what every shipped binary builds.

What it does not catch, so nobody reads a pass as more than it is:

  * Rule (2) is pseudo-only on purpose. It reads no tags: Lint's checkout fetches none, so the
    check cannot know whether a newer nested tag exists, and a clause saying "behind the release"
    would be red at every release prep before the new tag does. A release-tag pin that is behind
    passes. A v0.0.0 or other pre-release root pin that is not a pseudo-version passes both rules.
  * Rule (2) covers the root go.mod only, as the issue scopes it. examples/go.mod's pin of
    backendkit is not read.
  * The require lines of a module other than the root and its in-repo nested modules are not
    read, and no `replace` directive is read: a stale pin behind a replace is the point.
  * Comment lines and `replace`/`exclude` blocks are not requires. That is structural (the first
    token of a comment line is not a module path; the block type is tracked), and only the second
    has a mutation point.

Release prep: rule (1) goes red when python-sdk/pyproject.toml moves, exactly as check-app-design-docs
rule (d) does, and is satisfied in the same change by bumping the require lines (no tag is needed,
because the replace overrides it). Rule (2) does not move at release prep.

Known hits. The pins that were stale when this check landed are listed in
scripts/nested-gomod-pins-known-failures.txt as <go.mod> TAB <rule> TAB <module> TAB <version>. The
version is part of the key, so a pin bumped to another stale version is a new hit. The ledger can
only shrink: a hit not listed fails, and a listed line that no longer matches a hit fails
("stale ledger entry, delete the line").

Exit status: 0 passed, 1 a finding, 2 UNMEASURED (the check could not establish what it measures:
git failed, the helpers did not load, the version source is unreadable, no nested go.mod is
tracked, a version did not parse, the ledger is missing or malformed, a mutation did not apply).
1 and 2 both fail CI; 2 says the check is broken and the pins may be fine.

Modes: no argument checks the tree; --list prints the current findings in ledger format and exits
0 (it neither reads nor needs the ledger); --self-test runs the fixture cases; --mutation-test
shows each rule and each ledger direction is load-bearing. Python 3.9+, standard library only.
"""

import importlib.util
import os
import re
import subprocess
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
HELPERS_REL = "check-app-design-docs.py"
LEDGER = "scripts/nested-gomod-pins-known-failures.txt"
ROOT_MODULE = "github.com/cleat-team/cleat"
RULES = ("stale-self-require", "nested-pin-not-release")
NEEDED = ("Tree", "Unmeasured", "clean_env", "git_toplevel", "repo_version", "VERSION_SOURCE")

VERSION = re.compile(r"^v(\d+)\.(\d+)\.(\d+)(-[^+]*)?(\+.*)?$")
PSEUDO = re.compile(r"(?:^|\.)\d{14}-[0-9a-f]{12}$")
BLOCK_OPEN = re.compile(r"^(require|replace|exclude|retract|tool|godebug|ignore)\s*\($")


class Unmeasured(Exception):
    """The check could not establish what it measures."""


H = None
H_ERROR = None


def load_helpers():
    path = os.environ.get("CLEAT_DOC_HELPERS") or os.path.join(HERE, HELPERS_REL)
    try:
        spec = importlib.util.spec_from_file_location("cleat_doc_helpers_for_gomod", path)
        mod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(mod)
        for name in NEEDED:
            getattr(mod, name)
    except Exception as exc:  # noqa: BLE001 - a helper that does not load is UNMEASURED
        return None, "cannot load the helpers from %s: %s" % (path, exc)
    return mod, None


H, H_ERROR = load_helpers()
LINK_ERRORS = (Unmeasured, H.Unmeasured) if H is not None else (Unmeasured,)


def parse_go_mod(text):
    """Return (module path or None, [(module, version, line number)]) for the requires."""
    module = None
    requires = []
    block = None
    for n, raw in enumerate(text.split("\n"), 1):
        s = raw.strip()
        if not s or s.startswith("//"):
            continue
        if block is None:
            m = BLOCK_OPEN.match(re.sub(r"\s*//.*$", "", s))
            if m:
                block = m.group(1)  # MUTATION-POINT x-blocktype
                continue
        elif s.split("//")[0].strip() == ")":
            block = None
            continue
        tokens = s.split()
        if block is None:
            if tokens[0] == "module" and len(tokens) > 1:
                module = tokens[1].strip('"')
            elif tokens[0] == "require" and len(tokens) > 2:
                requires.append((tokens[1], tokens[2], n))
        elif block == "require" and len(tokens) > 1:
            requires.append((tokens[0], tokens[1], n))
    return module, requires


def parse_version(v, where):
    m = VERSION.match(v)
    if not m:
        raise Unmeasured("%s: %r is not a version this check can read" % (where, v))
    return int(m.group(1)), int(m.group(2)), bool(m.group(4) and PSEUDO.search(m.group(4)[1:]))


class Mods:
    def __init__(self, root):
        self.tree = H.Tree(root)
        self.gomods = [f for f in self.tree.files if f == "go.mod" or f.endswith("/go.mod")]
        if "go.mod" not in self.tree.fileset:
            raise Unmeasured("the root go.mod is not tracked")
        self.nested = [f for f in self.gomods if f != "go.mod"]
        if not self.nested:
            raise Unmeasured("no nested go.mod is tracked, so there is nothing to compare")
        self.parsed = {f: parse_go_mod(self.tree.read(f)) for f in self.gomods}
        version, _ = H.repo_version(self.tree)
        m = re.match(r"^(\d+)\.(\d+)", version)
        if not m:
            raise Unmeasured("%s names %r, which is not major.minor[.patch]" % (H.VERSION_SOURCE, version))
        self.release = (int(m.group(1)), int(m.group(2)))
        self.release_text = version


def rule_stale(mods):
    """(1) a nested go.mod's require of the root module is not a major or minor behind the release."""
    pass  # MUTATION-POINT rule-1
    out = []
    for f in mods.nested:
        for module, version, n in mods.parsed[f][1]:
            if module != ROOT_MODULE:
                continue
            major, minor, _ = parse_version(version, "%s:%d" % (f, n))
            if (major, minor) < mods.release:
                out.append((f, n, "stale-self-require", module, version,
                            "requires %s %s, a major or minor behind the release %s (python-sdk/pyproject.toml); "
                            "the require line is published with the nested module's tag"
                            % (module, version, mods.release_text)))
    return out


def rule_nested(mods):
    """(2) the root go.mod requires an in-repo nested module at a release, not a pseudo-version."""
    pass  # MUTATION-POINT rule-2
    out = []
    in_repo = {}
    for f in mods.nested:
        declared = mods.parsed[f][0]
        if declared and declared.startswith(ROOT_MODULE + "/"):
            in_repo[declared] = f
    for module, version, n in mods.parsed["go.mod"][1]:
        if module not in in_repo:
            continue
        _, _, pseudo = parse_version(version, "go.mod:%d" % n)
        if pseudo:
            out.append(("go.mod", n, "nested-pin-not-release", module, version,
                        "requires the in-repo module %s at the pseudo-version %s; the root go.mod has no "
                        "replace, so a shipped binary builds that commit instead of a release"
                        % (module, version)))
    return out


def read_ledger(root):
    path = os.path.join(root, LEDGER)
    try:
        with open(path, encoding="utf-8") as fh:
            lines = fh.read().split("\n")
    except OSError as exc:
        raise Unmeasured("cannot read the known-hits ledger %s: %s" % (LEDGER, exc))
    keys = []
    for i, raw in enumerate(lines, 1):
        if not raw.strip() or raw.startswith("#"):
            continue
        fields = raw.split("\t")
        if len(fields) != 4 or not all(fields) or fields[1] not in RULES:
            raise Unmeasured("%s:%d is not '<go.mod> TAB <rule> TAB <module> TAB <version>' with rule one of "
                             "%s: %r" % (LEDGER, i, "/".join(RULES), raw))
        keys.append(tuple(fields))
    return keys


def run_check(root, list_only=False):
    """Return (status, output lines)."""
    if H is None:
        return 2, ["UNMEASURED: %s" % H_ERROR,
                   "  this is a failure of the check, not a finding about the pins"]
    try:
        mods = Mods(root)
        found = rule_stale(mods) + rule_nested(mods)
        found.sort(key=lambda f: (f[0], f[2], f[3], f[4], f[1]))
        keys = sorted({(f[0], f[2], f[3], f[4]) for f in found})
        if list_only:
            return 0, ["\t".join(k) for k in keys]
        ledger = read_ledger(root)
    except LINK_ERRORS as exc:
        return 2, ["UNMEASURED: %s" % exc,
                   "  this is a failure of the check, not a finding about the pins"]
    problems = []
    ledger_set = set(ledger)
    seen = set()
    for k in ledger:
        if k in seen:
            problems.append("%s: duplicate ledger entry, delete the extra line: %s" % (LEDGER, "\t".join(k)))
        seen.add(k)
    for f in found:
        key = (f[0], f[2], f[3], f[4])
        suppress = key in ledger_set  # MUTATION-POINT ledger-suppress
        if suppress:
            continue
        problems.append("%s:%d: %s: %s" % (f[0], f[1], f[2], f[5]))
    found_keys = {(f[0], f[2], f[3], f[4]) for f in found}
    stale = ledger_set - found_keys  # MUTATION-POINT ledger-stale
    for k in sorted(stale):
        problems.append("%s: stale ledger entry, delete the line (the hit is gone): %s" % (LEDGER, "\t".join(k)))
    ledgered = len(ledger_set & found_keys)
    if problems:
        return 1, problems + [
            "FAIL: %d finding(s). Bump the pin (the require line of a nested module needs no tag, because "
            "its replace overrides it). The ledger %s only shrinks; adding a line needs a reason in the PR "
            "body." % (len(problems), LEDGER)]
    return 0, ["OK: nested go.mod pins: %d go.mod files, release %s, %d ledgered hits, 0 new, 0 stale"
               % (len(mods.gomods), mods.release_text, ledgered)]


# ---------------------------------------------------------------------------- self-test

SUB = "github.com/cleat-team/cleat/sub"
PSEUDO_SUB = "v1.2.4-0.20261216221952-9c93126bb434"


def gomod(module, *requires, tail=""):
    body = "module %s\n\ngo 1.27.0\n\n" % module
    if requires:
        body += "require (\n" + "".join("\t%s\n" % r for r in requires) + ")\n"
    return body + tail


BASE = {
    "go.mod": gomod(ROOT_MODULE, SUB + " v1.2.3"),
    "sub/go.mod": gomod(SUB, ROOT_MODULE + " v1.2.0"),
    "a/go.mod": gomod("example.com/a", ROOT_MODULE + " v1.2.0"),
    "python-sdk/pyproject.toml": '[project]\nname = "x"\nversion = "1.2.3"\n',
    LEDGER: "# header\n",
}


def case_list():
    """(name, edits, want status, text that must appear in the output)."""
    def a(*requires, tail=""):
        return {"a/go.mod": gomod("example.com/a", *requires, tail=tail)}

    def ledger(*lines):
        return {LEDGER: "# header\n" + "".join(l + "\n" for l in lines)}

    stale = a(ROOT_MODULE + " v1.1.9")
    stale_line = "a/go.mod\tstale-self-require\t%s\tv1.1.9" % ROOT_MODULE
    ok = "OK: nested go.mod pins"
    no_nested = {"sub/go.mod": None, "a/go.mod": None}
    return [
        ("good", {}, 0, ok),
        ("r1-stale", stale, 1, "stale-self-require"),
        ("r1-major", a(ROOT_MODULE + " v0.9.0"), 1, "stale-self-require"),
        ("r1-newer", a(ROOT_MODULE + " v1.3.0"), 0, ok),
        ("r1-patch-behind", a(ROOT_MODULE + " v1.2.0"), 0, ok),
        ("r1-pseudo-zero", a(ROOT_MODULE + " v0.0.0-20260101000000-abcdefabcdef"), 1, "stale-self-require"),
        ("r1-indirect", a("github.com/other/x v1.0.0", ROOT_MODULE + " v1.1.9 // indirect"), 1,
         "stale-self-require"),
        ("r1-single-line", {"a/go.mod": "module example.com/a\n\nrequire github.com/cleat-team/cleat v1.0.0\n"},
         1, "stale-self-require"),
        ("r1-comment", a("github.com/other/x v1.0.0",
                         tail="// github.com/cleat-team/cleat v0.1.0\n// require github.com/cleat-team/cleat v0.1.0\n"),
         0, ok),
        ("r1-replace-block", a(ROOT_MODULE + " v1.2.0",
                               tail="\nreplace (\n\t%s v0.1.0 => ../..\n)\n" % ROOT_MODULE), 0, ok),
        ("r1-replace-single", a(ROOT_MODULE + " v1.2.0", tail="\nreplace %s => ../..\n" % ROOT_MODULE), 0, ok),
        ("r1-incompatible", a(ROOT_MODULE + " v1.2.0+incompatible"), 0, ok),
        ("r1-other-module", a(ROOT_MODULE + "/cleat v0.0.0"), 0, ok),
        ("r2-pseudo", {"go.mod": gomod(ROOT_MODULE, SUB + " " + PSEUDO_SUB)}, 1, "nested-pin-not-release"),
        ("r2-behind-release", {"go.mod": gomod(ROOT_MODULE, SUB + " v1.1.0")}, 0, ok),
        ("r2-untracked-sub", {"go.mod": gomod(ROOT_MODULE, ROOT_MODULE + "/none " + PSEUDO_SUB)}, 0, ok),
        ("ledger-suppresses", dict(stale, **ledger(stale_line)), 0, "1 ledgered hits"),
        ("ledger-version-is-key", dict(a(ROOT_MODULE + " v1.0.0"), **ledger(stale_line)), 1,
         "stale ledger entry"),
        ("ledger-stale", ledger(stale_line), 1, "stale ledger entry"),
        ("ledger-duplicate", dict(stale, **ledger(stale_line, stale_line)), 1, "duplicate ledger entry"),
        ("ledger-malformed", ledger("a/go.mod\tstale-self-require"), 2, "UNMEASURED:"),
        ("ledger-bad-rule", ledger("a/go.mod\tbogus\tm\tv1.0.0"), 2, "UNMEASURED:"),
        ("ledger-missing", {LEDGER: None}, 2, "UNMEASURED:"),
        ("unmeasured-version", {"python-sdk/pyproject.toml": None}, 2, "UNMEASURED:"),
        ("unmeasured-no-nested", no_nested, 2, "UNMEASURED:"),
        ("unmeasured-bad-version", a(ROOT_MODULE + " latest"), 2, "UNMEASURED:"),
    ]


def build_fixture(tmp, edits):
    files = dict(BASE)
    files.update(edits)
    for rel, content in files.items():
        if content is None:
            continue
        path = os.path.join(tmp, rel)
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "w", encoding="utf-8") as fh:
            fh.write(content)
    for cmd in (["git", "init", "-q"], ["git", "add", "-A"]):
        subprocess.run(cmd, cwd=tmp, check=True, capture_output=True, env=H.clean_env())


def self_test():
    if H is None:
        print("UNMEASURED: %s" % H_ERROR)
        return 2
    cases = case_list()
    failed = []
    for name, edits, want, text in cases:
        with tempfile.TemporaryDirectory() as tmp:
            build_fixture(tmp, edits)
            status, lines = run_check(tmp)
        out = "\n".join(lines)
        if status == want and text in out:
            print("PASS %s" % name)
        else:
            print("FAIL %s: got %d, want %d with %r; output: %s" % (name, status, want, text, out))
            failed.append(name)
    with tempfile.TemporaryDirectory() as tmp:
        build_fixture(tmp, dict(case_list()[1][1], **{LEDGER: None}))
        status, lines = run_check(tmp, list_only=True)
    if status == 0 and lines == ["a/go.mod\tstale-self-require\t%s\tv1.1.9" % ROOT_MODULE]:
        print("PASS list-no-ledger")
    else:
        print("FAIL list-no-ledger: got %d, %r" % (status, lines))
        failed.append("list-no-ledger")
    total = len(cases) + 1
    if failed:
        print("self-test: FAIL (%d of %d)" % (len(failed), total))
        return 1
    print("self-test: PASS (%d of %d)" % (total, total))
    return 0


# ---------------------------------------------------------------------------- mutation test

MUTANTS = [
    ("rule-1", "return []", ["r1-stale", "r1-major", "r1-pseudo-zero", "r1-indirect", "r1-single-line"]),
    ("rule-2", "return []", ["r2-pseudo"]),
    ("x-blocktype", 'block = "require"', ["r1-replace-block"]),
    ("ledger-suppress", "suppress = False", ["ledger-suppresses"]),
    ("ledger-stale", "stale = set()", ["ledger-stale", "ledger-version-is-key"]),
]


def mutation_test():
    if H is None:
        print("UNMEASURED: %s" % H_ERROR)
        return 2
    with open(os.path.abspath(__file__), encoding="utf-8") as fh:
        source = fh.read().split("\n")
    env = H.clean_env()
    env["CLEAT_DOC_HELPERS"] = os.environ.get("CLEAT_DOC_HELPERS") or os.path.join(HERE, HELPERS_REL)
    for key, replacement, cases in MUTANTS:
        tag = "# MUTATION" + "-POINT " + key
        hits = [i for i, ln in enumerate(source) if ln.rstrip().endswith(tag)]
        if len(hits) != 1:
            print("UNMEASURED: mutation point %s matched %d lines, not 1\n"
                  "  this is a failure of the check, not a finding about the pins" % (key, len(hits)))
            return 2
        i = hits[0]
        indent = source[i][: len(source[i]) - len(source[i].lstrip())]
        mutant = source[:i] + [indent + replacement + "  # MUTANT"] + source[i + 1:]
        with tempfile.TemporaryDirectory() as tmp:
            path = os.path.join(tmp, "mutant.py")
            with open(path, "w", encoding="utf-8") as fh:
                fh.write("\n".join(mutant))
            res = subprocess.run([sys.executable, path, "--self-test"], capture_output=True, text=True,
                                 env=env)
        missing = [c for c in cases if "FAIL %s:" % c not in res.stdout]
        if res.returncode == 0 or missing:
            print("FAIL mutant %s: exit %d, did not turn red on: %s" % (key, res.returncode, ", ".join(missing)))
            return 1
        print("mutant %s: self-test red on %s (as required)" % (key, ", ".join(cases)))
    print("mutation-test: PASS (%d of %d)" % (len(MUTANTS), len(MUTANTS)))
    return 0


def main(argv):
    args = argv[1:]
    try:
        if args == ["--self-test"]:
            return self_test()
        if args == ["--mutation-test"]:
            return mutation_test()
        list_only = False
        if args[:1] == ["--list"]:
            list_only = True
            args = args[1:]
        root = None
        if len(args) == 2 and args[0] == "--root":
            root = args[1]
        elif args:
            raise Unmeasured("unknown arguments: %s" % " ".join(args))
        if H is None:
            raise Unmeasured(H_ERROR)
        status, lines = run_check(root or H.git_toplevel(), list_only=list_only)
    except LINK_ERRORS as exc:
        print("UNMEASURED: %s\n  this is a failure of the check, not a finding about the pins" % exc,
              file=sys.stderr)
        return 2
    print("\n".join(lines), file=sys.stderr if status else sys.stdout)
    return status


if __name__ == "__main__":
    sys.exit(main(sys.argv))
