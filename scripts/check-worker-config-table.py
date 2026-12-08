#!/usr/bin/env python3
"""Structural guard for the generated flag table in docs/reference/worker-config.md (cleat#4176).

This cannot know which flags cleat-worker registers: that needs Go, cgo and wasmtime, and the
Lint job runs check-doc-consistency.sh before it has them. The regenerating check is
TestTheWorkerConfigFlagTableIsCurrent in cmd/cleat-worker. This guard checks only what the file
itself can say:

  * BEGIN and END markers each present exactly once, in order;
  * the block has the table header and at least FLOOR rows, each starting with `--name`;
  * every '### --name' section outside the block has a row in the block (a section for a
    renamed or removed flag is caught here without Go).

Exit: 0 ok, 1 a finding, 2 UNMEASURED (the doc could not be read; a failure of the check,
not a finding about the doc).

Usage: scripts/check-worker-config-table.py [--self-test]
"""
import re
import sys

DOC = "docs/reference/worker-config.md"
# Keep in step with cmd/cleat-worker/worker_config_flag_table_test.go
# (TestThePythonGuardUsesTheSameMarkers fails if they drift).
BEGIN = "<!-- BEGIN GENERATED FLAG TABLE: scripts/gen-worker-config-table.sh writes this block from flag.VisitAll; do not edit by hand -->"
END = "<!-- END GENERATED FLAG TABLE -->"
HEADER = "| Flag | Type | Default | Usage |"
FLOOR = 140


def first_cell(row):
    """First cell of a table row, splitting on '|' not escaped as '\\|'."""
    body = row.strip()[1:]
    cell = re.split(r"(?<!\\)\|", body, maxsplit=1)[0]
    return cell.strip()


def check(doc, floor=FLOOR):
    """Return a list of findings for doc's text."""
    nb, ne = doc.count(BEGIN), doc.count(END)
    if nb != 1 or ne != 1:
        return [f"the generated flag table needs exactly one BEGIN and one END marker; found {nb} BEGIN and {ne} END"]
    start, end = doc.index(BEGIN), doc.index(END)
    if end < start:
        return ["the END marker comes before the BEGIN marker"]
    block = doc[start:end]
    outside = doc[:start] + doc[end + len(END):]
    out = []
    if HEADER not in block:
        out.append(f"the generated block has no '{HEADER}' header")
    names = set()
    for line in block.split("\n"):
        if not line.startswith("| `--"):
            continue
        m = re.fullmatch(r"`--([A-Za-z0-9][A-Za-z0-9._-]*)`", first_cell(line))
        if not m:
            out.append(f"a row's first cell is not `--name`: {line[:80]}")
            continue
        names.add(m.group(1))
    if len(names) < floor:
        out.append(f"the generated block has {len(names)} flag rows, floor is {floor}")
    for m in re.finditer(r"^### `?--([A-Za-z0-9][A-Za-z0-9._-]*)`?\s*$", outside, re.M):
        if m.group(1) not in names:
            out.append(f"### --{m.group(1)} has a section but no row in the generated table (renamed or removed flag?)")
    return out


def good_doc(n=3):
    rows = "".join(f"| `--f{i}` | int | `{i}` | u |\n" for i in range(n))
    return ("# t\n\n### --f0\n\n| Type | Default |\n|---|---|\n| int | `0` |\n\n" + BEGIN + "\n## Every flag (generated)\n\n"
            + HEADER + "\n|---|---|---|---|\n" + rows + END + "\n")


def self_test():
    cases = [
        ("a good doc", good_doc(), 0, None),
        ("missing END", good_doc().replace(END, ""), 1, "1 BEGIN and 0 END"),
        ("duplicated BEGIN", good_doc().replace("# t", BEGIN), 1, "2 BEGIN and 1 END"),
        ("END before BEGIN", END + "\n" + BEGIN, 1, "comes before"),
        ("below the floor", good_doc(2), 1, "floor is 3"),
        ("no header", good_doc().replace(HEADER, "| x |"), 1, "no '| Flag | Type"),
        ("a section with no row", good_doc().replace("### --f0", "### --gone"), 1, "### --gone has a section but no row"),
        ("a row without --name", good_doc().replace("| `--f1` |", "| `--f 1` |"), 1, "first cell is not"),
    ]
    bad = 0
    for name, doc, want, text in cases:
        got = check(doc, 3)
        ok = (len(got) == 0) == (want == 0) and (text is None or any(text in g for g in got))
        if not ok:
            bad += 1
            print(f"SELF-TEST FAIL: {name}: want exit {want} containing {text!r}, got {got}", file=sys.stderr)
    if bad:
        return 1
    print(f"check-worker-config-table self-test: {len(cases)} cases ok")
    return 0


def main(argv):
    if "--self-test" in argv:
        return self_test()
    try:
        with open(DOC, encoding="utf-8") as fh:
            doc = fh.read()
    except OSError as e:
        print(f"UNMEASURED: cannot read {DOC}: {e}\nThis is a failure of the check, not a finding about the doc.", file=sys.stderr)
        return 2
    findings = check(doc)
    for f in findings:
        print(f"ERROR: {DOC}: {f}", file=sys.stderr)
    if findings:
        return 1
    print(f"OK: {DOC} generated flag table is structurally intact")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
