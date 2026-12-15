#!/usr/bin/env bash
# cleat#4426: the harness's self-tests that need no Docker: bash -n, shellcheck (if installed), lstart-pin, judge_test.py, drive_test.py (a scripted docker),
# fit.py --self-test, interrupt_test.sh (a shim docker). Exit 0 only when every one passed; 2 when something could not be measured.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd); rc=0
sh_files=("$here/run.sh" "$here/gate.sh" "$here/selftest.sh" "$here/mutate.sh" "$here/interrupt_test.sh")
bash -n "${sh_files[@]}" || rc=1
if command -v shellcheck >/dev/null; then shellcheck -x "${sh_files[@]}" || rc=1; else echo "UNMEASURED: shellcheck not installed (the shell lint did not run)"; rc=2; fi

# lstart-pin: every `-o lstart=` read in this directory's scripts carries TZ=UTC (a pinned identity), or says why not. A predicate, not a count.
lstart_pin() { # $1 = a directory; prints offenders; rc 1 offender, 2 UNMEASURED (nothing to judge, or the known-positive was not reported)
  python3 -I - "$1" <<'PY'
import re, subprocess, sys
d = sys.argv[1]
def offenders(files):
    out = []
    for f in files:
        for i, l in enumerate(open(f, errors="replace"), 1):
            if re.search(r'-o[ ",]+lstart=', l) and not l.lstrip().startswith("#") and not ("TZ=UTC" in l or '"TZ": "UTC"' in l or "# unpinned on purpose" in l):
                out.append("%s:%d: %s" % (f, i, l.strip()[:120]))
    return out
# the shell and Python readers, from the working tree: tracked and new files alike (a new, uncommitted gate.sh must be read)
names = subprocess.run(["git", "-C", d, "ls-files", "-co", "--exclude-standard", "--", "*.sh", "*.py"], capture_output=True, text=True).stdout.split()
files = [d.rstrip("/") + "/" + n.rsplit("/", 1)[-1] for n in names if "/" not in n.replace("testdata/resident-daemon-pss/", "")]
need = {"gate.sh", "drive.py", "interrupt_test.sh"}
if not need <= {f.rsplit("/", 1)[-1] for f in files}:
    print("UNMEASURED: lstart-pin did not enumerate %s (saw %s)" % (sorted(need), sorted(f.rsplit("/", 1)[-1] for f in files))); sys.exit(2)
if not any(re.search(r'-o[ ",]+lstart=', l) for f in files for l in open(f, errors="replace")):
    print("UNMEASURED: lstart-pin found no lstart read at all"); sys.exit(2)
import tempfile, os
with tempfile.NamedTemporaryFile("w", suffix=".sh", delete=False) as t: t.write("x=$(ps -o %s -p 1)\n" % "lstart=")
kp = offenders([t.name]); os.unlink(t.name)
if not kp: print("UNMEASURED: lstart-pin does not decide (the known-positive was not reported)"); sys.exit(2)
bad = offenders(files)
for b in bad: print("lstart-pin: unpinned lstart read: " + b)
print("lstart-pin: %d file(s), %d unpinned" % (len(files), len(bad))); sys.exit(1 if bad else 0)
PY
}
lstart_pin "$here"; r=$?; [ "$r" = 0 ] || { [ "$rc" = 1 ] || rc=$r; }
# a failure (rc 1) outranks UNMEASURED (rc 2): a finding is named, a check that could not run is not

python3 -I "$here/check_rows.py" >/dev/null || rc=1
python3 -I "$here/judge_test.py" || rc=1
python3 -I "$here/drive_test.py" || rc=1
python3 -I "$here/fit.py" --self-test || rc=1
bash "$here/interrupt_test.sh"; r=$?; [ "$r" = 0 ] || { [ "$rc" = 1 ] || rc=$r; }
exit $rc
