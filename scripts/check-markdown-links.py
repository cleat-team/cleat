#!/usr/bin/env python3
"""Fail when a tracked markdown file links to, or names in backticks, something that does not exist.

Covered: every tracked *.md except the internal backlog and dated-record documents in SKIP below
(cleat#5368). scripts/check-app-design-docs.py applies the same three rules to one guide and one
skill; this script applies them to the rest of the tree and keeps that script's helpers.

  (a) every relative link resolves, anchor included. A link is rendered relative to its own
      document, so a link that resolves only from the repository root is broken. An anchor is
      accepted when it is a heading slug OR an explicit <a id="..."> / <a name="..."> in the
      destination;
  (u) every github.com/cleat-team/cleat/blob|tree/<ref>/<path> URL names a path in today's tree,
      anchor included;
  (b) every file path named in backticks exists (from the document's directory or the root), by
      exactly the definition check-app-design-docs.py rule (b) uses.

Not flagged, on purpose: a GitHub line anchor (#L12, #L12-L30, #L12C3-L14C9). Whether the line
holds what the sentence says is a judgement this script cannot make, and a line anchor into a
file that exists is not a broken link. The path part of such a link is still checked.

A fragment under changelog.d/ (other than its README.md) is folded into CHANGELOG.md at release
prep (scripts/fold-changelog.py), so its links are resolved from CHANGELOG.md's directory, not
the fragment's own.

Known hits. Rule (b) is noisy on a tree this size (bare basenames, gitignored directories,
historical paths), and fixing the documents is a separate change. The hits that exist today are
listed in scripts/markdown-links-known-failures.txt as <doc> TAB <kind> TAB <target>. The ledger
can only shrink: a finding not in it fails, and a line in it that no longer matches a finding
fails too ("stale ledger entry, delete the line"), so a doc that is fixed, renamed or deleted
takes its line out in the same change.

What it does not catch, so nobody reads a pass as more than it is:

  * The ledger key has no line number, so it does not drift when a document is edited above the
    hit. A second occurrence of a ledgered target in the same document is covered by the same
    line.
  * A blob/<sha>/<path> permalink is checked against TODAY's tree, so a valid permalink to a file
    that has since moved is flagged.
  * It reads no network: an http(s) link is not followed. A heading slug follows the helper's
    approximation of GitHub's, which does not model every punctuation case.
  * A fragment's same-document anchor (#x) is checked against CHANGELOG.md, not the fragment.
  * SKIP documents are not read at all. A broken path in one is invisible here.

Exit status: 0 passed, 1 a finding, 2 UNMEASURED (the check could not establish what it
measures: git failed, the helpers did not load, no document was checked, the ledger is missing
or malformed, a mutation point did not apply). 1 and 2 both fail CI; 2 says the check is broken
and the docs may be fine.

Modes: no argument checks the tree; --list prints the current findings in ledger format and
exits 0 (it neither reads nor needs the ledger, which is how the first one is generated);
--self-test runs the fixture cases; --mutation-test shows each rule, exemption and ledger
direction is load-bearing by removing it and requiring the self-test to go red for the named
cases. Python 3.9+, standard library only.
"""

import importlib.util
import os
import posixpath
import re
import subprocess
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
HELPERS_REL = "check-app-design-docs.py"
LEDGER = "scripts/markdown-links-known-failures.txt"
KINDS = ("link", "anchor", "url", "path")
NEEDED = ("Tree", "Unmeasured", "clean_env", "git_toplevel", "strip_fences", "links_of", "spans_of",
          "doc_lines", "strip_line_suffix", "is_path", "resolve", "REPO_URL")

# Documents that are not checked. Each is a root-level name (never matched with fnmatch, whose *
# crosses a slash), with the reason beside it.
SKIP_NAMES = {
    "IMPROVEMENT-PLAN.md",         # the backlog; "#3241"-style section references are deliberate
    "IMPROVEMENT-PLAN-CLOSED.md",  # the archived part of the backlog
    "BRANCH-TRIAGE.md",            # a dated assessment of branches that have since been deleted
    "WORKSTREAM.md",               # live coordination record; names scratch paths on purpose
}
SKIP_PREFIXES = ("IMPROVEMENT-PLAN.d/",)  # the backlog's sections
SKIP_ROOT_STEMS = ("REVIEW-", "REMEDIATION-")  # root-level dated review and remediation records

LINE_ANCHOR = re.compile(r"^L\d+(C\d+)?(-L\d+(C\d+)?)?$")
HTML_ANCHOR = re.compile(r"""<a\b[^>]*?\b(?:id|name)\s*=\s*["']([^"']+)["']""", re.I)
SCHEME = re.compile(r"^(https?:|mailto:)")


class Unmeasured(Exception):
    """The check could not establish what it measures."""


H = None
H_ERROR = None


def load_helpers():
    path = os.environ.get("CLEAT_DOC_HELPERS") or os.path.join(HERE, HELPERS_REL)
    try:
        spec = importlib.util.spec_from_file_location("cleat_doc_helpers_for_links", path)
        mod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(mod)
        for name in NEEDED:
            getattr(mod, name)
    except Exception as exc:  # noqa: BLE001 - a helper that does not load is UNMEASURED
        return None, "cannot load the helpers from %s: %s" % (path, exc)
    return mod, None


H, H_ERROR = load_helpers()
if H is not None:
    LINK_ERRORS = (Unmeasured, H.Unmeasured)
else:
    LINK_ERRORS = (Unmeasured,)


def skipped(rel):
    if rel in SKIP_NAMES:
        return True
    if any(rel.startswith(p) for p in SKIP_PREFIXES):
        return True
    return "/" not in rel and rel.startswith(SKIP_ROOT_STEMS)


def link_base(doc):
    """The document a link in `doc` is resolved from."""
    base = doc
    if doc.startswith("changelog.d/") and doc != "changelog.d/README.md":
        base = "CHANGELOG.md"  # MUTATION-POINT x-fragbase
    return base


class Ctx:
    def __init__(self, root):
        self.tree = H.Tree(root)
        self.all_md = [f for f in self.tree.files if f.endswith(".md")]
        self.docs = []
        self.skipped = []
        for f in self.all_md:
            skip = skipped(f)  # MUTATION-POINT x-skip
            (self.skipped if skip else self.docs).append(f)
        self._anchors = {}

    def anchors_of(self, dest):
        if dest not in self._anchors:
            found = set(self.tree.slugs(dest))
            found |= set(self._html_anchors(dest))  # MUTATION-POINT x-htmlanchor
            self._anchors[dest] = found
        return self._anchors[dest]

    def _html_anchors(self, dest):
        out = []
        for _, line in H.strip_fences(self.tree.read(dest)):
            out.extend(m.group(1) for m in HTML_ANCHOR.finditer(line))
        return out

    def anchor_hit(self, dest, anchor):
        """True when `anchor` is missing from the markdown file `dest`."""
        if not (anchor and dest.endswith(".md") and dest in self.tree.fileset):
            return False
        exempt = bool(LINE_ANCHOR.match(anchor))  # MUTATION-POINT x-lineanchor
        if exempt:
            return False
        return anchor not in self.anchors_of(dest)


def finding(doc, line, kind, target, message):
    return (doc, line, kind, target, message)


def rule_links(ctx):
    """(a) every relative link resolves, anchor included."""
    pass  # MUTATION-POINT rule-a
    out = []
    for doc in ctx.docs:
        base = link_base(doc)
        for n, target in H.links_of(ctx.tree, doc):
            if SCHEME.match(target):
                continue
            path, _, anchor = target.partition("#")
            if path == "":
                dest = base
            else:
                dest = H.resolve(ctx.tree, base, path, directory_ok=True, root_ok=False)
                if dest is None:
                    out.append(finding(doc, n, "link", path,
                                       "link target does not resolve: %s" % path))
                    continue
            if ctx.anchor_hit(dest, anchor):
                out.append(finding(doc, n, "anchor", target,
                                   "anchor #%s is not a heading or explicit anchor in %s" % (anchor, dest)))
    return out


def rule_urls(ctx):
    """(u) every github.com/cleat-team/cleat/blob|tree/<ref>/<path> URL resolves against the tree."""
    pass  # MUTATION-POINT rule-u
    out = []
    tree = ctx.tree
    for doc in ctx.docs:
        for n, line in H.doc_lines(tree, doc):
            for m in H.REPO_URL.finditer(line):
                path = m.group(1).rstrip(".,")
                anchor = m.group(2) or ""
                if not (path in tree.fileset or path.rstrip("/") in tree.dirs):
                    out.append(finding(doc, n, "url", path,
                                       "repository URL target does not resolve: %s" % path))
                    continue
                if ctx.anchor_hit(path, anchor):
                    out.append(finding(doc, n, "anchor", "%s#%s" % (path, anchor),
                                       "anchor #%s is not a heading or explicit anchor in %s" % (anchor, path)))
    return out


def rule_paths(ctx):
    """(b) every file path named in backticks exists."""
    pass  # MUTATION-POINT rule-b
    out = []
    for doc in ctx.docs:
        for n, raw in H.spans_of(ctx.tree, doc):
            span = H.strip_line_suffix(raw)
            if not H.is_path(span):
                continue
            if H.resolve(ctx.tree, doc, span, directory_ok=span.endswith("/")) is None:
                out.append(finding(doc, n, "path", span,
                                   "path named in backticks does not exist: %s" % span))
    return out


def collect(root):
    ctx = Ctx(root)
    if not ctx.docs:
        raise Unmeasured("no tracked .md file is left to check after the skip list "
                         "(%d tracked, %d skipped)" % (len(ctx.all_md), len(ctx.skipped)))
    found = []
    for rule in (rule_links, rule_urls, rule_paths):
        found.extend(rule(ctx))
    found.sort(key=lambda f: (f[0], f[1], f[2], f[3]))
    return ctx, found


def ledger_decode(target):
    """Undo ledger_encode. The ledger stores 'migrations/' as 'migrations%2F' so that the file does
    not itself read, to scripts/check-postgres-migration-citations.py, as a citation of every
    migration a document names (cleat#5368: that guard scans every tracked file but its own baseline).
    """
    target = target.replace("migrations%2F", "migrations/")  # MUTATION-POINT ledger-decode-migrations
    target = target.replace("%25", "%")  # MUTATION-POINT ledger-decode-percent
    return target


def ledger_encode(target):
    target = target.replace("%", "%25")  # MUTATION-POINT ledger-encode-percent
    target = target.replace("migrations/", "migrations%2F")  # MUTATION-POINT ledger-encode-migrations
    return target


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
        if len(fields) != 3 or not all(fields) or fields[1] not in KINDS:
            raise Unmeasured("%s:%d is not '<doc> TAB <kind> TAB <target>' with kind one of %s: %r"
                             % (LEDGER, i, "/".join(KINDS), raw))
        keys.append((fields[0], fields[1], ledger_decode(fields[2])))
    return keys


def run_check(root, list_only=False):
    """Return (status, output lines)."""
    if H is None:
        return 2, ["UNMEASURED: %s" % H_ERROR,
                   "  this is a failure of the check, not a finding about the docs"]
    try:
        ctx, found = collect(root)
        keys = sorted({(f[0], f[2], f[3]) for f in found})
        if list_only:
            return 0, ["\t".join((k[0], k[1], ledger_encode(k[2]))) for k in keys]
        ledger = read_ledger(root)
    except LINK_ERRORS as exc:
        return 2, ["UNMEASURED: %s" % exc,
                   "  this is a failure of the check, not a finding about the docs"]
    problems = []
    ledger_set = set(ledger)
    seen = set()
    for k in ledger:
        if k in seen:
            problems.append("%s: duplicate ledger entry, delete the extra line: %s" % (LEDGER, "\t".join(k)))
        seen.add(k)
    for f in found:
        key = (f[0], f[2], f[3])
        suppress = key in ledger_set  # MUTATION-POINT ledger-suppress
        if suppress:
            continue
        problems.append("%s:%d: %s" % (f[0], f[1], f[4]))
    found_keys = {(f[0], f[2], f[3]) for f in found}
    stale = ledger_set - found_keys  # MUTATION-POINT ledger-stale
    for k in sorted(stale):
        problems.append("%s: stale ledger entry, delete the line (the hit is gone): %s" % (LEDGER, "\t".join(k)))
    ledgered = len(ledger_set & found_keys)
    if problems:
        return 1, problems + [
            "FAIL: %d finding(s). Fix the document. The ledger %s only shrinks; adding a line needs a "
            "reason in the PR body." % (len(problems), LEDGER)]
    return 0, ["OK: markdown links: %d files checked, %d skipped, %d ledgered hits, 0 new, 0 stale"
               % (len(ctx.docs), len(ctx.skipped), ledgered)]


# ---------------------------------------------------------------------------- self-test

# Built from pieces: a literal citation here would itself read, to the migration-citation guard, as a
# citation of a migration that does not exist.
MIG = "migra" + "tions/postgres/999_gone.sql"
MIG_ENC = "migra" + "tions%2Fpostgres/999_gone.sql"

BASE = {
    "docs/a.md": (
        "# A\n\n## Real heading\n\n"
        "See [b](b.md#sec) and [self](#real-heading).\n"
        "URL https://github.com/cleat-team/cleat/blob/develop/src/real.go and "
        "https://github.com/cleat-team/cleat/tree/develop/docs.\n"
        "Paths `src/real.go` and `b.md`.\n"
        "Seeded known hit `seeded/gone.go`.\n"
    ),
    "docs/b.md": "# B\n\n## Sec\n",
    "src/real.go": "package real\n",
    "CHANGELOG.md": "# Changelog\n\n## Unreleased\n",
    "changelog.d/README.md": "# Fragments\n",
    "changelog.d/1-x.md": "- a fixed thing\n",
    LEDGER: "# header\ndocs/a.md\tpath\tseeded/gone.go\n",
}


def case_list():
    """(name, edits, want status, text that must appear in the output)."""
    def a_add(s):
        return {"docs/a.md": BASE["docs/a.md"] + s}

    ok = "OK: markdown links"
    ledger_none = {LEDGER: "# header\n"}

    def ledger_with(*lines):
        return {LEDGER: "# header\n" + "".join(l + "\n" for l in lines)}

    no_md = {k: None for k in BASE if k.endswith(".md")}
    return [
        ("good", {}, 0, ok),
        ("a-link", a_add("[x](missing.md)\n"), 1, "does not resolve: missing.md"),
        ("a-anchor", a_add("[x](b.md#no-such)\n"), 1, "anchor #no-such"),
        ("a-self-anchor-ok", a_add("[x](#real-heading)\n"), 0, ok),
        ("a-self-anchor-bad", a_add("[x](#missing)\n"), 1, "anchor #missing"),
        ("a-html-anchor", {"docs/b.md": BASE["docs/b.md"] + '<a id="custom-id"></a>\n',
                           "docs/a.md": BASE["docs/a.md"] + "[x](b.md#custom-id)\n"}, 0, ok),
        ("a-root-relative", a_add("[x](src/real.go)\n"), 1, "does not resolve: src/real.go"),
        ("u-url", a_add("https://github.com/cleat-team/cleat/blob/develop/docs/gone.md\n"), 1,
         "does not resolve: docs/gone.md"),
        ("u-anchor", a_add("https://github.com/cleat-team/cleat/blob/develop/docs/b.md#no-such\n"), 1,
         "anchor #no-such"),
        ("b-path", a_add("`src/missing.go`\n"), 1, "does not exist: src/missing.go"),
        ("b-line", a_add("`src/gone.go:12`\n"), 1, "does not exist: src/gone.go"),
        ("line-anchor-md", a_add("[x](b.md#L12) [y](b.md#L3-L9) [z](b.md#L3C2-L9C4)\n"), 0, ok),
        ("line-anchor-url", a_add("https://github.com/cleat-team/cleat/blob/develop/docs/b.md#L40\n"), 0, ok),
        ("line-anchor-missing-file", a_add("[x](gone.go#L12)\n"), 1, "does not resolve: gone.go"),
        ("http-ignored", a_add("[x](https://example.com/none)\n"), 0, ok),
        ("changelog-checked", {"CHANGELOG.md": BASE["CHANGELOG.md"] + "[x](missing.md)\n"}, 1,
         "CHANGELOG.md:4"),
        ("frag-root-ok", {"changelog.d/1-x.md": "[a](docs/a.md)\n"}, 0, ok),
        ("frag-root-bad", {"changelog.d/1-x.md": "[a](../docs/a.md)\n"}, 1, "does not resolve"),
        ("skip-backlog", {"IMPROVEMENT-PLAN.d/x.md": "`gone/x.go`\n"}, 0, ok),
        ("skip-is-root-only", {"docs/REVIEW-x.md": "`gone/x.go`\n"}, 1, "docs/REVIEW-x.md"),
        ("ledger-suppresses", {}, 0, "1 ledgered hits"),
        ("ledger-stale", ledger_with("docs/a.md\tpath\tseeded/gone.go", "docs/a.md\tpath\tgone/never.go"), 1,
         "stale ledger entry"),
        ("ledger-duplicate", ledger_with("docs/a.md\tpath\tseeded/gone.go", "docs/a.md\tpath\tseeded/gone.go"),
         1, "duplicate ledger entry"),
        ("ledger-decodes-migrations", dict(a_add("`%s`\n" % MIG), **ledger_with(
            "docs/a.md\tpath\tseeded/gone.go", "docs/a.md\tpath\t" + MIG_ENC)),
         0, "2 ledgered hits"),
        ("ledger-decodes-percent", dict(a_add("`seeded/a%b.go`\n"), **ledger_with(
            "docs/a.md\tpath\tseeded/gone.go", "docs/a.md\tpath\tseeded/a%25b.go")),
         0, "2 ledgered hits"),
        ("ledger-unledgered", ledger_none, 1, "does not exist: seeded/gone.go"),
        ("ledger-malformed", ledger_with("docs/a.md\tpath"), 2, "UNMEASURED:"),
        ("ledger-bad-kind", ledger_with("docs/a.md\tbogus\tx"), 2, "UNMEASURED:"),
        ("ledger-missing", {LEDGER: None}, 2, "UNMEASURED:"),
        ("vacuous", no_md, 2, "UNMEASURED:"),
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
    # --list neither reads nor needs the ledger, and prints the seeded hit.
    with tempfile.TemporaryDirectory() as tmp:
        build_fixture(tmp, {LEDGER: None})
        status, lines = run_check(tmp, list_only=True)
    if status == 0 and lines == ["docs/a.md\tpath\tseeded/gone.go"]:
        print("PASS list-no-ledger")
    else:
        print("FAIL list-no-ledger: got %d, %r" % (status, lines))
        failed.append("list-no-ledger")
    # --list writes the encoded form, so a regenerated ledger carries no literal migrations path and no bare '%'.
    with tempfile.TemporaryDirectory() as tmp:
        build_fixture(tmp, {LEDGER: None, "docs/a.md": BASE["docs/a.md"]
                            + "`%s` `seeded/a%%b.go`\n" % MIG})
        status, lines = run_check(tmp, list_only=True)
    want_lines = ["docs/a.md\tpath\t" + MIG_ENC,
                  "docs/a.md\tpath\tseeded/a%25b.go",
                  "docs/a.md\tpath\tseeded/gone.go"]
    if status == 0 and lines == want_lines:
        print("PASS list-encodes")
    else:
        print("FAIL list-encodes: got %d, %r" % (status, lines))
        failed.append("list-encodes")
    total = len(cases) + 2
    if failed:
        print("self-test: FAIL (%d of %d)" % (len(failed), total))
        return 1
    print("self-test: PASS (%d of %d)" % (total, total))
    return 0


# ---------------------------------------------------------------------------- mutation test

MUTANTS = [
    ("rule-a", "return []", ["a-link", "a-anchor", "a-self-anchor-bad", "a-root-relative"]),
    ("rule-u", "return []", ["u-url", "u-anchor"]),
    ("rule-b", "return []", ["b-path", "b-line"]),
    ("x-lineanchor", "exempt = False", ["line-anchor-md", "line-anchor-url"]),
    ("x-htmlanchor", "pass", ["a-html-anchor"]),
    ("x-fragbase", "base = doc", ["frag-root-ok", "frag-root-bad"]),
    ("x-skip", "skip = False", ["skip-backlog"]),
    ("ledger-suppress", "suppress = False", ["ledger-suppresses", "good"]),
    ("ledger-stale", "stale = set()", ["ledger-stale"]),
    ("ledger-decode-migrations", "pass", ["ledger-decodes-migrations"]),
    ("ledger-decode-percent", "pass", ["ledger-decodes-percent"]),
    ("ledger-encode-percent", "pass", ["list-encodes"]),
    ("ledger-encode-migrations", "pass", ["list-encodes"]),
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
                  "  this is a failure of the check, not a finding about the docs" % (key, len(hits)))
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
        print("UNMEASURED: %s\n  this is a failure of the check, not a finding about the docs" % exc,
              file=sys.stderr)
        return 2
    print("\n".join(lines), file=sys.stderr if status else sys.stdout)
    return status


if __name__ == "__main__":
    sys.exit(main(sys.argv))
