# Held-instance memory vs the C# guest's GC settings (cleat#4440): measurement aids

Measurement only: nothing here is compiled into the repository, shipped, or run by CI. The [measurement record](../../docs/benchmarks/csharp-gc-options.md) links the raw runs for both campaigns.

## What is here, and where it came from

The instrument is carried from the public measurement branch `feature/resident-memory-percent-design` (not merged; `git fetch origin
feature/resident-memory-percent-design`). Each file, and what was changed:

| file | from (on that branch) | changed |
|---|---|---|
| `guest/Program.cs` | `testdata/heldmem/cs-churn/Program.cs` | added: `churn_ms` (a Stopwatch around the stage-0 churn loop only), `gen1_collections`, `gen2_collections`, `loh_size` (LOH size after the last GC the churn caused, not a peak), `loh_after`, and the `"probe":"1"` input (LOH-placement check, then the whole `GC.GetConfigurationVariables()` dictionary). Removed: the two `AppContext.GetData("...HeapHardLimit")` prints (they read the runtimeconfig route; this guest sets no runtimeconfig option, so they printed `null` on every build, and whether that route reaches this GC for this key is not established here). The allocation pattern of a measurement row is unchanged. |
| `guest/heldmem_gc.csproj` | `testdata/heldmem/cs/defer_order.csproj` | the `RuntimeHostConfigurationOption` item is replaced by `IlcArg --runtimeopt:` items driven by `HmSegment`, `HmConserve`, `HmGen0Max`, `HmLoh`, `HmHardLimit`; the host pack follows the build platform (arm64 here). Independent fixture mode defaults to `GCSegmentSize=0x800000`. With `HmSdkProps`, the project uses the SDK GC arguments and WIT and retains the measurement guest’s exports. |
| `guest/nuget.config` | `packages/cleat-csharp/nuget.config` | none |
| `held_mem_measure_test.go.txt` | `engine/held_mem_measure_test.go` | C# case only; `compiles_core` removed; `variant`/`probe` fields; `Swap`/`SwapPss` read; `info`..`info4` logged as `HELDMEM_GUEST_INFO` when they arrive. The two 700 ms sleeps are kept (they measured the known positives). |
| `hm_fit.py` | `testdata/heldmem/analysis/hm_fit.py` | grouped by variant; excludes and counts failed/discarded/probe rows; 1-point and 2-point groups never reach the fit; `--self-test`. |
| `engine/backend_wasmtime.go`, `engine/component_cgo.go` patches | the same branch | **not carried, not needed**: the harness compiles against unpatched develop. The carried test depends on `compilesOf`, which develop defines in `engine/a_component_is_compiled_once_test.go`; if a later engine renames it, `run.sh --build-binary` fails to compile. The patch's other use (`compiles_core`) was removed, and `run.sh` sets neither `HELDMEM_COW` nor `HELDMEM_GUEST_ENV`. |
| `lib.sh`, `build-guest.sh`, `run.sh`, `batch.sh` | new (the branch's `hm_batch*.sh` call a script that is not in the tree) | the disk gate, the one-container rule, the disk watch, the build and run drivers |

The harness is a `.go.txt` so that no tree-scanning guard sees it as a test; `run.sh --build-binary` copies it to
`engine/zz_heldmem_gc_measure_test.go` in a scratch `git worktree` pinned by `HM_ENGINE_SHA` (the branch's merge base with `origin/develop` by default)
and removes the worktree after building `engine.test`.

## Re-running

Run from the repository root with Bash, Docker and Python 3. Use one session directory and raw output file per platform. Set `CLEW_SESSION` to a unique Docker-safe identifier for this run if the session has not already set it. On Linux set `HM_DF_PATH` to the filesystem hosting Docker data. Use a native Linux x86-64 Docker daemon with `HM_PLATFORM=linux/amd64` for an x86-64 fit. The driver selects the matching build platform and WASI SDK. Keep emulated runs in their own file and exclude them from sizing.

```bash
export CLEW_SESSION
export HM_PLATFORM=linux/arm64
export HM_DIR=$(mktemp -d "${TMPDIR:-/tmp}/heldmem.XXXXXX")
export HM_RAW="$HM_DIR/arm64.jsonl"
export HM_ENGINE_SHA=dcc8f82c15d121cf7ab5c81da0d40ed469cc1055
probe=testdata/heldmem-gc

"$probe/run.sh" --build-binary
HM_SDK_REF="$HM_ENGINE_SHA" "$probe/build-guest.sh" shipped
HM_USE_SDK=1 "$probe/build-guest.sh" conserve9
"$probe/build-guest.sh" default -p:HmSegment=default
HM_USE_SDK=1 "$probe/build-guest.sh" override0 -p:CleatGcConserveMemoryHex=0

for label in shipped conserve9 override0; do "$probe/batch.sh" probe "$label"; done
for label in shipped conserve9; do
    "$probe/run.sh" "$label" 1 churn_big=256 mb=16 mode=block
done
for first in shipped conserve9 shipped conserve9 shipped; do
    if [ "$first" = shipped ]; then second=conserve9; else second=shipped; fi
    for label in "$first" "$second"; do "$probe/run.sh" "$label" 1 churn_small=16; done
done
for churn in 256 0; do
    for first in shipped conserve9; do
        if [ "$first" = shipped ]; then second=conserve9; else second=shipped; fi
        for n in 4 8 16 32; do
            for label in "$first" "$second"; do
                "$probe/run.sh" "$label" "$n" "churn_big=$churn"
            done
        done
    done
done
"$probe/batch.sh" fit default 256
for n in 4 16; do
    for label in shipped conserve9; do
        "$probe/run.sh" "$label" "$n" churn_big=256 mb=16
    done
done
HM_USE_SDK=1 "$probe/build-guest.sh" ordinary -p:HmCompactionScreen=true
HM_USE_SDK=1 "$probe/build-guest.sh" compact -p:HmCompactionScreen=true -p:HmCompact=true
for n in 4 16; do
    for label in ordinary compact; do
        "$probe/run.sh" "$label" "$n" churn_big=256 mb=16
    done
done
for n in 4 16; do
    for label in ordinary compact; do
        "$probe/run.sh" "$label" "$n" churn_big=256
    done
done
python3 "$probe/hm_fit.py" "$HM_RAW"
python3 "$probe/hm_fit.py" --self-test
```

The source instrument uses two 700 ms sampling waits per row. Each row checks the held count and uses a fresh Linux process. The driver tags rows with observed process or cgroup swap. `batch.sh` repeats those once. For an interleaved run, repeat a discarded row once with the same arguments. Check that each sizing cell has two valid rows per N and that each row has post-collection guest diagnostics.

The build and probe drivers remove their containers and temporary directories on exit. After saving the raw data and build metadata, remove the four session volumes.

```bash
prefix="cleat-heldmem-4440-${CLEW_SESSION}-${HM_PLATFORM##*/}"
docker volume rm "$prefix-nuget" "$prefix-wasisdk" "$prefix-gomod" "$prefix-gocache"
```

The disk gate requires 55 GiB free before starting a container. The watcher stops its own container below 50 GiB. A run requires 70 MiB per instance plus 300 MiB in available Docker VM memory and keeps that estimate within half the VM's total memory. Run only one probe or build per session and platform at a time. The driver reports an existing session container and leaves it for the session owner to inspect.
