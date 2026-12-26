#!/usr/bin/env bash
# build-guest.sh <variant-label> [msbuild -p:Name=Value ...]   (cleat#4440)
# Builds testdata/heldmem-gc/guest for $HM_PLATFORM in a named container, into $HM_DIR/wasm/<label>.wasm.
# Exit: 0 built; 1 refused (compile error, not exactly one wasm); 2 UNMEASURED (no docker, disk gate, disk floor, own container present, bad hash).
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd); root=$(cd "$here/../.." && pwd)
# shellcheck source=testdata/heldmem-gc/lib.sh
. "$here/lib.sh"
label=${1:?usage: build-guest.sh <label> [-p:Name=Value ...]}; shift
command -v docker >/dev/null 2>&1 || { echo "UNMEASURED: docker is not on PATH" >&2; exit 2; }
# shellcheck source=/dev/null
. "$root/packages/cleat-csharp/toolchain.env"
hm_disk_gate; hm_no_other_own_container
scratch=$(mktemp -d "$HM_DIR/build.XXXXXX") || exit 2
name="${NAME_PREFIX}-guest"
nuget_vol="${NAME_PREFIX}-nuget"; sdk_vol="${NAME_PREFIX}-wasisdk"
cleanup() {
  hm_watch_stop
  if [ -s "$scratch/container.id" ]; then
    docker rm -f -v "$(cat "$scratch/container.id")" >/dev/null 2>&1
  fi
  rm -rf "$scratch"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
cp -R "$here/guest/." "$scratch/" || exit 2
mkdir -p "$scratch/wit" || exit 2
cp "$root/python-sdk/wit/cleat.wit" "$scratch/wit/cleat.wit" || exit 2
case "$HM_PLATFORM" in
  linux/arm64) url=$CLEAT_CS_WASISDK_URL_ARM64; sha=$CLEAT_CS_WASISDK_SHA256_ARM64 ;;
  linux/amd64) url=$CLEAT_CS_WASISDK_URL_AMD64; sha=$CLEAT_CS_WASISDK_SHA256_AMD64 ;;
esac
if [ -n "${HM_SDK_REF:-}" ] || [ "${HM_USE_SDK:-0}" = 1 ]; then
  props=packages/cleat-csharp/build/Cleat.Sdk.props
  mkdir -p "$scratch/sdk/build" "$scratch/sdk/wit"
  cp "$scratch/wit/cleat.wit" "$scratch/sdk/wit/" || exit 2
  if [ -n "${HM_SDK_REF:-}" ]; then
    git -C "$root" show "$HM_SDK_REF:$props" > "$scratch/sdk/build/Cleat.Sdk.props" || exit 2
    git -C "$root" show "$HM_SDK_REF:python-sdk/wit/cleat.wit" > "$scratch/sdk/wit/cleat.wit" || exit 2
  else
    cp "$root/$props" "$scratch/sdk/build/" || exit 2
  fi
  set -- -p:HmSdkProps=/work/sdk/build/Cleat.Sdk.props "$@"
fi
# shellcheck disable=SC2016  # the script is for the container shell, not this one
inner='set -e
sdk=/root/.wasi-sdk/wasi-sdk-29.0
if [ ! -f "$sdk/.verified" ]; then
  find /root/.wasi-sdk -mindepth 1 -maxdepth 1 -exec rm -rf {} + ; mkdir -p "$sdk"
  curl -fsSL -o /tmp/wasi.tgz "$WASISDK_URL"
  echo "$WASISDK_SHA  /tmp/wasi.tgz" | sha256sum -c - >/dev/null || { echo "UNMEASURED: wasi-sdk sha256 mismatch"; exit 12; }
  tar xzf /tmp/wasi.tgz -C "$sdk" --strip-components=1; touch "$sdk/.verified"
fi
export WASI_SDK_PATH=$sdk
cd /work
dotnet restore --configfile nuget.config >/tmp/restore.log 2>&1 || { tail -30 /tmp/restore.log; exit 12; }
dotnet --version
dotnet build -c Release --no-restore "$@" >/tmp/build.log 2>&1 || { tail -60 /tmp/build.log; exit 11; }
ls /root/.wasi-sdk
rsp=$(find /work/obj -name "*.ilc.rsp" | head -1); echo "RSP $rsp"; grep -- "--runtimeopt" "$rsp" || true
cp /work/bin/Release/net10.0/wasi-wasm/publish/*.wasm /out/ ; ls /out'
mkdir -p "$scratch/out"
start=$(date +%s)
docker run -d --cidfile "$scratch/container.id" --name "$name" --platform "$HM_PLATFORM" \
  -v "$nuget_vol":/root/.nuget -v "$sdk_vol":/root/.wasi-sdk -v "$scratch":/work -v "$scratch/out":/out \
  -e WASISDK_URL="$url" -e WASISDK_SHA="$sha" -e DOTNET_CLI_TELEMETRY_OPTOUT=1 -e DOTNET_NOLOGO=1 \
  "$CLEAT_CS_SDK_IMAGE" bash -c "$inner" bash "$@" >/dev/null || { echo "UNMEASURED: docker run failed" >&2; exit 2; }
docker image inspect --format 'image: {{index .RepoDigests 0}}' "$CLEAT_CS_SDK_IMAGE"
hm_watch_start "$name" 1800
rc=$(docker wait "$name" 2>/dev/null || echo 125)
docker logs "$name" 2>&1 | tail -80
hm_floor_check || exit 2
end=$(date +%s)
case $rc in 0) ;; 11) echo "REFUSED: the project does not build" >&2; exit 1 ;; *) echo "UNMEASURED: container exited $rc" >&2; exit 2 ;; esac
n=$(find "$scratch/out" -name '*.wasm' | wc -l | tr -d ' ')
[ "$n" = 1 ] || { echo "REFUSED: expected exactly one wasm, found $n" >&2; exit 1; }
cp "$scratch/out/"*.wasm "$HM_DIR/wasm/$label.wasm"
cp "$(find "$scratch/obj" -name '*.ilc.rsp' | head -1)" "$HM_DIR/wasm/$label.ilc.rsp" 2>/dev/null || true
echo "BUILT $label bytes=$(wc -c < "$HM_DIR/wasm/$label.wasm" | tr -d ' ') sha256=$(shasum -a 256 "$HM_DIR/wasm/$label.wasm" | cut -d' ' -f1) build_seconds=$((end - start)) args=[$*]"
