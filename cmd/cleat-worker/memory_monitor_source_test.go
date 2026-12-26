package main

import (
	"strings"
	"testing"
	"time"
)

// aSource is a memory source that accepts or declines without touching the host.
func aSource(name string, accepts bool) memorySource {
	return memorySource{name: name, probe: func() (func() (MemoryInfo, error), bool) {
		if !accepts {
			return nil, false
		}
		return func() (MemoryInfo, error) {
			return MemoryInfo{AvailableBytes: 1 << 30, UsedBytes: 1 << 20, TotalBytes: 1<<30 + 1<<20, Source: name, CollectedAt: time.Now()}, nil
		}, true
	}}
}

// TestTheProductionSourceOrderIsUnchanged is the "sources (1) and (2) stay preferred" acceptance item, asserted on the list NewMemoryMonitor actually
// walks. A test that supplies its own []memorySource cannot see a reordering of this literal.
func TestTheProductionSourceOrderIsUnchanged(t *testing.T) {
	var names []string
	for _, s := range productionMemorySources() {
		names = append(names, s.name)
	}
	const want = "cgroupv2,procmeminfo,procrss"
	if got := strings.Join(names, ","); got != want {
		t.Fatalf("the production probe order is %q, want %q: the cgroup limit and /proc/meminfo must stay preferred over process RSS", got, want)
	}
}

// TestNewMemoryMonitorUsesTheProductionList checks that NewMemoryMonitor walks productionMemorySources rather than a list of its own: it must choose the
// first source in that list that accepts, or the Go heap if none does.
func TestNewMemoryMonitorUsesTheProductionList(t *testing.T) {
	want := "goheap"
	for _, s := range productionMemorySources() {
		if _, ok := s.probe(); ok {
			want = s.name
			break
		}
	}
	if got := NewMemoryMonitor(0).source; got != want {
		t.Fatalf("NewMemoryMonitor chose source %q, but the first accepting entry of the production list is %q", got, want)
	}
}

func TestMemoryMonitorPrefersTheEarlierSourceAndSkipsDecliningOnes(t *testing.T) {
	cases := []struct {
		name   string
		source []memorySource
		want   string
	}{
		{"all three accept", []memorySource{aSource("cgroupv2", true), aSource("procmeminfo", true), aSource("procrss", true)}, "cgroupv2"},
		{"procmeminfo and procrss accept", []memorySource{aSource("procmeminfo", true), aSource("procrss", true)}, "procmeminfo"},
		{"only procrss accepts", []memorySource{aSource("procrss", true)}, "procrss"},
		{"a declining cgroupv2 is skipped", []memorySource{aSource("cgroupv2", false), aSource("procmeminfo", true), aSource("procrss", true)}, "procmeminfo"},
		{"no source accepts", nil, "goheap"},
	}
	for _, c := range cases {
		mm := newMemoryMonitor(0, c.source)
		if mm.source != c.want {
			t.Errorf("%s: source = %q, want %q", c.name, mm.source, c.want)
		}
		if mm.readFn == nil {
			t.Errorf("%s: readFn is nil, so every read would panic", c.name)
		}
	}
}

// TestTheBlindWarning covers the host with no source that sees workflow memory: the monitor falls back to the Go heap and says so, naming both flags and the
// consequence, so an operator is not left believing --memory-soft-limit binds on guest memory. It is empty for every source that does see it, and it is
// answered about the CHOSEN source, never about a single reading.
func TestTheBlindWarning(t *testing.T) {
	blind := newMemoryMonitor(0, nil)
	if blind.source != "goheap" {
		t.Fatalf("a monitor with no accepting source chose %q, want goheap", blind.source)
	}
	msg := blind.BlindWarning()
	if msg == "" {
		t.Fatal("a goheap monitor returned no blind warning")
	}
	for _, want := range []string{"--memory-soft-limit", "--memory-hard-limit", "workflow memory", "Go heap"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the blind warning does not name %q:\n%s", want, msg)
		}
	}

	for _, name := range []string{"cgroupv2", "procmeminfo", "procrss"} {
		mm := newMemoryMonitor(0, []memorySource{aSource(name, true)})
		if mm.BlindWarning() != "" {
			t.Errorf("a monitor on %q warns that it is blind: %s", name, mm.BlindWarning())
		}
	}

	// The other half of the separation: a procrss monitor whose CURRENT reading fell back to the Go heap is not blind (its source is fine), so the
	// startup warning stays empty. The per-reading degradation is fallbackWarn's job.
	fallingBack := newMemoryMonitor(0, []memorySource{{"procrss", func() (func() (MemoryInfo, error), bool) { return readGoHeap, true }}})
	if fallingBack.source != "procrss" {
		t.Fatalf("source = %q, want procrss", fallingBack.source)
	}
	if got := fallingBack.BlindWarning(); got != "" {
		t.Fatalf("BlindWarning answered about a reading rather than about the chosen source: %s", got)
	}
}
