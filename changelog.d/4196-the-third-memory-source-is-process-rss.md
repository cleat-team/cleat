---
section: fixed
---
- **The memory monitor's last-resort source can see workflow memory (cleat#4196).** On a host with neither a cgroup v2 limit nor `/proc/meminfo` — macOS,
  and containers with neither — the monitor read the Go runtime's own heap (`HeapInuse` against `Sys`), which does not include the linear memory a wasm
  guest allocates through wasmtime, so `--memory-soft-limit` and `--memory-hard-limit` could not fire on the memory guests use and a parked instance was
  invisible to them. The third source is now this process's **current RSS against the machine's total** (`procrss`: `/proc/self/statm` on Linux, the
  `proc_info` syscall on macOS, with `sysinfo`/`hw.memsize` as the total), with cgroup v2 and `/proc/meminfo` still preferred in that order. The Go heap
  remains the fallback when no source can be read, and the worker now logs a start-up warning on such a host saying that the two limits cannot see
  workflow memory; a reading that falls back while the chosen source is failing also logs one warning per check interval rather than degrading silently.
  Where `procrss` is the source, three recorded metrics change meaning: `cleat_memory_rss_bytes` is now this process's real RSS (it includes guest
  memory), `cleat_memory_total_bytes` is the machine's RAM, and `cleat_memory_available_bytes` is the machine's RAM **minus this process's RSS, counting
  no other process** — on a host that is full of other workloads it reads as almost all available, so an alert on it would never fire. Alert on
  `cleat_memory_rss_bytes` or `cleat_memory_pressure` instead. The per-workflow memory estimate and the residency pressure now include parked guests'
  memory, and `--component-precompile-parallel=auto` now compiles in parallel on a Mac, because the total it reads is real RAM rather than the Go heap's
  few MiB.
