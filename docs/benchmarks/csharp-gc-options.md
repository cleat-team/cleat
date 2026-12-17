# C# held-instance memory after large-object churn (cleat#4440)

## SDK default confirmation, December 16, 2026 (December 17 UTC)

The production C# SDK now embeds `GCConserveMemory=0x9` alongside the 8 MiB segment size. The paired Linux arm64 probe measured **57.428 → 32.920 MiB of Pss per instance after stage-0 churn**, a 42.7% reduction. Idle measured 16.705 → 16.698 MiB. The worker charges **34 MiB** (32.920 MiB plus the existing 1 MiB allowance, rounded up). At 20% of a 2 GiB limit that covers 12 whole C# runs, up from six. The eight-run fallback budget is 272 MiB.

[Raw rows](csharp-gc-options/sdk-arm64.jsonl) and [exact reproduction commands](../../testdata/heldmem-gc/README.md). The probe held real C# components, touched every 4 KiB in 256 MiB of 4 MiB chunks, replaced each chunk with the next, dropped the last, and performed the fixture's ordinary full collection before parking. The same base engine and sampling waits served both SDK arms. Each cell has two successful rows at each N. The median columns are total Pss above the process baseline in MiB. The slope uses all eight rows, including both repeats at each N.

| SDK and workload | N=4 (2) | N=8 (2) | N=16 (2) | N=32 (2) | Slope (MiB/instance) | R² | Worst residual (MiB) | Median churn (ms) | Gen2 before collection |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| Original, 256 MiB churn | 231.352 | 461.652 | 921.486 | 1839.516 | 57.428 | 0.9999996 | 0.645 | 23.35 | 60 |
| Conserve 9, 256 MiB churn | 133.529 | 265.955 | 529.432 | 1055.545 | 32.920 | 0.9999989 | 0.527 | 17.80 | 63 |
| Original, idle | 68.740 | 136.170 | 270.605 | 536.656 | 16.705 | 0.9999897 | 0.861 | — | 0 |
| Conserve 9, idle | 68.676 | 136.453 | 270.312 | 536.547 | 16.698 | 0.9999919 | 0.708 | — | 0 |
| Default segments, 256 MiB churn | 261.680 | 522.230 | 1041.807 | 2080.928 | 64.964 | 0.9999998 | 0.451 | 8.75 | 60 |

All 67 saved rows reached their requested count and reported the post-collection heap. Process and cgroup readings showed zero swap. The three N=1 configuration probes are excluded from sizing; block mode, timing, live-set and compaction screens are separate cells. One interrupted driver invocation produced no reading, then the same configuration completed on retry. The original and default-segment controls reproduced the earlier 57.44 (churn), 16.70 (idle) and 64.95 MiB (default segments, churn). The preregistered gates were candidate churn ≤36 MiB, idle within 2 MiB of the original, R² ≥0.99, residual ≤2 MiB and five alternating timing pairs with candidate median ≤1.20× the original.

### Runtime and workload controls

- Original, candidate and explicit `CleatGcConserveMemoryHex=0` emitted the same `GCSegmentSize=0x800000` flag. The original omitted the conservation flag, the candidate emitted `0x9`, and the override emitted `0`. The guest reported effective `GCConserveMem` values of 0, 9 and 0 respectively. The independent default-segment control omitted both flags.
- The N=1 block controls finished normally after 256 MiB of churn plus 16 MiB touched live data. The original and candidate held-mode live-set screen at N=4 and 16 read 57.843 and 57.626 MiB per instance for the original, and 45.538 and 45.233 MiB for the candidate. Live data can put the candidate above the charge.
- Five alternating N=1 pairs churned 16 MiB as 16 KiB objects. Original loop times in milliseconds were 0.334, 0.328, 0.329, 0.784 and 0.354 (median 0.334). Candidate times were 0.334, 0.347, 0.345, 0.351 and 1.159 (median 0.347, 1.039×). Every row reported 102 gen0 and zero gen2 collections. The loop drops objects immediately. Long-lived small-object latency is UNMEASURED. The 64 and 128 MiB live-set cases from the original segment-size work were also unmeasured under conserve 9.
- The explicit LOH compaction screen on conserve 9 compared `GC.Collect()` with `CompactOnce` followed by forced, blocking, compacting full collection. With 16 MiB live, per-instance Pss at N=4 and 16 was 45.535 and 45.239 MiB with ordinary collection, and 45.496 and 45.252 MiB with compaction. Both reported 20.5 MiB GC-committed after collection and verified each live page on the warm-up's normal resident wake. Collection times (ordinary → compact) were 0.020 → 0.038 ms at N=4 and 0.058 → 0.067 ms at N=16. With no live data, Pss was 33.35 → 33.37 and 33.13 → 33.12 MiB at N=4 and 16, with 4.25 MiB committed in both arms. The matched screens showed no repeatable benefit, so the campaign did not proceed to compaction fits.
- Hard limit, gen0 budget and LOH threshold evidence is in the earlier campaign below. The hard limit read back zero on wasm32. The gen0 cap and 1 MiB LOH threshold left churn close to 57.4 MiB, and the 5 MiB LOH threshold trapped.

### Build provenance

- Docker reported Linux aarch64 on the arm64 Mac host, VM kernel `7.2.12-orbstack-00394-gbecdd6130068` and 12,599,537,664 bytes of memory. At least 8.6 GiB was available before each run. One engine binary used develop commit `dcc8f82c15d121cf7ab5c81da0d40ed469cc1055`, Wasmtime 48.0.10, Go 1.27.4, image `golang:1.27.4-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34`, and binary SHA-256 `9d7b521c0885156a735d26e18695afbeabf6fdb5477bd29852fbf24ea64fe07e`.
- Both SDK builds used .NET 10.0.404 in the [pinned SDK image](../../packages/cleat-csharp/toolchain.env) at `sha256:fe0fd4e93bd2fbb47c883b7a6369e5c8d3db8bf01cdc5981f6ee35fbdf3ff4fb`, WASI SDK 29.0, Componentize.DotNet 0.8.0-preview00011 and LLVM ILCompiler 10.0.0-rc.1.26306.1. The original SDK props came from the same develop commit. The candidate props had the new conservation flag and default (git blob `f5bd478c33fc33a864b034916ca1d4bd1e1c5338`; the final change also documents the setting).

| Component | SHA-256 |
|---|---|
| Original SDK | `5037981cce605d3063360262ccf2236ed0d6c772c052b1a69dbc7075296a082f` |
| Conserve 9 SDK | `d5f4e630e0ed1711cc4bdb9a718423c1903e8d16e59e5d246c2e1a729b7af180` |
| Explicit override 0 | `8e1561aacca6601a4130fdc2b6bfff49fba809419b618d52f0f80b59c70fdb09` |
| Default segments | `29a3cbd07dfb678e9480a034380683c7255f0c0bae4320e59c08a02e35d3675e` |
| Ordinary collection screen | `68000168d78099df0bf6b22a77751193a7b9a91b9351255242e230002737a7de` |
| Explicit compaction screen | `538df53a03492a13625c59972b8cc24c29d289427ae41a48d5159e20d4429345` |

### Not done

- **Host page discard is UNMEASURED.** The parked component callback gets a store context, and the GC reports an aggregate committed-byte count. A discard prototype needs exact page-aligned free ranges, backing mapping and pointer-lifetime guarantees, and a paired Pss test checking live data, reallocation and wake.
- **Pre-initialized snapshots are UNMEASURED.** The TypeScript build shows deterministic Wizer pre-initialization for Javy. The C# toolchain would need a deterministic runtime-only initialization entry point in the appropriate core module, with the component bindings preserved, followed by paired idle and churn fits and wake checks.
- **Native x86-64 is UNMEASURED.** The available local Docker daemon is arm64. The project has x64 CI runners, but their existing jobs do not run this Pss campaign. A native Linux x86-64 session can run the same driver with its own output file.
- Python and Go charges retain their existing measurements. Upstream runtime changes are outside this issue's implementation.

## Original GC knob campaign

The [December 16 SDK confirmation](#sdk-default-confirmation-december-16-2026-december-17-utc) above records the SDK and charge changes that followed this campaign.

Measured 2026-12-02, arm64 Linux containers on an arm64 host only. **x86-64 is UNMEASURED.** This is a measurement: it changes no behaviour, and
it does not change `packages/cleat-csharp/build/Cleat.Sdk.props`, the engine, or any SDK source. Raw run lines:
`docs/benchmarks/csharp-gc-options/raw.jsonl` (one JSON line per run, failed and probe rows included and tagged). Aids and how to re-run:
`testdata/heldmem-gc/README.md`. Every claim below is labelled **READ** (a place), **MEASURED** (date, command, printed line) or **UNMEASURED**.

Labels used for commands: `build` is `bash testdata/heldmem-gc/build-guest.sh <label> [-p:...]`, `run` is `bash testdata/heldmem-gc/run.sh <label> <N> [knobs]`,
`fit` is `bash testdata/heldmem-gc/batch.sh fit <label> <churn_big> [mb]` (N = 4, 8, 16, 32, two repetitions each, one container per run),
`screen` is `batch.sh screen <label> 256` (one reading at N=4 and one at N=16). The table fits come from
`python3 testdata/heldmem-gc/hm_fit.py docs/benchmarks/csharp-gc-options/raw.jsonl`.

## 1. The known positives, first

**All reproduced.** MEASURED 2026-12-02, `fit shipped 256`, `fit shipped 0`, `fit default 256`, `fit default 0`. Per-instance Pss is the slope of
(Pss held minus Pss before holding) against N; the branch figures are from `testdata/heldmem/raw/churn/README.md` on
`feature/resident-memory-percent-design`.

| baseline | after the 256 MiB churn, this session | the branch | no churn, this session | the branch |
|---|---|---|---|---|
| shipped (8 MiB segments) | **57.44** MiB Pss, 57.79 RSS at N=16 | 57.44 / 57.72 | **16.70** | 16.85 |
| default segments | **64.95** MiB Pss, 65.32 RSS at N=16 | 64.97 / 65.26 | **48.77** | 48.9 |

All four are within 2 MiB of the branch's (largest difference 0.15 MiB). Falsifications: (1) the default-segment build reads far above the shipped one
(64.95 against 57.44 after the churn, 48.77 against 16.70 without); (2) the churn raises the shipped build from 16.70 to 57.44. Every difference
below uses this session's shipped row, 57.44, not the issue's.

## 2. Method

- **The instrument** is carried from the branch (READ; see the table in `testdata/heldmem-gc/README.md`): the guest is held through the real residency path
  in one process, N instances, the Pss read from `/proc/self/smaps_rollup`, the held count checked equal to N. One container, one process per run. A run is
  discarded if `Swap`/`SwapPss` (the process) or the container's `memory.swap.current` is non-zero: **0 of 170 rows were** (2 of the 170 are failure rows, section 5.3) (MEASURED, `raw.jsonl`).
- **Swap, the VM-level reading.** Every row records `vm_swap_used_kib_before` and `vm_swap_used_kib_after` from the container's `/proc/meminfo` (SwapTotal minus SwapFree, the Docker VM's, not the container's): **34724 KiB on all 170 rows, identical before and after every run** (MEASURED, `raw.jsonl`). It was not a discard criterion because the VM's swap is not the container's: the cgroup's `memory.swap.current` (`cgroup_swap_before`/`_after`) reads 0 on every row and so does the process's `Swap`/`SwapPss`. Read literally, "the container's memory shows swap" would discard every row; the constant before/after value is the reason for reading it as pre-existing VM swap that no run touched.
- **The churn** is the stage-0 pattern: 256 MiB in 4 MiB chunks, one byte per 4 KiB page, each kept in a static until replaced, then dropped
  (`churn_big=256`). Every measurement row uses it; no measurement row is a re-run of the branch's other patterns (1 MiB or 16 KiB blocks), which that README says show no
  growth and were not the old basis. The only `churn_small=16` rows are the gen0 behavioural control rows (`shipped`, `gen0_256k`, `gen0_1m`, section 5.2).
- **"Completed"** in hold mode: a held guest is cancelled and never returns `{"kept":...}`; a churn that fails or traps errors before the park, so the run
  would be a failure row. Completed therefore means held after the churn with its post-churn report present (`completed k of k` in the fit output).
  One `mode=block` row at N=1 per reported conserve value did return normally after release.
- **The routes.** Each setting is passed as `<IlcArg Include="--runtimeopt:<key>=<hex>">`, the route `Cleat.Sdk.props` uses for `GCSegmentSize`
  (READ, `Cleat.Sdk.props` comment: a `RuntimeHostConfigurationOption` does not reach this GC). The guest project sets `GCSegmentSize=0x800000` itself (the props' one
  flag); the default-segment baseline omits it. `build` prints the `--runtimeopt` lines of each build's `.ilc.rsp` (MEASURED 2026-12-02: shipped printed exactly `--runtimeopt:GCSegmentSize=0x800000`; `cons9` printed that and `--runtimeopt:GCConserveMemory=0x9`; the default-segment build printed none).
- **Values are hex, and hex is how the GC parses them.** READ, `RhConfig.cpp:126-135` at the pinned commit: an embedded value is `strtoull(value, NULL, 16)` because
  `GCToEEInterface::GetIntConfigValue` calls `ReadConfigValue(privateKey, &v)` with the default `decimal=false` (`gcenv.ee.cpp:771`; `RhConfig.h` default). MEASURED: each
  variant's dump shows the parsed value (`0x9` read as 9, `0x40000` as 262144, `0x500000` as 5242880, section 4).
- **Spelling is exact.** READ, `RhConfig.cpp:181-187`: `GetEmbeddedVariable(..., caseSensitive=true, ...)` compares with `strcmp`. The table's key is `GCGen0MaxBudget`
  (`gcconfig.h:101`); the issue's `GCgen0MaxBudget` would silently match nothing and read as "no effect". It was not used.
- **The GC source** was read at the commit the pinned package was built from: `<repository ... commit="8449ba666dd991e495d8363d9852f18eb86a1aa1">` in
  `microsoft.dotnet.ilcompiler.llvm/10.0.0-rc.1.26306.1`'s nuspec (READ from this task's NuGet volume), file paths under `src/coreclr/` of `dotnet/runtimelab`
  at that commit. The line numbers below are that commit's.
- **The engine** in the test binary is develop at `7c2904e2bfd864e9bd04f6710c3a548d5af80c46` (the branch's merge-base with `origin/develop`).
- **Images** (MEASURED, `docker image inspect --format '{{index .RepoDigests 0}}'`): `mcr.microsoft.com/dotnet/sdk@sha256:fe0fd4e93bd2fbb47c883b7a6369e5c8d3db8bf01cdc5981f6ee35fbdf3ff4fb`
  (the builds) and `golang@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34` (`golang:1.27.4-bookworm`, the test binary and every run). Neither was removed: they are shared images.
- **The Docker VM**: 11.7 GiB, 10 CPUs (MEASURED, `docker info`). N=32 fits (32 x 60 MiB + 300 MiB is under half). Each row records the load average and the number of other running
  containers; **other containers while a row ran: 0 for every row**, and the 1-minute load average was 1.5 to 8.1 on 10 CPUs, never above the CPU count (MEASURED, `raw.jsonl` fields `other_containers`, `load_avg`). The per-row "loaded" tag planned for this measurement was not implemented; no row exceeded the CPU count (the maximum 1-minute load was 8.06 on 10 CPUs).

## 3. What this GC can do on WASI, said before any result

READ, `gc/wasm/gcenv.wasm.cpp` at the pinned commit: `VirtualReserve` is `posix_memalign` followed by `memset(..., 0, size)` (lines 21-36), so every reserved byte is written;
`VirtualRelease` is `free()` (58-64), which never shrinks linear memory; `VirtualDecommit` is `memset(address, 0, size)` (101-105), which writes the pages. **Nothing the GC does after the
churn can lower a held instance's resident memory; only how far the heap grew during the churn can.** A setting can help only by making the churn's peak smaller.

## 4. The four settings: what each is, and the control that it reached the GC

| setting | C++ name / key (READ, `gcconfig.h`) | what the GC does with it (READ) |
|---|---|---|
| `GCConserveMemory` | `GCConserveMem`, key `GCConserveMemory`, INT, default 0 (139) | clamped to 0-9 (`gc.cpp:14355-14376`; not written back). Used for the gen2 LOH-compaction decision (21165-21192; `compact_loh` asserts on it at 31764) and, in `desired_new_allocation`, to cap the growth factor of gen2 and the LOH at `((10/setting)-1)*0.5+1` (44296-44306) and to switch off the fragmentation-driven reduction (44332). The `conserve = 5` that dynamic adaptation sets (14364) is under `DYNAMIC_HEAP_COUNT`, which needs `USE_REGIONS && MULTIPLE_HEAPS` (`gcpriv.h:150-156`), so it is off on this target. |
| gen0 budget | `GCGen0MaxBudget`, key `GCGen0MaxBudget` (101): the **largest** gen0 budget. `GCgen0size` (`Gen0Size`, 87) is the smallest budget and has no public key; not used | the effective value is written back by `SetGCGen0MaxBudget` (`gc.cpp:44146`) |
| LOH threshold | `LOHThreshold`, key `GCLOHThreshold` (82), default 85000 | floored at 85000 (`gc.cpp:49370-49371`); the write-back (49442) is under `USE_REGIONS`, which wasm32 lacks (`gcpriv.h:147`: `HOST_64BIT`), so the dump shows the parsed value |
| hard limit | `GCHeapHardLimit`, key `GCHeapHardLimit` (104) | read only inside `#ifdef HOST_64BIT` in `compute_hard_limit()` (`gc.cpp:53682-53686`); the write-back at 49462 writes `heap_hard_limit`, which stays 0 on a 32-bit host |

`GC.GetConfigurationVariables()` reports each key by its C++ name with the parsed value (READ, `gcconfig.cpp:47-50, 88-90`; `GC.NativeAot.cs` `ConfigCallback` drops entries with no public key). The probe row of each build
(`batch.sh probe <label>`: N=1, no churn, `probe=1`) prints the whole dictionary (`cfg_count` 32 on every build) and the LOH placement of a 4 MiB array (`loh_probe_gen`).

MEASURED 2026-12-02, `raw.jsonl` probe rows (the shipped build is the negative control; each variant row is the positive):

| build | `GCConserveMem` | `GCGen0MaxBudget` | `LOHThreshold` | `GCHeapHardLimit` | `loh_probe_gen` | control verdict |
|---|---|---|---|---|---|---|
| shipped | 0 | 6291456 | 85000 | 0 | 2 | |
| default segments | 0 | **8388608** | 85000 | 0 | 2 | (bonus check, MEASURED `raw.jsonl` probe row of the default build: the effective gen0 maximum budget follows the segment size, 8 MiB at default segments against 6 MiB at the shipped 8 MiB segments; it is the only one of the 30 dumped keys that differs from the shipped build's. `ConcurrentGC` reads False in both, so the derived 6 MiB against 8 MiB for concurrent GC off held) |
| `cons9` (`0x9`) | **9** | 6291456 | 85000 | 0 | 2 | reached the GC |
| `cons5` (`0x5`) | **5** | 6291456 | 85000 | 0 | 2 | reached the GC |
| `gen0_256k` (`0x40000`) | 0 | **262144** | 85000 | 0 | 2 | reached the GC (dump only; the behavioural control did not differ, 5.2) |
| `gen0_1m` (`0x100000`) | 0 | **1048576** | 85000 | 0 | 2 | reached the GC (dump only; 5.2) |
| `loh5m` (`0x500000`) | 0 | 6291456 | **5242880** | 0 | **0** | reached the GC; the effective check agrees (a 4 MiB array is no longer in the LOH) |
| `loh1m` (`0x100000`) | 0 | 6291456 | **1048576** | 0 | 2 | reached the GC (the parsed value); a 4 MiB array stays in the LOH, as predicted |
| `hl16m` (`0x1000000`) | 0 | 6291456 | 85000 | **0** | 2 | **not shown to reach the GC** (below) |
| `hl64m` (`0x4000000`) | 0 | 6291456 | 85000 | **0** | 2 | **not shown to reach the GC** (below) |

(The `cfg` values for the other 28 keys are identical across builds; they are in the probe rows' `guest_info4`.)

**Hard limit.** The dump reads 0 on both hard-limit builds, which is the value READ above predicts for a 32-bit host: the setting is not read on this target. That is
**"no effect shown: not read by this GC on a 32-bit host (READ `gc.cpp:53682-53686`; MEASURED dump `GCHeapHardLimit` = 0 on `hl16m` and `hl64m`)"**, not "no effect". The flag was
embedded: the value string is in each built wasm (MEASURED, `LC_ALL=C strings -a hl16m.wasm | grep -cx 0x1000000` printed 1; `hl64m` `0x4000000` 1; shipped `0x1000000` 0), and the `.ilc.rsp` carries it. A third
reading, that the key was parsed and ignored for another reason, is not separable from this one by the dump; both give "not shown to reach the GC".

## 5. One table per setting

Per-instance Pss is the fit slope (or, for a screen, the two-point slope between N=4 and N=16, labelled). `RSS16` is the mean RSS delta per instance at N=16. Every row below completed
(held after the churn) unless it says otherwise. Churn time is the mean of the guest's `churn_ms` (a Stopwatch around the 4 MiB churn loop only; a near-zero figure on a row without that churn means no churn ran there).
`gen2` is `GC.CollectionCount(2)` at the park call, a count that stayed at the same value (60 or 63) at N=4, 8, 16 and 32, consistent with a per-guest GC; compared only at the same N of the same variant.

### 5.1 `GCConserveMemory` (the only setting that moved the number)

| value | build | run | per-instance Pss | RSS16 | R2 | max resid | N x reps | completed | churn ms | control |
|---|---|---|---|---|---|---|---|---|---|---|
| shipped (0) | `build shipped` | `fit shipped 256` | **57.44** | 57.79 | 1.0000 | 0.61 | 4,8,16,32 x 2 (+1 extra at N=4) | 9 of 9 | 41 | dump 0; gen2 60 at N=4 and N=16 |
| `0x9` | `build cons9 -p:HmConserve=0x9` | `fit cons9 256` | **32.94** | 33.32 | 1.0000 | 1.03 | 4,8,16,32 x 2 (+1 extra at N=4, N=16) | 10 of 10 | 34 | dump 9; gen2 **63** at N=4 and N=16 (shipped 60) |
| `0x5` | `build cons5 -p:HmConserve=0x5` | `fit cons5 256` | **32.93** | 33.31 | 1.0000 | 0.82 | same | 10 of 10 | 38 | dump 5; gen2 **63** (shipped 60) |

Screen rows (MEASURED, `screen`): `cons9` 33.19 at N=4 and 33.08 at N=16; `cons5` 33.38 and 33.10; shipped: the only screen row is 57.72 at N=4 (no shipped N=16 screen was run); the means of its fit rows are 57.78 at N=4 (57.72, 57.80, 57.82) and 57.57 at N=16 (57.56, 57.58) (DERIVED, mean of per-instance deltas, not screen rows).
`loh_size` after the churn is 4194352 for shipped, `cons9` and `cons5` alike. **Conserve 9 and 5 are indistinguishable** (32.94 against 32.93); other values (1-4, 6-8) are UNMEASURED: the
cap of ten builds set for this measurement was reached.

- **Difference from this session's shipped row:** 57.44 minus 32.94 = **24.50 MiB per instance lower** (RSS16: 57.79 minus 33.32 = 24.47). Against the charge of 59 MiB: **26.06 MiB under** (59 minus 32.94). Against 16.70 (idle): 16.24 MiB above.
- **Cost, completion and time:** the 256 MiB churn completed on every row (10 of 10 each; and the N=1 `mode=block` rows returned normally after release: `cons9` 34.34, `cons5` 34.52 MiB, one instance, shared part included). Churn time 34 ms and 38 ms
  against 41 ms for shipped: not slower (MEASURED; a single guest's loop, no repeated timing, so differences of a few ms are not claimed).
- **What the gen2 count says.** Conserve reached the GC and changed its behaviour (three more gen2 collections in the same 64-chunk churn, 63 against 60, as the growth cap predicted by the READ), and the
  per-instance Pss moved by 24.5 MiB. **Why a few more gen2 collections cut 24 MiB is not established here**: the post-churn heap sizes the guest prints are equal (`loh_size`), the peak is not observable from the guest,
  and which of conserve's two uses (LOH compaction or the growth cap) does it is UNMEASURED. It would take a per-collection trace of the LOH, which this instrument does not take.

### 5.2 gen0 budget (`GCGen0MaxBudget`)

| value | build | run | per-instance Pss | RSS16 | R2 | max resid | N x reps | completed | churn ms | control |
|---|---|---|---|---|---|---|---|---|---|---|
| shipped (default 6 MiB) | | | 57.44 | 57.79 | | | | | 41 | dump 6291456 |
| `0x40000` (256 KiB) | `build gen0_256k -p:HmGen0Max=0x40000` | `fit gen0_256k 256` | **57.41** | 57.79 | 1.0000 | 0.78 | 4,8,16,32 x 2 (+1 extra at N=4, N=16) | 10 of 10 | 40 | dump 262144; `gen0_collections` 102 under `churn_small=16` at N=1, same as shipped |
| `0x100000` (1 MiB) | `build gen0_1m -p:HmGen0Max=0x100000` | `screen gen0_1m 256` | 57.50 (2-point screen) | 57.80 (the single N=16 reading) | no R2 | | N=4 and N=16, 1 each | 2 of 2 | 38 | dump 1048576 |

Change from shipped: **-0.03 MiB** (256 KiB) and +0.06 (1 MiB, screen): no effect on the number. The setting reached the GC (the dump), so this is "no effect" on this metric, not "not shown to reach". The stage-0 churn
allocates only objects above the large-object threshold, so the gen0 budget has nothing to act on there; the behavioural control (`run <label> 1 churn_small=16`, 16 MiB of ordinary garbage in 16 KiB blocks, N=1) **did not differ**: `gen0_collections` printed **102** for the shipped build, `gen0_256k` and `gen0_1m` alike (MEASURED, `raw.jsonl`). So the dump shows the setting reached the GC (and its effective, written-back value), and no printed behaviour differs: the effective budget on this target is not governed by the maximum at these values (about 160 KiB of allocation per collection in all three, which is below even 256 KiB). **The gen0 setting's behaviour under a real small-object workload is UNMEASURED.**
(The combined interaction with a LOH threshold above the chunk size could not be run: that build traps, section 5.3.)

### 5.3 `GCLOHThreshold`

| value | build | run | per-instance Pss | RSS16 | R2 | max resid | N x reps | completed | churn ms | control |
|---|---|---|---|---|---|---|---|---|---|---|
| shipped (85000) | | | 57.44 | 57.79 | | | | | 41 | dump 85000; `loh_probe_gen` 2 |
| `0x500000` (5 MiB) | `build loh5m -p:HmLoh=0x500000` | `screen loh5m 256` | **no number: the churn FAILED** | | | | N=4, N=16 | **0 of 2** | | dump 5242880; `loh_probe_gen` 0 |
| `0x100000` (1 MiB) | `build loh1m -p:HmLoh=0x100000` | `fit loh1m 256` | **57.42** | 57.80 | 1.0000 | 0.85 | 4,8,16,32 x 2 (+1 extra at N=4, N=16) | 10 of 10 | 39 | dump 1048576; `loh_probe_gen` 2 (4 MiB still LOH) |

- **5 MiB:** the guest traps in the churn (`wasm trap: wasm unreachable instruction executed`, exit 1, 0.17-0.19 s into the test, before the guest's first report), at N=4 and N=16. **That is a failure row, not a low-memory row.** The probe row (N=1, no churn) ran and printed
  `loh_probe_gen` 0, so the setting did reach the GC and does what it says; the 4 MiB chunks then go to the small-object heap. DERIVED, not run: a 4 MiB object in a small-object segment of 8 MiB does not fit repeatedly. Why it traps (an allocation refused, rather than another cause) is UNMEASURED. It is a cost of the setting, and a reason not to raise the threshold above the chunk size here.
- **1 MiB** is below the 4 MiB chunk, so the chunks stay in the LOH: **-0.02 MiB**, no effect on the number (it reached the GC, per the dump).

### 5.4 `GCHeapHardLimit`

Preceded by section 4: not read on a 32-bit host (READ `gc.cpp:53682-53686`), dump 0 on both builds.

| value | build | run | per-instance Pss | RSS16 | R2 | max resid | N x reps | completed | churn ms | control |
|---|---|---|---|---|---|---|---|---|---|---|
| `0x1000000` (16 MiB) | `build hl16m -p:HmHardLimit=0x1000000` | `fit hl16m 256` | **57.41** | 57.79 | 1.0000 | 0.69 | 4,8,16,32 x 2 (+1 extra at N=4, N=16) | 10 of 10 | 44 | dump 0: **no effect shown: not read by this GC on a 32-bit host** |
| `0x4000000` (64 MiB) | `build hl64m -p:HmHardLimit=0x4000000` | `screen hl64m 256` | 57.52 (2-point screen) | 57.81 (single N=16 reading) | no R2 | | N=4 and N=16 | 2 of 2 | 31 | dump 0: same |

Change from shipped: -0.03 MiB. The verdict rests on the source reading and the dump reading 0. (An earlier draft offered the completed churn as a second sign; it is dropped: the churn keeps about two 4 MiB chunks live at once, not 256 MiB, so a limit that was read could plausibly let it complete.) The first value was
planned as 16 MiB and the second (planned as 32 MiB, only if the first showed the limit was read) was built as 64 MiB because builds cost seconds; both were built, so none was cut.

## 6. The combined row

**Not built: only one setting helped** (conserve). The best value of each non-moving setting was fitted for completeness (5.2-5.4), and none moved the number.

## 7. The live-set check (`mb=16`: 16 MiB of live 1 MiB arrays held)

MEASURED, `fit <label> 0 16` against `fit <label> 0 0` (no churn), each increment from its own rows:

| build | per-instance, mb=0 | per-instance, mb=16 | increment | the issue's +20.5 |
|---|---|---|---|---|
| shipped | 16.70 | 37.24 | **+20.54** | reproduced |
| `cons9` | 16.70 | 37.20 | **+20.50** | the option neither helps nor hurts the live set |
| `cons5` | 16.69 | 37.19 | +20.50 | same |

With the churn **and** the live set (`fit <label> 256 16`, an added row beyond the task): shipped **57.43** (the live set hides inside the churn's peak), `cons9` **45.04**; conserve is 12.4 MiB lower than the shipped build there,
but 12.1 MiB above its own churn-only figure (32.94), so under conserve the live set and the churn costs do add. All 8 of 8 completed.

## 8. The recommendation, and its margin

**`GCConserveMemory=9` (or 5; they measure the same) is the one setting that lowers a held C# instance's memory after the stage-0 churn, and by a lot: 57.44 to 32.94 MiB per instance, 24.50 MiB lower, with the 256 MiB churn completing and no slower.**
The per-instance cost is **26.06 MiB under the 59 MiB charge** and 16.24 MiB over an idle instance. For the live set alone it changes nothing (+20.5 either way); for the live set with churn it is 45.04, 14 MiB under 59.
**A maintainer decides what "well under 59 MiB" means; these are the numbers and the margin.** The other three settings did nothing measurable: the gen0 budget (0.03 MiB), a below-chunk LOH threshold (0.02 MiB), and the hard limit (not read on this target);
an above-chunk LOH threshold makes the churn trap.

If a maintainer takes it, the follow-up is a **separate task** that adds `<IlcArg Include="--runtimeopt:GCConserveMemory=0x9" />` to `Cleat.Sdk.props` and lowers the engine's C# charge (`defaultResidentInstanceBytes`); neither is done here.

**What this does not establish (all UNMEASURED):**
- x86-64 (direction 5); the same build there, and the charge on x86-64 are not known.
- A real workflow's allocation pattern: the only churn here is the stage-0 probe's, 4 MiB chunks of large objects. What conserve costs a workload that allocates many small, long-lived objects (more gen2 collections, a smaller heap budget, so more GC time) was not measured; the only time figure is the churn loop's wall time.
- The effect on the engine's `--memory-soft-limit` accounting.
- Conserve values other than 5 and 9; combinations with the segment size; why conserve works (section 5.1); whether the margin holds in a real worker (this is one process holding N guests, not the worker).
- Whether a different conserve value helps a larger churn (only 256 MiB total was run).

## 9. Not done

Compacting or decommitting before a run is parked (issue direction 2); pre-initialised snapshots (3); the upstream reports (4); x86-64 (5); any change to `Cleat.Sdk.props`, the GC segment size, the engine's 59 MiB charge or the SDK; Python and Go. The earlier measurements' conclusions are not restated here as this document's.

## 10. Deviations

- The harness is kept as `held_mem_measure_test.go.txt`, never compiled in the tree; `run.sh --build-binary` copies it into a scratch worktree.
- The guest is built with `build-guest.sh`, not `packages/cleat-csharp/build.sh`: that script refuses a project with no `CleatEntryPointsFile` (READ, `build.sh:185`).
- "Completed" in hold mode is evidenced by being held after the churn with its post-churn report present.
- The probe (dump and LOH check) runs only in a separate N=1, churn-0 row per build, so measurement rows keep the branch's allocation pattern.
- The two 700 ms fixed sleeps in the harness are kept for comparability with the known positives; each is a fixed, bounded delay, not an open-ended wait on a condition.
- One extra repetition exists at N=4 in the first fit of each baseline and at N=16 of some variants (a sanity run taken before the batch): fits include them.
- A second hard-limit value was built although the plan for this measurement allowed skipping it; only `gen0_1m` and `hl64m` are screen-only (2-point), and both conserve values have 10-row fits.
- Rows were kept regardless of the machine's load (up to 8.1 on 10 CPUs); none was above the CPU count.
- Each row's context fields record the load average and the count of other containers only, not their names (the repository is public).
- One short-lived, unnamed read-only container (`docker run --rm ... cat nuspec`) read the pinned package's nuspec from the task's NuGet volume; it was removed on exit.

## 11. Containers and volumes

Containers created by this task: `cleat-cleat-4440-csharp-gc-options-measurement-b*` (guest builds), `-x*` (the test binary), `-r*` (every run), each removed with `docker rm -f -v` by the driver on every exit path.
Volumes created: `cleat-cleat-4440-csharp-gc-options-measurement-nuget`, `-wasisdk`, `-gomod`, `-gocache`, removed at the end. The disk floors (55 GiB to start, 50 GiB to stop) were enforced by `lib.sh`; the watch never fired (MEASURED: no `disk-stop` marker, free disk 71.5 GiB at the start and 64.4 GiB at the end of the measurements).
