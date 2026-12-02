#!/usr/bin/env python3
"""Fail when the app-design guide or the agent skill names something that does not exist.

Covered: docs/how-to/design-an-application-on-cleat.md (the guide), every tracked .md under
skills/cleat-app-design/ (the skill), and the skill's templates (cleat#4696). Rules:

  (a) every relative link in the guide and the skill resolves, anchor included; every
      github.com/cleat-team/cleat/blob|tree/<ref>/<path> URL in them or in a template resolves
      against the tree; a template's comments carry no relative or repository path (a template is
      copied into another project, where such a path means nothing);
  (b) every file path the guide or the skill names in backticks exists;
  (c) every identifier, flag or hyphenated header name the guide or the skill names in backticks
      occurs in a tracked code file (not a .md file, not under the skill, not this script);
  (v) SKILL.md has front matter (name, description) and exactly one **cleat version:** line;
  (d) the **cleat version:** line of the skill and of the guide each name the version that
      python-sdk/pyproject.toml gives, as a whole token (0.6.1 is not 0.6.10).

What it does not catch, so nobody reads a pass as more than it is:

  * (c) is a lookup of a NAME. A common word in backticks (`status`) occurs everywhere and always
    passes; the rule catches a renamed or deleted SPECIFIC name, not a changed meaning.
  * A flag written with a value in backticks (`--concurrency 10`) is not a lone token, so rule (c)
    does not classify it; write the flag alone in its own span to have it checked.
  * Nothing here compiles the templates or judges whether the guide's prose is true. A claim of a
    cost is held to a source by review, not by this script.
  * A "//" or "#" inside a string literal in a template starts "comment text" for rule (a) part 3.
    That can over-report and never under-report; reword the template.
  * Rule (d) is expected to fail at release prep, and on a merge of a release or hotfix branch
    back into develop that moves the version. That is the versioning working, not a defect.

Exit status: 0 passed, 1 a finding, 2 UNMEASURED (the check could not establish what it measures:
a covered file is missing, git failed, the version source is unreadable, the guide yielded nothing
to check, a mutation did not apply). 1 and 2 both fail CI; 2 says the check is broken and the docs
may be fine.

Modes: no argument checks the tree; --self-test runs the fixture cases; --mutation-test shows each
rule and each corpus exclusion is load-bearing by removing it and requiring the self-test to go red
for the named cases. Python 3.9+, standard library only.
"""

import os
import posixpath
import re
import subprocess
import sys
import tempfile

GUIDE = "docs/how-to/design-an-application-on-cleat.md"
SKILL_DIR = "skills/cleat-app-design"
SKILL = SKILL_DIR + "/SKILL.md"
TEMPLATES = SKILL_DIR + "/templates/"
VERSION_SOURCE = "python-sdk/pyproject.toml"
SELF_REL = "scripts/check-app-design-docs.py"
MAX_CORPUS_BYTES = 2 * 1024 * 1024

REPO_URL = re.compile(
    r"https://github\.com/cleat-team/cleat/(?:blob|tree)/[^/\s#)]+/([^\s#)>\]]+)(?:#([^\s)>\]]+))?"
)
EXTENSIONS = {
    ".go", ".py", ".md", ".yaml", ".yml", ".toml", ".json", ".sql", ".sh", ".ts", ".rs", ".java",
    ".cs", ".txt", ".mod", ".sum", ".wasm", ".wat", ".tmpl", ".wit",
}
VERSION_LINE = re.compile(r"^\*\*cleat version:\*\* \S.*$")
VERSION_TOKEN = re.compile(
    r"(?<![0-9A-Za-z.])v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z]+(?:\.[0-9A-Za-z]+)*)?)(?![0-9A-Za-z-]|\.[0-9A-Za-z])"
)
LINK = re.compile(r"!?\[[^\]]*\]\(([^)\s]+)(?:\s+\"[^\"]*\")?\)")
REFDEF = re.compile(r"^\[[^\]]+\]:\s*(\S+)")
SPAN = re.compile(r"`([^`\n]*)`")
IDENT = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)*(\(\))?$")
FLAG = re.compile(r"^--?[A-Za-z][A-Za-z0-9-]*$")
HYPHENATED = re.compile(r"^[A-Za-z][A-Za-z0-9]*(-[A-Za-z0-9]+)+$")
WORD = re.compile(r"[A-Za-z_][A-Za-z0-9_]*")
GIT_ENV_STRIP = (
    "GIT_DIR", "GIT_INDEX_FILE", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY",
    "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_PREFIX",
)


class Unmeasured(Exception):
    """The check could not establish what it measures."""


def clean_env():
    return {k: v for k, v in os.environ.items() if k not in GIT_ENV_STRIP}


def git_toplevel():
    out = subprocess.run(["git", "rev-parse", "--show-toplevel"], capture_output=True, text=True,
                         env=clean_env())
    if out.returncode != 0:
        raise Unmeasured("git rev-parse --show-toplevel failed: " + out.stderr.strip())
    return out.stdout.strip()


class Tree:
    """The tracked files of a checkout. Never a directory walk: a walk finds scratch copies."""

    def __init__(self, root):
        self.root = root
        out = subprocess.run(["git", "ls-files", "-z"], cwd=root, capture_output=True,
                             env=clean_env())
        if out.returncode != 0:
            raise Unmeasured("git ls-files failed: " + out.stderr.decode("utf-8", "replace").strip())
        self.files = sorted(p for p in out.stdout.decode("utf-8", "replace").split("\0") if p)
        self.fileset = set(self.files)
        self.dirs = set()
        for f in self.files:
            d = posixpath.dirname(f)
            while d:
                self.dirs.add(d)
                d = posixpath.dirname(d)
        self._slugs = {}

    def read(self, rel):
        try:
            with open(os.path.join(self.root, rel), encoding="utf-8", errors="replace") as fh:
                return fh.read()
        except OSError as exc:
            raise Unmeasured("cannot read %s (tracked but absent from the working tree?): %s" % (rel, exc))

    def slugs(self, rel):
        if rel not in self._slugs:
            seen = {}
            found = set()
            for _, line in strip_fences(self.read(rel)):
                m = re.match(r"^#{1,6}\s+(.*?)\s*#*\s*$", line)
                if not m:
                    continue
                slug = "".join(c for c in m.group(1).lower() if c.isalnum() or c in " -_")
                slug = slug.replace(" ", "-")
                n = seen.get(slug, 0)
                seen[slug] = n + 1
                found.add(slug if n == 0 else "%s-%d" % (slug, n))
            self._slugs[rel] = found
        return self._slugs[rel]


def strip_fences(text):
    """Yield (line number, line) for the lines outside fenced code blocks."""
    fence = None
    for i, line in enumerate(text.split("\n"), 1):
        m = re.match(r"^\s*(```+|~~~+)", line)
        if m:
            marker = m.group(1)[0]
            if fence is None:
                fence = marker
            elif fence == marker:
                fence = None
            continue
        if fence is None:
            yield i, line


def strip_line_suffix(span):
    return re.sub(r":~?\d+(-\d+)?$", "", span)


def is_path(span):
    """True when a backticked span names a file or directory (shared by rules (a) and (b))."""
    if not span or re.search(r"\s", span):
        return False
    if span[0] in "/-" or span.startswith("http"):
        return False
    if any(c in span for c in "{}?=&<>*:"):
        return False
    if span.endswith("/"):
        return True
    return posixpath.splitext(span.rstrip("/").split("/")[-1])[1] in EXTENSIONS


def exists_in(tree, path, directory_ok=False):
    path = path.rstrip(".,")
    if path in tree.fileset:
        return True
    return directory_ok and path.rstrip("/") in tree.dirs


def resolve(tree, doc, target, directory_ok=False, root_ok=True):
    """Try the doc's directory, then (when root_ok) the repo root, as written.

    A markdown link is rendered relative to the doc, so rule (a) passes root_ok=False: a link that
    resolves only from the repository root is broken on GitHub. A path in backticks (rule (b)) is
    prose, and may be written from the root.
    """
    doc_dir = posixpath.dirname(doc)
    for base in ((doc_dir, "") if root_ok else (doc_dir,)):
        cand = posixpath.normpath(posixpath.join(base, target))
        if cand.startswith("../") or cand == "..":
            continue
        if exists_in(tree, cand, directory_ok):
            return cand
    return None


def doc_lines(tree, doc):
    """(line number, line) outside fences, with inline code spans blanked for link extraction."""
    return list(strip_fences(tree.read(doc)))


def spans_of(tree, doc):
    out = []
    for n, line in doc_lines(tree, doc):
        for m in SPAN.finditer(line):
            out.append((n, m.group(1)))
    return out


def links_of(tree, doc):
    out = []
    for n, line in doc_lines(tree, doc):
        bare = SPAN.sub("", line)
        for m in LINK.finditer(bare):
            out.append((n, m.group(1)))
        m = REFDEF.match(bare)
        if m:
            out.append((n, m.group(1)))
    return out


class Covered:
    def __init__(self, tree):
        self.tree = tree
        self.docs = [GUIDE] + [f for f in tree.files if f.startswith(SKILL_DIR + "/") and f.endswith(".md")]
        self.templates = [f for f in tree.files if f.startswith(TEMPLATES) and not f.endswith(".md")]
        self.checked_links = 0
        self.anchors = 0
        self.urls = 0
        self.paths = 0
        self.symbols = 0
        self.flags = 0
        self.hyphenated = 0
        self.not_checked = 0
        self.guide_links = 0
        self.guide_spans = 0


def check_target(tree, doc, line, target, label, findings):
    path, _, anchor = target.partition("#")
    if path == "":
        dest = doc
    else:
        dest = resolve(tree, doc, path, directory_ok=True, root_ok=False)
        if dest is None:
            findings.append("%s:%d: link target does not resolve: %s" % (label, line, path))
            return None
    if anchor and dest.endswith(".md") and dest in tree.fileset:
        if anchor not in tree.slugs(dest):
            findings.append("%s:%d: anchor #%s is not a heading in %s" % (label, line, anchor, dest))
    return dest


def rule_links(cov, findings):
    """(a) links resolve; template comments carry no path."""
    pass  # MUTATION-POINT rule-a
    tree = cov.tree
    for doc in cov.docs:
        for n, target in links_of(tree, doc):
            if re.match(r"^(https?:|mailto:)", target):
                continue
            cov.checked_links += 1
            if "#" in target and target.split("#", 1)[1]:
                cov.anchors += 1
            check_target(tree, doc, n, target, doc, findings)
        for n, line in doc_lines(tree, doc):
            for m in REPO_URL.finditer(line):
                cov.urls += 1
                cov.checked_links += 1
                _check_repo_url(tree, doc, n, m.group(1).rstrip(".,"), m.group(2), findings)
    for tmpl in cov.templates:
        text = tree.read(tmpl)
        for n, line in enumerate(text.split("\n"), 1):
            for m in REPO_URL.finditer(line):
                cov.urls += 1
                cov.checked_links += 1
                _check_repo_url(tree, tmpl, n, m.group(1).rstrip(".,"), m.group(2), findings)
        for n, comment in template_comments(tmpl, text):
            bad = bool(LINK.search(comment)) or "../" in comment
            if not bad:
                for tok in comment.split():
                    tok = tok.strip(".,;:()\"'`[]")
                    if "/" in tok and is_path(strip_line_suffix(tok)):
                        bad = True
                        break
            if bad:
                findings.append("%s:%d: a template comment carries a relative or repository path; "
                                "link the guide by its absolute URL" % (tmpl, n))


def _check_repo_url(tree, doc, line, path, anchor, findings):
    if not (path in tree.fileset or path.rstrip("/") in tree.dirs):
        findings.append("%s:%d: link target does not resolve: %s" % (doc, line, path))
        return
    if anchor and path.endswith(".md") and anchor not in tree.slugs(path):
        findings.append("%s:%d: anchor #%s is not a heading in %s" % (doc, line, anchor, path))


def template_comments(name, text):
    """Yield (line number, comment text) for a template file; URLs are removed first."""
    base = posixpath.basename(name)
    if base.endswith(".go.tmpl") or base == "go.mod.txt":
        marker = "//"
    elif base.endswith((".py", ".yaml", ".yml", ".txt")):
        marker = "#"
    else:
        raise Unmeasured("a template of a kind this check does not read: %s (add its comment "
                         "marker to template_comments)" % name)
    in_doc = False
    for n, line in enumerate(text.split("\n"), 1):
        line = re.sub(r"https?://\S+", "", line)
        if base.endswith(".py"):
            toggles = line.count('"""')
            if in_doc or toggles:
                yield n, line
            if toggles % 2 == 1:
                in_doc = not in_doc
            if in_doc or toggles:
                continue
        idx = line.find(marker)
        if idx >= 0:
            yield n, line[idx + len(marker):]


def rule_paths(cov, findings):
    """(b) a file path named in backticks exists."""
    pass  # MUTATION-POINT rule-b
    tree = cov.tree
    for doc in cov.docs:
        for n, raw in spans_of(tree, doc):
            span = strip_line_suffix(raw)
            if not is_path(span):
                continue
            cov.paths += 1
            if resolve(tree, doc, span, directory_ok=span.endswith("/")) is None:
                findings.append("%s:%d: path named in backticks does not exist: %s" % (doc, n, span))


def classify(raw):
    span = strip_line_suffix(raw)
    if is_path(span):
        return "path", span
    if IDENT.match(span):
        return "ident", span[:-2] if span.endswith("()") else span
    if FLAG.match(span):
        return "flag", span.lstrip("-")
    if HYPHENATED.match(span):
        return "hyphen", span
    return None, span


def rule_symbols(cov, findings):
    """(c) a symbol, flag or header named in backticks occurs in tracked code."""
    pass  # MUTATION-POINT rule-c
    tree = cov.tree
    wanted = []  # (doc, line, kind, needle, raw)
    for doc in cov.docs:
        for n, raw in spans_of(tree, doc):
            kind, needle = classify(raw)
            if kind is None:
                cov.not_checked += 1
            elif kind != "path":
                wanted.append((doc, n, kind, needle.split(".")[-1] if kind == "ident" else needle, raw))
    idents = {w[3] for w in wanted if w[2] == "ident"}
    needles = {w[3] for w in wanted if w[2] in ("flag", "hyphen")}
    found = set()
    corpus = 0
    for rel in tree.files:
        skip_md = rel.endswith(".md")  # MUTATION-POINT x-md
        skip_skill = rel.startswith(SKILL_DIR + "/")  # MUTATION-POINT x-skill
        if skip_md or skip_skill or rel == SELF_REL:
            continue
        path = os.path.join(tree.root, rel)
        try:
            if os.path.getsize(path) > MAX_CORPUS_BYTES:
                continue
            with open(path, "rb") as fh:
                data = fh.read()
        except OSError:
            continue
        if b"\0" in data:
            continue
        text = data.decode("utf-8", "replace")
        corpus += 1
        if idents:
            found.update(idents.intersection(WORD.findall(text)))
        for needle in needles:
            if needle not in found and needle in text:
                found.add(needle)
    for doc, n, kind, needle, raw in wanted:
        if kind == "ident":
            cov.symbols += 1
        elif kind == "flag":
            cov.flags += 1
        else:
            cov.hyphenated += 1
        if needle not in found:
            findings.append("%s:%d: %s named in backticks occurs in no tracked code file outside the "
                            "skill: %s" % (doc, n, {"ident": "symbol", "flag": "flag",
                                                    "hyphen": "name"}[kind], raw))
    cov.corpus = corpus


def rule_skill_shape(cov, findings):
    """(v) SKILL.md has front matter and exactly one version line."""
    pass  # MUTATION-POINT rule-v
    text = cov.tree.read(SKILL)
    m = re.match(r"^---\n(.*?)\n---\n", text, re.S)
    if not m:
        findings.append("%s: no YAML front matter" % SKILL)
    else:
        fields = dict(re.findall(r"^([A-Za-z_-]+):\s*(.*)$", m.group(1), re.M))
        for key in ("name", "description"):
            if not fields.get(key, "").strip():
                findings.append("%s: front matter has no %s" % (SKILL, key))
        if fields.get("name", "").strip() and fields["name"].strip() != posixpath.basename(SKILL_DIR):
            findings.append("%s: front matter name %r is not the directory name %r"
                            % (SKILL, fields["name"].strip(), posixpath.basename(SKILL_DIR)))
    n = sum(1 for line in text.split("\n") if VERSION_LINE.match(line))
    if n != 1:
        findings.append("%s: expected exactly one **cleat version:** line, found %d" % (SKILL, n))


def repo_version(tree):
    if VERSION_SOURCE not in tree.fileset:
        raise Unmeasured("the version source %s is not tracked" % VERSION_SOURCE)
    text = tree.read(VERSION_SOURCE)
    table = re.search(r"^\[project\]\s*$(.*?)(?=^\[|\Z)", text, re.S | re.M)
    m = table and re.search(r'^version\s*=\s*"([^"]+)"', table.group(1), re.M)
    if not m:
        raise Unmeasured("no [project] version in %s" % VERSION_SOURCE)
    regex_version = m.group(1)
    how = "regex only"
    try:
        import tomllib  # 3.11+
    except ImportError:
        tomllib = None
    if tomllib is not None:
        try:
            parsed = tomllib.loads(text)["project"]["version"]
        except Exception as exc:  # noqa: BLE001 - any parse failure is the same UNMEASURED
            raise Unmeasured("tomllib could not read %s: %s" % (VERSION_SOURCE, exc))
        if parsed != regex_version:
            raise Unmeasured("the two readings of %s disagree: regex %s, tomllib %s"
                             % (VERSION_SOURCE, regex_version, parsed))
        how = "regex+tomllib"
    return regex_version, how


def rule_version(cov, findings):
    """(d) the version lines name the repository's version."""
    pass  # MUTATION-POINT rule-d
    version = cov.version
    for doc in (SKILL, GUIDE):
        lines = [(i, ln) for i, ln in enumerate(cov.tree.read(doc).split("\n"), 1) if VERSION_LINE.match(ln)]
        if len(lines) != 1:
            if doc == GUIDE:
                findings.append("%s: the guide has no single **cleat version:** line" % GUIDE)
            continue  # SKILL.md's own count is rule (v)'s finding
        n, ln = lines[0]
        if version not in VERSION_TOKEN.findall(ln):
            findings.append(
                "%s:%d: the cleat version line does not name the repository version %s (from %s).\n"
                "  Edit this line in %s and in %s (the two must agree).\n"
                "  This is expected at release prep, and on a merge of a release or hotfix branch "
                "back into develop that moves the version." % (doc, n, version, VERSION_SOURCE, SKILL, GUIDE))


RULES = {"a": rule_links, "b": rule_paths, "c": rule_symbols, "v": rule_skill_shape, "d": rule_version}


def run_check(root):
    """Return (status, output lines)."""
    try:
        tree = Tree(root)
        for needed in (GUIDE, SKILL):
            if needed not in tree.fileset:
                raise Unmeasured("%s is not tracked" % needed)
        cov = Covered(tree)
        cov.corpus = 0
        cov.version, how = repo_version(tree)
        guide_links = [t for _, t in links_of(tree, GUIDE) if not re.match(r"^(https?:|mailto:)", t)]
        guide_links += [m.group(0) for _, ln in doc_lines(tree, GUIDE) for m in REPO_URL.finditer(ln)]
        cov.guide_links = len(guide_links)
        cov.guide_spans = len(spans_of(tree, GUIDE))
        findings = []
        for key in ("a", "b", "c", "v", "d"):
            RULES[key](cov, findings)
        if cov.guide_links == 0 or cov.guide_spans == 0:
            raise Unmeasured("the guide yielded %d links and %d code spans to check" %
                             (cov.guide_links, cov.guide_spans))
    except Unmeasured as exc:
        return 2, ["UNMEASURED: %s" % exc,
                   "  this is a failure of the check, not a finding about the docs"]
    if findings:
        return 1, findings + ["FAIL: %d finding(s)" % len(findings)]
    return 0, [
        "OK: app-design docs: guide + %d skill docs + %d template files; links=%d (anchors=%d, repo "
        "URLs=%d); paths=%d; symbols=%d flags=%d hyphenated=%d; not checked=%d; corpus files=%d; "
        "version=%s (source: %s)" % (len(cov.docs) - 1, len(cov.templates), cov.checked_links,
                                     cov.anchors, cov.urls, cov.paths, cov.symbols, cov.flags,
                                     cov.hyphenated, cov.not_checked, cov.corpus, cov.version, how)]


# ---------------------------------------------------------------------------- self-test

GUIDE_URL = "https://github.com/cleat-team/cleat/blob/develop/" + GUIDE

BASE = {
    GUIDE: (
        "# Guide\n\n**cleat version:** develop after v1.2.3 (unreleased)\n\n## Second\n\n"
        "See [other](other.md#second-heading) and https://github.com/cleat-team/cleat/blob/develop/src/real.go.\n"
        "Names: `RealSymbol`, `--real-flag`, `X-Real-Header`, `src/real.go`, `tiers.yaml`, "
        "`release/v0.6.0`.\n"
    ),
    "docs/how-to/other.md": "# Other\n\n## Second heading\n\nOnlyInProse\n",
    "docs/determinism.md": "# Determinism\n",
    "src/real.go": "package real\n// RealSymbol real-flag X-Real-Header\n",
    "tiers.yaml": "tier1: {}\n",
    VERSION_SOURCE: '[project]\nname = "x"\nversion = "1.2.3"\n',
    SKILL: (
        "---\nname: cleat-app-design\ndescription: A skill.\n---\n\n# Skill\n\n"
        "**cleat version:** develop after v1.2.3 (unreleased)\n\n"
        "[the guide](../../docs/how-to/design-an-application-on-cleat.md) names `src/real.go`.\n"
    ),
    TEMPLATES + "README.md": "# Templates\n\n[the guide](../../../docs/how-to/design-an-application-on-cleat.md)\n",
    TEMPLATES + "go/main.go.tmpl": (
        "package main\n\n// see " + GUIDE_URL + "\nfunc TemplateOnlyName() {}\n"
    ),
}


def case_list():
    """(name, edits, want status, text that must appear in the output)."""
    def guide_add(s):
        return {GUIDE: BASE[GUIDE] + s}

    def skill_add(s):
        return {SKILL: BASE[SKILL] + s}

    tmpl = TEMPLATES + "go/main.go.tmpl"
    ok = "OK: app-design docs"
    return [
        ("good", {}, 0, ok),
        ("a-file", guide_add("[x](missing.md)\n"), 1, "link target does not resolve: missing.md"),
        ("a-root-relative", guide_add("[x](src/real.go)\n"), 1, "link target does not resolve: src/real.go"),
        ("a-anchor", guide_add("[x](other.md#no-such-heading)\n"), 1, "anchor #no-such-heading"),
        ("a-url", skill_add("https://github.com/cleat-team/cleat/blob/develop/docs/gone.md\n"), 1,
         "does not resolve: docs/gone.md"),
        ("a-template-relative", {tmpl: BASE[tmpl] + "// see ../../../docs/how-to/x.md\n"}, 1,
         "a template comment carries a relative or repository path"),
        ("a-template-repopath", {tmpl: BASE[tmpl] + "// see docs/how-to/other.md\n"}, 1,
         "a template comment carries a relative or repository path"),
        ("a-template-code", {tmpl: BASE[tmpl] + "func f() { return handlers[name](payload) }\n"}, 0, ok),
        ("b", skill_add("`src/missing.go`\n"), 1, "path named in backticks does not exist: src/missing.go"),
        ("b-guide", guide_add("`src/gone.go`\n"), 1, "does not exist: src/gone.go"),
        ("b-bare", guide_add("`gone.yaml`\n"), 1, "does not exist: gone.yaml"),
        ("b-line", guide_add("`src/gone.go:12`\n"), 1, "does not exist: src/gone.go"),
        ("b-relative", guide_add("`../determinism.md`\n"), 0, ok),
        ("b-subdir", {TEMPLATES + "README.md": BASE[TEMPLATES + "README.md"] + "`go/main.go.tmpl`\n"}, 0, ok),
        ("b-relative-missing", guide_add("`../gone.md`\n"), 1, "does not exist: ../gone.md"),
        ("c-symbol", guide_add("`NoSuchSymbol`\n"), 1,
         "occurs in no tracked code file outside the skill: NoSuchSymbol"),
        ("c-prose-only", guide_add("`OnlyInProse`\n"), 1, "OnlyInProse"),
        ("c-template-only", guide_add("`TemplateOnlyName`\n"), 1, "TemplateOnlyName"),
        ("c-flag", guide_add("`--no-such-flag`\n"), 1, "--no-such-flag"),
        ("v", {SKILL: BASE[SKILL].replace("**cleat version:**", "cleat version:")}, 1, "cleat version"),
        ("d-version", {SKILL: BASE[SKILL].replace("v1.2.3", "0.0.0")}, 1,
         "does not name the repository version 1.2.3"),
        ("d-prefix", {SKILL: BASE[SKILL].replace("v1.2.3", "v1.2.30")}, 1,
         "does not name the repository version 1.2.3"),
        ("d-guide", {GUIDE: BASE[GUIDE].replace("v1.2.3", "0.0.0")}, 1,
         GUIDE + ":3: the cleat version line does not name the repository version 1.2.3"),
        ("d-merge-back", {SKILL: BASE[SKILL].replace("v1.2.3", "0.0.0")}, 1,
         "merge of a release or hotfix branch back into develop"),
        ("d-unmeasured", {VERSION_SOURCE: None}, 2, "UNMEASURED:"),
        ("unmeasured", {GUIDE: None}, 2, "UNMEASURED:"),
        ("vacuous", {GUIDE: "# Guide\n\n**cleat version:** develop after v1.2.3 (unreleased)\n\nProse only.\n"},
         2, "UNMEASURED:"),
    ]


# "good" is the base fixture, which names `release/v0.6.0` in the guide; it must pass and the
# branch name must appear in no finding (a branch-shaped span is not a path and is not checked).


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
        subprocess.run(cmd, cwd=tmp, check=True, capture_output=True, env=clean_env())


def self_test():
    cases = case_list()
    failed = []
    for name, edits, want, text in cases:
        with tempfile.TemporaryDirectory() as tmp:
            build_fixture(tmp, edits)
            status, lines = run_check(tmp)
        out = "\n".join(lines)
        good = status == want and text in out
        if name == "good":
            good = good and "release/v0.6.0" not in out
        if good:
            print("PASS %s" % name)
        else:
            print("FAIL %s: got %d, want %d with %r; output: %s" % (name, status, want, text, out))
            failed.append(name)
    if failed:
        print("self-test: FAIL (%d of %d)" % (len(failed), len(cases)))
        return 1
    print("self-test: PASS (%d of %d)" % (len(cases), len(cases)))
    return 0


# ---------------------------------------------------------------------------- mutation test

MUTANTS = [
    ("rule-a", ["a-file", "a-root-relative", "a-anchor", "a-url", "a-template-relative", "a-template-repopath"]),
    ("rule-b", ["b", "b-guide", "b-bare", "b-line", "b-relative-missing"]),
    ("rule-c", ["c-symbol", "c-prose-only", "c-template-only", "c-flag"]),
    ("rule-v", ["v"]),
    ("rule-d", ["d-version", "d-prefix", "d-guide"]),
    ("x-md", ["c-prose-only"]),
    ("x-skill", ["c-template-only"]),
]


def mutation_test():
    with open(os.path.abspath(__file__), encoding="utf-8") as fh:
        source = fh.read().split("\n")
    for key, cases in MUTANTS:
        tag = "# MUTATION" + "-POINT " + key
        hits = [i for i, ln in enumerate(source) if ln.rstrip().endswith(tag)]
        if len(hits) != 1:
            print("UNMEASURED: mutation point %s matched %d lines, not 1\n"
                  "  this is a failure of the check, not a finding about the docs" % (key, len(hits)))
            return 2
        i = hits[0]
        indent = source[i][: len(source[i]) - len(source[i].lstrip())]
        if key.startswith("rule-"):
            new = indent + "return []  # MUTANT"
        else:
            new = indent + ("skip_md" if key == "x-md" else "skip_skill") + " = False  # MUTANT"
        mutant = source[:i] + [new] + source[i + 1:]
        with tempfile.TemporaryDirectory() as tmp:
            path = os.path.join(tmp, "mutant.py")
            with open(path, "w", encoding="utf-8") as fh:
                fh.write("\n".join(mutant))
            res = subprocess.run([sys.executable, path, "--self-test"], capture_output=True, text=True,
                                 env=clean_env())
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
        root = None
        if len(args) == 2 and args[0] == "--root":
            root = args[1]
        elif args:
            raise Unmeasured("unknown arguments: %s" % " ".join(args))
        status, lines = run_check(root or git_toplevel())
    except Unmeasured as exc:
        print("UNMEASURED: %s\n  this is a failure of the check, not a finding about the docs" % exc,
              file=sys.stderr)
        return 2
    print("\n".join(lines), file=sys.stderr if status else sys.stdout)
    return status


if __name__ == "__main__":
    sys.exit(main(sys.argv))
