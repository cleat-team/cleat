//go:build wakecost

// The idle-run wake-cost measurement for cleat#4554, behind the `wakecost` build tag.
//
// It lives in the cleat/ module rather than tests/scale/ because it uses this package's WasmTestEnv, and
// the root module must not require (or import) the SDK module: `scripts/check-go-mod-tidy.sh` failed with
// `+ github.com/cleat-team/cleat/cleat v0.6.1` when the same file imported wasmtest from tests/scale. The
// root go.mod header and engine/sdk_resolution_test.go say why that require is wrong; testdata/ is the
// only root-module place tidy tolerates an SDK import. Running from this module needs no go.mod change.
//
// It measures ONE thing, separately per language: instantiate + replay to the wait point of a guest that
// is suspended in one hour-long signal wait. What that instrument INCLUDES: module instantiate and replay
// of the recorded history, against a compiled, cached module, with in-memory stores, on wasmtime. What it
// EXCLUDES: component compilation, the claim, the history load and finalize -- all of which the end-to-end
// promise latency measured by testdata/idle-scale/row.py does include. The two numbers are reported side by
// side in docs/benchmarks/idle-long-lived-runs.md and are not compared as if they were the same quantity.
//
// n = 101 is not a round number chosen for comfort: under the nearest-rank definition the report uses
// (idx = ceil(p*n) - 1), p99 of 101 is index 99, the SECOND slowest replay -- a percentile. At 31 the same
// formula returns index 30, the maximum, so a 31-sample row labelled p99 would publish the slowest replay
// as a percentile. Each WAKE row carries `samples` and `max_ms` so a reader can check both.
//
// Run with CGO ON (the default) and the wasmtime archive prepared. The command runs INSIDE the cleat/
// module, so the path is ./cleat/wasmtest/ from the repo root (or ./wasmtest/ from cleat/):
//
//	IDLESCALE_PY_WASM=$TMPDIR/idlescale/wasm/py/idle_updates.wasm \
//	  go test ./cleat/wasmtest/ -tags wakecost -run TestIdleWakeCost -count=1 -timeout 10m -v
//
// No CI job passes `-tags wakecost`, so this file is compiled by no CI job; the commands that do compile
// it are listed in testdata/idle-scale/README.md.
//
// The Python arm's component is built by `testdata/idle-scale/build.sh python`; its entry is the fixed
// `idle_updates` (testdata/idle-scale/guests/idle_updates.py.txt). The Go arm builds testdata/updatelongwait
// in-test unless IDLESCALE_GO_GUEST/IDLESCALE_GO_ENTRY/IDLESCALE_INPUT override it (the M4 mutant points
// them at a guest that returns at once).
//
// This test cannot skip, and deliberately: the build tag is the request to measure, so a missing component
// or a missing backend is t.Fatalf, not t.Skip. That is also why no skip-ledger fragment is declared for it.
package wasmtest

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/wasm"
)

const wakeSamples = 101

func TestIdleWakeCost(t *testing.T) {
	t.Run("go", func(t *testing.T) { measureWake(t, "go") })
	t.Run("python", func(t *testing.T) { measureWake(t, "python") })
}

// requireWasmtime proves the backend BEFORE any timing and returns the constructed backend's own Name().
// NewWasmTestEnv registers a backend only through wasmtimeBackendOptions(), which returns nil on a
// constructor error and always nil under !cgo; with no backend, Engine.resolveBackend returns (nil, nil) and
// the guest runs on the wazero dev runtime -- the path `cleat run` uses and the worker never does -- with the
// await_signals assertion still green. It is the same constructor wasmtimeBackendOptions calls, so the probe
// and the env cannot succeed and fail independently.
//
// The returned name is a READING of a real backend object, not a string literal: the row records what the
// constructor produced, and parse.wake_check refuses any value other than "wasmtime", so the table check and
// the row can disagree if the backend ever stops being wasmtime.
func requireWasmtime(t *testing.T, wasmBytes []byte) string {
	t.Helper()
	wt, err := engine.NewWasmtimeBackend(context.Background())
	if err != nil {
		t.Fatalf("wakecost: no wasmtime backend on this host (%v); this measurement is about the backend the "+
			"worker runs, and a wasmtest env would silently fall back to wazero", err)
	}
	t.Cleanup(func() { _ = wt.Close(context.Background()) })
	lang := wasm.DetectLanguage(wasmBytes)
	if !slices.Contains(engine.WasmtimeLanguages, lang) {
		t.Fatalf("wakecost: the guest's own metadata says language %q, which engine.WasmtimeLanguages (%v) does "+
			"not cover; the env would run it on wazero, not wasmtime", lang, engine.WasmtimeLanguages)
	}
	return wt.Name()
}

func projectRoot(t *testing.T) string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("wakecost: getwd: %v", err)
	}
	// The /var vs /private/var trap: Go's module resolution needs the resolved path.
	if resolved, rerr := filepath.EvalSymlinks(cwd); rerr == nil {
		cwd = resolved
	}
	root := filepath.Clean(filepath.Join(cwd, "..", ".."))
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("wakecost: %s does not look like the repo root: %v", root, err)
	}
	return root
}

func buildGoGuest(t *testing.T, guest string) []byte {
	t.Helper()
	root := projectRoot(t)
	out := t.TempDir()
	dir := guest
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, guest)
	}
	cmd := exec.Command("go", "run", filepath.Join(root, "cmd", "cleat"),
		"build", "--target", "go", "-o", out, dir)
	cmd.Dir = root
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("wakecost: building %s failed: %v\n%s", guest, err, lastLines(string(b), 15))
	}
	matches, err := filepath.Glob(filepath.Join(out, "*.wasm"))
	if err != nil || len(matches) == 0 {
		t.Fatalf("wakecost: no .wasm under %s after building %s", out, guest)
	}
	b, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatalf("wakecost: reading %s: %v", matches[0], err)
	}
	return b
}

func measureWake(t *testing.T, lang string) {
	var (
		wasmBytes []byte
		entry     string
		input     = envOr("IDLESCALE_INPUT", `{"wait_ms":3600000}`)
	)
	if lang == "go" {
		guest := envOr("IDLESCALE_GO_GUEST", "testdata/updatelongwait")
		entry = envOr("IDLESCALE_GO_ENTRY", "update_in_a_long_wait")
		wasmBytes = buildGoGuest(t, guest)
	} else {
		entry = "idle_updates" // fixed by the fixture's @cleat_entry; not overridable
		tmp := os.Getenv("TMPDIR")
		if tmp == "" {
			tmp = "/tmp"
		}
		def := filepath.Join(tmp, "idlescale", "wasm", "py", "idle_updates.wasm")
		path := envOr("IDLESCALE_PY_WASM", def)
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("wakecost: the Python component is not readable at %s (%v); run `testdata/idle-scale/build.sh python` "+
				"first, or set IDLESCALE_PY_WASM. The build tag is the request to measure, so this fails rather than skips", path, err)
		}
		wasmBytes = b
	}

	backendName := requireWasmtime(t, wasmBytes)
	env := NewWasmTestEnv(t)
	t.Cleanup(env.Close)

	// The guest must actually reach the wait: without this assertion the number could be the cost of a guest
	// that returned at once (M4 proves it: an empty history prints "[]").
	_, history, err := env.Execute(t, wasmBytes, entry, input)
	if err != nil {
		t.Fatalf("wakecost: Execute(%s): %v", entry, err)
	}
	if len(history) == 0 {
		t.Fatalf("wakecost: the history ends in [], not await_signals: the guest returned without making a durable call")
	}
	last := history[len(history)-1]
	if last.EventType != EventType(engine.EventTypeAwaitSignals) {
		t.Fatalf("wakecost: the history ends in %v, not await_signals: the guest did not suspend in a wait, so this "+
			"number would be the cost of something else", eventTypes(history))
	}
	var in struct {
		WaitMs int64 `json:"wait_ms"`
	}
	// The wake-cost probe inspects the recorded engine timeout.
	if err := json.Unmarshal([]byte(input), &in); err == nil && in.WaitMs > 0 && last.rec.TimeoutMs != in.WaitMs {
		t.Fatalf("wakecost: the recorded wait has TimeoutMs=%d, not the %d asked for", last.rec.TimeoutMs, in.WaitMs)
	}

	times := make([]float64, 0, wakeSamples)
	for i := 0; i < wakeSamples; i++ {
		start := time.Now()
		if _, err := env.Replay(t, wasmBytes, entry, input, history); err != nil {
			t.Fatalf("wakecost: Replay %d of %d: %v", i+1, wakeSamples, err)
		}
		times = append(times, float64(time.Since(start).Microseconds())/1000.0)
	}

	row := map[string]any{
		"phase": "wake", "utc": time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		"lang": lang, "n": len(times), "samples": len(times), "entry": entry,
		"p50_ms": percentile(times, 0.50), "p99_ms": percentile(times, 0.99),
		"max_ms": slices.Max(times), "min_ms": slices.Min(times),
		"wasm_bytes": len(wasmBytes), "compiled": "warm", "db": "none", "backend": backendName,
		"samples_ms": times,
	}
	line, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("wakecost: marshalling the row: %v", err)
	}
	if path := os.Getenv("IDLESCALE_RAW"); path != "" {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatalf("wakecost: appending to IDLESCALE_RAW=%s: %v", path, err)
		}
		if _, err := f.Write(append(line, '\n')); err != nil {
			f.Close()
			t.Fatalf("wakecost: writing the row: %v", err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("wakecost: closing %s: %v", path, err)
		}
	}
	fmt.Printf("WAKE %s\n", line)
}

// percentile is the same nearest-rank definition as testdata/idle-scale/parse.py: idx = ceil(p*n) - 1.
func percentile(samples []float64, p float64) float64 {
	s := append([]float64(nil), samples...)
	sort.Float64s(s)
	idx := int(math.Ceil(p*float64(len(s)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(s) {
		idx = len(s) - 1
	}
	return s[idx]
}

func eventTypes(history []Event) []string {
	out := make([]string, len(history))
	for i, ev := range history {
		out[i] = string(ev.EventType)
	}
	return out
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
