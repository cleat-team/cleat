//go:build cgo

package engine

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/cleat-team/cleat/wasm"
)

// cleat#4426, on the real thing: a real Go guest on real wasmtime holds a known amount of live data, sleeps (held), and the charge the resident set made is checked
// against the guest's OWN reading of its linear memory immediately before and after the sleep call.
//
// The size is read at the sleep's host call, so it lies between p1 (read just before the call) and p2 (just after); wasm memory never shrinks. That sandwich is the primary
// assertion. The fixture is testdata/residentheld; the probe that reads memory.size is a second build step because `cleat build` stages only *.go.
//
// Rows: sleep with 0 and with 16 MiB. The signal path is pinned on a real guest by the wait_for_event row (a slice of a WaitForEvent IS an await_signals) and
// all five wrappers by TestOnlyTheCoreModuleWaitsCarryTheGuestMemorySize; the await_promise path has its own real-guest row in this file.

const wasmPage = 65536

// buildFixtureWasmWithMemoryProbe builds the fixture with `cleat build`, then rebuilds it with the linear-memory probe and puts the cleat.metadata back.
func buildFixtureWasmWithMemoryProbe(t *testing.T, fixture string) []byte {
	t.Helper()
	dir, built := buildFixtureDir(t, fixture)
	cleatBuilt, err := os.ReadFile(built)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := wasm.ReadMetadata(cleatBuilt)
	if err != nil || meta == nil {
		t.Fatalf("the cleat-built module has no cleat.metadata (%v)", err)
	}
	if err := os.Remove(filepath.Join(dir, "linear_memory_default.go")); err != nil {
		t.Fatalf("linear_memory_default.go is not in the build dir: the layout changed: %v", err)
	}
	src := filepath.Join("..", "testdata", fixture)
	for from, to := range map[string]string{"linear_memory_probe.go.txt": "linear_memory_probe.go", "linear_memory_probe_wasm.s.txt": "linear_memory_probe_wasm.s"} {
		b, err := os.ReadFile(filepath.Join(src, from))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, to), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-o", "probe.wasm", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the probe failed:\n%s\n%v", out, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "probe.wasm"))
	if err != nil {
		t.Fatal(err)
	}
	withMeta, err := wasm.WriteMetadata(raw, meta)
	if err != nil {
		t.Fatalf("WriteMetadata: %v", err)
	}
	got, err := wasm.ReadMetadata(withMeta)
	if err != nil || got == nil || got.WorkflowName != meta.WorkflowName || got.Language != meta.Language {
		t.Fatalf("the metadata did not round-trip: %+v vs %+v (%v)", got, meta, err)
	}
	return withMeta
}

type heldProbeRow struct {
	charge, p0, p1, p2 uint64
}

func runHeldProbe(t *testing.T, rt *Runtime, wt *wasmtimeBackend, wasmBytes []byte, entry string, mb int) heldProbeRow {
	t.Helper()
	m := newReplayMetrics(t)
	cfg := DefaultResidencyConfig()
	cfg.MaxRuns = 2
	cfg.MemoryBudgetBytes = 256 << 20
	cfg.Metrics = m
	set, err := NewResidentSet(cfg)
	if err != nil {
		t.Fatalf("NewResidentSet: %v", err)
	}
	set.AttachToCodeCache(wt)
	admitted := make(chan struct{}, 1)
	info := ResidentRunInfo{WorkflowID: "wf-resident-charge", Language: "go", CodeKey: CodeID(wasmBytes), ClaimCheck: claimStillHeld,
		HoldAdmitted: func() { admitted <- struct{}{} },
		HoldEnded:    func(context.Context, bool) error { return nil }}
	eng := NewEngine(rt, &phasedWorkCaller{}, WithBackends(WasmtimeLanguages, wt), WithWorkflowID("wf-resident-charge"), WithResidency(set.ForRun(info)),
		WithSignalStore(&awaitWorld{deliveries: map[string][]SignalDelivery{}}), WithPromiseStore(&promiseWorld{status: "pending"}))
	eng.Metrics = m

	type result struct {
		res       string
		suspended *SuspendResult
		err       error
	}
	done := make(chan result, 1)
	go func() {
		res, _, sus, _, _, err := eng.Execute(context.Background(), wasmBytes, entry, json.RawMessage(fmt.Sprintf(`{"mb":%d,"ms":3000}`, mb)))
		done <- result{res, sus, err}
	}()
	var row heldProbeRow
	select {
	case <-admitted:
	case r := <-done:
		t.Fatalf("PRECONDITION FAILED: never held, the charge measured nothing (res=%q suspended=%v err=%v)", r.res, r.suspended != nil, r.err)
	case <-time.After(60 * time.Second):
		t.Fatal("PRECONDITION FAILED: never held, the charge measured nothing (timeout)")
	}
	row.charge = chargedBytes(set)
	if g := residentCounter(t, m, "cleat_resident_memory_charged_bytes"); uint64(g) != row.charge {
		t.Errorf("gauge %d != charge %d", g, row.charge)
	}
	if set.Len() != 1 {
		t.Fatalf("set.Len() = %d, want 1", set.Len())
	}
	select {
	case r := <-done:
		if r.err != nil || r.suspended != nil {
			t.Fatalf("the run did not complete in place: err=%v suspended=%v", r.err, r.suspended != nil)
		}
		var out struct{ P0, P1, P2 int64 }
		if err := json.Unmarshal([]byte(r.res), &out); err != nil {
			t.Fatalf("result %q: %v", r.res, err)
		}
		if out.P0 < 0 || out.P1 < 0 || out.P2 < 0 {
			t.Fatalf("the probe is not live (p0=%d p1=%d p2=%d): the cleat-built stub was used", out.P0, out.P1, out.P2)
		}
		row.p0, row.p1, row.p2 = uint64(out.P0), uint64(out.P1), uint64(out.P2)
	case <-time.After(30 * time.Second):
		t.Fatal("the held sleep did not end")
	}
	if got := chargedBytes(set); got != 0 {
		t.Errorf("%d bytes still charged after the join", got)
	}
	return row
}

func TestAHeldCoreModuleIsChargedItsMeasuredMemoryOnRealWasmtime(t *testing.T) {
	wasmBytes := buildFixtureWasmWithMemoryProbe(t, "residentheld")
	rt, wt := newResidentBackend(t, 30*time.Second)
	// Warm-up so the compile is not inside a deadline.
	{
		eng := NewEngine(rt, &phasedWorkCaller{}, WithBackends(WasmtimeLanguages, wt), WithWorkflowID("wf-warm"))
		if _, _, _, _, _, err := eng.Execute(context.Background(), wasmBytes, "HoldThenSleep", json.RawMessage(`{"mb":0,"ms":50}`)); err != nil {
			t.Fatalf("warm-up: %v", err)
		}
	}
	rows := map[int]heldProbeRow{}
	for _, mb := range []int{0, 16} {
		r := runHeldProbe(t, rt, wt, wasmBytes, "HoldThenSleep", mb)
		rows[mb] = r
		A := uint64(residentStoreAllowance)
		lo, hi := r.p1*wasmPage+A, r.p2*wasmPage+A
		t.Logf("mb=%d: charge=%d (%.2f MiB), size before=%.2f MiB after=%.2f MiB, table figure %d MiB", mb, r.charge, float64(r.charge)/(1<<20), float64(r.p1*wasmPage)/(1<<20), float64(r.p2*wasmPage)/(1<<20), defaultResidentInstanceBytes["go"]>>20)
		if r.charge < lo || r.charge > hi {
			t.Errorf("mb=%d: charge %d is outside the sandwich [%d, %d] of the guest's own size readings plus the allowance", mb, r.charge, lo, hi)
		}
		if (r.p2-r.p1)*wasmPage > 1<<20 {
			t.Errorf("mb=%d: the guest grew %d bytes during the wait call; the sandwich cannot place the charge within 1 MiB (a measurement failure; do not widen)", mb, (r.p2-r.p1)*wasmPage)
		}
		if mb == 16 {
			if (r.p1-r.p0)*wasmPage < 16<<20 {
				t.Errorf("the probe is not live: 16 MiB held but memory grew %d bytes", (r.p1-r.p0)*wasmPage)
			}
			if r.charge < A+16<<20 {
				t.Errorf("the 16 MiB of live data is not in the charge: %d", r.charge)
			}
		}
		if mb == 0 {
			if r.charge > 5<<20+A || r.charge == defaultResidentInstanceBytes["go"] {
				t.Errorf("an idle Go guest was charged %d (%.2f MiB), want at most 5 MiB + the allowance and not the table's 24 MiB", r.charge, float64(r.charge)/(1<<20))
			}
		}
	}
	if rows[16].charge < rows[0].charge {
		t.Fatalf("the 16 MiB guest (%d) was charged less than the idle one (%d)", rows[16].charge, rows[0].charge)
	}
	d := rows[16].charge - rows[0].charge
	t.Logf("charge(16 MiB) - charge(0) = %.2f MiB; held at the issue's 410 MiB budget: idle %d runs, 16 MiB %d runs", float64(d)/(1<<20), (410<<20)/rows[0].charge, (410<<20)/rows[16].charge)
	if d < 12<<20 || d > 20<<20 {
		t.Errorf("FINDING: charge(16)-charge(0) = %.2f MiB, outside [12, 20] MiB", float64(d)/(1<<20))
	}
}

// The other two direct waits, on a real guest: each wrapper must carry the size through its own host call, the engine's await, the park request and the charge.
// Stripping the size from either wrapper (or the store's context on the way) charges the table's 24 MiB, which is outside the sandwich.
func TestAHeldAwaitSignalsAndAwaitPromiseAreChargedTheirMeasuredMemoryOnRealWasmtime(t *testing.T) {
	wasmBytes := buildFixtureWasmWithMemoryProbe(t, "residentheld")
	rt, wt := newResidentBackend(t, 30*time.Second)
	{
		eng := NewEngine(rt, &phasedWorkCaller{}, WithBackends(WasmtimeLanguages, wt), WithWorkflowID("wf-warm"))
		if _, _, _, _, _, err := eng.Execute(context.Background(), wasmBytes, "HoldThenSleep", json.RawMessage(`{"mb":0,"ms":50}`)); err != nil {
			t.Fatalf("warm-up: %v", err)
		}
	}
	A := uint64(residentStoreAllowance)
	for _, entry := range []string{"HoldThenAwaitSignal", "HoldThenAwaitPromise"} {
		r := runHeldProbe(t, rt, wt, wasmBytes, entry, 16)
		lo, hi := r.p1*wasmPage+A, r.p2*wasmPage+A
		t.Logf("%s mb=16: charge=%d (%.2f MiB), sandwich [%d, %d]", entry, r.charge, float64(r.charge)/(1<<20), lo, hi)
		if r.charge < lo || r.charge > hi {
			t.Errorf("%s: charge %d is outside the sandwich [%d, %d]: the wait did not carry the guest's measured size", entry, r.charge, lo, hi)
		}
		if r.charge == defaultResidentInstanceBytes["go"] {
			t.Errorf("%s: charged the table's figure", entry)
		}
	}
}

// withSecondMemory returns the module with a second, unused linear memory added to its memory section. Memory 0 stays the "memory" export, so the module runs as before; a
// crafted module could keep its data in the second one and export a tiny first.
func withSecondMemory(t *testing.T, raw []byte) []byte {
	t.Helper()
	out := append([]byte{}, raw[:8]...)
	off := 8
	for off < len(raw) {
		id := raw[off]
		size, n := binary.Uvarint(raw[off+1:])
		if n <= 0 {
			t.Fatalf("bad section size at %d", off)
		}
		end := off + 1 + n + int(size)
		if id != 5 {
			out = append(out, raw[off:end]...)
			off = end
			continue
		}
		body := raw[off+1+n : end]
		count, cn := binary.Uvarint(body)
		if count != 1 {
			t.Fatalf("the fixture has %d memories, want 1", count)
		}
		nb := append([]byte{2}, body[cn:]...)
		nb = append(nb, 0, 1) // memory 1: no maximum, one page
		out = append(out, 5)
		out = binary.AppendUvarint(out, uint64(len(nb)))
		out = append(out, nb...)
		out = append(out, raw[end:]...)
		return out
	}
	t.Fatal("no memory section")
	return nil
}

// A core module with a second memory is charged the table figure: only the memory exported as "memory" is read, and charging one memory of two would let a module keep
// its data in the other and be charged almost nothing.
func TestACoreModuleWithASecondMemoryIsChargedTheTableFigureOnRealWasmtime(t *testing.T) {
	wasmBytes := withSecondMemory(t, buildFixtureWasmWithMemoryProbe(t, "residentheld"))
	if n, err := wasm.CountMemories(wasmBytes); err != nil || n != 2 {
		t.Fatalf("PRECONDITION FAILED: the module has %d memories (%v), want 2", n, err)
	}
	rt, wt := newResidentBackend(t, 30*time.Second)
	{
		eng := NewEngine(rt, &phasedWorkCaller{}, WithBackends(WasmtimeLanguages, wt), WithWorkflowID("wf-warm"))
		if _, _, _, _, _, err := eng.Execute(context.Background(), wasmBytes, "HoldThenSleep", json.RawMessage(`{"mb":0,"ms":50}`)); err != nil {
			t.Fatalf("warm-up of the two-memory module: %v", err)
		}
	}
	r := runHeldProbe(t, rt, wt, wasmBytes, "HoldThenSleep", 0)
	if want := defaultResidentInstanceBytes["go"]; r.charge != want {
		t.Fatalf("a two-memory module was charged %d, want the table figure %d", r.charge, want)
	}
}
