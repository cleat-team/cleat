#!/usr/bin/env bash
# run.sh --build-binary
# run.sh <variant-label> <N> [churn_big=<MiB>] [churn_small=<MiB>] [mb=<MiB>] [probe=1] [mode=hold|block]   (cleat#4440)
# The second form runs $HM_DIR/wasm/<label>.wasm: one process in one container per configuration (no allocator retention carries from one to the next),
# and appends ONE JSON line to $HM_RAW (default $HM_DIR/raw.jsonl) (a failed, discarded or stopped run appends a tagged line too).
# Exit: 0 a row was appended; 1 the run failed (a failure row was appended); 2 UNMEASURED (no docker, disk gate, floor reached, own container present).
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd); root=$(cd "$here/../.." && pwd)
# shellcheck source=testdata/heldmem-gc/lib.sh
. "$here/lib.sh"
command -v docker >/dev/null 2>&1 || { echo "UNMEASURED: docker is not on PATH" >&2; exit 2; }
raw="$HM_RAW"
GO_IMAGE=golang:1.27.4-bookworm
src=""
out=""
# shellcheck disable=SC2329  # invoked by the trap
cleanup() {
  hm_watch_stop
  if [ -n "$out" ] && [ -s "$out/container.id" ]; then
    docker rm -f -v "$(cat "$out/container.id")" >/dev/null 2>&1
  fi
  if [ -n "$src" ]; then
    git -C "$root" worktree remove --force "$src" 2>/dev/null || rmdir "$src"
  fi
  if [ -n "$out" ]; then rm -rf "$out"; fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if [ "${1:-}" = "--build-binary" ]; then
  hm_disk_gate; hm_no_other_own_container
  # Pin the engine independently of the SDK being measured.
  base=${HM_ENGINE_SHA:-$(git -C "$root" merge-base HEAD origin/develop)}; echo "BASE=$base"
  src=$(mktemp -d "$HM_DIR/src.XXXXXX") || exit 2
  out=$(mktemp -d "$HM_DIR/engine.XXXXXX") || exit 2
  mkdir -p "$HM_DIR/bin" || exit 2
  git -C "$root" worktree add --detach "$src" "$base" >/dev/null || exit 2
  cp "$here/held_mem_measure_test.go.txt" "$src/engine/zz_heldmem_gc_measure_test.go" || exit 2
  name="${NAME_PREFIX}-engine"
  docker run -d --cidfile "$out/container.id" --name "$name" --platform "$HM_PLATFORM" -v "$src":/src -v "$out":/b \
    -v "${NAME_PREFIX}-gomod":/go/pkg/mod -v "${NAME_PREFIX}-gocache":/root/.cache/go-build -w /src "$GO_IMAGE" bash -c '
    set -eo pipefail
    apt-get update >/dev/null && apt-get install -y --no-install-recommends xz-utils binutils curl ca-certificates >/dev/null
    make wasmtime-archive 2>&1 | tail -3
    go version
    CGO_ENABLED=1 go test -c -o /b/engine.test ./engine/
    /b/engine.test -test.list "^TestMeasureHeldInstanceMemory$"' >/dev/null || exit 2
  hm_watch_start "$name" 2400
  rc=$(docker wait "$name" 2>/dev/null || echo 125); docker logs "$name" 2>&1 | tail -40
  hm_floor_check || exit 2
  echo "go image: $(docker image inspect --format '{{index .RepoDigests 0}}' "$GO_IMAGE")"
  [ "$rc" = 0 ] || { echo "UNMEASURED: the test binary did not build (container exit $rc)" >&2; exit 2; }
  mv "$out/engine.test" "$HM_DIR/bin/engine.test" || exit 2
  git -C "$src" rev-parse HEAD > "$HM_DIR/bin/engine.sha" || exit 2
  ls -l "$HM_DIR/bin/engine.test"; exit 0
fi

label=${1:?usage: run.sh <label> <N> [key=value ...]}; n=${2:?N}; shift 2
if ! [[ "$n" =~ ^[1-9][0-9]{0,3}$ ]]; then echo "Invalid instance count: $n" >&2; exit 2; fi
churn_big=0; churn_small=0; mb=0; probe=0; mode=hold; knobs="$*"
for kv in "$@"; do
  case $kv in
    churn_big=*) churn_big=${kv#*=} ;; churn_small=*) churn_small=${kv#*=} ;; mb=*) mb=${kv#*=} ;;
    probe=*) probe=${kv#*=} ;; mode=*) mode=${kv#*=} ;; *) echo "unknown knob $kv" >&2; exit 2 ;;
  esac
done
[ -f "$HM_DIR/wasm/$label.wasm" ] || { echo "UNMEASURED: no $HM_DIR/wasm/$label.wasm" >&2; exit 2; }
[ -x "$HM_DIR/bin/engine.test" ] || { echo "UNMEASURED: no test binary; run.sh --build-binary first" >&2; exit 2; }
hm_disk_gate; hm_no_other_own_container
vm_mem=$(docker info --format '{{.MemTotal}}')
per=70
if [ $((n * per + 300)) -gt $((vm_mem / 1048576 / 2)) ]; then
  echo "UNMEASURED: N=$n x ${per} MiB + 300 MiB exceeds half of the Docker VM's $((vm_mem / 1048576)) MiB" >&2; exit 2
fi
# Context, taken on the host just before the container starts. Names are NOT committed (public repo); the full list stays under $HM_DIR.
utc=$(date -u +%FT%TZ)
others=$(docker ps --format '{{.Names}}' | grep -v "^${NAME_PREFIX}-" || true)
other_n=$(printf '%s' "$others" | grep -c . || true)
other_mm=$(printf '%s' "$others" | grep -ciE 'heldmem|memmeasure|held-mem|bench|soak' || true)
load=$(uptime | sed 's/.*load averages*: //')
{ echo "== $utc $label n=$n"; echo "$load"; echo "$others"; } >> "$HM_DIR/context.log"
out=$(mktemp -d "$HM_DIR/out.XXXXXX") || exit 2
name="${NAME_PREFIX}-run"
# shellcheck disable=SC2016  # the script is for the container shell, not this one
inner='sw() { cat /sys/fs/cgroup/memory.swap.current 2>/dev/null || echo ABSENT; }
echo "CG_SWAP_BEFORE $(sw)"; grep -E "^(MemAvailable|SwapTotal|SwapFree)" /proc/meminfo | tr -s " " | tr "\n" ";"; echo
available=$(grep "^MemAvailable:" /proc/meminfo | tr -s " " | cut -d" " -f2)
if [ "${available:-0}" -lt "$HM_REQUIRED_KIB" ]; then echo "MEMORY_GATE"; exit 2; fi
/b/engine.test -test.run "^TestMeasureHeldInstanceMemory$" -test.count=1 -test.v -test.timeout 10m; echo "TEST_EXIT $?"
echo "CG_SWAP_AFTER $(sw)"; grep -E "^(MemAvailable|SwapTotal|SwapFree)" /proc/meminfo | tr -s " " | tr "\n" ";"; echo'
docker run -d --cidfile "$out/container.id" --name "$name" --platform "$HM_PLATFORM" -v "$HM_DIR/bin":/b:ro -v "$HM_DIR/wasm":/w:ro -v "$out":/o \
  -e HM_REQUIRED_KIB="$(((n * per + 300) * 1024))" -e HELDMEM_LANG=csharp -e HELDMEM_MODE="$mode" -e HELDMEM_N="$n" -e HELDMEM_CHURN_BIG="$churn_big" -e HELDMEM_CHURN_SMALL="$churn_small" \
  -e HELDMEM_MB="$mb" -e HELDMEM_PROBE="$probe" -e HELDMEM_CS_WASM="/w/$label.wasm" -e HELDMEM_LABEL="$label" -e HELDMEM_OUT=/o/row.jsonl \
  "$GO_IMAGE" bash -c "$inner" >/dev/null || exit 2
hm_watch_start "$name" 720
container_exit=$(docker wait "$name")
docker logs "$name" > "$out/log.txt" 2>&1
hm_floor_check || { python3 - "$raw" "$label" "$n" "$utc" "$HM_DIR/disk-stop" <<'PY'
import json,sys
raw,label,n,utc,stop=sys.argv[1:]
open(raw,'a').write(json.dumps({"variant":label,"n":int(n),"utc":utc,"failed":"disk_floor","reading":open(stop).read().strip()})+"\n")
PY
  exit 2; }
if [ "$container_exit" = 2 ]; then
  echo "UNMEASURED: insufficient available Docker VM memory for N=$n" >&2
  exit 2
fi
python3 - "$raw" "$out" "$label" "$n" "$utc" "$knobs" "$vm_mem" "$load" "$other_n" "$other_mm" <<'PY'
import json,sys,re,os
raw,out,label,n,utc,knobs,vm,load,other_n,other_mm=sys.argv[1:]
log=open(out+"/log.txt",errors="replace").read()
cmd=f"run.sh {label} {n} {knobs}".strip()
ctx={"variant":label,"utc":utc,"cmd":cmd,"docker_vm_mem":int(vm),"load_avg":load,"other_containers":int(other_n),"other_memmeasure_like":int(other_mm)}
def g(tag):
    m=re.search(tag+r" (\S+)",log); return m.group(1) if m else "UNMEASURED: absent"
ctx["cgroup_swap_before"]=g("CG_SWAP_BEFORE"); ctx["cgroup_swap_after"]=g("CG_SWAP_AFTER")
mem=re.findall(r"MemAvailable:\s*(\d+) kB;SwapTotal:\s*(\d+) kB;SwapFree:\s*(\d+) kB",log)
if mem: ctx["vm_mem_available_kib_before"]=int(mem[0][0]); ctx["vm_swap_used_kib_before"]=int(mem[0][1])-int(mem[0][2]); ctx["vm_swap_used_kib_after"]=int(mem[-1][1])-int(mem[-1][2])
m=re.search(r"TEST_EXIT (\d+)",log); rc=int(m.group(1)) if m else -1
row=None
p=out+"/row.jsonl"
if os.path.exists(p) and os.path.getsize(p): row=json.loads(open(p).read().strip().splitlines()[-1])
if rc!=0 or row is None:
    info={}
    for mm in re.finditer(r"HELDMEM_GUEST_INFO (info\d?) (\{.*\})",log):
        info["guest_"+mm.group(1)]=mm.group(2)
    r={**ctx,"n":int(n),"failed":True,"exit":rc,"tail":"\n".join(log.strip().splitlines()[-20:]),**info}
    open(raw,"a").write(json.dumps(r)+"\n"); print("FAILED row appended:",cmd,"exit",rc); sys.exit(1)
r={**row,**ctx}
swap=[r["held"].get("Swap",0),r["held"].get("SwapPss",0),r["base"].get("Swap",0),r["base"].get("SwapPss",0)]
cg=[ctx["cgroup_swap_before"],ctx["cgroup_swap_after"]]
if any(swap) or any(c.isdigit() and int(c)>0 for c in cg): r["discarded"]="swap"
open(raw,"a").write(json.dumps(r)+"\n")
h,b=r["held"],r["base"]
print(f"ROW {cmd}: n={r['n']} held_check={r['held_check']} PssPerInst={(h['Pss']-b['Pss'])/r['n']/1024:.2f} MiB RssPerInst={(h['Rss']-b['Rss'])/r['n']/1024:.2f} MiB"+(" DISCARDED(swap)" if "discarded" in r else ""))
PY
rc=$?
exit $rc
