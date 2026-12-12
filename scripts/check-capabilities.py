#!/usr/bin/env python3
"""Check the capability registry and the shipped tier advertisement against the tree.

This is the `conformance` read mode's tree-reading half (cleat#4946 slice 1). The Go
loader (contract/) owns the rules that need no tree: R1, R2 as a report, R3, R4, R7,
R10. This script owns those same rules as a SECOND derivation, plus the rules that
read the tree: R5 (a `spec:` resolves), R6 (the registry's call set equals the export
set), R8 (the registry's `wit:` entries equal the WIT's functions), R8b (other WIT
copies are subsets), R9 (an "(internal" heading is plumbing), and the dialect
vocabulary's three copies.

Rules:

  R1  subset        every advertised id is in the registry, live at its version
  R2  completeness  every workflow-facing live id is in the file form (a finding)
  R3  version       the advertisement's registry_version is at most the registry's
  R5  spec          every `spec:` resolves: the file is tracked and the anchor is a
                    heading slug of it (computed with check-app-design-docs.py's slugger)
  R6  exports       the registry's live call ids equal engine/imports.go's exports,
                    both directions (no prefix filter: three exports are unprefixed)
  R7  limits        every `limits:` key is in the closed vocabulary
  R8  WIT           every function the world imports maps to exactly one live row;
                    every `wit:` entry names a function the source WIT declares
  R8b other WITs    every other tracked *.wit declaring package cleat:host-calls is a
                    function-level subset of python-sdk/wit/cleat.wit
  R9  role          every row's role is in the closed set, and every ABI.md heading
                    marked "(internal" has role: plumbing
  R10 qualifier     every `only:` key and value is in the closed vocabulary

A qualified id is a DECLARED VARIANCE, not a failure: the per-id coverage table prints
it `partial` with the shapes it excludes, and the set of qualified ids is compared with
scripts/capability-qualified-baseline.txt in BOTH directions -- a new qualified id
fails, and a baseline line no longer qualified fails as stale. That is the repo's
ratchet convention.

Exit status: 0 passed, 1 a finding, 2 UNMEASURED (PyYAML missing, git failed, a source
file is unreadable, the dialect literal cannot be found, or an extractor matched
nothing). 1 and 2 both fail CI; 2 says the check is broken and the tree may be fine.

Modes: no argument checks the tree; --self-test runs fixtures K1-K10, K8b, K11-K13
(extractor vacuity) and the baseline ratchet, asserting on message TEXT, not only on a
non-zero exit.

Go test cache note: this reads files outside any Go package directory, so a Go test
that read them could say (cached) while they changed. CI runs the chained go test with
-count=1 for the same reason; run this script explicitly, never from a cache.
"""

import importlib.util
import os
import re
import subprocess
import sys
import tempfile

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

REGISTRY = "contract/capabilities.yaml"
FILE_FORM = "deploy/capabilities/database.yaml"
BASELINE = "scripts/capability-qualified-baseline.txt"
SOURCE_WIT = "python-sdk/wit/cleat.wit"
EXPORTS_GO = "engine/imports.go"
GO_CONTRACT = "contract/contract.go"
TIERS = "tiers.yaml"
ABI = "ABI.md"

# The closed limits vocabulary (R7), seeded from today's worker flags. The Go struct
# is the authority; this is the second derivation.
LIMIT_KEYS = {
    "max-body-size",
    "max-priority-magnitude",
    "wasm-memory-max-mb",
    "wasm-instance-timeout",
    "max-queued",
}

ROLES = {"workflow-facing", "plumbing", "legacy-noop"}
KINDS = {"call", "guarantee"}


class Unmeasured(Exception):
    """The check could not establish what it measures."""


# ---- the rules, over parsed data (so the self-test can drive them) ----


def _live(reg, version):
    out = {}
    for row in reg.get("capabilities") or []:
        if not isinstance(row, dict):
            continue
        since = row.get("since_registry", 0)
        removed = row.get("removed_registry")
        if since <= version and (removed is None or removed > version):
            out[row.get("id")] = row
    return out


def _ad_entries(ad):
    """Yield (id, only) for a file form's capabilities, bare string or mapping."""
    for entry in ad.get("capabilities") or []:
        if isinstance(entry, str):
            yield entry, None
        elif isinstance(entry, dict):
            yield entry.get("id"), entry.get("only")
        else:
            yield None, None


def rule_r1(reg, ad):
    out = []
    v = ad.get("registry_version", 0)
    live = _live(reg, v)
    for cid, _ in _ad_entries(ad):
        if cid is None:
            out.append("R1: a capability entry has no id")
            continue
        if cid not in live:
            out.append('R1: unknown id "%s": no registry row is live at registry_version %s' % (cid, v))
    return out


def rule_r2(reg, ad):
    out = []
    v = ad.get("registry_version", 0)
    have = {cid for cid, _ in _ad_entries(ad) if cid}
    for cid, row in sorted(_live(reg, v).items()):
        if row.get("role") != "workflow-facing":
            continue
        if cid not in have:
            out.append('R2: missing %s: it is workflow-facing and live at registry_version %s, and the file form does not list it' % (cid, v))
    return out


def rule_r3(reg, ad):
    ad_v = ad.get("registry_version", 0)
    reg_v = reg.get("registry_version", 0)
    if ad_v > reg_v:
        return ['R3: registry_version %s is newer than this tool\'s %s; update the tool' % (ad_v, reg_v)]
    return []


def rule_r5(reg, slugs_for, tracked):
    out = []
    for row in reg.get("capabilities") or []:
        if not isinstance(row, dict):
            continue
        cid = row.get("id")
        spec = row.get("spec") or ""
        if "#" not in spec:
            out.append('R5: %s spec %r has no #anchor' % (cid, spec))
            continue
        path, anchor = spec.split("#", 1)
        if path not in tracked:
            out.append('R5: %s spec file %r is not tracked by git' % (cid, path))
            continue
        try:
            slugs = slugs_for(path)
        except Exception as exc:  # noqa: BLE001 - surfaced as a finding naming the file
            out.append('R5: %s spec file %r could not be read: %s' % (cid, path, exc))
            continue
        if anchor not in slugs:
            out.append('R5: %s spec anchor "%s" does not resolve in %s' % (cid, anchor, path))
    return out


def rule_r6(reg, exports, version):
    out = []
    live_calls = {cid for cid, row in _live(reg, version).items() if row.get("kind") == "call"}
    want = {"call." + n for n in exports}
    for cid in sorted(want - live_calls):
        out.append('R6: export "%s" has no registry row (want %s)' % (cid[len("call."):], cid))
    for cid in sorted(live_calls - want):
        out.append('R6: registry id "%s" has no export' % cid)
    return out


def rule_r7(ad, limit_keys=LIMIT_KEYS):
    out = []
    limits = ad.get("limits") or {}
    if not isinstance(limits, dict):
        return ['R7: limits: must be a mapping']
    for key in limits:
        if key not in limit_keys:
            out.append('R7: unknown limit "%s" (want one of %s)' % (key, ", ".join(sorted(limit_keys))))
    return out


def _wit_refs(reg, version):
    """Map (interface, function) -> [ids] for live rows' `wit:` entries."""
    refs = {}
    for cid, row in _live(reg, version).items():
        for entry in row.get("wit") or []:
            if "#" not in entry or "/" not in entry:
                refs.setdefault((None, entry), []).append(cid)
                continue
            iface_part, fn = entry.split("#", 1)
            iface = iface_part.split("/", 1)[1]
            refs.setdefault((iface, fn), []).append(cid)
    return refs


def rule_r8(reg, wit_funcs, declared, version):
    """wit_funcs: set of (interface, function) the world imports.
    declared: set of (interface, function) the source WIT declares.
    """
    out = []
    refs = _wit_refs(reg, version)
    for key in sorted(wit_funcs):
        ids = refs.get(key, [])
        if len(ids) == 0:
            out.append('R8: WIT function %s#%s has no registry row' % key)
        elif len(ids) > 1:
            out.append('R8: WIT function %s#%s maps to more than one id: %s' % (key[0], key[1], ", ".join(sorted(ids))))
    for key, ids in sorted(refs.items()):
        if key[0] is None:
            out.append('R8: a wit: entry %r is not of the form cleat:host-calls/<interface>#<function>' % (key[1],))
            continue
        if key not in declared:
            out.append('R8: %s names wit function %s#%s, which the source WIT does not declare' % (", ".join(ids), key[0], key[1]))
    return out


def rule_r8b(source_funcs, copies):
    """copies: dict path -> set of (interface, function)."""
    out = []
    for path, funcs in sorted(copies.items()):
        for iface, fn in sorted(funcs - source_funcs):
            out.append('R8b: %s declares %s#%s, which the source WIT does not' % (path, iface, fn))
    return out


def rule_r9(reg, internal_names, version):
    out = []
    for cid, row in _live(reg, version).items():
        if row.get("role") not in ROLES:
            out.append('R9: %s role %r is not one of %s' % (cid, row.get("role"), ", ".join(sorted(ROLES))))
    for name in sorted(internal_names):
        row = _live(reg, version).get("call." + name)
        if row is None:
            continue
        if row.get("role") != "plumbing":
            out.append('R9: ABI.md marks %s "(internal" but its role is %r, not plumbing' % (name, row.get("role")))
    return out


def rule_r10(ad, dialects):
    out = []
    for cid, only in _ad_entries(ad):
        if only is None:
            continue
        if not isinstance(only, dict):
            out.append('R10: %s only: must be a mapping' % cid)
            continue
        if not only:
            out.append('R10: %s only: claims the id in no shape; write the id as a bare string or grant it a shape' % cid)
            continue
        for key, value in only.items():
            if key == "dialect":
                if not isinstance(value, list):
                    out.append('R10: %s only.dialect must be a list' % cid)
                    continue
                if not value:
                    out.append('R10: %s only.dialect is empty, so the claim covers no shape' % cid)
                for d in value:
                    if d not in dialects:
                        out.append('R10: %s only.dialect %r is not one of %s' % (cid, d, ", ".join(sorted(dialects))))
            elif key == "sharded":
                if not isinstance(value, bool):
                    out.append('R10: %s only.sharded must be true or false' % cid)
            else:
                out.append('R10: %s unknown only key %r (want dialect or sharded)' % (cid, key))
    return out


def rule_baseline(ad, baseline):
    """Both directions: a newly qualified id fails, a stale baseline line fails."""
    qualified = {cid for cid, only in _ad_entries(ad) if only is not None}
    out = []
    for cid in sorted(qualified - baseline):
        out.append('R2/baseline: %s is newly qualified; a qualified id is a declared variance and must be added to %s with its reason' % (cid, BASELINE))
    for cid in sorted(baseline - qualified):
        out.append('R2/baseline: %s is in %s but is no longer qualified; a baseline is a ratchet: it may shrink, never silently hold' % (cid, BASELINE))
    return out


def rule_dialects(tiers_dialects, ad, go_dialects):
    out = []
    for cid, only in _ad_entries(ad):
        if not isinstance(only, dict):
            continue
        for d in only.get("dialect") or []:
            if d not in tiers_dialects:
                out.append('dialects: %s only.dialect %r is not in tiers.yaml dialects %s' % (cid, d, sorted(tiers_dialects)))
    if set(go_dialects) != set(tiers_dialects):
        out.append('dialects: contract/contract.go Dialects %s disagrees with tiers.yaml %s' % (sorted(go_dialects), sorted(tiers_dialects)))
    return out


# ---- tree reading ----


def read(rel):
    path = os.path.join(ROOT, rel)
    try:
        with open(path, encoding="utf-8") as fh:
            return fh.read()
    except OSError as exc:
        raise Unmeasured("cannot read %s: %s" % (rel, exc))


def git_tracked():
    try:
        out = subprocess.run(["git", "ls-files"], cwd=ROOT, capture_output=True, text=True, check=True)
    except (OSError, subprocess.CalledProcessError) as exc:
        raise Unmeasured("git ls-files failed: %s" % exc)
    return set(out.stdout.splitlines())


def load_slugger():
    path = os.path.join(ROOT, "scripts/check-app-design-docs.py")
    try:
        spec = importlib.util.spec_from_file_location("cleat_app_design_docs_for_slugs", path)
        mod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(mod)
    except Exception as exc:  # noqa: BLE001 - a broken slugger means UNMEASURED
        raise Unmeasured("could not import the slugger from scripts/check-app-design-docs.py: %s" % exc)
    return mod.Tree(ROOT)


def strip_comments(src):
    return "\n".join(re.sub(r"//.*$", "", line) for line in src.split("\n"))


def parse_wit(src, name="the WIT source"):
    src = strip_comments(src)
    imports, declared = set(), set()
    m = re.search(r"world\s+cleat-workflow\s*\{(.*?)\n\}", src, re.S)
    if m:
        imports = set(re.findall(r"import\s+([A-Za-z0-9_-]+);", m.group(1)))
    for im in re.finditer(r"interface\s+([A-Za-z0-9_-]+)\s*\{(.*?)\n\}", src, re.S):
        iface, body = im.group(1), im.group(2)
        for fn in re.findall(r"^\s*([A-Za-z0-9_-]+)\s*:\s*func\(", body, re.M):
            declared.add((iface, fn))
    if not declared:
        # Both callers need this: an extractor that stopped matching would hand
        # R8 and R8b an empty set, and both would pass while checking nothing. It
        # also governs the tracked fixture copies, which is deliberate -- a copy
        # whose interfaces cannot be extracted is the same blindness as the source.
        raise Unmeasured(
            "the WIT interface extractor found no `interface` declaration in %s; "
            "the WIT shape changed and R8/R8b would check nothing" % name)
    world_funcs = {(i, f) for (i, f) in declared if i in imports}
    return imports, declared, world_funcs


def parse_source_wit(src, name):
    """parse_wit plus the world half's vacuity check -- the source WIT only.

    The world check stays out of parse_wit so R8b does not become UNMEASURED
    because a tracked fixture copy is pinned to an older build and carries no
    world. R8's closure is the one that reads world_funcs.
    """
    imports, declared, world_funcs = parse_wit(src, name)
    if not world_funcs:
        raise Unmeasured(
            "the WIT world extractor found no function imported by `world cleat-workflow` "
            "in %s; the world block changed shape and R8 would check nothing" % name)
    return imports, declared, world_funcs


def parse_exports(src):
    names = set(re.findall(r'\.Export\("([^"]+)"\)', src))
    if not names:
        raise Unmeasured(
            'the export extractor found no .Export("...") call in the Go source it was '
            "given; R6 would compare the registry against an empty set")
    return names


def export_set():
    return parse_exports(read(EXPORTS_GO))


def parse_abi_internal_names(text):
    names = set()
    for line in text.split("\n"):
        if line.startswith("####") and "(internal" in line:
            m = re.search(r"`([^`]+)`", line)
            if m:
                names.add(m.group(1))
    if not names:
        raise Unmeasured(
            'the ABI.md extractor found no heading marked "(internal" in the text it was '
            "given; R9 would check nothing")
    return names


def abi_internal_names():
    return parse_abi_internal_names(read(ABI))


def go_dialect_literal():
    src = read(GO_CONTRACT)
    m = re.search(r"var\s+Dialects\s*=\s*\[\]string\{([^}]*)\}", src)
    if not m:
        raise Unmeasured("could not find `var Dialects = []string{...}` in %s" % GO_CONTRACT)
    return re.findall(r'"([^"]*)"', m.group(1))


def tiers_dialects():
    # The dialect set lives at tiers.yaml's tier1.dialects ("dialects above is ENGINE
    # support ... not CLI support"). It is the manifest's grant, so it is the source
    # this guard derives from rather than a fourth hand-typed copy.
    doc = _safe_load(TIERS)
    tier1 = doc.get("tier1")
    vals = tier1.get("dialects") if isinstance(tier1, dict) else None
    if not isinstance(vals, list) or not vals:
        raise Unmeasured("tiers.yaml has no tier1.dialects list")
    return set(vals)


def _safe_load(rel):
    import yaml  # local import so the ImportError message is one place

    try:
        return yaml.safe_load(read(rel)) or {}
    except Exception as exc:  # noqa: BLE001 - a malformed file is UNMEASURED, not a finding
        raise Unmeasured("cannot parse %s as YAML: %s" % (rel, exc))


# ---- the tree check ----


def check_tree():
    import yaml  # noqa: F401 - proves the dependency at the top of the run

    reg = _safe_load(REGISTRY)
    ad = _safe_load(FILE_FORM)
    if reg.get("schema_version") != 1:
        raise Unmeasured("%s schema_version is %r, not 1" % (REGISTRY, reg.get("schema_version")))
    if ad.get("schema_version") != 1:
        raise Unmeasured("%s schema_version is %r, not 1" % (FILE_FORM, ad.get("schema_version")))

    tracked = git_tracked()
    slugger = load_slugger()
    _imports, declared, world_funcs = parse_source_wit(read(SOURCE_WIT), SOURCE_WIT)
    exports = export_set()
    version = reg.get("registry_version", 0)
    dialects = tiers_dialects()
    go_dialects = go_dialect_literal()

    slugs_cache = {}

    def slugs_for(path):
        if path not in slugs_cache:
            if path not in tracked:
                raise Unmeasured("%s is not tracked" % path)
            slugs_cache[path] = slugger.slugs(path)
        return slugs_cache[path]

    baseline = set()
    try:
        for line in read(BASELINE).split("\n"):
            line = line.split("#", 1)[0].strip()
            if line:
                baseline.add(line)
    except Unmeasured:
        # The baseline file must exist; its absence is a finding about the tree.
        baseline = set()

    copies = {}
    for path in sorted(tracked):
        if not path.endswith(".wit") or path == SOURCE_WIT:
            continue
        src = read(path)
        if re.search(r"^\s*package\s+cleat:host-calls\b", src, re.M):
            _i, funcs, _w = parse_wit(src, path)
            copies[path] = funcs

    findings = []
    findings += rule_r1(reg, ad)
    findings += rule_r2(reg, ad)
    findings += rule_r3(reg, ad)
    findings += rule_r5(reg, slugs_for, tracked)
    findings += rule_r6(reg, exports, version)
    findings += rule_r7(ad)
    findings += rule_r8(reg, world_funcs, declared, version)
    findings += rule_r8b(declared, copies)
    findings += rule_r9(reg, abi_internal_names(), version)
    findings += rule_r10(ad, dialects)
    findings += rule_baseline(ad, baseline)
    findings += rule_dialects(dialects, ad, go_dialects)

    print_coverage(reg, ad, version)

    if findings:
        print("", file=sys.stderr)
        for f in findings:
            print("  " + f, file=sys.stderr)
        print("check-capabilities: %d finding(s)" % len(findings), file=sys.stderr)
        return 1
    print("OK: the registry and the shipped file form agree with the tree "
          "(%d rows, %d qualified)." % (len(reg.get("capabilities") or []), len(baseline)))
    return 0


def describe_only(only):
    parts = []
    dialects = only.get("dialect")
    if isinstance(dialects, list):
        excluded = [d for d in ("postgres", "mysql", "mssql") if d not in dialects]
        if excluded:
            parts.append("dialect: " + ", ".join(excluded))
    sharded = only.get("sharded")
    if sharded is False:
        parts.append("sharded: true")
    elif sharded is True:
        parts.append("sharded: false")
    return "; ".join(parts) if parts else "no shape excluded"


def print_coverage(reg, ad, version):
    only_by_id = {cid: only for cid, only in _ad_entries(ad) if only is not None}
    print("capability coverage (%d rows):" % len(reg.get("capabilities") or []))
    for row in reg.get("capabilities") or []:
        if not isinstance(row, dict):
            continue
        cid = row.get("id")
        if cid in only_by_id:
            print("  %-45s partial (%s)" % (cid, describe_only(only_by_id[cid])))
        else:
            print("  %-45s covered" % cid)


# ---- self-test: K1-K10, K8b, the baseline ratchet, asserted on TEXT ----


def _selftest_registry():
    return {
        "registry_version": 3,
        "capabilities": [
            {"id": "call.cleat_sleep", "kind": "call", "role": "workflow-facing",
             "spec": "ABI.md#24-cleat_sleep", "since_registry": 1,
             "wit": ["cleat:host-calls/durable-sleep#durable-sleep"]},
            {"id": "call.cleat_poll_work", "kind": "call", "role": "plumbing",
             "spec": "ABI.md#258-cleat_poll_work", "since_registry": 1},
            {"id": "guarantee.change-feed.cursor-expiry", "kind": "guarantee",
             "role": "workflow-facing", "spec": "docs/reference/change-feed.md#the-cursor-and-what-next-is",
             "since_registry": 1},
        ],
    }


def _selftest_ad():
    return {
        "registry_version": 1,
        "capabilities": [
            "call.cleat_sleep",
            "call.cleat_poll_work",
            {"id": "guarantee.change-feed.cursor-expiry",
             "only": {"dialect": ["postgres"], "sharded": False}},
        ],
        "limits": {"max-body-size": 1},
    }


# Extractor fixtures. Each pair is (something the extractor must refuse, something it
# must read); both go THROUGH the extractor, never around it, because a fixture that
# hands a rule a pre-built set cannot see an extractor that stopped matching.
_WIT_WITH_WORLD = (
    "package cleat:host-calls;\n\n"
    "interface durable-sleep {\n    durable-sleep: func();\n}\n\n"
    "world cleat-workflow {\n    import durable-sleep;\n}\n"
)
_WIT_NO_WORLD = (
    "package cleat:host-calls;\n\n"
    "interface durable-sleep {\n    durable-sleep: func();\n}\n"
)
_WIT_NO_IFACE = (
    "package cleat:host-calls;\n\n"
    "world cleat-workflow {\n    import durable-sleep;\n}\n"
)
_GO_NO_EXPORTS = "package engine\n\n// a fixture with no export call\n"
_GO_EXPORT = 'var x = h.Export("cleat_sleep")\n'
_ABI_NO_INTERNAL = "# ABI\n\n#### 2.4 `cleat_sleep`\n\nA sleep.\n"
_ABI_INTERNAL = "# ABI\n\n#### 2.58 `cleat_poll_work` (internal - Go dispatch protocol)\n"


def _expect_unmeasured(name, fn, want):
    """Run fn; return a failure sentence unless it raised Unmeasured containing want."""
    try:
        fn()
    except Unmeasured as exc:
        if want not in str(exc):
            return "raised, but %r is not in %r" % (want, str(exc))
        return None
    except Exception as exc:  # noqa: BLE001 - any other exception is a failed case
        return "raised %s, not Unmeasured: %s" % (type(exc).__name__, exc)
    return "reported nothing; the extractor returned an empty set"


def self_test():
    slugs = {
        "ABI.md": {"24-cleat_sleep", "258-cleat_poll_work"},
        "docs/reference/change-feed.md": {"the-cursor-and-what-next-is"},
    }
    tracked = set(slugs)
    cases = []  # (name, findings, must_contain, must_not_contain)

    # Negative control for each rule: the clean input reports nothing.
    reg, ad = _selftest_registry(), _selftest_ad()
    exports = {"cleat_sleep", "cleat_poll_work"}
    world = {("durable-sleep", "durable-sleep")}
    declared = world | {("durable-live", "durable-live-for-event")}
    dialects = {"postgres", "mysql", "mssql"}

    for name, got in [
        ("control R1", rule_r1(reg, ad)),
        ("control R2", rule_r2(reg, ad)),
        ("control R3", rule_r3(reg, ad)),
        ("control R5", rule_r5(reg, lambda p: slugs[p], tracked)),
        ("control R6", rule_r6(reg, exports, 3)),
        ("control R7", rule_r7(ad)),
        ("control R8", rule_r8(reg, world, declared, 3)),
        ("control R8b", rule_r8b(declared, {})),
        ("control R9", rule_r9(reg, {"cleat_poll_work"}, 3)),
        ("control R10", rule_r10(ad, dialects)),
        ("control baseline", rule_baseline(ad, {"guarantee.change-feed.cursor-expiry"})),
        ("control dialects", rule_dialects(dialects, ad, ["postgres", "mysql", "mssql"])),
    ]:
        cases.append((name, got, None, "") if not got else (name, got, "NEGATIVE CONTROL FAILED", ""))

    # K1: an id with no registry row.
    bad = dict(ad, capabilities=ad["capabilities"] + ["call.not_a_real_call"])
    cases.append(("K1", rule_r1(reg, bad), "call.not_a_real_call", None))
    # K2: an omitted workflow-facing id.
    bad = dict(ad, capabilities=[c for c in ad["capabilities"] if c != "call.cleat_sleep"])
    cases.append(("K2", rule_r2(reg, bad), "missing call.cleat_sleep", None))
    # K3: a newer version says update the tool, not unknown id.
    bad = dict(ad, registry_version=999)
    cases.append(("K3", rule_r3(reg, bad), "update the tool", "unknown id"))
    # K5: a misspelt anchor, plus the positive control ABI.md#24-cleat_sleep resolves.
    bad = _selftest_registry()
    bad["capabilities"][0]["spec"] = "docs/reference/change-feed.md#no-such-heading"
    cases.append(("K5", rule_r5(bad, lambda p: slugs[p], tracked),
                  "no-such-heading", None))
    # K6: the registry missing one export, and one with an extra name.
    cases.append(("K6 missing", rule_r6(reg, exports | {"cleat_extra"}, 3), "cleat_extra", None))
    reg_extra = _selftest_registry()
    reg_extra["capabilities"].append({"id": "call.cleat_ghost", "kind": "call",
                                      "role": "workflow-facing", "spec": "ABI.md#x",
                                      "since_registry": 1})
    cases.append(("K6 extra", rule_r6(reg_extra, exports, 3), "call.cleat_ghost", None))
    # K7: an unknown limit name.
    bad = dict(ad, limits={"wasm-memry-max-mb": 1})
    cases.append(("K7", rule_r7(bad), "wasm-memry-max-mb", None))
    # K8: a WIT function with no row, and a wit: naming a function the WIT lacks.
    cases.append(("K8 gap", rule_r8(reg, world | {("durable-cron", "durable-schedule-cron")}, declared, 3),
                  "durable-schedule-cron", None))
    reg_bad_wit = _selftest_registry()
    reg_bad_wit["capabilities"][0]["wit"] = ["cleat:host-calls/durable-sleep#no-such-fn"]
    cases.append(("K8 phantom", rule_r8(reg_bad_wit, world, declared, 3), "no-such-fn", None))
    # K8b: a copy declaring a function the source lacks.
    cases.append(("K8b", rule_r8b(declared, {"engine/testdata/x/wit/cleat.wit": {("durable-extra", "durable-new")}}),
                  "durable-new", None))
    # K9: a plumbing export marked workflow-facing.
    reg_bad_role = _selftest_registry()
    reg_bad_role["capabilities"][1]["role"] = "workflow-facing"
    cases.append(("K9", rule_r9(reg_bad_role, {"cleat_poll_work"}, 3), "cleat_poll_work", None))
    # K10: the misspelt key, the misspelt value, and the vacuous list -- three defects.
    k10_key = dict(ad, capabilities=["call.cleat_sleep", {"id": "guarantee.change-feed.cursor-expiry", "only": {"dialekt": ["postgres"]}}])
    cases.append(("K10 key", rule_r10(k10_key, dialects), "dialekt", None))
    k10_val = dict(ad, capabilities=["call.cleat_sleep", {"id": "guarantee.change-feed.cursor-expiry", "only": {"dialect": ["postgre"]}}])
    cases.append(("K10 value", rule_r10(k10_val, dialects), "postgre", None))
    k10_empty = dict(ad, capabilities=["call.cleat_sleep", {"id": "guarantee.change-feed.cursor-expiry", "only": {"dialect": []}}])
    cases.append(("K10 vacuous", rule_r10(k10_empty, dialects), "covers no shape", None))
    # M4's rule: a newly qualified id fails; a stale baseline line fails.
    newly = dict(ad, capabilities=["call.cleat_sleep", {"id": "call.cleat_poll_work", "only": {"dialect": ["postgres"]}}])
    cases.append(("baseline new", rule_baseline(newly, {"guarantee.change-feed.cursor-expiry"}),
                  "newly qualified", None))
    cases.append(("baseline stale", rule_baseline(ad, {"guarantee.change-feed.cursor-expiry", "call.cleat_ghost"}),
                  "no longer qualified", None))

    failed = 0
    for name, got, must, must_not in cases:
        text = "\n".join(got)
        if must == "NEGATIVE CONTROL FAILED":
            failed += 1
            print("FAIL %s: the clean input reported %s" % (name, text), file=sys.stderr)
            continue
        if must is not None and must not in text:
            failed += 1
            print("FAIL %s: %r not in %r" % (name, must, text), file=sys.stderr)
            continue
        if must is not None and not got:
            failed += 1
            print("FAIL %s: reported nothing" % name, file=sys.stderr)
            continue
        if must_not and must_not in text:
            failed += 1
            print("FAIL %s: %r must not appear in %r" % (name, must_not, text), file=sys.stderr)
            continue
        print("ok   %s" % name)

    # The K5 positive control: the anchor the negative fixture misspells must resolve.
    if "24-cleat_sleep" not in slugs["ABI.md"]:
        failed += 1
        print("FAIL K5 positive control: ABI.md#24-cleat_sleep does not resolve", file=sys.stderr)
    else:
        print("ok   K5 positive control")

    # K11-K13: the extractors themselves. Every case asserts on the raise's TEXT, so a
    # raise that fires for the wrong reason is not mistaken for the one under test.
    for name, fn, want in [
        ("K11a no interface", lambda: parse_wit(_WIT_NO_IFACE, "the fixture"), "interface"),
        ("K11b no world", lambda: parse_source_wit(_WIT_NO_WORLD, "the fixture"), "world cleat-workflow"),
        ("K12 no exports", lambda: parse_exports(_GO_NO_EXPORTS), ".Export("),
        ("K13 no internal heading", lambda: parse_abi_internal_names(_ABI_NO_INTERNAL), "(internal"),
    ]:
        why = _expect_unmeasured(name, fn, want)
        if why:
            failed += 1
            print("FAIL %s: %s" % (name, why), file=sys.stderr)
        else:
            print("ok   %s" % name)

    # The positive controls assert CONTENT, not merely a non-empty set: a fixture that
    # reads nothing and a control that says "some set came back" agree with each other.
    controls = [
        ("K11 control", ("durable-sleep", "durable-sleep")
         in parse_source_wit(_WIT_WITH_WORLD, "the fixture")[2]),
        ("K12 control", "cleat_sleep" in parse_exports(_GO_EXPORT)),
        ("K13 control", parse_abi_internal_names(_ABI_INTERNAL) == {"cleat_poll_work"}),
    ]
    for name, ok in controls:
        if not ok:
            failed += 1
            print("FAIL %s: the extractor did not read the fixture's member" % name, file=sys.stderr)
        else:
            print("ok   %s" % name)

    if failed:
        print("check-capabilities --self-test: %d failure(s)" % failed, file=sys.stderr)
        return 1
    print("OK: check-capabilities self-test passed")
    return 0


def main(argv):
    if "--self-test" in argv:
        return self_test()
    try:
        import yaml  # noqa: F401
    except ImportError:
        print("UNMEASURED: PyYAML is not installed (pip install pyyaml); the check cannot read tiers.yaml.", file=sys.stderr)
        print("(this is a failure of the check, not a finding about the tree)", file=sys.stderr)
        return 2
    try:
        return check_tree()
    except Unmeasured as exc:
        print("UNMEASURED: %s" % exc, file=sys.stderr)
        print("(this is a failure of the check, not a finding about the tree)", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
