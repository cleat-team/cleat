// Package main is a TEST FIXTURE for cleat#4426: a guest that holds a known amount of live data and then waits, and reports its own linear-memory size
// immediately before and after the wait call. It makes no claim about the engine.
//
// The size comes from linearMemoryPages, which is a stub returning -1 here so that `cleat build` (which stages only *.go) succeeds on its own. The test then
// swaps in linear_memory_probe.go.txt and linear_memory_probe_wasm.s.txt, which read the wasm `memory.size` instruction, and rebuilds with `go build`.
package main

import (
	"strconv"

	"github.com/cleat-team/cleat/cleat"
)

var held []byte
var chunk []byte

// hold keeps mb MiB of live data, writing one byte per 4 KiB page so every page is touched.
func hold(mb int) {
	if mb <= 0 {
		return
	}
	held = make([]byte, mb<<20)
	for i := 0; i < len(held); i += 4096 {
		held[i] = 1
	}
}

// churn allocates mb MiB in 4 MiB chunks, each kept in a package variable until the next replaces it, and drops the last one before the wait.
func churn(mb int) {
	for done := 0; done < mb; done += 4 {
		chunk = make([]byte, 4<<20)
		for i := 0; i < len(chunk); i += 4096 {
			chunk[i] = 1
		}
	}
	chunk = nil
}

// field reads the integer after `"key":` in a flat JSON object, or 0.
func field(input, key string) int {
	pat := `"` + key + `":`
	for i := 0; i+len(pat) <= len(input); i++ {
		if input[i:i+len(pat)] != pat {
			continue
		}
		j := i + len(pat)
		k := j
		for k < len(input) && input[k] >= '0' && input[k] <= '9' {
			k++
		}
		n, _ := strconv.Atoi(input[j:k])
		return n
	}
	return 0
}

func report(p0, p1, p2 int32) string {
	return `{"p0":` + strconv.Itoa(int(p0)) + `,"p1":` + strconv.Itoa(int(p1)) + `,"p2":` + strconv.Itoa(int(p2)) + `}`
}

// HoldThenSleep holds {"mb"} MiB, churns {"churn"} MiB, then sleeps {"ms"} milliseconds.
func HoldThenSleep(h cleat.HostCalls, input string) (string, error) {
	p0 := linearMemoryPages()
	hold(field(input, "mb"))
	churn(field(input, "churn"))
	p1 := linearMemoryPages()
	h.DurableSleepMs(int64(field(input, "ms")))
	p2 := linearMemoryPages()
	return report(p0, p1, p2), nil
}

// HoldThenAwaitSignal holds {"mb"} MiB and then waits {"ms"} milliseconds for a signal nobody sends (cleat_await_signals).
func HoldThenAwaitSignal(h cleat.HostCalls, input string) (string, error) {
	p0 := linearMemoryPages()
	hold(field(input, "mb"))
	p1 := linearMemoryPages()
	_, _, _, _ = h.DurableAwaitSignals([]string{"never"}, int64(field(input, "ms")))
	p2 := linearMemoryPages()
	return report(p0, p1, p2), nil
}

// HoldThenAwaitPromise holds {"mb"} MiB and then waits {"ms"} milliseconds for a promise nobody settles (cleat_await_promise).
func HoldThenAwaitPromise(h cleat.HostCalls, input string) (string, error) {
	p0 := linearMemoryPages()
	hold(field(input, "mb"))
	p1 := linearMemoryPages()
	_, _, _ = h.AwaitPromiseMs("never", int64(field(input, "ms")))
	p2 := linearMemoryPages()
	return report(p0, p1, p2), nil
}
