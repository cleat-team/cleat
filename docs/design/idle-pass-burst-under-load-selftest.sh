#!/usr/bin/env bash
# Self-test for idle-pass-burst-under-load.sh with a fake `docker` and a fake `go`: no daemon, no database.
# Cases: normal run (unrelated .bak survives, credential redacted, provenance row), rejected override,
# pre-existing same-name volume (never mounted or removed), ambiguous `docker run` failure (exit 3 even
# though every inventory is empty), dirty tree refused / allowed, assume-unchanged refused.
# Prints PASS/FAIL per case and exits non-zero on any FAIL. It does not cover stalled cleanup (UNMEASURED).
set -uo pipefail
SCRIPT=$(cd "$(dirname "$0")" && pwd)/idle-pass-burst-under-load.sh
W=$(mktemp -d "${TMPDIR:-/tmp}/ulst.XXXXXX"); trap 'rm -rf "$W"' EXIT
mkdir "$W/bin" "$W/repo"
cat >"$W/bin/docker" <<'D'
#!/usr/bin/env bash
echo "$*" >>"$FAKE_LOG"
case "$1 $2" in
  "volume ls") case " $* " in *"name="*) [ "${FAKE_MODE:-}" = preexisting ] && echo "$VOLNAME_HINT"; exit 0 ;; *) exit 0 ;; esac ;;
  "volume create") exit 0 ;;
  "volume inspect") grep -o 'volume create --label cleat4712ul=[^ ]*' "$FAKE_LOG" | head -1 | sed 's/.*=//'; exit 0 ;;
esac
case "$1" in
  run) [ "${FAKE_MODE:-}" = runfail ] && { echo "Error response from daemon: boom" >&2; exit 125; }; exit 0 ;;
  port) echo "127.0.0.1:55555"; exit 0 ;;
  exec) exit 0 ;;
  ps) exit 0 ;;
  rm) exit 0 ;;
esac
exit 0
D
cat >"$W/bin/go" <<'G'
#!/usr/bin/env bash
echo "row env=$CLEAT_TEST_POSTGRES" >"$ULOAD_OUT"; echo "log env=$CLEAT_TEST_POSTGRES"; exit 0
G
chmod +x "$W/bin/docker" "$W/bin/go"
cd "$W/repo" && git init -q . && git config user.email t@t && git config user.name t && mkdir cmd docs && echo a >cmd/a.go && git add . && git commit -qm init
fail=0
chk() { if [ "$2" = "$3" ]; then echo "PASS $1"; else echo "FAIL $1: got '$2' want '$3'"; fail=1; fi; }
run() { # mode, extra args...
  local mode=$1; shift; : >"$W/log"; rm -rf "$W/out"; mkdir "$W/out"; echo keep >"$W/out/unrelated.bak"
  FAKE_MODE=$mode FAKE_LOG="$W/log" PATH="$W/bin:$PATH" TMPDIR="$W" bash "$SCRIPT" pg "$W/out" "$@" >"$W/stdout" 2>"$W/stderr"; local r=$?; [ -n "${SHOWERR:-}" ] && cat "$W/stderr" >&2; echo $r
}
chk "normal exits 0" "$(run normal)" 0
chk "unrelated .bak survives" "$(cat "$W/out/unrelated.bak" 2>/dev/null)" keep
chk "credential redacted in published rows+log" "$(grep -c 'postgres://postgres:Ul' "$W"/out/rows-* "$W"/out/test-* | awk -F: '{s+=$2} END{print s}')" 0
chk "provenance row says dirty=0" "$(grep -c 'provenance .* dirty=0' "$W"/out/rows-*)" 1
chk "no private temp dir left" "$(ls -d "$W"/uload.* 2>/dev/null | wc -l | tr -d ' ')" 0
chk "override of the DSN refused (exit 2)" "$(run normal CLEAT_TEST_POSTGRES=postgres://elsewhere/x)" 2
chk "override: docker never called" "$(wc -l <"$W/log" | tr -d ' ')" 0
chk "ULOAD_OUT override refused (exit 2)" "$(run normal ULOAD_OUT=/tmp/x)" 2
# a pre-existing same-name volume: the name is only known to the script, so the fake echoes whatever name is asked for
sed -i.bak 's|\[ "${FAKE_MODE:-}" = preexisting \] \&\& echo "$VOLNAME_HINT"|[ "${FAKE_MODE:-}" = preexisting ] \&\& { for a in "$@"; do case $a in name=*) n=${a#name=^}; echo "${n%\\$}";; esac; done; }|' "$W/bin/docker"; rm -f "$W/bin/docker.bak"
chk "pre-existing volume refused (exit 1)" "$(run preexisting)" 1
chk "pre-existing volume: no create, run or rm" "$(grep -cE '^(volume create|run|volume rm|rm) ' "$W/log")" 0
chk "ambiguous docker run exits 3 with empty inventories" "$(run runfail)" 3
echo x >>cmd/a.go
chk "dirty tree refused (exit 2)" "$(run normal)" 2
chk "dirty tree allowed with ULOAD_ALLOW_DIRTY=1 (exit 0)" "$(run normal ULOAD_ALLOW_DIRTY=1)" 0
chk "dirty recorded" "$(grep -c 'provenance .* dirty=1' "$W"/out/rows-*)" 1
git checkout -q cmd/a.go && git update-index --assume-unchanged cmd/a.go && echo y >>cmd/a.go
chk "assume-unchanged source refused (exit 2)" "$(run normal)" 2
exit $fail
