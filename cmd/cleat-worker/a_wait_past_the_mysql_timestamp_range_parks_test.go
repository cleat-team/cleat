package main

// cleat#4621, end to end on the real binary, on every dialect. A guest that waits for longer than MySQL's TIMESTAMP range (AwaitPromise or AwaitSignals with WaitForever, which the
// engine clamps to 100 years, or a sleep of 20 years) made the suspension's write of next_wake_at fail and the RUN fail with a permanent error on MySQL
// (`Error 1292 (22007): Incorrect datetime value: '2126-11-06 ...' for column 'next_wake_at'`; migrations/mysql/001_schema.sql declares the column timestamp(6)). The MySQL store now caps the
// value it writes at 2038-01-01 UTC (engine/mysql_lifecycle.go, capMySQLWakeTime). For each wait, on each dialect:
//
//   - the run PARKS (not failed, not assigned, not done) with a next_wake_at far in the future: the cap on MySQL, the real time on PostgreSQL and SQL Server, which is what shows they
//     do not share the limit;
//   - on MySQL, when the capped wake FIRES (forced here by setting next_wake_at to now), the run is claimed, the wait re-reads, finds nothing settled and re-parks at the cap, and the
//     wait still works afterwards: a promise resolved through the API completes the run, a signal ends the wait.
//
// The parked and woken states are read through the API; the wake is forced through the owner login on the TENANT database (cleat_00000000_...), where the worker keeps its rows.

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestAWaitPastTheMySQLTimestampRangeParksOnEveryDialect(t *testing.T) {
	dialects := []deployDialect{
		{"postgres", "CLEAT_TEST_POSTGRES", "postgres"},
		{"mysql", "CLEAT_TEST_MYSQL", "mysql"},
		{"mssql", "CLEAT_TEST_MSSQL", "sqlserver"},
	}
	for _, c := range dialects {
		t.Run(c.name, func(t *testing.T) {
			if c.admin() == "" {
				t.Skipf("%s not set", c.env)
			}
			repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
			if err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(t.TempDir(), "cleat-worker")
			build := exec.Command("go", "build", "-o", bin, "./cmd/cleat-worker")
			build.Dir = repoRoot
			if out, err := build.CombinedOutput(); err != nil {
				t.Fatalf("go build: %v\n%s", err, out)
			}
			wasmDir := t.TempDir()
			cb := exec.Command("go", "run", "./cmd/cleat", "build", "--target", "go", "-o", wasmDir, "./testdata/longwait")
			cb.Dir = repoRoot
			if out, err := cb.CombinedOutput(); err != nil {
				t.Fatalf("cleat build: %v\n%s", err, out)
			}
			files, _ := filepath.Glob(filepath.Join(wasmDir, "*.wasm"))
			if len(files) != 1 {
				t.Fatalf("PRECONDITION FAILED: cleat build produced %d .wasm files, want 1", len(files))
			}
			wasmBytes, _ := os.ReadFile(files[0])

			ownerDSN, owner := deployScratch(t, c)
			if code, out := runWorker(t, bin, nil, "--driver="+c.name, "--db="+ownerDSN, "--migrate-only"); code != 0 {
				t.Fatalf("--migrate-only exited %d:\n%s", code, out)
			}
			appDSN := appRoleDSNFor(t, c, owner, ownerDSN)
			code, minted := runWorker(t, bin, nil, "--driver="+c.name, "--db="+ownerDSN, "--generate-api-key", "00000000-0000-0000-0000-000000000000")
			if code != 0 {
				t.Fatalf("--generate-api-key exited %d:\n%s", code, minted)
			}
			m := regexp.MustCompile(`(?m)^Key:\s*(\S+)`).FindStringSubmatch(minted)
			if m == nil {
				t.Fatalf("PRECONDITION FAILED: no `Key:` line:\n%s", minted)
			}
			apiKey := m[1]

			cmd := exec.Command(bin, "--driver="+c.name, "--db="+appDSN, "--migrate-db="+ownerDSN, "--api-addr=127.0.0.1:0")
			cmd.Env = os.Environ()
			var out syncBuffer
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan struct{})
			go func() { _ = cmd.Wait(); close(exited) }()
			defer func() { _ = cmd.Process.Kill(); <-exited }()

			httpc := &http.Client{Timeout: 10 * time.Second}
			var base string
			healthy := false
			for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline) && !healthy; {
				select {
				case <-exited:
					t.Fatalf("worker exited:\n%s", out.String())
				default:
				}
				if a := boundAPIAddr(out.String()); a != "" {
					base = "http://" + a
				}
				if base != "" {
					if resp, err := httpc.Get(base + "/healthz"); err == nil {
						resp.Body.Close()
						healthy = resp.StatusCode == http.StatusOK
					}
				}
				if !healthy {
					time.Sleep(300 * time.Millisecond)
				}
			}
			if !healthy {
				t.Fatalf("worker not healthy:\n%s", out.String())
			}
			do := func(method, path, body string) (int, string) {
				t.Helper()
				var rd io.Reader
				if body != "" {
					rd = strings.NewReader(body)
				}
				req, _ := http.NewRequest(method, base+path, rd)
				req.Header.Set("Authorization", "Bearer "+apiKey)
				req.Header.Set("Content-Type", "application/json")
				resp, err := httpc.Do(req)
				if err != nil {
					t.Fatalf("%s %s: %v", method, path, err)
				}
				defer resp.Body.Close()
				b, _ := io.ReadAll(resp.Body)
				return resp.StatusCode, strings.TrimSpace(string(b))
			}

			const def = "long-wait"
			pl, _ := json.Marshal(map[string]string{"name": def, "wasm_bytes_base64": base64.StdEncoding.EncodeToString(wasmBytes)})
			if s, b := do("POST", "/api/definitions", string(pl)); s != http.StatusCreated && s != http.StatusOK {
				t.Fatalf("PRECONDITION FAILED: deploying %s = %d %s", def, s, b)
			}
			type run struct {
				Status     string    `json:"status"`
				AssignedTo string    `json:"assigned_to"`
				NextWakeAt time.Time `json:"next_wake_at"`
				Error      string    `json:"error"`
			}
			getRun := func(id string) (run, string) {
				_, b := do("GET", "/api/workflows/"+id, "")
				var r run
				_ = json.Unmarshal([]byte(b), &r)
				return r, b
			}
			// parked waits until the run is waiting for a wake more than a year away, and fails at once on `failed`, which is what the bug looked like.
			parked := func(id string, notBefore time.Time) run {
				t.Helper()
				for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
					r, _ := getRun(id)
					if r.Status == "failed" {
						_, raw := getRun(id)
						t.Fatalf("the run FAILED instead of parking: %s", raw)
					}
					if r.Status == "ready" && r.AssignedTo == "" && time.Until(r.NextWakeAt) > 365*24*time.Hour && r.NextWakeAt.After(notBefore) {
						return r
					}
				}
				_, raw := getRun(id)
				t.Fatalf("the run never parked with a wake more than a year away: %s\n%s", raw, tail(out.String(), 2000))
				return run{}
			}
			start := func(mode string) string {
				s, b := do("POST", "/api/workflows/"+def+"/start", `{"input":{"mode":"`+mode+`"}}`)
				if s != http.StatusCreated {
					t.Fatalf("start %s = %d %s", mode, s, b)
				}
				var st struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal([]byte(b), &st)
				return st.ID
			}

			for _, mode := range []string{"promise", "signal", "sleep"} {
				id := start(mode)
				r := parked(id, time.Time{})
				t.Logf("%s / %s: parked, next_wake_at = %s (%.1f years ahead)", c.name, mode, r.NextWakeAt.UTC().Format(time.RFC3339), time.Until(r.NextWakeAt).Hours()/24/365)
				if c.name == "mysql" {
					want := time.Date(2038, time.January, 1, 0, 0, 0, 0, time.UTC)
					if !r.NextWakeAt.Equal(want) {
						t.Errorf("mysql / %s: next_wake_at = %s; want the cap %s", mode, r.NextWakeAt.UTC(), want)
					}
					// The capped wake FIRES: force next_wake_at to now. The run must be claimed, re-read its wait and re-park at the cap, not fail and not complete.
					forced := time.Now()
					if _, err := owner.Exec(`UPDATE cleat_00000000_0000_0000_0000_000000000000.workflow_instances SET next_wake_at = NOW(6) WHERE id = ?`, id); err != nil {
						t.Fatalf("forcing the wake: %v", err)
					}
					re := parked(id, forced)
					if re.Status == "done" {
						t.Fatalf("mysql / %s: the capped wake completed the run", mode)
					}
					t.Logf("mysql / %s: after the forced wake the run re-parked at %s", mode, re.NextWakeAt.UTC().Format(time.RFC3339))
					// And the wait still works afterwards.
					switch mode {
					case "promise":
						_, pb := do("GET", "/api/workflows/"+id+"/promises", "")
						var ps []struct {
							PromiseID string `json:"promise_id"`
						}
						_ = json.Unmarshal([]byte(pb), &ps)
						if len(ps) != 1 {
							t.Fatalf("promises = %s", pb)
						}
						if s, b := do("POST", "/api/workflows/"+id+"/promises/"+ps[0].PromiseID+"/resolve", `{"result":"{\"ok\":true}"}`); s != http.StatusOK {
							t.Fatalf("resolve = %d %s", s, b)
						}
					case "signal":
						if s, b := do("POST", "/api/workflows/"+id+"/signal", `{"signal_name":"go","payload":"{}"}`); s != http.StatusOK && s != http.StatusAccepted && s != http.StatusCreated {
							t.Fatalf("signal = %d %s", s, b)
						}
					}
					if mode != "sleep" {
						done := false
						for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline) && !done; time.Sleep(400 * time.Millisecond) {
							fr, _ := getRun(id)
							done = fr.Status == "done"
						}
						if !done {
							fr, raw := getRun(id)
							t.Errorf("mysql / %s: the run did not complete after the wait was satisfied (status %s): %s", mode, fr.Status, raw)
						}
					}
				}
			}
		})
	}
}
