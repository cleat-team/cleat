#!/usr/bin/env python3
"""Two structural rules for the TypeScript guest's tier placement (cleat#3825, moved to tier 1 by cleat#4185).

  1. DOCS CLAIM NO MORE, AND NO LESS, THAN tiers.yaml GRANTS. LANGUAGE_SUPPORT.md's language table is
     read row by row and each row's Tier and Status cells are compared with what tiers.yaml says
     about that language. tiers.yaml is the source of truth for support; a row that says
     Tier 2 or "Shipped" for a language tiers.yaml marks IN DEVELOPMENT or NOT SUPPORTED is
     the defect this repo's CLAUDE.md opens with (prose that claims what the manifest does
     not grant). TypeScript is tier 1 (`tier1.languages`), so its row must say 1: a row that
     still says 2 is refused, which is the same comparison in the other direction. It fails
     CLOSED on wording it does not recognise: a Tier cell must be a bare 1, 2 or a dash, and a
     language tiers.yaml does not grant must carry a status that says it is not built, in
     development or not supported.
     README.md is also scanned, line by line, for TypeScript or JavaScript. While tiers.yaml grants
     TypeScript nothing, a support word or check mark beside it is refused; while it grants tier 1,
     a line that pairs it with "tier 2" is refused. That is a LINE HEURISTIC, not a parser: it
     misses a claim split over two lines and one hidden by a negation of another language on the
     same line. NOT covered: the rest of docs/ -- a scan there measured two hits, both comparisons
     with other products, so it is left out rather than made noisy.

  2. TypeScript tests live in ONE tier-1 package, and it is the ONLY pattern that reaches it. A test
     function whose name starts with TestTypeScript, TestJavaScript, TestJavy or TestQuickJS, and
     any test file that names the toolchain (javy, esbuild, quickjs), must be under
     tests/typescript/. That package must be in tiers.yaml's tier1.packages (and so
     `typescript` in tier1.languages, and the reverse: each without the other is a finding), must
     resolve to exactly that package, must NOT be in tier2.packages, and NO OTHER tier-1 pattern
     may reach it -- decided by asking `go list`, not by comparing strings, because a pattern can
     reach the package without containing its name (`./tests/typescript`, `./tests/typescript/`,
     `./tests/type...`). The last clause is the one that replaced the old rule: while the
     package was tier 2 the question was "does tier 1 reach it at all", and a test needing a
     toolchain in a tier-1 package leaked three times. Now the toolchain IS provisioned, but only
     in the Tier 1 Gate's per-dialect TypeScript jobs (scripts/tier-gate.sh --typescript), and the
     rest pool excludes the package by its literal string, so a second pattern would run it in a
     rest shard with no toolchain and no CLEAT_TS_DIALECT. The rule also refuses to pass over zero
     tests, and over a `go list` that cannot show engine in tier 1.

Exit statuses (CLAUDE.md, "give 'I could not look' its own exit status"):
  0  passed
  1  a finding: the tree says more than tiers.yaml grants, or a test is misplaced
  2  UNMEASURED: the check could not establish what it measures (missing file, no table, no
     tests, PyYAML absent). This is a failure of the check, not a finding about the tree.

  usage: scripts/check-typescript-tier.py            check the repository
         scripts/check-typescript-tier.py --self-test  known-positive / negative-control pairs
"""
import os
import re
import subprocess
import sys

try:
    import yaml
except ImportError:
    print("UNMEASURED: PyYAML is not installed (pip install pyyaml); the check cannot read tiers.yaml.\n"
          "(this is a failure of the check, not a finding about the tree)", file=sys.stderr)
    sys.exit(2)

TS_PKG = "tests/typescript"
TS_PATTERN = "./tests/typescript/..."

# The doc's language names, mapped to tiers.yaml's keys. A row the map does not know is a
# finding, not a skip: a language the guard cannot classify is exactly its blind spot, so the
# next one is added to this map on purpose. None means "not in tiers.yaml at all".
LANG_KEY = {
    "Go": "go",
    "Python": "python",
    "Rust": "rust",
    "Java/Kotlin": "java",
    "AssemblyScript": "assemblyscript",
    "TypeScript (real)": "typescript",
    "C": None,
    "Zig": None,
    "C#/.NET": "csharp",
}

NOT_SUPPORTED = re.compile(r"^\s*(IN DEVELOPMENT|NOT SUPPORTED)", re.I)
# A language tiers.yaml does not grant must say so. This is an ALLOWLIST of wording that does
# not claim support, not a denylist of wording that does: a denylist passes "Stable, released"
# and "Beta" and "Available", and every new synonym. An unrecognised status is a finding.
NON_CLAIMING = re.compile(r"^\s*(not built|in development|not supported|planned|not started)\b", re.I)
# ...and the wording must not claim support ANYWHERE in the cell either: a prefix match alone
# passes "In development; supported on Linux". The negated forms are removed first, so "In
# development, not supported" is not a claim.
_NEGATED = re.compile(r"\b(?:not|un)\s*(?:yet\s+)?supported\b", re.I)
_SUPPORT_WORD = re.compile(r"\bsupport(?:s|ed)?\b|\bships?\b|\bshipped\b|\bproduction\b|\bstable\b|"
                           r"\bavailable\b|\breleased\b|\bGA\b|\btier\s*[12]\b|\u2705", re.I)


def status_is_non_claiming(status):
    return bool(NON_CLAIMING.match(status)) and not _SUPPORT_WORD.search(_NEGATED.sub("", status))
# Tier cell: a bare digit, or a dash for none. Anything else ("Tier 2", "Beta", "**2**") is
# refused rather than mapped to "none", which would equal "not granted" and pass.
TIER_CELL = re.compile(r"^(?:\*{0,2})([12]|[\u2014\u2013-])(?:\*{0,2})$")
# README: a line that pairs TypeScript with a support claim, minus the negations.
# A LINE HEURISTIC, not a parser. It reads each README line alone, so it misses a claim split
# over two lines, and a negation of ANOTHER language on the same line ("Rust is not supported;
# TypeScript is") hides a claim. It is a tripwire for the obvious sentence and table row; the
# rest is review's job. The tiers.yaml entry says the same.
README_CLAIM = re.compile(r"typescript|javascript", re.I)
README_SUPPORT = re.compile(r"\bsupport(s|ed)?\b|\bships?\b|\bshipped\b|\bproduction\b|\btier [12]\b|\bstable\b|\u2705", re.I)
README_TIER2 = re.compile(r"\btier[- ]?2\b", re.I)
README_NEGATION = re.compile(r"not supported|in development|not built|unsupported", re.I)

NAME_PREFIX = re.compile(r"^func (Test(?:TypeScript|JavaScript|Javy|QuickJS)\w*)\(", re.M)
TOOLCHAIN = re.compile(r"\bjavy\b|esbuild|quickjs", re.I)

# Paths allowed to name the TypeScript toolchain outside tests/typescript/, with the
# reason. A path->reason map rather than a looser regex, for the same reason
# wasmAPIAllowedInLongRunning exists: it makes a person state why, once, where the next
# reader can find it. Loosening the pattern would also stop it catching the cases it
# exists for, and splitting strings inside a test to dodge a text scan hides the fact
# that the test is about the toolchain's name.
TOOLCHAIN_EXEMPT = {
    "engine/js_engine_pin_is_reported_test.go":
        "asserts the warning a worker logs when a module's cleat.js-engine pin is newer; it "
        "names the pin's own JSON keys (javy, rquickjs_core) and the log key, runs no JS "
        "toolchain, and cannot live in tests/typescript/ because the behaviour under test is "
        "the engine's, not the TypeScript package's (cleat#3830)",
}


def check_exemptions(test_files, exempt):
    """Raise when an exemption names a path the scan did not see.

    An exemption whose path has been renamed is worse than none: the reason stays behind,
    the new path is refused, and the next reader finds a rule with a stale exception and
    no file.
    """
    missing = [q for q in exempt if q not in test_files]
    if missing:
        raise Unmeasured("TOOLCHAIN_EXEMPT names path(s) the scan did not see: "
                         + ", ".join(sorted(missing))
                         + " -- the exemption's premise cannot be checked")



class Unmeasured(Exception):
    pass


def levels(tiers):
    """{language key: 1 | 2 | 0}. 0 means tiers.yaml grants no support (absent, or marked
    IN DEVELOPMENT / NOT SUPPORTED)."""
    out = {}
    for lang in (tiers.get("tier1") or {}).get("languages") or []:
        out[str(lang)] = 1
    for comp in (tiers.get("tier2") or {}).get("components") or []:
        cid = str(comp.get("id", ""))
        if not cid.startswith("sdk-"):
            continue
        lang = cid[len("sdk-"):]
        if lang in out:
            continue
        out[lang] = 0 if NOT_SUPPORTED.match(str(comp.get("status", ""))) else 2
    return out


def doc_rows(text):
    """Rows of LANGUAGE_SUPPORT.md's language table: [(name, status, tier)]."""
    lines = text.splitlines()
    start = None
    for i, l in enumerate(lines):
        if re.match(r"^\|\s*Language\s*\|\s*WASM compiler\s*\|\s*Status\s*\|", l):
            start = i
            break
    if start is None:
        raise Unmeasured("LANGUAGE_SUPPORT.md has no `| Language | WASM compiler | Status |` table")
    header = [c.strip() for c in lines[start].strip().strip("|").split("|")]
    try:
        si, ti = header.index("Status"), header.index("Tier")
    except ValueError:
        raise Unmeasured("the language table has no Status and Tier columns")
    rows = []
    for l in lines[start + 2:]:
        if not l.startswith("|"):
            break
        cells = [c.strip() for c in l.strip().strip("|").split("|")]
        if len(cells) <= max(si, ti):
            continue
        name = re.sub(r"\*+", "", cells[0]).strip()
        rows.append((name, cells[si], cells[ti]))
    if not rows:
        raise Unmeasured("the language table has no rows")
    return rows


def check_docs(tiers, doc_text, readme_text=""):
    lv = levels(tiers)
    findings = []
    for name, status, tier in doc_rows(doc_text):
        if name not in LANG_KEY:
            findings.append(f"LANGUAGE_SUPPORT.md row '{name}' is not in this guard's language map; "
                            f"add it deliberately so its claim can be checked")
            continue
        key = LANG_KEY[name]
        granted = lv.get(key, 0) if key else 0
        m = TIER_CELL.match(tier.strip())
        if not m:
            findings.append(f"LANGUAGE_SUPPORT.md Tier cell for {name} is '{tier.strip()}', which is not a bare "
                            f"1, 2 or a dash; the guard will not guess what other wording means")
            continue
        claimed = {"1": 1, "2": 2}.get(m.group(1), 0)
        if claimed != granted:
            findings.append(f"LANGUAGE_SUPPORT.md says tier '{tier.strip()}' for {name}, but tiers.yaml grants "
                            f"{'tier ' + str(granted) if granted else 'no support'}")
        if granted == 0 and not status_is_non_claiming(status):
            findings.append(f"LANGUAGE_SUPPORT.md status for {name} reads '{status}', but tiers.yaml grants it no "
                            f"support, so the status must say not built, in development or not supported")
    if lv.get("typescript", 0) == 0:
        for i, line in enumerate(readme_text.splitlines(), 1):
            if README_CLAIM.search(line) and README_SUPPORT.search(line) and not README_NEGATION.search(line):
                findings.append(f"README.md:{i} pairs TypeScript/JavaScript with a support claim, but tiers.yaml grants TypeScript "
                                f"no support: {line.strip()[:100]}")
    elif lv.get("typescript", 0) == 1:
        # The other direction (cleat#4185): the sentence that said TypeScript was tier 2 outlived the move
        # in prose once already. A line that names TypeScript and tier 2 together is stale while tiers.yaml
        # grants tier 1. Only that pairing: a line about C# beside a TypeScript link is not read as a claim.
        for i, line in enumerate(readme_text.splitlines(), 1):
            if re.search(r"typescript", line, re.I) and README_TIER2.search(line):
                findings.append(f"README.md:{i} pairs TypeScript with tier 2, but tiers.yaml grants it tier 1: {line.strip()[:100]}")
    return findings


def check_placement(tiers, test_files, resolve, ts_pkg_path, exempt=None):
    """test_files: {path: source text} for every tracked *_test.go.
    resolve(patterns) -> set of package import paths, as `go list` would answer.
    ts_pkg_path: the import path of tests/typescript."""
    findings = []
    t1 = (tiers.get("tier1") or {}).get("packages") or []
    t2 = (tiers.get("tier2") or {}).get("packages") or []
    langs = [str(x) for x in (tiers.get("tier1") or {}).get("languages") or []]
    has_lang = "typescript" in langs
    has_pkg = TS_PATTERN in t1
    # The pairing (cleat#4185). scripts/tier-gate.sh --typescript exits 2 on the same disagreement; naming it
    # here fails it in Lint, before a gate run has to.
    if has_pkg and not has_lang:
        findings.append(f"tiers.yaml tier1.packages lists {TS_PATTERN} but tier1.languages does not name typescript "
                        f"(a package without its language: the gate would run it and demand no toolchain)")
    if has_lang and not has_pkg:
        findings.append(f"tiers.yaml tier1.languages names typescript but tier1.packages does not list {TS_PATTERN} "
                        f"(a language without its package: nothing in the Tier 1 Gate would run a TypeScript test)")
    if not has_pkg and not has_lang:
        findings.append(f"tiers.yaml tier1.packages does not list {TS_PATTERN}, and tier1.languages does not name typescript")
    if has_pkg:
        got = resolve([TS_PATTERN])
        if got != {ts_pkg_path}:
            findings.append(f"tier1 pattern {TS_PATTERN} resolves to {sorted(got)}, want exactly {ts_pkg_path}")
    t1_set = resolve(t1)
    # The positive control: a resolver that returns nothing, or cannot see engine, would make
    # "no other tier-1 pattern reaches the TypeScript package" true of everything.
    if not any(p.endswith("/engine") for p in t1_set):
        raise Unmeasured("resolving tier1.packages did not include engine, so the resolver cannot be trusted to "
                         "say no second pattern reaches the TypeScript package")
    others = [p for p in t1 if p != TS_PATTERN and ts_pkg_path in resolve([p])]
    if others:
        findings.append(f"tier1.packages selects the TypeScript package a second time (via {others}); the Tier 1 Gate's rest "
                        f"pool excludes it by the literal string {TS_PATTERN}, so a second pattern would run it in a rest "
                        f"shard, which has no TypeScript toolchain and no CLEAT_TS_DIALECT, where a skip is a failure")
    in_t2 = [p for p in t2 if ts_pkg_path in resolve([p])]
    if in_t2:
        findings.append(f"tiers.yaml tier2.packages still selects the TypeScript package (via {in_t2}); it is a tier-1 "
                        f"package now, and listing it in both tiers claims two contracts for one suite")
    inside = 0
    for path, src in sorted(test_files.items()):
        in_pkg = path.startswith(TS_PKG + "/")
        for m in NAME_PREFIX.finditer(src):
            if in_pkg:
                inside += 1
            else:
                findings.append(f"{path}: {m.group(1)} is outside {TS_PKG}/ (a TypeScript test in another "
                                f"package has no TypeScript toolchain and no CLEAT_TS_DIALECT, which the Tier 1 Gate provisions only for that package)")
        if not in_pkg and TOOLCHAIN.search(src) and path not in (TOOLCHAIN_EXEMPT if exempt is None else exempt):
            findings.append(f"{path} names the TypeScript toolchain (javy, esbuild or quickjs) but is outside "
                            f"{TS_PKG}/; the TypeScript toolchain is provisioned only for that package, by the Tier 1 Gate's "
                            f"--typescript jobs, so a test that needs it anywhere else has no toolchain and no CLEAT_TS_DIALECT")
    if inside == 0:
        raise Unmeasured(f"{TS_PKG}/ holds no TestTypeScript* function, so the placement rule examined nothing "
                         f"and 'must run' would be satisfied by an empty package")
    return findings


def go_resolver(root):
    def resolve(patterns):
        if not patterns:
            return set()
        try:
            out = subprocess.run(["go", "list"] + list(patterns), cwd=root, capture_output=True, text=True)
        except FileNotFoundError:
            raise Unmeasured("`go` is not on PATH; the check cannot ask which packages a tier-1 pattern selects")
        if out.returncode != 0:
            raise Unmeasured(f"`go list` failed: {out.stderr.strip()[:200]}")
        return {l for l in out.stdout.split("\n") if l}
    # The package's own import path, from go itself. `go list -m` is not usable here: in this
    # repo's workspace (go.work, several modules) it prints EVERY module, one per line.
    own = resolve(["./" + TS_PKG])
    if len(own) != 1:
        raise Unmeasured(f"`go list ./{TS_PKG}` returned {sorted(own)}, want exactly one package")
    return resolve, next(iter(own))


def repo_inputs(root):
    tiers = yaml.safe_load(open(os.path.join(root, "tiers.yaml")))
    doc = open(os.path.join(root, "LANGUAGE_SUPPORT.md")).read()
    readme = open(os.path.join(root, "README.md")).read()
    # git ls-files, not a directory walk: a walk descends into .claude/worktrees/ (a second
    # copy of the repo) and attributes a test to a package that exists only in a scratch checkout.
    out = subprocess.run(["git", "ls-files", "*_test.go"], cwd=root, capture_output=True, text=True)
    if out.returncode != 0:
        raise Unmeasured(f"git ls-files failed: {out.stderr.strip()}")
    files = {}
    for p in out.stdout.split("\n"):
        if p:
            try:
                files[p] = open(os.path.join(root, p)).read()
            except OSError:
                pass  # a tracked file deleted in the working tree: nothing to read
    if not files:
        raise Unmeasured("git ls-files found no *_test.go files")
    return tiers, doc, readme, files


def run(tiers, doc, readme, files, resolve, ts_pkg_path):
    check_exemptions(files, TOOLCHAIN_EXEMPT)
    return check_docs(tiers, doc, readme) + check_placement(tiers, files, resolve, ts_pkg_path)


# ---------------------------------------------------------------------------------------------
# --self-test: each rule against a case that must be refused and one that must pass.

_MOD = "example.com/m"
_UNIVERSE = ["engine", "cmd/cleat", "plugins/x", "tests/integrity", "tests/typescript", "tests/typeahead"]


def _fake_resolve(patterns):
    """Mimics `go list` for the three pattern spellings that matter: `./a/...` (a and below),
    `./a` or `./a/` (exactly a), and `./a/pre...` (a wildcard over the final element)."""
    out = set()
    for p in patterns:
        q = p[2:] if p.startswith("./") else p
        if q.endswith("/..."):
            base = q[:-4]
            out |= {f"{_MOD}/{d}" for d in _UNIVERSE if d == base or d.startswith(base + "/")}
        elif q.endswith("..."):
            pre = q[:-3]
            out |= {f"{_MOD}/{d}" for d in _UNIVERSE if d.startswith(pre)}
        else:
            q = q.rstrip("/")
            out |= {f"{_MOD}/{d}" for d in _UNIVERSE if d == q}
    return out


_TS = _MOD + "/" + TS_PKG
_TIERS = {
    "tier1": {"languages": ["go", "python", "typescript"], "packages": ["./engine/...", "./cmd/...", TS_PATTERN]},
    "tier2": {"packages": ["./plugins/..."],
              "components": [
                  {"id": "sdk-rust"},
              ]},
}
_DOC = """# Language support
| Language | WASM compiler | Status | Binary size | Tier |
|----------|---------------|--------|-------------|------|
| **Go** | go | Shipped | ~4 MB | 1 |
| **Python** | componentize-py | Shipped | 18 MB | 1 |
| **Rust** | cargo | Shipped | ~50 KB | 2 |
| **TypeScript** (real) | Javy/QuickJS | Shipped (tier 1) | ~1.1 MB | 1 |
| **C#/.NET** | componentize-dotnet | In development, not supported | ~1 MB | — |

after the table
"""
_README = "# cleat\nA durable workflow engine. Go, Python and TypeScript are tier 1.\n"
_README_NO_TS = "# cleat\nA durable workflow engine. Go and Python are tier 1.\n"
_TESTS = {"tests/typescript/a_test.go": "package typescript\nfunc TestTypeScriptLabel(t *testing.T) {}\n",
          "engine/x_test.go": "package engine\nfunc TestSomething(t *testing.T) {}\n"}
# The row every "ungranted language" case edits. TypeScript is granted now, so the wording rules are
# exercised on C#/.NET, which _TIERS does not grant.
_UNGRANTED_ROW = "| **C#/.NET** | componentize-dotnet | In development, not supported | ~1 MB | — |"


def self_test():
    import copy
    bad = 0

    def expect(name, findings, want):
        nonlocal bad
        ok = (want is None and not findings) or (want is not None and any(want in f for f in findings))
        print(f"  {'ok  ' if ok else 'FAIL'}  {name}" + ("" if ok else f"   got: {findings}"))
        bad += 0 if ok else 1

    def expect_unmeasured(name, fn):
        nonlocal bad
        try:
            fn()
        except Unmeasured as e:
            print(f"  ok    {name}   ({str(e)[:90]})")
            return
        print(f"  FAIL  {name}   did not raise Unmeasured")
        bad += 1

    def docs(d=_DOC, r=_README, t=_TIERS):
        return check_docs(t, d, r)

    def place(t=_TIERS, f=_TESTS):
        return check_placement(t, f, _fake_resolve, _TS)

    def ungranted_row(status, tier="\u2014"):
        return _DOC.replace(_UNGRANTED_ROW, f"| **C#/.NET** | componentize-dotnet | {status} | ~1 MB | {tier} |")

    def without_typescript():
        t = copy.deepcopy(_TIERS)
        t["tier1"]["languages"].remove("typescript")
        t["tier1"]["packages"].remove(TS_PATTERN)
        t["tier2"]["packages"].append(TS_PATTERN)
        return t

    print("-- negative control")
    expect("a consistent tree passes both rules", docs() + place(), None)

    print("-- rule 1: the doc table")
    ts_row = "| Shipped (tier 1) | ~1.1 MB | 1 |"
    expect("known-positive: the TypeScript row still says tier 2 while tiers.yaml grants tier 1",
           docs(_DOC.replace(ts_row, "| Shipped (tier 2) | ~1.1 MB | 2 |")), "tier '2' for TypeScript (real)")
    expect("known-positive: the TypeScript row says a dash while tiers.yaml grants tier 1",
           docs(_DOC.replace(ts_row, "| Shipped (tier 1) | ~1.1 MB | \u2014 |")), "tier '\u2014' for TypeScript (real)")
    expect("known-positive: the doc OVER-claims TypeScript when tiers.yaml grants it nothing",
           docs(t=without_typescript(), d=_DOC.replace(ts_row, "| Shipped | ~1.1 MB | 1 |")), "tier '1' for TypeScript (real)")
    expect("known-positive: Shipped with a dash tier", docs(ungranted_row("Shipped")), "must say not built")
    for wording in ("Beta", "Available", "Stable, released", "Supported on Linux", "Experimental"):
        expect(f"known-positive: status '{wording}' is not an allowed non-claiming wording",
               docs(ungranted_row(wording)), "must say not built")
    expect("known-positive: a bold **2** is read as the digit (bold is formatting) and refused as a tier mismatch",
           docs(ungranted_row("In development, not supported", "**2**")), "says tier '**2**' for C#/.NET")
    for cell in ("Tier 2", "Beta", "2 (beta)", ""):
        expect(f"known-positive: Tier cell '{cell}' is not a bare 1, 2 or dash", docs(ungranted_row("In development, not supported", cell)), "not a bare")
    for wording in ("In development; supported on Linux", "Not built, but shipped in beta", "Planned (production in Q3)",
                    "In development \u2705 supported"):
        expect(f"known-positive: status '{wording}' starts well and claims support later",
               docs(ungranted_row(wording)), "must say not built")
    for wording in ("Not built", "In development, not supported", "Planned", "Not supported", "In development; not yet supported"):
        expect(f"negative control: status '{wording}' is fine for an ungranted language", docs(ungranted_row(wording)), None)
    expect("negative control: a bold dash tier cell is fine", docs(ungranted_row("In development, not supported", "**\u2014**")), None)
    d = _DOC.replace("| **Rust** | cargo | Shipped | ~50 KB | 2 |", "| **Rust** | cargo | Shipped | ~50 KB | \u2014 |")
    expect("known-positive: the doc UNDER-claims a tier-2 language", docs(d), "tier '\u2014' for Rust")
    d = _DOC.replace("| **TypeScript**", "| **Brainfuck** | x | Shipped | 1 B | 1 |\n| **TypeScript**")
    expect("known-positive: a language the guard does not know", docs(d), "not in this guard's language map")
    t = copy.deepcopy(_TIERS)
    t["tier1"]["languages"].remove("typescript")
    t["tier2"]["components"].append({"id": "sdk-typescript", "status": "supported"})
    expect("known-positive: tiers.yaml grants TypeScript tier 2 but the doc says tier 1", docs(t=t), "tier '1' for TypeScript (real)")
    print("-- rule 1: README")
    for line in ("cleat supports TypeScript workflows.", "TypeScript is production-ready (tier 2).", "TypeScript: stable.",
                 "| TypeScript | \u2705 |", "JavaScript workflows are supported."):
        expect(f"known-positive (TypeScript ungranted): README line '{line}'",
               docs(t=without_typescript(), d=_DOC.replace(ts_row, "| Not built | ~1.1 MB | \u2014 |"), r=_README_NO_TS + line + "\n"), "README.md:3")
    for line in ("TypeScript is in development and not supported.", "We write the dashboard in TypeScript."):
        expect(f"negative control (TypeScript ungranted): README line '{line}'",
               docs(t=without_typescript(), d=_DOC.replace(ts_row, "| Not built | ~1.1 MB | \u2014 |"), r=_README_NO_TS + line + "\n"), None)
    for line in ("TypeScript is tier 2.", "[TypeScript](docs/x.md) and C# (the last two are tier 2)", "Tier-2: TypeScript"):
        expect(f"known-positive (TypeScript tier 1): README line '{line}' still says tier 2", docs(r=_README + line + "\n"), "README.md:3")
    for line in ("C# is tier 2: see `tiers.yaml`.", "TypeScript is tier 1.", "We write the dashboard in TypeScript."):
        expect(f"negative control (TypeScript tier 1): README line '{line}'", docs(r=_README + line + "\n"), None)

    print("-- rule 2: placement")
    f = dict(_TESTS); f["engine/ts_test.go"] = "package engine\nfunc TestTypeScriptThing(t *testing.T) {}\n"
    expect("known-positive: TestTypeScript* outside tests/typescript/", place(f=f), "engine/ts_test.go")
    for nm in ("TestJavaScriptGuestBuildsWithJavy", "TestJavyThing", "TestQuickJSThing"):
        f = dict(_TESTS); f["engine/zz_test.go"] = f"package engine\nfunc {nm}(t *testing.T) {{}}\n"
        expect(f"known-positive: {nm} outside tests/typescript/", place(f=f), "engine/zz_test.go")
    f = dict(_TESTS); f["engine/zz_test.go"] = "package engine\n// builds with esbuild\nfunc TestBuilds(t *testing.T) {}\n"
    expect("known-positive: an unprefixed test that names the toolchain", place(f=f), "names the TypeScript toolchain")
    exempted = "engine/js_engine_pin_is_reported_test.go"
    f = dict(_TESTS); f[exempted] = "package engine\n// names javy and rquickjs_core\nfunc TestPin(t *testing.T) {}\n"
    expect("negative control: the exempted path may name the toolchain", place(f=f), None)
    f = dict(_TESTS); f["engine/unexempted_test.go"] = "package engine\n// names javy and rquickjs_core\nfunc TestPin(t *testing.T) {}\n"
    expect("known-positive: the SAME text at a path with no exemption is still refused", place(f=f),
           "names the TypeScript toolchain")
    expect_unmeasured("UNMEASURED: an exemption names a path the scan did not see",
                      lambda: check_exemptions(_TESTS, {"engine/gone_test.go": "stale"}))
    f = dict(_TESTS); f[exempted] = "package engine\n"
    check_exemptions(f, TOOLCHAIN_EXEMPT)
    print("  ok    negative control: a present exemption path does not raise")
    f = dict(_TESTS); f["internal/plugingen/typescript_test.go"] = "package plugingen\nfunc TestGenerateTypeScript_Simple(t *testing.T) {}\n"
    expect("negative control: TestGenerateTypeScript_* (the client generator) is not a guest test", place(f=f), None)
    t = copy.deepcopy(_TIERS); t["tier1"]["packages"].remove(TS_PATTERN)
    expect("known-positive: the package is missing from tier1.packages (the language is still named)", place(t=t), "language without its package")
    t = copy.deepcopy(_TIERS); t["tier1"]["languages"].remove("typescript")
    expect("known-positive: the package is listed and the language is not", place(t=t), "package without its language")
    t = copy.deepcopy(_TIERS); t["tier1"]["languages"].remove("typescript"); t["tier1"]["packages"].remove(TS_PATTERN)
    expect("known-positive: neither the package nor the language is in tier 1 (a demotion that left this guard behind)",
           place(t=t), "does not list")
    t = copy.deepcopy(_TIERS); t["tier2"]["packages"].append(TS_PATTERN)
    expect("known-positive: the package is still in tier2.packages", place(t=t), "tier2.packages still selects")
    t = copy.deepcopy(_TIERS); t["tier2"]["packages"].append("./tests/typescript")
    expect("known-positive: tier 2 reaches the package by another spelling", place(t=t), "tier2.packages still selects")
    for pat in ("./tests/...", "./tests/typescript", "./tests/typescript/", "./tests/type..."):
        t = copy.deepcopy(_TIERS); t["tier1"]["packages"].append(pat)
        expect(f"known-positive: tier 1 gains a second pattern '{pat}'", place(t=t), "a second time")
    for pat in ("./tests/integrity/...", "./tests/typea..."):
        t = copy.deepcopy(_TIERS); t["tier1"]["packages"].append(pat)
        expect(f"negative control: tier 1 gains '{pat}', which does not reach it", place(t=t), None)
    t = copy.deepcopy(_TIERS)
    t["tier1"]["packages"] = ["./engine/...", "./tests/typescript/...", "./tests/typescript/..."]
    expect("negative control: the package named twice by the SAME string is not a second pattern", place(t=t), None)
    expect_unmeasured("UNMEASURED: tests/typescript/ holds no TestTypeScript* test",
                      lambda: place(f={"engine/x_test.go": _TESTS["engine/x_test.go"]}))
    t = copy.deepcopy(_TIERS); t["tier1"]["packages"] = ["./nothing/...", TS_PATTERN]
    expect_unmeasured("UNMEASURED: tier-1 resolution cannot show engine (the positive control)", lambda: place(t=t))
    expect_unmeasured("UNMEASURED: the doc has no language table", lambda: doc_rows("# nothing here\n"))
    expect_unmeasured("UNMEASURED: the table has no rows",
                      lambda: doc_rows("| Language | WASM compiler | Status | Binary | Tier |\n|---|---|---|---|---|\n"))

    print(f"self-test: {'FAILED' if bad else 'every known-positive refused, every negative control passed'}")
    return 1 if bad else 0


def main():
    if len(sys.argv) > 2 or (len(sys.argv) == 2 and sys.argv[1] != "--self-test"):
        print(__doc__, file=sys.stderr)
        return 2  # a usage error is not a pass and not a finding
    if len(sys.argv) == 2:
        return self_test()
    root = subprocess.run(["git", "rev-parse", "--show-toplevel"], capture_output=True, text=True).stdout.strip() \
        or os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
    try:
        tiers, doc, readme, files = repo_inputs(root)
        resolve, ts_pkg_path = go_resolver(root)
        findings = run(tiers, doc, readme, files, resolve, ts_pkg_path)
    except Unmeasured as e:
        print(f"UNMEASURED: {e}\n(this is a failure of the check, not a finding about the tree)", file=sys.stderr)
        return 2
    except FileNotFoundError as e:
        print(f"UNMEASURED: {e}\n(this is a failure of the check, not a finding about the tree)", file=sys.stderr)
        return 2
    if findings:
        print(f"{len(findings)} finding(s):", file=sys.stderr)
        for f in findings:
            print(f"  - {f}", file=sys.stderr)
        return 1
    rows = doc_rows(doc)
    n = sum(1 for p in files if p.startswith(TS_PKG + "/"))
    print(f"OK: {len(rows)} language row(s) in LANGUAGE_SUPPORT.md agree with tiers.yaml; "
          f"TestTypeScript* tests are confined to {TS_PKG}/ ({n} file(s) there).")
    return 0


if __name__ == "__main__":
    sys.exit(main())
