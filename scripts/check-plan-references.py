#!/usr/bin/env python3
"""Every `§N.M` in the repo still resolves to exactly one place.

cleat#1727 split the open sections out of IMPROVEMENT-PLAN.md into
IMPROVEMENT-PLAN.d/. R3 exists because breaking cross-references is the failure
that made "delete the closed sections" unimplementable, so the split is only
safe if every reference still lands somewhere. This is that check.

TWO NAMESPACES, AND THE SECOND ONE IS WHY THIS SCRIPT IS NOT A ONE-LINER.

A `§N.M` does not always name a `### N.M` heading. The Phase 2 table carries
rows `2.1`-`2.9` in the same numeric shape, and three sections cited FROM CODE --
`§2.4`, `§2.5`, `§2.7` -- resolve to *rows*, not headings. Measured:

    rows that are not headings : 0.1-0.6, 2.1-2.7, 2.9   (14)
    ...of those, cited in code : 2.4, 2.5, 2.7

A checker that models only headings reports those three as dangling. That check
has been written once already, it did exactly that, and the finding was wrong.

THE KNOWN-POSITIVE IS §2.8, WHERE THE TWO NAMESPACES DELIBERATELY JOIN. Row 2.8
says "see below" and `### 2.8 results` is the write-up, so 2.8 is the one number
present in both. --self-test asserts that a deliberately single-namespace reading
FAILS on the row-only references and that the real reading does not: a self-test
that only checks the happy path is satisfied by every broken version of this
script.

THE FIVE REFERENCES THAT RESOLVE TO NOTHING LIVE IN A SHRINK-ONLY BASELINE.

scripts/plan-references-baseline.txt lists references that resolve to nothing and
are tolerated. They predate the split, and they are not repaired here for the
reason the file gives: repairing a reference means knowing where its author meant
it to point, and a plausible guess invents a link rather than restoring one.

The full mode fails on any dangling reference NOT in that file, and fails when a
listed one stops dangling -- so the list cannot rot in either direction, and it is
what makes the full mode safe to gate in CI. Until cleat#2441, only --self-test
ran there, and a NEW dangling reference went unreported by the job whose whole
subject is references that resolve to nothing.

Usage:
    scripts/check-plan-references.py
    scripts/check-plan-references.py --self-test
"""

import pathlib
import re
import subprocess
import sys

PLAN = pathlib.Path("IMPROVEMENT-PLAN.md")
PLAN_D = pathlib.Path("IMPROVEMENT-PLAN.d")
ARCHIVE = pathlib.Path("IMPROVEMENT-PLAN-CLOSED.md")
BASELINE = pathlib.Path("scripts/plan-references-baseline.txt")


def baseline():
    """The references recorded as dangling, as the bare numbers the checker keys.

    A missing or unreadable file returns an empty set rather than raising: every
    dangling reference then reports as NEW, which is loud and correct. The
    opposite default -- tolerating everything when the file cannot be read --
    would make this check pass by failing to load, which is the failure mode the
    whole file is about.
    """
    try:
        lines = BASELINE.read_text().splitlines()
    except OSError:
        return set()
    return {ln.strip() for ln in lines if ln.strip() and not ln.startswith("#")}

HEADING_RE = re.compile(r"^### (\d+\.\d+) ", re.M)
ROW_RE = re.compile(r"^\|\s*(\d+\.\d+)\s*\|", re.M)
REF_RE = re.compile(r"§(\d+\.\d+)")

CODE_GLOBS = ["*.go", "*.sh", "*.yml", "*.yaml", "*.rs", "*.py", "*.java", "*.ts"]

# A §N.M immediately preceded by ANOTHER document's name belongs to that
# document, not to the plan. Anchored to the end of the preceding text so it
# only fires when the filename actually qualifies this reference -- a filename
# earlier in a long line must not silence a real plan citation after it.
QUALIFIED_RE = re.compile(
    r"(?:^|[\s(\[`*])(?!IMPROVEMENT-PLAN)[A-Za-z0-9_-]+\.md[`*\]) ]*\s*$")


def plan_text():
    """Everything that can DEFINE a section, concatenated."""
    parts = []
    for p in [PLAN, ARCHIVE]:
        if p.exists():
            parts.append(p.read_text(encoding="utf-8"))
    if PLAN_D.is_dir():
        for f in sorted(PLAN_D.glob("*.md")):
            parts.append(f.read_text(encoding="utf-8"))
    return "\n".join(parts)


def defined(text, headings_only=False):
    """The set of section numbers a reference can resolve to.

    headings_only exists for the self-test: it is the deliberately-wrong reading
    whose job is to DISAGREE, so the difference can be examined. A scan that
    cannot be made to fail proves nothing about the scan that ships.
    """
    d = set(HEADING_RE.findall(text))
    if not headings_only:
        d |= set(ROW_RE.findall(text))
    return d


# A document that numbers its own sections owns its own §N.M namespace.
SELF_HEADING_RE = re.compile(r"^#{1,4}\s+(\d+\.\d+)[ .]", re.M)


def self_defined(path):
    """Section numbers a file defines FOR ITSELF.

    event-routing-design.md numbers its own sections 4.3 and 6.2, and those are
    ITS OWN headings -- not IMPROVEMENT-PLAN sections. Resolving every reference
    against the plan reports six such links as dangling and sends the reader to
    fix links that were never broken. Same trap as a text search that cannot
    tell a thing from a sentence about the thing: the sigil is identical, the
    namespace is not.

    AND THE PROSE IN THIS FILE KEEPS WALKING INTO IT. This docstring named those
    two numbers WITH the sigil, as the example of references that are not plan
    sections, and both were then reported dangling -- CODE_GLOBS scans .py, this
    file defines no headings, and QUALIFIED_RE did not fire because words sat
    between the filename and the sigil. The explanation of why those references
    are not dangling was counted as two dangling references. Rephrasing it
    carefully did not help either: the replacement prose quoted the broken form
    and reintroduced them, and a third instance was already sitting in a comment
    in references() whose example filenames were in DOUBLE QUOTES, which the
    boundary class does not admit.

    So the rule for this file is not "phrase it carefully". It is: WRITE THE
    NUMBER WITHOUT THE SIGIL in any prose that is talking ABOUT a reference
    rather than making one. self_test() asserts it, because three attempts at
    remembering it produced three misses.
    """
    try:
        return set(SELF_HEADING_RE.findall(
            pathlib.Path(path).read_text(encoding="utf-8", errors="replace")))
    except OSError:
        return set()


# Documents, other than the plan, that number their own sections and are
# legitimately cited from code elsewhere. An EXPLICIT registry, not "every
# tracked .md file": a blanket scan over every .md file was tried first and
# reverted, because ABI.md numbers its OWN host-call ABI entries the same
# shape (`#### 2.59 \`cleat_complete\``) and docs/reference/database-backends.md
# has its own `### 7.4` -- both pure numeric coincidences with two of the
# plan's own genuinely-dangling numbers (see ci.yml's comment on the same
# check for the current list). Unioning every .md file's headings into
# the resolved set made BOTH of those read as fixed, when neither citation had
# anything to do with either file -- the measurement-error direction this
# repo's own CLAUDE.md names explicitly: an error that flatters the number
# survives because nobody has a reason to re-check a result that already
# looks like success. A reference must name a SPECIFIC other document to be
# exempted from the plan's namespace, not merely find one by accident.
FOREIGN_DOCS = [
    "docs/contributor/design/event-routing-design.md",
    # The tier-capability design document owns §6-§9 and its §9 is the
    # validation contract that contract/validate and cmd/cleat/capability-check
    # implement, so those files cite it directly (cleat#4946 slice 2). Its
    # numbers do not collide with any plan heading or any baseline entry; a
    # collision would be the accident that lets a genuinely dangling plan
    # reference resolve, which is why this is an explicit list.
    "docs/design/tier-capabilities.md",
]


def foreign_defined():
    """Section numbers owned by a document in FOREIGN_DOCS, cited from
    somewhere other than that document itself.

    self_defined() exempts a reference from event-routing-design.md's own
    prose to event-routing-design.md's own §4.3 -- the citing file defines the
    heading itself. It does nothing for plugins/eventtriggers/keys.go citing
    that SAME §4.3 from outside the file that owns it, because self_defined()
    only ever looks at the citing file. cleat#2867, found live: five
    references from plugins/eventtriggers/*.go into event-routing-design.md's
    own §3.1/§4.1/§4.3/§4.4/§6.5 read as dangling plan references for exactly
    that reason -- the citing files obviously define no such headings
    themselves, and plan_text() has never read event-routing-design.md, so
    nothing anywhere resolves them.
    """
    owned = set()
    for path in FOREIGN_DOCS:
        owned |= self_defined(path)
    return owned


def references():
    """Every §N.M in the repo that plausibly names a PLAN section.

    A reference is skipped when the citing file defines that number as one of
    its own headings; see self_defined().
    """
    refs = {}
    out = subprocess.run(
        ["git", "grep", "-nE", r"§[0-9]+\.[0-9]+", "--"] + CODE_GLOBS + ["*.md"],
        capture_output=True, text=True).stdout
    own = {}
    for line in out.split("\n"):
        if not line:
            continue
        loc, _, body = line.partition(":")
        if loc not in own:
            own[loc] = self_defined(loc)
        for m in REF_RE.finditer(body):
            n = m.group(1)
            if n in own[loc]:
                continue
            if QUALIFIED_RE.search(body[:m.start()]):
                # `ABI.md` §2.53 and database-backends.md §7.4 -- the
                # reference names ANOTHER document's numbering explicitly.
                # Resolving those against the plan reported four dangling links
                # that are not links to the plan at all.
                #
                # WRITTEN WITH THE FILENAMES IN DOUBLE QUOTES FIRST, and the
                # 7.4 in this very comment was then reported dangling: the
                # boundary class below admits whitespace, parens, brackets,
                # backticks and asterisks, and NOT a double quote. The quotes
                # are gone rather than the class widened -- a qualifier that
                # exempts MORE is the direction in which a real dangling
                # reference disappears silently, and this comment is only ever
                # read by a person.
                #
                # It must also be the BARE filename: a path does not qualify,
                # because the class before it does not admit "/". Nothing in the
                # tree is affected by that today -- widening the pattern to
                # [A-Za-z0-9_/.-]* before the name reports 0 additional
                # exemptions -- so it is recorded rather than changed.
                continue
            refs.setdefault(n, set()).add(loc)
    return refs


def run(headings_only=False):
    text = plan_text()
    have = defined(text, headings_only) | foreign_defined()
    refs = references()
    dangling = {n: locs for n, locs in refs.items() if n not in have}
    return have, refs, dangling


def self_test():
    """Known-positive: the single-namespace reading must FAIL on row-only refs."""
    ok = True
    _, _, loose_dangling = run(headings_only=False)
    _, _, tight_dangling = run(headings_only=True)

    # 1. The shipping reading resolves the three row-only references.
    for n in ("2.4", "2.5", "2.7"):
        if n in loose_dangling:
            print(f"SELF-TEST FAIL: §{n} reported dangling by the real reading; "
                  f"it resolves to a Phase 2 table ROW.", file=sys.stderr)
            ok = False

    # 2. The deliberately-wrong reading MUST report them. If it does not, this
    #    self-test is asserting nothing -- the two readings have collapsed into
    #    one and the row namespace is no longer being exercised at all.
    missed = [n for n in ("2.4", "2.5", "2.7") if n not in tight_dangling]
    if missed:
        print(f"SELF-TEST FAIL: the headings-only reading did NOT flag {missed}. "
              f"This test can no longer tell the two namespaces apart, so a "
              f"regression to headings-only would pass it.", file=sys.stderr)
        ok = False

    # 3. §2.8 is the join: present in BOTH namespaces, so it must resolve under
    #    either reading. A checker that handles one namespace passes every
    #    reference except the ones that matter, and 2.8 is where that shows.
    text = plan_text()
    if "2.8" not in defined(text, headings_only=True):
        print("SELF-TEST FAIL: §2.8 is not a heading; it is the documented join "
              "between the two namespaces and the anchor this test rests on.",
              file=sys.stderr)
        ok = False
    if "2.8" not in set(ROW_RE.findall(text)):
        print("SELF-TEST FAIL: §2.8 is not a table row; the join it anchors is "
              "gone, so this self-test is no longer testing what it claims.",
              file=sys.stderr)
        ok = False

    # 4. Vacuity: a git-grep that matched nothing makes every reference resolve.
    _, refs, _ = run()
    if len(refs) < 100:
        print(f"SELF-TEST FAIL: found only {len(refs)} distinct §N.M references; "
              f"the scan is reading almost nothing and everything would look "
              f"resolvable.", file=sys.stderr)
        ok = False

    # 5. THIS FILE MUST NOT CITE A SECTION IT CANNOT RESOLVE. A guard that
    #    explains a rule in prose is scanned by its own rule, and the sigil in an
    #    explanation is indistinguishable from the sigil in a citation. That is
    #    not hypothetical here: self_defined()'s docstring named 4.3 and 6.2
    #    WITH the sigil, as the example of references that are NOT plan
    #    sections, and both were reported dangling -- taking the set from the
    #    five ci.yml documents to seven, unnoticed, because only --self-test is
    #    gated. Two more attempts at the same paragraph reintroduced them.
    #
    #    Cheap, permanent, and it fails for the right reason: the message names
    #    the file rather than the reference, because the repair is to rephrase
    #    the prose, not to chase a link.
    _, refs, dangling = run()
    mine = sorted(n for n, locs in dangling.items() if __file__.split("/")[-1]
                  in " ".join(locs))
    if mine:
        print(f"SELF-TEST FAIL: this checker's own source cites {mine}, which "
              f"resolve to nothing. A sigil written in an explanation is counted "
              f"as a citation. Qualify it with the bare filename immediately "
              f"before, or drop the sigil.", file=sys.stderr)
        ok = False

    print("self-test: PASS" if ok else "self-test: FAIL", file=sys.stderr)
    return 0 if ok else 1


def main():
    if "--self-test" in sys.argv:
        return self_test()

    have, refs, dangling = run()
    if not have:
        print("ERROR: no section numbers found at all. The plan is unreadable "
              "from here, and every reference would look dangling.",
              file=sys.stderr)
        return 2

    by_num = lambda n: [int(p) for p in n.split(".")]

    # The stale direction is checked FIRST and unconditionally, because it has to
    # fire when nothing is dangling at all -- which is exactly the state it would
    # otherwise be invisible in. If every baselined reference got repaired, the
    # code below would fall straight through to "OK" and the ledger would go on
    # describing a tree that no longer exists.
    recorded = baseline()
    retired = sorted(recorded - set(dangling), key=by_num)
    if retired:
        print("ERROR: reference(s) recorded as dangling now resolve: "
              + ", ".join(f"§{n}" for n in retired), file=sys.stderr)
        print("\nThey are still listed in " + str(BASELINE) + ". Delete those "
              "lines: the list is shrink-only, and an entry that no longer "
              "describes reality hides the next real one.", file=sys.stderr)
        return 1

    new = {n: locs for n, locs in dangling.items() if n not in recorded}
    if new:
        print("ERROR: §N.M references that resolve to nothing:", file=sys.stderr)
        for n in sorted(new, key=by_num):
            locs = sorted(new[n])
            print(f"  §{n}  cited from {len(locs)} place(s): "
                  f"{', '.join(locs[:3])}{' ...' if len(locs) > 3 else ''}",
                  file=sys.stderr)
        print("\nA reference that resolves to nothing is a pointer into prose "
              "that reads as correct.", file=sys.stderr)
        if recorded:
            print(f"\n({len(recorded)} pre-split reference(s) are recorded in "
                  f"{BASELINE} and are not what this is about.)", file=sys.stderr)
        return 1

    if dangling:
        print(f"OK: all {len(refs)} distinct §N.M reference(s) resolve except the "
              f"{len(dangling)} recorded as dangling by the pre-split baseline "
              f"({BASELINE}), against {len(have)} defined section number(s) "
              f"across both namespaces.")
        return 0

    print(f"OK: all {len(refs)} distinct §N.M reference(s) resolve, against "
          f"{len(have)} defined section number(s) across both namespaces.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
