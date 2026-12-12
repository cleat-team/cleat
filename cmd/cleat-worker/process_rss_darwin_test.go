//go:build darwin

package main

import "testing"

// TestNewMemoryMonitorChoosesProcessRSSOnDarwin is the local evidence for the acceptance's "the new source chosen on macOS": a Mac has no cgroup v2 and no
// /proc/meminfo, so the monitor must fall through to procrss rather than to the Go heap (and so print no blind warning). Linux CI picks procmeminfo and
// cannot exercise this; no CI job runs the darwin build at all, so this is measured only on the implementer's machine.
func TestNewMemoryMonitorChoosesProcessRSSOnDarwin(t *testing.T) {
	mm := NewMemoryMonitor(0)
	if mm.source != "procrss" {
		t.Fatalf("the monitor chose source %q on macOS, want procrss (this host has neither cgroup v2 nor /proc/meminfo)", mm.source)
	}
	if msg := mm.BlindWarning(); msg != "" {
		t.Fatalf("a worker on the procrss source warns that it is blind: %s", msg)
	}
	info := mm.Read()
	if info.Source != "procrss" {
		t.Fatalf("the reading is labelled %q, want procrss", info.Source)
	}
	if info.UsedBytes == 0 || info.TotalBytes == 0 {
		t.Fatalf("the reading has used=%d total=%d, want both non-zero", info.UsedBytes, info.TotalBytes)
	}
	if info.UsedBytes >= info.TotalBytes {
		t.Fatalf("the reading has used=%d >= total=%d, which cannot be true of a live process on its own machine", info.UsedBytes, info.TotalBytes)
	}
}
