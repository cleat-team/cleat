#!/usr/bin/env bash
# cleat#4426: the harness's self-tests that need no Docker: bash -n, shellcheck (if installed), judge_test.py, fit.py --self-test.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd); rc=0
bash -n "$here/run.sh" "$here/selftest.sh" "$here/mutate.sh" || rc=1
if command -v shellcheck >/dev/null; then shellcheck "$here/run.sh" "$here/selftest.sh" "$here/mutate.sh" || rc=1; else echo "shellcheck not installed: NOT RUN"; fi
python3 -I "$here/judge_test.py" || rc=1
python3 -I "$here/fit.py" --self-test || rc=1
exit $rc
