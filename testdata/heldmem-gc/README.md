# Held-instance memory vs the C# guest's GC settings (cleat#4440): measurement aids

Measurement only: nothing here is compiled into the repository, shipped, or run by CI. The results and the recommendation are in
`docs/benchmarks/csharp-gc-options.md`; the raw run lines are in `docs/benchmarks/csharp-gc-options/raw.jsonl`.

## What is here, and where it came from

The instrument is carried from the public measurement branch `feature/resident-memory-percent-design` (not merged; `git fetch origin
feature/resident-memory-percent-design`). Each file, and what was changed:

| file | from (on that branch) | changed |
|---|---|---|
| `guest/Program.cs` | `testdata/heldmem/cs-churn/Program.cs` | added: `churn_ms` (a Stopwatch around the stage-0 churn loop only), `gen1_collections`, `gen2_collections`, `loh_size` (LOH size after the last GC the churn caused, not a peak), `loh_after`, and the `"probe":"1"` input (LOH-placement check, then the whole `GC.GetConfigurationVariables()` dictionary). Removed: the two `AppContext.GetData("...HeapHardLimit")` prints (they read the runtimeconfig route; this guest sets no runtimeconfig option, so they printed `null` on every build, and whether that route reaches this GC for this key is not established here). The allocation pattern of a measurement row is unchanged. |
| `guest/heldmem_gc.csproj` | `testdata/heldmem/cs/defer_order.csproj` | the `RuntimeHostConfigurationOption` item is replaced by `IlcArg --runtimeopt:` items driven by `HmSegment`, `HmConserve`, `HmGen0Max`, `HmLoh`, `HmHardLimit`; the host pack follows the build platform (arm64 here). It does not import `Cleat.Sdk.props` (that file adds `GCSegmentSize` unconditionally, so a default-segment build would be impossible); with no `Hm*` property set it carries exactly the props' one flag, `GCSegmentSize=0x800000`. |
| `guest/nuget.config` | `packages/cleat-csharp/nuget.config` | none |
| `held_mem_measure_test.go.txt` | `engine/held_mem_measure_test.go` | C# case only; `compiles_core` removed; `variant`/`probe` fields; `Swap`/`SwapPss` read; `info`..`info4` logged as `HELDMEM_GUEST_INFO` when they arrive. The two 700 ms sleeps are kept (they measured the known positives). |
| `hm_fit.py` | `testdata/heldmem/analysis/hm_fit.py` | grouped by variant; excludes and counts failed/discarded/probe rows; 1-point and 2-point groups never reach the fit; `--self-test`. |
| `engine/backend_wasmtime.go`, `engine/component_cgo.go` patches | the same branch | **not carried, not needed**: the harness compiles against unpatched develop. The carried test depends on `compilesOf`, which develop defines in `engine/a_component_is_compiled_once_test.go`; if a later engine renames it, `run.sh --build-binary` fails to compile. The patch's other use (`compiles_core`) was removed, and `run.sh` sets neither `HELDMEM_COW` nor `HELDMEM_GUEST_ENV`. |
| `lib.sh`, `build-guest.sh`, `run.sh`, `batch.sh` | new (the branch's `hm_batch*.sh` call a script that is not in the tree) | the disk gate, the one-container rule, the disk watch, the build and run drivers |

The harness is a `.go.txt` so that no tree-scanning guard sees it as a test; `run.sh --build-binary` copies it to
`engine/zz_heldmem_gc_measure_test.go` in a scratch `git worktree` pinned to the task branch's merge-base with `origin/develop`
(`7c2904e2bfd864e9bd04f6710c3a548d5af80c46` at the time of the run), builds `engine.test` there, and removes the worktree. The test binary's engine is develop at `7c2904e2bfd864e9bd04f6710c3a548d5af80c46`.

## Re-running

```
bash testdata/heldmem-gc/run.sh --build-binary                        # once
bash testdata/heldmem-gc/build-guest.sh shipped                       # the SDK's shipped build (8 MiB segments, no other option)
bash testdata/heldmem-gc/build-guest.sh default -p:HmSegment=default  # default segments
bash testdata/heldmem-gc/build-guest.sh cons9 -p:HmConserve=0x9       # one GC setting; values are in 0x hex (the GC parses them base 16)
bash testdata/heldmem-gc/batch.sh probe cons9                         # N=1, no churn: the control row (LOH placement, configuration dump)
bash testdata/heldmem-gc/batch.sh screen cons9 256                    # N=4 and N=16, churn 256
bash testdata/heldmem-gc/batch.sh fit cons9 256 0                     # N=4,8,16,32 x 2, churn 256 MiB, mb 0
python3 testdata/heldmem-gc/hm_fit.py docs/benchmarks/csharp-gc-options/raw.jsonl
python3 testdata/heldmem-gc/hm_fit.py --self-test
```

Needs Docker (arm64 Linux containers, native on an arm64 host), the SDK image pinned in `packages/cleat-csharp/toolchain.env`, and
`golang:1.27.4-bookworm`. Builds and runs take seconds each (measured: a guest build 4-5 s once the volumes are warm; a run 3-20 s), so the
an estimate of 8-12 minutes per build made before measuring did not apply and no variant or fit was cut.

## Safety rules the drivers enforce

- Refuses to start a container with less than 55 GiB free on `/System/Volumes/Data` (`hm_disk_gate`, exit 2).
- Refuses while any container named `cleat-cleat-4440-csharp-gc-options-measurement-*` exists (`hm_no_other_own_container`, exit 2). It lists the names and
  removes nothing: a leftover is this task's own and is removed by hand with `docker rm -f -v <name>`.
- While a container runs, a background watch reads the free disk every 20 s; below 50 GiB it writes `$TMPDIR/hmgc/disk-stop` and then removes its own
  container by exact name, and the driver exits 2. The marker is cleared when the watcher starts, and the watcher starts after `docker run -d` has returned.
- Every container is named with that prefix and removed with `docker rm -f -v` on every exit path. Volumes: `...-nuget`, `...-wasisdk`, `...-gomod`, `...-gocache`.
