cleat#4440 C# held-instance memory: cut the 17 MiB idle / 57 MiB churned cost and lower the charge

## Why this task exists

Measured per held instance (Pss fit over N=4..32, real residency path, 2026-11-23, cleat#4386/#4435): a C# instance with 8 MiB GC segments costs 16.8 MiB idle and 57.4 MiB after the stage-0 large-object churn (4 MiB chunks kept until replaced); the 0.6.0 charge is 59 MiB, versus Python 11 MiB and Go 24 MiB. Small-object churn does not grow it; large objects do because wasm linear memory never shrinks and the GC's LOH keeps the high-water mark. Issue cleat#4440 asks to reduce it in 0.8.0.

## For this task (issue cleat#4440)

Measure and reduce the C# held-instance cost against the issue's directions:
1. **GC configuration** through `--runtimeopt` (the only path reaching the NativeAOT-LLVM GC): try `GCHeapHardLimit`, `GCConserveMemory`, the gen0 budget and the large-object threshold; see whether the LOH can be decommitted or compacted.
2. **Compact before parking**: force a full compacting GC when a run is held, and let the host discard the pages above the GC's committed range (e.g. `madvise(MADV_DONTNEED)` on that tail of linear memory) if the GC reports it and wasmtime allows it.
3. **Pre-initialised snapshots** (Wizer-style), so startup zero-fill and runtime initialisation live in the shared CoW image rather than each instance.
4. Upstream (dotnet/runtimelab#3150, dotnet/runtime#113693) is referenced, not a deliverable.
5. Measure x86-64 as well where the probe supports it (current numbers are arm64).

Acceptance from the issue: a C# held instance after the stage-0 churn costs **well under 59 MiB**, measured with the same probe; lower the resident charge in the same PR (and update the help table/doc text that states it). Use the existing probe/harness first (reuse, do not rebuild). Pre-register a sacrifice order across the arms; a direction that cannot be measured or built is recorded UNMEASURED with what would settle it. Do not weaken Python/Go charges or the residency correctness paths.

## Acceptance

- `Refs #4440` on its own line; READY PR; real measurement cells (before/after, same probe), red-before/known-positive where applicable, Deviations (or none), Not done (each unmeasured direction named); tests for any code change (including the lowered charge); changelog fragment `changelog.d/4440-*.md`; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
