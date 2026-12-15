#!/usr/bin/env python3
# cleat#4426: the readiness check. The eight scored rows were taken at 2c7a92e2 and scored at ec913b40; this harness changed process control, the ledger and
# the absence test since, and NOT what scores a row. So: the scoring files and the rows are byte-identical to what the rows were scored with, the eight selected rows
# are all usable with their end marker, and T1 holds per guest. T2 is printed, never gated (its live16 verdict is the recorded finding). Run from anywhere: python3 -I check_rows.py
import json, os, subprocess, sys
root = subprocess.run(["git", "-C", os.path.dirname(os.path.abspath(__file__)), "rev-parse", "--show-toplevel"], capture_output=True, text=True, check=True).stdout.strip()
os.chdir(root)
H = lambda p: subprocess.run(["git", "hash-object", p], capture_output=True, text=True, check=True).stdout.strip()
blobs = {"testdata/resident-daemon-pss/judge.py": "fc03358d9a4bd8b84747297e1cba651b815d5e9a",
         "testdata/resident-daemon-pss/fit.py": "30d4e1365deb0ba330c79cbb9e209ce9e5ac82b9",
         "docs/benchmarks/resident-daemon-pss/raw.jsonl": "4f09dc96b11b67c39b57d4a6090c2c15c9f7669f"}
diff = {p: H(p) for p, b in blobs.items() if H(p) != b}
print("scoring files and rows byte-identical: %s" % (not diff)); assert not diff, diff
rows = [json.loads(l) for l in open("docs/benchmarks/resident-daemon-pss/raw.jsonl")]
sel = {r["cell"]: r for r in rows if r["selected"]}
want = {"idle-4-a", "idle-4-b", "idle-16-c", "idle-16-d", "live16-4-a", "live16-4-b", "live16-16-c", "live16-16-d"}
assert set(sel) == want and len(sel) == sum(r["selected"] for r in rows) == 8, sorted(set(sel) ^ want)
bad = [c for c in sorted(want) if not (sel[c]["class"] == "usable" and sel[c]["row"]["abort"] is None
       and sel[c]["row"]["alone_events"]["end_marker_seen"] is True and sel[c]["row"]["phases"][-1] == "final")]
unsel = sorted(r["cell"] for r in rows if not r["selected"])
print("selected ok: %d of 8; bad: %s; excluded by name: %s" % (8 - len(bad), bad, unsel))
assert not bad and unsel == ["idle-4-y", "live16-4-x"]
sys.path.insert(0, "testdata/resident-daemon-pss"); import fit
fs = {(r["row"]["guest"], r["row"]["n"], r["row"]["rep"]): r["row"] for r in sel.values()}
out, _ = fit.analyse(fs, next(iter(fs.values()))["SOFT_MIB"]); print("\n".join(out))  # the PR body's slope table
t1 = sorted(l.split("  ")[0] for l in out if l.startswith("T1 "))
print("T1: %s" % t1); assert t1 == ["T1 idle PASS", "T1 live16 PASS"], t1
