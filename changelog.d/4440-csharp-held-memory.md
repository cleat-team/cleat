---
section: changed
---
- **The C# SDK enables GC memory conservation with 8 MiB segments (cleat#4440).** On Linux arm64, a rebuilt C# workflow used about 33 MiB per
  held instance after large-object churn, down from 57 MiB (2026-12-16, fit with `python3 testdata/heldmem-gc/hm_fit.py docs/benchmarks/csharp-gc-options/sdk-arm64.jsonl`).
  The worker charge drops from 59 to 34 MiB per held C# run. Rebuild C# components to get the reduction. Set `CleatGcConserveMemoryHex=0` in
  the workflow project to opt out. Older and opted-out builds receive the same charge and can use more memory.
