// Package main implements OS-level memory monitoring for the cleat-worker
// daemon. It probes for the best available memory source (cgroup v2,
// /proc/meminfo, or this process's current RSS against the machine total) and
// provides cached reads with a configurable check interval. The Go heap is the
// fallback when no source probes, and it does not see the linear memory a wasm
// guest allocates through wasmtime; the worker warns at startup when that is
// the only source the host offers (cleat#4196).
package main

import (
	"bufio"
	"context"
	"log/slog"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MemoryInfo is a point-in-time snapshot of memory usage.
type MemoryInfo struct {
	AvailableBytes uint64
	UsedBytes      uint64
	TotalBytes     uint64
	// Source names where the reading came from: "cgroupv2", "procmeminfo", "procrss" (this process's current RSS against the machine total), or
	// "goheap" (the Go runtime's own heap, which does not see the linear memory a wasm guest allocates through wasmtime). A monitor whose chosen
	// source is not "goheap" also reports "goheap" for an individual reading when that source's helper failed on it — see fallbackWarn.
	Source      string
	CollectedAt time.Time
}

// MemoryMonitor reads system/container memory on demand with caching.
type MemoryMonitor struct {
	checkInterval time.Duration
	readFn        func() (MemoryInfo, error)
	// source is the name of the source the CONSTRUCTOR chose. It does not change after startup, so it is not the same as a reading's Source: a
	// procrss monitor reports individual "goheap" readings while its helper is failing.
	source      string
	lastReading *MemoryInfo
	lastReadAt  time.Time
	mu          sync.RWMutex

	fallbackWarnMu   sync.Mutex
	lastFallbackWarn time.Time

	logger *slog.Logger
}

func (m *MemoryMonitor) log() *slog.Logger {
	if m.logger != nil {
		return m.logger
	}
	return slog.Default()
}

// NewMemoryMonitor probes for the best available memory source and returns a
// MemoryMonitor that uses it consistently.
//
// Probe order:
//  1. cgroup v2 (/sys/fs/cgroup/memory.max + memory.current - memory.stat inactive_file)
//  2. /proc/meminfo (MemTotal + MemAvailable)
//  3. procrss (this process's current RSS against the machine total: /proc/self/statm on Linux, proc_info on macOS, hw.memsize for the total)
//
// The Go runtime heap (runtime.ReadMemStats) is the fallback when none of the
// three probes: it does not include the linear memory a wasm guest allocates
// through wasmtime, so --memory-soft-limit and --memory-hard-limit are blind to
// workflow memory on such a host and the worker says so at startup
// (BlindWarning, cleat#4196).
func NewMemoryMonitor(interval time.Duration) *MemoryMonitor {
	return newMemoryMonitor(interval, productionMemorySources())
}

// memorySource is one candidate memory source: a name and a probe that either
// returns a read function or declines.
type memorySource struct {
	name  string
	probe func() (func() (MemoryInfo, error), bool)
}

// productionMemorySources is the probe order, in one place so a test can assert
// both the order and the set. Sources 1 and 2 stay preferred: they describe the
// limit this process actually runs under, where procrss describes the process
// against the whole machine.
func productionMemorySources() []memorySource {
	return []memorySource{
		{"cgroupv2", probeCgroupV2},
		{"procmeminfo", probeProcMeminfo},
		{"procrss", probeProcessRSS},
	}
}

// newMemoryMonitor walks sources IN ORDER and uses the first that accepts. With
// none, the Go heap is the fallback and source says so.
func newMemoryMonitor(interval time.Duration, sources []memorySource) *MemoryMonitor {
	mm := &MemoryMonitor{checkInterval: interval}
	for _, s := range sources {
		if fn, ok := s.probe(); ok {
			mm.readFn = fn
			mm.source = s.name
			return mm
		}
	}
	mm.readFn = readGoHeap
	mm.source = "goheap"
	return mm
}

// probeProcessRSS offers this process's current RSS against the machine total.
func probeProcessRSS() (func() (MemoryInfo, error), bool) {
	return probeProcessRSSWith(processRSS, machineTotal)
}

// probeProcessRSSWith is probeProcessRSS against injected readers, so a test can
// drive every branch without depending on the host.
//
// HELPER CONTRACT: ok == true implies a non-zero value. Both production helpers
// satisfy it (a live process's RSS is never 0, and machineTotal is the machine's
// RAM). The read closure does not trust it: a (0, true) answer is treated as
// failure and falls back, the same as a helper that says false. That is what
// keeps PressureLevel's TotalBytes == 0 -> 1.0 (hard pressure, EvictAll every
// tick) unreachable from a half-broken helper and not only from a fully dead one.
//
// A FAILED READ FALLS BACK rather than returning an error. MemoryMonitor.Read
// logs an error and returns the LAST reading, or the zero MemoryInfo if none has
// ever succeeded — and a zero TotalBytes is hard pressure forever. Falling back
// to the Go heap degrades to exactly what this host did before the procrss
// source existed, and fallbackWarn makes the interval visible instead of silent.
func probeProcessRSSWith(rss, total func() (uint64, bool)) (func() (MemoryInfo, error), bool) {
	u, ok := rss()
	if !ok || u == 0 {
		return nil, false
	}
	t, ok := total()
	if !ok || t == 0 {
		return nil, false
	}
	return func() (MemoryInfo, error) {
		u, ok := rss()
		if !ok || u == 0 {
			return readGoHeap()
		}
		t, ok := total()
		if !ok || t == 0 {
			return readGoHeap()
		}
		avail := uint64(0)
		if t > u {
			avail = t - u
		}
		return MemoryInfo{AvailableBytes: avail, UsedBytes: u, TotalBytes: t, Source: "procrss", CollectedAt: time.Now()}, nil
	}, true
}

// blind reports whether the source the constructor chose is the Go heap, which
// does not see workflow memory. It answers about the SOURCE, not about a
// reading: Read().Source is "goheap" during a fallback interval even when this
// monitor's chosen source is "procrss". The per-reading degradation is
// fallbackWarn's job; a per-reading blind answer would flap for a transient
// helper failure and would be wrong about the host.
func (m *MemoryMonitor) blind() bool { return m.source == "goheap" }

// BlindWarning returns the operator-facing warning for a host on which the only
// memory source is the Go heap, or "" when some source sees workflow memory. The
// caller logs it, once, at startup; the constructor stays logger-free because
// compile_headroom.go builds a monitor without one.
func (m *MemoryMonitor) BlindWarning() string {
	if !m.blind() {
		return ""
	}
	return "--memory-soft-limit/--memory-hard-limit cannot see workflow memory on this host: the only memory source readable is the Go " +
		"heap, which does not include the linear memory a wasm guest allocates through wasmtime, so the limits are fractions of the Go " +
		"runtime's own memory and will not fire on the memory guests allocate"
}

// fallbackWarn logs a warn when a reading fell back to the Go heap while the
// monitor's chosen source is not goheap — that is, the chosen source's helper
// failed on this reading and the monitor is temporarily blind to workflow
// memory. proc_info and statm can fail transiently (EAGAIN under resource
// pressure), which is correlated with exactly the condition the monitor exists
// to detect, so silence here would blind the operator when it matters.
//
// Rate-limited to one line per checkInterval: Read only calls the read function
// on a cache miss, so its natural rate is already the interval; SampleUsage
// bypasses the cache and needs the limiter. A zero interval (the compile-headroom
// monitor) keeps no cache and so warns per reading.
func (m *MemoryMonitor) fallbackWarn(info MemoryInfo) {
	if m.source == "" || m.source == "goheap" || info.Source != "goheap" {
		return
	}
	m.fallbackWarnMu.Lock()
	defer m.fallbackWarnMu.Unlock()
	if time.Since(m.lastFallbackWarn) < m.checkInterval {
		return
	}
	m.lastFallbackWarn = time.Now()
	m.log().WarnContext(context.Background(),
		"memory monitor source failed; this reading is the Go heap, which does not see workflow memory",
		"configured_source", m.source)
}

// probeCgroupV2 reads the process's own cgroup, from the real root.
func probeCgroupV2() (func() (MemoryInfo, error), bool) { return probeCgroupV2At("/") }

// probeCgroupV2At returns a read function backed by cgroup v2 memory accounting under root ("/" in the worker; a fake root laid out like / in a test).
//
// THE LIMIT AND THE USAGE ARE THE PROCESS'S OWN CGROUP HIERARCHY'S, not the mount's root (cleat#4431). The root of the cgroup mount is the process's own cgroup only inside a
// PRIVATE cgroup namespace; under a host cgroup namespace (docker run --cgroupns=host, a systemd unit with MemoryMax=) it is the whole host, whose memory.max is "max", and this
// used to read that: a 512 MiB container had its --memory-soft-limit and --memory-hard-limit taken as fractions of the HOST's memory and usage.
//
// WHICH LEVEL: every cgroup on the process's path with a numeric memory.max is a candidate (cgroupV2Levels), each measured against ITS OWN memory.current (a parent's limit
// bounds the parent's total, siblings included), and at EVERY read the one with the LEAST HEADROOM (limit minus use) is reported, because that is the level that runs out first and
// it changes over time: a leaf at 2 GiB using 1 GiB under a parent at 4 GiB using 3.9 GiB is about to hit the parent's limit, not its own (cleat-review3, measured).
//
// NO LIMIT AT ANY LEVEL: this source declines (false), and the monitor falls through to /proc/meminfo, which pairs the host's MemTotal with host-wide usage (MemAvailable). That is
// the same principle: with no cgroup limit the host's memory is what runs out, so the numerator has to be host-wide; pairing the host's total with this cgroup's own usage, as the
// first version of this change did, reads a busy host as nearly empty.
func probeCgroupV2At(root string) (func() (MemoryInfo, error), bool) {
	levels := cgroupV2Levels(root)
	if len(levels) == 0 {
		return nil, false
	}

	return func() (MemoryInfo, error) {
		var best MemoryInfo
		found := false
		var lastErr error
		for _, l := range levels {
			currentData, err := os.ReadFile(root + "sys/fs/cgroup" + l.Dir + "memory.current")
			if err != nil {
				lastErr = err
				continue
			}
			used, err := strconv.ParseUint(strings.TrimSpace(string(currentData)), 10, 64)
			if err != nil {
				lastErr = err
				continue
			}
			// THE WORKING SET, NOT THE RAW COUNTER (cleat#4498). memory.current counts page cache, and the kernel lets a cgroup's cache grow up to its limit and reclaims it only there,
			// so a container that has merely read files sits near 100% by this counter while nothing in it is short of memory. Inactive file pages are what the kernel drops first;
			// subtracting them is what the kubelet does (working set = usage - inactive_file) for the same reason. Where memory.stat cannot be read the raw counter stands, which is
			// the stricter reading and the one this source always gave.
			if inactive, ok := cgroupInactiveFile(root + "sys/fs/cgroup" + l.Dir + "memory.stat"); ok {
				if inactive > used {
					inactive = used
				}
				used -= inactive
			}
			avail := l.Limit - used
			if l.Limit < used {
				avail = 0
			}
			// The least headroom binds; on a tie the tighter limit.
			if !found || avail < best.AvailableBytes || (avail == best.AvailableBytes && l.Limit < best.TotalBytes) {
				best = MemoryInfo{AvailableBytes: avail, UsedBytes: used, TotalBytes: l.Limit, Source: "cgroupv2", CollectedAt: time.Now()}
				found = true
			}
		}
		if !found {
			return MemoryInfo{}, lastErr
		}
		return best, nil
	}, true
}

// cgroupInactiveFile returns the inactive_file figure, in bytes, from a cgroup v2 memory.stat. ok is false when the file cannot be read or has no such line.
func cgroupInactiveFile(path string) (uint64, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[0] == "inactive_file" {
			v, err := strconv.ParseUint(f[1], 10, 64)
			if err != nil {
				return 0, false
			}
			return v, true
		}
	}
	return 0, false
}

// probeProcMeminfo checks for /proc/meminfo and returns a read function
// backed by MemTotal and MemAvailable parsing.
func probeProcMeminfo() (func() (MemoryInfo, error), bool) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return nil, false
	}
	f.Close()

	return readProcMeminfo, true
}

// readProcMeminfo parses /proc/meminfo and returns a MemoryInfo snapshot.
// MemAvailable is the kernel's best estimate including reclaimable cache.
func readProcMeminfo() (MemoryInfo, error) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return MemoryInfo{}, err
	}
	defer f.Close()

	var memTotal, memAvail uint64
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		key := fields[0]
		val, parseErr := strconv.ParseUint(fields[1], 10, 64)
		if parseErr != nil {
			continue
		}
		switch {
		case strings.HasPrefix(key, "MemTotal:"):
			memTotal = val * 1024 // kB to bytes
		case strings.HasPrefix(key, "MemAvailable:"):
			memAvail = val * 1024 // kB to bytes
		}
	}

	if memTotal == 0 {
		return MemoryInfo{}, os.ErrNotExist
	}
	if memAvail > memTotal {
		memAvail = memTotal
	}

	return MemoryInfo{
		AvailableBytes: memAvail,
		UsedBytes:      memTotal - memAvail,
		TotalBytes:     memTotal,
		Source:         "procmeminfo",
		CollectedAt:    time.Now(),
	}, nil
}

// readGoHeap uses runtime.ReadMemStats as a final fallback memory source.
// TotalBytes is mem.Sys (OS memory obtained via mmap), UsedBytes is
// mem.HeapInuse, and AvailableBytes is the difference.
func readGoHeap() (MemoryInfo, error) {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	total := mem.Sys
	used := mem.HeapInuse
	avail := total - used
	if total < used {
		avail = 0
	}

	return MemoryInfo{
		AvailableBytes: avail,
		UsedBytes:      used,
		TotalBytes:     total,
		Source:         "goheap",
		CollectedAt:    time.Now(),
	}, nil
}

// Read returns a cached MemoryInfo if the last reading is within
// checkInterval. Otherwise it calls the stored read function.
func (m *MemoryMonitor) Read() MemoryInfo {
	m.mu.RLock()
	if m.lastReading != nil && time.Since(m.lastReadAt) < m.checkInterval {
		info := *m.lastReading
		m.mu.RUnlock()
		return info
	}
	m.mu.RUnlock()

	m.mu.Lock()
	defer m.mu.Unlock()

	// Double-check after acquiring write lock.
	if m.lastReading != nil && time.Since(m.lastReadAt) < m.checkInterval {
		return *m.lastReading
	}

	info, err := m.readFn()
	if err != nil {
		m.log().WarnContext(context.Background(), "memory monitor read failed", "error", err)
		if m.lastReading != nil {
			return *m.lastReading
		}
		return MemoryInfo{}
	}

	m.lastReading = &info
	m.lastReadAt = time.Now()
	m.fallbackWarn(info)
	return info
}

// SampleUsage bypasses the cache and always reads fresh memory statistics.
// Returns UsedBytes. Useful for before/after workflow memory delta measurement.
func (m *MemoryMonitor) SampleUsage() uint64 {
	info, err := m.readFn()
	if err != nil {
		m.log().WarnContext(context.Background(), "memory monitor sample failed", "error", err)
		return 0
	}
	m.fallbackWarn(info)
	return info.UsedBytes
}

// PressureLevel computes a normalized 0.0-1.0 memory pressure value.
//
//   - If AvailableBytes > 0 (e.g. /proc/meminfo): usedFraction = 1 - avail/total
//   - Otherwise: usedFraction = used/total
//   - usedFraction <= softFraction: returns 0.0
//   - usedFraction >= hardFraction: returns 1.0
//   - Otherwise: linearly interpolates between softFraction and hardFraction
func PressureLevel(info MemoryInfo, softFraction, hardFraction float64) float64 {
	var usedFraction float64
	if info.TotalBytes == 0 {
		return 1.0
	}

	if info.AvailableBytes > 0 {
		usedFraction = 1.0 - (float64(info.AvailableBytes) / float64(info.TotalBytes))
	} else {
		usedFraction = float64(info.UsedBytes) / float64(info.TotalBytes)
	}

	if math.IsNaN(usedFraction) || math.IsInf(usedFraction, 0) {
		return 1.0
	}

	if usedFraction <= softFraction {
		return 0.0
	}
	if usedFraction >= hardFraction {
		return 1.0
	}
	return (usedFraction - softFraction) / (hardFraction - softFraction)
}
