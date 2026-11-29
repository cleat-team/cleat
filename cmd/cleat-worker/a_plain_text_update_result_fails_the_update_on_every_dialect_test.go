package main

// cleat#4611, end to end on the real binary: an update handler that returns plain text (not a JSON document) used to make the host's write of the outcome fail, log it and answer
// the guest "success"; the request stayed pending, the SDK's dispatch loop polled it again and ran the handler again (measured on release/v0.6.1 + PostgreSQL: about 88 runs a second,
// the caller's promise pending for the whole 400 s). Now the update FAILS, with a message that names the rule, and the same message on every dialect, because the host decides it before
// any store is asked (PostgreSQL's jsonb and the MySQL and SQL Server CHECK constraints each say it differently).
//
// Per dialect, through the worker's HTTP API with a minted key and a real guest (testdata/updateresultswait), one run, two updates:
//
//   - `json` (a JSON result) is the control: the caller's promise resolves, so the harness can see a normal completion;
//   - `plain` (the text `done`): the caller's promise is REJECTED with the rule's message, and
//   - the run is still alive afterwards: a `done` signal ends it normally and it reports that its handlers ran EXACTLY twice (once each).
//
// The engine half, with a store whose failures are injected, is engine/a_failed_update_outcome_fails_the_update_test.go.

import (
	"database/sql"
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

func TestAPlainTextUpdateResultFailsTheUpdateOnEveryDialect(t *testing.T) {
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
			cb := exec.Command("go", "run", "./cmd/cleat", "build", "--target", "go", "-o", wasmDir, "./testdata/updateresultswait")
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

			const def = "update-results-wait"
			pl, _ := json.Marshal(map[string]string{"name": def, "wasm_bytes_base64": base64.StdEncoding.EncodeToString(wasmBytes)})
			if s, b := do("POST", "/api/definitions", string(pl)); s != http.StatusCreated && s != http.StatusOK {
				t.Fatalf("PRECONDITION FAILED: deploying %s = %d %s", def, s, b)
			}
			s, b := do("POST", "/api/workflows/"+def+"/start", `{"input":{}}`)
			if s != http.StatusCreated {
				t.Fatalf("start = %d %s", s, b)
			}
			var started struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal([]byte(b), &started)
			runID := started.ID

			type promise struct {
				PromiseName string `json:"promise_name"`
				Status      string `json:"status"`
				Result      string `json:"result"`
				ErrorMsg    string `json:"error_msg"`
			}
			// settled waits for the update's promise to leave pending and returns it.
			settled := func(name string) promise {
				t.Helper()
				var last []promise
				for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
					_, body := do("GET", "/api/workflows/"+runID+"/promises", "")
					last = nil
					_ = json.Unmarshal([]byte(body), &last)
					for _, p := range last {
						if p.PromiseName == "update:"+name && p.Status != "pending" {
							return p
						}
					}
				}
				t.Fatalf("the promise of update %q never left pending (last read: %+v)\n--- worker tail ---\n%s", name, last, tail(out.String(), 3000))
				return promise{}
			}

			// The control: a JSON result resolves. Without this a harness that could not see a completion would pass the rejection below by seeing nothing.
			if s, b := do("POST", "/api/workflows/"+runID+"/update/json", `{}`); s != http.StatusAccepted {
				t.Fatalf("update json = %d %s", s, b)
			}
			if p := settled("json"); p.Status != "resolved" || strings.ReplaceAll(p.Result, " ", "") != `{"ok":true}` {
				t.Fatalf("CONTROL: the json update's promise = %+v; want resolved with {\"ok\":true}", p)
			}

			if s, b := do("POST", "/api/workflows/"+runID+"/update/plain", `{}`); s != http.StatusAccepted {
				t.Fatalf("update plain = %d %s", s, b)
			}
			p := settled("plain")
			const want = `an update handler's result must be a JSON document; got "done"`
			if p.Status != "rejected" || !strings.Contains(p.ErrorMsg, want) {
				t.Errorf("the plain-text update's promise = %+v; want rejected with %q", p, want)
			}

			// The run continues normally, and the handlers ran exactly once each.
			if s, b := do("POST", "/api/workflows/"+runID+"/signal", `{"signal_name":"done","payload":"{}"}`); s != http.StatusOK && s != http.StatusAccepted && s != http.StatusCreated {
				t.Fatalf("signal = %d %s", s, b)
			}
			var final struct {
				Status string `json:"status"`
				Result any    `json:"result"`
			}
			for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
				_, body := do("GET", "/api/workflows/"+runID, "")
				_ = json.Unmarshal([]byte(body), &final)
				if final.Status == "done" || final.Status == "failed" {
					break
				}
			}
			if final.Status != "done" {
				t.Fatalf("the run is %q after the signal; want done (it must continue normally after a failed update)\n--- worker tail ---\n%s", final.Status, tail(out.String(), 3000))
			}
			res, _ := json.Marshal(final.Result)
			if r := strings.ReplaceAll(strings.ReplaceAll(string(res), `\"`, `"`), " ", ""); !strings.Contains(r, `"runs":2`) {
				t.Errorf("the run's result = %s; want the handlers to have run exactly twice (once each)", res)
			}
			if n := strings.Count(out.String(), "complete_update: recording the outcome"); n != 0 {
				t.Errorf("the worker logged %d failed outcome writes; the host's own validation should have kept a plain-text result from reaching the store", n)
			}
		})
	}
}

// appRoleDSNFor returns the DSN of the unprivileged login the worker serves as, per dialect (it refuses to serve as a login that bypasses row-level security).
func appRoleDSNFor(t *testing.T, c deployDialect, owner *sql.DB, ownerDSN string) string {
	t.Helper()
	switch c.name {
	case "postgres":
		return pgAppRoleDSN(t, owner, ownerDSN)
	case "mysql":
		return mysqlAppRoleDSN(t, owner, ownerDSN, true)
	case "mssql":
		return mssqlAppRoleDSN(t, owner, ownerDSN)
	}
	t.Fatalf("no app role for %s", c.name)
	return ""
}
