cleat#4196: the MemoryMonitor's third source must see workflow memory — process RSS, or a startup warning that it is blind

**Scope, first line: `cmd/cleat-worker`'s memory monitor and its platform helpers. No engine behavior change beyond what the monitor feeds.**

## Why this task exists

`MemoryMonitor` (`cmd/cleat-worker/memory_monitor.go`) picks a memory source in order: (1) cgroup v2 `memory.max`/`memory.current`, (2) host `/proc/meminfo`, (3) `readGoHeap` (`UsedBytes = HeapInuse`, `TotalBytes = Sys`). A wasm guest's linear memory is allocated by wasmtime through cgo/`mmap`, outside the Go runtime's accounting, so on source (3) workflow memory is invisible — and the ratio is Go heap vs Go's own OS memory, not against the machine. Source (3) is reached on macOS and on VMs/containers lacking cgroup v2 and `/proc/meminfo`. With residency, parked instances stay resident at measured cost, and `--memory-soft-limit` as a second guard cannot see them.

## For this task

1. **Measure first, with a known-positive.** Run N parked guests using the stage-0 probe (`stage0-probe/` in the cleat-internal checkout) and read both `runtime.ReadMemStats` and the process's current RSS. Expected: the Go heap barely moves while RSS rises by N times the per-instance cost. If that does not hold, STOP and report — the diagnosis changes.
2. **Implement the third source as current process RSS** with the machine total as the denominator: `/proc/self/statm` on Linux, `proc_pidinfo`/`task_info` on macOS. **Not** `getrusage` `ru_maxrss` (a high-water mark — wrong for a soft limit).
3. **Keep sources (1) and (2) unchanged and preferred.** Do not change the selection order.
4. **When no reliable source exists**, the worker must warn at startup that `--memory-soft-limit` is blind on this host, rather than silently doing nothing.

## Acceptance

- The measurement above, with its output (Go heap vs RSS for N parked guests), and the new source chosen on macOS.
- A test that the new source's value rises for memory outside the Go heap (a test that mmaps or allocates through cgo), with its red-before on the old source.
- The blind-host warning has a unit test.
- `go build ./...`, `go vet ./cmd/cleat-worker`, `go test ./cmd/cleat-worker`; the repo's tree-scanning guards (a targeted `-run` does not cover them), including any testdata/wording guards.
- A changelog fragment: this is operator-visible (a warning and a new memory source).
- Every claim READ / MEASURED / UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
