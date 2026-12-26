//go:build linux || darwin

package main

import (
	"bytes"
	"log/slog"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestProcessRSSRisesForMemoryOutsideTheGoHeap is the acceptance's red-before: memory the Go runtime did not allocate — an anonymous mmap, which is how
// wasmtime obtains a guest's linear memory — must move the procrss reading and must not move the Go heap.
//
// It reads through probeProcessRSS(), the production path. Reading through probeProcessRSSWith(processRSS, machineTotal) instead would bypass the wrapper,
// so replacing probeProcessRSS's body (with readGoHeap, say) would leave this test green while the worker shipped blind.
func TestProcessRSSRisesForMemoryOutsideTheGoHeap(t *testing.T) {
	read, ok := probeProcessRSS()
	if !ok {
		// A host that cannot read its own RSS cannot host the third source at all. Linux and darwin both can, and this file only builds there, so this is
		// a fatal failure rather than a skip (a skip here would hide a broken helper on both platforms the source exists for).
		t.Fatalf("this host cannot read its process RSS (probeProcessRSS declined), so the third memory source cannot work here")
	}

	// Point A and point B are read the same way, and each begins with a full GC, so a collection cannot land between one point's RSS reading and its
	// heap reading and be credited to the difference.
	readPoint := func() (rss, heap uint64) {
		t.Helper()
		runtime.GC()
		debug.FreeOSMemory()
		info, err := read()
		if err != nil {
			t.Fatalf("the procrss reader returned an error: %v", err)
		}
		if info.Source != "procrss" {
			t.Fatalf("a reading from the procrss source is labelled %q, want procrss (a goheap label means a helper failed mid-test)", info.Source)
		}
		goHeap, err := readGoHeap()
		if err != nil {
			t.Fatalf("readGoHeap: %v", err)
		}
		return info.UsedBytes, goHeap.UsedBytes
	}

	rssA, heapA := readPoint()

	const size = 64 << 20
	buf, err := unix.Mmap(-1, 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE)
	if err != nil {
		t.Fatalf("mmap %d bytes: %v", size, err)
	}
	defer func() { _ = unix.Munmap(buf) }()
	for i := 0; i < len(buf); i += 4096 {
		buf[i] = 1 // touch every page so the mapping is resident and not merely reserved
	}

	rssB, heapB := readPoint()

	// SIGNED deltas. The heap can legitimately SHRINK between the two points (each point collects, and a goroutine left behind by an earlier test in this
	// binary can free memory during the window). Unsigned subtraction of a shrink wraps to about 1.8e19 and would report the heap grew when it fell —
	// a red for a reason this test says cannot happen.
	rssDelta := int64(rssB) - int64(rssA)
	heapDelta := int64(heapB) - int64(heapA)
	if rssDelta < 32<<20 {
		t.Fatalf("the procrss source rose %d MiB for a 64 MiB anonymous mapping, want at least 32 MiB (rssA=%d rssB=%d)", rssDelta>>20, rssA, rssB)
	}
	if heapDelta >= rssDelta/4 {
		t.Fatalf("the Go heap rose %d MiB against a %d MiB RSS rise: what is being read is the Go heap, not the process", heapDelta>>20, rssDelta>>20)
	}
}

// TestProbeProcessRSSWithFallsBackAndSaturates pins the helper contract and the failure semantics: the source declines unless BOTH helpers answer with a
// non-zero value, and a read whose helper fails afterwards returns a usable Go-heap reading instead of an error or a zero TotalBytes (which
// PressureLevel maps to permanent hard pressure).
func TestProbeProcessRSSWithFallsBackAndSaturates(t *testing.T) {
	okRSS := func() (uint64, bool) { return 200 << 20, true }
	okTotal := func() (uint64, bool) { return 1 << 30, true }
	dead := func() (uint64, bool) { return 0, false }
	zeroButTrue := func() (uint64, bool) { return 0, true }

	t.Run("both helpers answer, so the source is chosen and its reading is procrss", func(t *testing.T) {
		read, ok := probeProcessRSSWith(okRSS, okTotal)
		if !ok {
			t.Fatal("probeProcessRSSWith declined although both helpers answered")
		}
		info, err := read()
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if info.Source != "procrss" || info.UsedBytes != 200<<20 || info.TotalBytes != 1<<30 || info.AvailableBytes != 1<<30-200<<20 {
			t.Fatalf("got %+v, want source=procrss used=200MiB total=1GiB available=824MiB", info)
		}
	})

	t.Run("an rss helper that fails declines the source", func(t *testing.T) {
		if _, ok := probeProcessRSSWith(dead, okTotal); ok {
			t.Fatal("probeProcessRSSWith accepted a failing rss helper")
		}
	})
	t.Run("a total helper that fails declines the source", func(t *testing.T) {
		if _, ok := probeProcessRSSWith(okRSS, dead); ok {
			t.Fatal("probeProcessRSSWith accepted a failing total helper")
		}
	})
	t.Run("a (0, true) rss answer declines the source", func(t *testing.T) {
		if _, ok := probeProcessRSSWith(zeroButTrue, okTotal); ok {
			t.Fatal("probeProcessRSSWith accepted a zero rss as a reading; a zero TotalBytes later is permanent hard pressure")
		}
	})
	t.Run("a (0, true) total answer declines the source", func(t *testing.T) {
		if _, ok := probeProcessRSSWith(okRSS, zeroButTrue); ok {
			t.Fatal("probeProcessRSSWith accepted a zero total as a reading")
		}
	})

	// The helpers answer once (the probe) and then fail (the read). Each fallback case must produce a USABLE reading: readGoHeap's, not the zero
	// MemoryInfo.
	probeThen := func(v uint64, then func() (uint64, bool)) func() (uint64, bool) {
		calls := 0
		return func() (uint64, bool) {
			calls++
			if calls == 1 {
				return v, true
			}
			return then()
		}
	}
	for _, c := range []struct {
		name  string
		rss   func() (uint64, bool)
		total func() (uint64, bool)
	}{
		{"rss stops answering", probeThen(200<<20, dead), okTotal},
		{"total stops answering", okRSS, probeThen(1<<30, dead)},
		{"rss answers (0, true)", probeThen(200<<20, zeroButTrue), okTotal},
		{"total answers (0, true)", okRSS, probeThen(1<<30, zeroButTrue)},
	} {
		t.Run("a read falls back to the Go heap when "+c.name, func(t *testing.T) {
			read, ok := probeProcessRSSWith(c.rss, c.total)
			if !ok {
				t.Fatalf("the source was not chosen although both helpers answered on the probe")
			}
			info, err := read()
			if err != nil {
				t.Fatalf("read returned an error (%v); it must fall back so Read() never caches a zero reading", err)
			}
			if info.Source != "goheap" {
				t.Fatalf("the falling-back reading is labelled %q, want goheap", info.Source)
			}
			if info.TotalBytes == 0 {
				t.Fatal("the falling-back reading has TotalBytes == 0, which PressureLevel maps to hard pressure")
			}
		})
	}

	t.Run("an rss above the machine total saturates the available bytes at zero", func(t *testing.T) {
		read, ok := probeProcessRSSWith(func() (uint64, bool) { return 2 << 30, true }, func() (uint64, bool) { return 1 << 30, true })
		if !ok {
			t.Fatal("probeProcessRSSWith declined a process larger than its machine total")
		}
		info, err := read()
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if info.AvailableBytes != 0 {
			t.Fatalf("AvailableBytes = %d, want 0 (saturated, not wrapped)", info.AvailableBytes)
		}
	})
}

// TestFallbackReadingsAreWarned covers the visibility mechanism: a monitor whose chosen source is not the Go heap and whose reading came back as the Go
// heap is temporarily blind to workflow memory, and the operator must see that rather than a silently degraded gauge. The warn is rate-limited to one line
// per check interval because SampleUsage bypasses the read cache.
func TestFallbackReadingsAreWarned(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	// The probe succeeds, every later read fails.
	calls := 0
	rss := func() (uint64, bool) {
		calls++
		return 100 << 20, calls == 1
	}
	read, ok := probeProcessRSSWith(rss, func() (uint64, bool) { return 1 << 30, true })
	if !ok {
		t.Fatal("the fake source was expected to be chosen")
	}
	mm := newMemoryMonitor(time.Hour, []memorySource{{"procrss", func() (func() (MemoryInfo, error), bool) { return read, true }}})
	mm.logger = logger

	if info := mm.Read(); info.Source != "goheap" {
		t.Fatalf("the reading is labelled %q, want goheap for a failed procrss helper", info.Source)
	}
	warned := buf.String()
	for _, want := range []string{"level=WARN", "configured_source=procrss", "does not see workflow memory"} {
		if !strings.Contains(warned, want) {
			t.Fatalf("the fallback warn lacks %q:\n%s", want, warned)
		}
	}

	// A second fallback reading inside the interval is silent: SampleUsage bypasses the read cache, so the rate limit is what keeps this to one line per
	// check interval.
	buf.Reset()
	_ = mm.SampleUsage()
	if buf.Len() != 0 {
		t.Fatalf("a second fallback inside the check interval warned again:\n%s", buf.String())
	}

	// A monitor whose chosen source IS the Go heap does not warn about falling back to it: that is every reading, not a degradation.
	buf.Reset()
	goheap := newMemoryMonitor(time.Hour, nil)
	goheap.logger = logger
	goheap.Read()
	if buf.Len() != 0 {
		t.Fatalf("a goheap monitor warned about a goheap reading:\n%s", buf.String())
	}

	// And a healthy procrss reading does not warn.
	buf.Reset()
	healthy := newMemoryMonitor(time.Hour, []memorySource{{"procrss", func() (func() (MemoryInfo, error), bool) {
		return probeProcessRSSWith(func() (uint64, bool) { return 100 << 20, true }, func() (uint64, bool) { return 1 << 30, true })
	}}})
	healthy.logger = logger
	if info := healthy.Read(); info.Source != "procrss" {
		t.Fatalf("the healthy fake source produced a %q reading", info.Source)
	}
	if buf.Len() != 0 {
		t.Fatalf("a healthy procrss reading warned:\n%s", buf.String())
	}
}
