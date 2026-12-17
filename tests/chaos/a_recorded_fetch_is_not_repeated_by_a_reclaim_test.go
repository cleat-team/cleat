//go:build chaos

package chaos

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
)

const (
	fetchGuest      = "chaosscript_rust_fetch"
	fetchHost       = "2001:db8::1"
	fetchCheckpoint = "fetch_checkpoint"
)

func buildFetchGuest(t *testing.T) ([]byte, string) {
	t.Helper()
	root, stage := tree(t), t.TempDir()
	source := filepath.Join(root, "testdata", fetchGuest)
	if err := os.Mkdir(filepath.Join(stage, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	lock := read(filepath.Join(source, "Cargo.lock"))
	manifest := string(read(filepath.Join(source, "Cargo.toml")))
	for _, dependency := range []string{"cleat-sdk", "cleat-macro"} {
		path, err := filepath.Abs(filepath.Join(root, "crates", dependency))
		if err != nil {
			t.Fatal(err)
		}
		manifest = strings.ReplaceAll(manifest, strconv.Quote("../../crates/"+dependency), strconv.Quote(path))
	}
	for path, data := range map[string][]byte{
		"Cargo.toml": []byte(manifest),
		"Cargo.lock": lock,
		"src/lib.rs": read(filepath.Join(source, "src/lib.rs")),
	} {
		if err := os.WriteFile(filepath.Join(stage, path), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	outDir := filepath.Join(stage, "out")
	cmd := exec.Command("go", "run", "./cmd/cleat", "build", "--target", "rust", "-o", outDir, stage)
	cmd.Dir = root
	cmd.Env = append(cmd.Environ(), "CARGO_NET_OFFLINE=true", "CARGO_TARGET_DIR="+filepath.Join(stage, "target"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build Rust fetch guest: %v\n%s\nInstall wasm32-unknown-unknown and prewarm Cargo as described in tests/chaos/README.md.", err, out)
	}
	if !bytes.Equal(lock, read(filepath.Join(stage, "Cargo.lock"))) {
		t.Fatal("building the fetch guest changed its staged Cargo.lock")
	}
	module := read(filepath.Join(outDir, fetchGuest+".wasm"))
	imports, err := wasm.ScanWasmImports(module)
	if err != nil || !slices.Contains(imports, wasm.ScannedImport{Module: "env", Name: "cleat_fetch", Kind: 0}) {
		t.Fatalf("fetch guest is missing the env.cleat_fetch function import: %v (imports %v)", err, imports)
	}
	entries, err := wasm.ReadEntryPointsSection(module)
	if err != nil || !slices.Equal(entries, []string{"fetch_replay"}) {
		t.Fatalf("fetch guest entry points = %v, want [fetch_replay]: %v", entries, err)
	}
	return module, entries[0]
}

func TestChaosARecordedFetchIsNotRepeatedByAReclaim(t *testing.T) {
	root, bin := tree(t), filepath.Join(t.TempDir(), "chaos-fetch-worker")
	cmd := exec.Command("go", "test", "-c", "-o", bin, "./cmd/cleat-worker")
	cmd.Dir = root
	started := time.Now()
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fetch worker test executable: %v\n%s", err, output)
	}
	t.Logf("built fetch worker test executable in %s", time.Since(started).Round(time.Millisecond))
	module, entry := buildFetchGuest(t)
	db, svc := ownerDB(t), newService(t)
	queue := "chaos-fetch-replay"
	deployGuest(t, db, module, queue, fetchGuest, entry)
	t.Cleanup(func() {
		if _, err := db.Exec(`DELETE FROM workflow_defs WHERE tenant_id = $1 AND name = $2 AND version = 1`, defaultTenant, fetchGuest); err != nil {
			t.Errorf("remove fetch definition: %v", err)
		}
	})
	grant, err := db.Exec(`INSERT INTO admin.tenant_egress_allow (tenant_id, host) VALUES ($1, $2) ON CONFLICT DO NOTHING`, defaultTenant, fetchHost)
	if err != nil {
		t.Fatal(err)
	}
	if count, err := grant.RowsAffected(); err != nil {
		t.Fatal(err)
	} else if count == 1 {
		t.Cleanup(func() {
			if _, err := db.Exec(`DELETE FROM admin.tenant_egress_allow WHERE tenant_id = $1 AND host = $2`, defaultTenant, fetchHost); err != nil {
				t.Errorf("remove fetch grant: %v", err)
			}
		})
	}

	control, crash := "chaos-fetch-control", "chaos-fetch-crash"
	bodies := map[string]string{"/fetch/" + control: "body for " + control, "/fetch/" + crash: "body for " + crash}
	var mu sync.Mutex
	counts := make(map[string]int)
	counter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, expected := bodies[r.URL.RequestURI()]
		if !expected || r.Method != http.MethodGet {
			t.Errorf("unexpected fetch request %s %s", r.Method, r.URL.RequestURI())
			http.Error(w, "unexpected fetch request", http.StatusBadRequest)
			return
		}
		mu.Lock()
		counts[r.URL.Path]++
		mu.Unlock()
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(counter.Close)
	listener, err := netip.ParseAddrPort(counter.Listener.Addr().String())
	if err != nil || !listener.Addr().Is4() || !listener.Addr().IsLoopback() {
		t.Fatalf("fetch counter needs an IPv4 loopback listener: %s (%v)", counter.Listener.Addr(), err)
	}

	warmReaper(t, &env{bin: buildWorker(t), svc: svc})
	awaitWarmReaper(t)
	for _, run := range []string{control, crash} {
		t.Run(run, func(t *testing.T) {
			path := "/fetch/" + run
			url := "http://" + netip.AddrPortFrom(netip.MustParseAddr(fetchHost), listener.Port()).String() + path
			wantBody := bodies[path]
			checkCount := func() {
				t.Helper()
				mu.Lock()
				defer mu.Unlock()
				n := counts[path]
				if n != 1 {
					t.Fatalf("fetch endpoint arrivals = %d, want 1", n)
				}
				t.Logf("fetch endpoint arrivals = %d", n)
			}
			g := &gate{run: run, op: fetchCheckpoint, nth: 1, mode: "before"}
			svc.arm(g)
			disarm := sync.OnceFunc(func() {
				svc.disarm()
				close(g.abort)
			})
			input, err := json.Marshal(map[string]string{"run": run, "url": url})
			if err != nil {
				t.Fatal(err)
			}
			testutil.SeedRun(t, db, testutil.RunSeed{ID: run, DefName: fetchGuest, TenantID: defaultTenant, Input: string(input), TaskQueue: queue})
			t.Cleanup(func() {
				for _, query := range []string{`DELETE FROM event_history WHERE workflow_id = $1`, `DELETE FROM workflow_instances WHERE id = $1`} {
					if _, err := db.Exec(query, run); err != nil {
						t.Errorf("remove run %s: %v", run, err)
					}
				}
			})
			start := func() (*worker, func()) {
				t.Helper()
				w := launchWorkerWithEnv(t, bin, queue, svc.srv.URL, []string{
					"CLEAT_CHAOS_FETCH_WORKER=1", "CLEAT_CHAOS_FETCH_LISTENER=" + listener.String(),
				}, "--enable-workflow-fetch")
				stop := sync.OnceFunc(w.kill)
				t.Cleanup(stop)
				return w, stop
			}
			t.Cleanup(disarm)
			w, stop := start()
			awaitFetchBoundary(t, db, w, run, g.arrived, wantBody)
			// Terminal finalization removes event_history rows, so inspect the
			// committed fetch while both arms are still at the checkpoint.
			checkRecordedFetch(t, db, run, url, wantBody)
			checkCount()
			if requests := svc.requestsOf(run); len(requests) != 0 {
				t.Fatalf("checkpoint already performed at before gate: %+v", requests)
			}
			if run == control {
				close(g.release)
			} else {
				before, status, err := reclaimState(db, run)
				if err != nil || status != "running" {
					t.Fatalf("lease at the gate = %q, want running: %v", status, err)
				}
				stop()
				select {
				case <-w.exited:
					exit, ok := w.exitErr.(*exec.ExitError)
					if !ok || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
						t.Fatalf("original worker did not exit from SIGKILL: %s", w.exitReason())
					}
				default:
					t.Fatal("original worker did not exit after SIGKILL")
				}
				disarm()
				ageLease(t, db, run)
				if _, seen := reclaimedAfter(t, db, run, before, time.Now()); !seen {
					t.Fatal("warm reaper did not reclaim the fetch run")
				}
				after, status, err := reclaimState(db, run)
				if err != nil || after <= before || status != "ready" {
					t.Fatalf("reclaimed lease = (%d, %q), want count > %d and ready: %v", after, status, before, err)
				}
				t.Logf("killed worker after committed fetch, reclaim count %d → %d", before, after)
				w, _ = start()
			}
			awaitFetchBoundary(t, db, w, run, nil, wantBody)
			requests := svc.requestsOf(run)
			if len(requests) != 1 || requests[0].Op != fetchCheckpoint || requests[0].Failed || requests[0].Held != wantBody {
				t.Fatalf("want one successful checkpoint carrying %q, got %+v", wantBody, requests)
			}
			t.Logf("run completed with %q and one successful checkpoint", wantBody)
			checkCount()
		})
		if t.Failed() {
			return
		}
	}
}

// A nil gate waits for a terminal result. In the crash arm a terminal state
// before reaching the gate is a fixture failure.
func awaitFetchBoundary(t *testing.T, db *sql.DB, w *worker, run string, gate <-chan struct{}, wantBody string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), runBudget)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-gate:
			return
		case <-w.exited:
			t.Fatalf("fetch worker exited: %s", w.exitReason())
		case <-ctx.Done():
			t.Fatalf("timed out waiting for fetch run %s\n%s", run, tail(w.output(), 4000))
		case <-tick.C:
			var status string
			var msg, result sql.NullString
			err := db.QueryRowContext(ctx, `SELECT w.status, p.error_msg, p.result::text FROM workflow_leases w
				JOIN workflow_payloads p ON p.id = w.id WHERE w.id = $1`, run).Scan(&status, &msg, &result)
			if err != nil {
				t.Fatalf("read fetch run %s: %v", run, err)
			}
			switch status {
			case "done", "completed", "failed", "terminated":
				var body string
				if gate != nil || (status != "done" && status != "completed") || msg.String != "" ||
					json.Unmarshal([]byte(result.String), &body) != nil || body != wantBody {
					t.Fatalf("unexpected fetch run %s terminal state %q, result %q, error %q\n%s",
						run, status, result.String, msg.String, tail(w.output(), 4000))
				}
				return
			}
		}
	}
}

func checkRecordedFetch(t *testing.T, db *sql.DB, run, url, wantBody string) {
	t.Helper()
	// The fetch response in the event payload is a base64-encoded JSON string
	// on disk. Scan into []byte via encoding/json to decode the stored bytes.
	var count int
	var raw []byte
	err := db.QueryRow(`SELECT count(*), COALESCE(min(payload::text), '{}') FROM event_history
		WHERE workflow_id = $1 AND event_type = 'fetch'`, run).Scan(&count, &raw)
	if err != nil || count != 1 {
		t.Fatalf("durable fetch event count = %d, want 1: %v", count, err)
	}
	var payload struct {
		Method   string `json:"fetch_method"`
		URL      string `json:"fetch_url"`
		Error    string `json:"error"`
		Response []byte `json:"fetch_response_b64"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode durable fetch event: %v", err)
	}
	var response struct {
		Status int
		Body   string
	}
	err = json.Unmarshal(payload.Response, &response)
	if err != nil || payload.Method != http.MethodGet || payload.URL != url || payload.Error != "" ||
		response.Status != http.StatusOK || response.Body != wantBody {
		t.Fatalf("durable fetch: %s %s, error %q, response %s (%v), want GET %s and HTTP 200 with %q",
			payload.Method, payload.URL, payload.Error, payload.Response, err, url, wantBody)
	}
}
