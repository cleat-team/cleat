package main

// cleat#4618, end to end on the real binary on MySQL. ResolvePromise wrote the promise and then woke the run in a SEPARATE autocommit statement whose error was discarded, so a wake that failed
// left a settled promise whose run was not woken: measured, the API answered {"status":"resolved"} and the run resumed only at its await's own deadline, because the claim predicate is
// `next_wake_at <= NOW(6)` and nothing else reads promise state. The promise write and the wake are now one transaction and the wake's error is returned, so:
//
//   - CONTROL: with no fault the same call answers 200 and the run completes (a harness that could not see a completion would pass everything below);
//   - FAULT: a trigger in the tenant database fails exactly the promise_seq bump. The API must NOT answer 200, the promise must still be pending, and the run must not have completed;
//   - and once the trigger is gone the same resolve works and the run completes, which is what a caller who was told "failed" can now do.
//
// The trigger goes in the TENANT database (cleat_00000000_...), which is where the worker keeps the rows; the scratch database the harness creates is not the one it writes to.
// PostgreSQL and SQL Server already ran both statements in one transaction and return the wake's error (engine/a_combined_update_outcome_is_atomic_on_every_dialect_test.go).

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

func TestASettledPromiseWhoseWakeFailedIsNotAnsweredAsResolvedOnMySQL(t *testing.T) {
	dialects := []deployDialect{{"mysql", "CLEAT_TEST_MYSQL", "mysql"}}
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
			cb := exec.Command("go", "run", "./cmd/cleat", "build", "--target", "go", "-o", wasmDir, "./testdata/promisewait")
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

			const def = "promise-wait"
			pl, _ := json.Marshal(map[string]string{"name": def, "wasm_bytes_base64": base64.StdEncoding.EncodeToString(wasmBytes)})
			if s, b := do("POST", "/api/definitions", string(pl)); s != http.StatusCreated && s != http.StatusOK {
				t.Fatalf("PRECONDITION FAILED: deploying %s = %d %s", def, s, b)
			}
			type run struct {
				Status     string    `json:"status"`
				AssignedTo string    `json:"assigned_to"`
				NextWakeAt time.Time `json:"next_wake_at"`
			}
			getRun := func(id string) run {
				_, b := do("GET", "/api/workflows/"+id, "")
				var r run
				_ = json.Unmarshal([]byte(b), &r)
				return r
			}
			promiseStatus := func(id, promiseID string) string {
				_, b := do("GET", "/api/workflows/"+id+"/promises", "")
				var ps []struct {
					PromiseID string `json:"promise_id"`
					Status    string `json:"status"`
				}
				_ = json.Unmarshal([]byte(b), &ps)
				for _, p := range ps {
					if p.PromiseID == promiseID {
						return p.Status
					}
				}
				return "<absent>"
			}
			// startParked starts a run and waits until it is parked on its gate promise: not running, and woken only by its deadline, which is minutes away.
			startParked := func() (runID, promiseID string) {
				s, b := do("POST", "/api/workflows/"+def+"/start", `{"input":{}}`)
				if s != http.StatusCreated {
					t.Fatalf("start = %d %s", s, b)
				}
				var st struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal([]byte(b), &st)
				for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(400 * time.Millisecond) {
					r := getRun(st.ID)
					_, pb := do("GET", "/api/workflows/"+st.ID+"/promises", "")
					var ps []struct {
						PromiseID   string `json:"promise_id"`
						PromiseName string `json:"promise_name"`
					}
					_ = json.Unmarshal([]byte(pb), &ps)
					if r.Status == "ready" && r.AssignedTo == "" && time.Until(r.NextWakeAt) > 60*time.Second && len(ps) == 1 && ps[0].PromiseName == "gate" {
						return st.ID, ps[0].PromiseID
					}
				}
				_, rb := do("GET", "/api/workflows/"+st.ID, "")
				t.Fatalf("run %s never parked on its gate promise; run=%s\n%s", st.ID, rb, tail(out.String(), 2500))
				return "", ""
			}
			waitDone := func(id string, within time.Duration) bool {
				for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(400 * time.Millisecond) {
					if getRun(id).Status == "done" {
						return true
					}
				}
				return false
			}
			resolve := func(id, promiseID string) (int, string) {
				return do("POST", "/api/workflows/"+id+"/promises/"+promiseID+"/resolve", `{"result":"{\"ok\":true}"}`)
			}

			// CONTROL: no fault.
			a, pa := startParked()
			if s, b := resolve(a, pa); s != http.StatusOK {
				t.Fatalf("CONTROL: resolve = %d %s", s, b)
			}
			if !waitDone(a, 30*time.Second) {
				t.Fatalf("CONTROL FAILED: the run did not complete after its promise was resolved with a working wake (status %s)", getRun(a).Status)
			}

			// FAULT: a trigger in the tenant database fails exactly the wake statement.
			b, pb := startParked()
			// The tenant database is SERVER-WIDE ("cleat_" + the tenant id), not per scratch database, so an unscoped trigger would fail every default-tenant promise wake on this MySQL
			// instance while it exists, other sessions' runs included, and a harness timeout would leak it. It fires for THIS run only (cleat-review, #4627), and is dropped first
			// as well as last.
			const trigger = "cleat_00000000_0000_0000_0000_000000000000.zz_4618_fail_wake"
			if _, err := owner.Exec(`DROP TRIGGER IF EXISTS ` + trigger); err != nil {
				t.Fatalf("dropping a stale trigger: %v", err)
			}
			if _, err := owner.Exec(`CREATE TRIGGER ` + trigger + ` BEFORE UPDATE ON cleat_00000000_0000_0000_0000_000000000000.workflow_instances FOR EACH ROW
				BEGIN IF NEW.id = '` + b + `' AND NEW.promise_seq <> OLD.promise_seq THEN SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'injected wake failure'; END IF; END`); err != nil {
				t.Fatalf("creating the failure trigger: %v", err)
			}
			defer owner.Exec(`DROP TRIGGER IF EXISTS ` + trigger)
			s, body := resolve(b, pb)
			if s == http.StatusOK {
				t.Errorf("the API answered %d %s although the wake failed: the caller is told the promise is resolved and the run is not woken", s, body)
			}
			if st := promiseStatus(b, pb); st != "pending" {
				t.Errorf("the promise is %q after a failed wake; want pending (the settle rolled back with it)", st)
			}
			if waitDone(b, 8*time.Second) {
				t.Errorf("the run completed although the wake failed")
			}

			// RECOVERY: the fault gone, the same call works and the run completes.
			if _, err := owner.Exec(`DROP TRIGGER IF EXISTS ` + trigger); err != nil {
				t.Fatalf("dropping the trigger: %v", err)
			}
			if s, rb := resolve(b, pb); s != http.StatusOK {
				t.Fatalf("RECOVERY: resolving again after the fault was removed = %d %s", s, rb)
			}
			if !waitDone(b, 30*time.Second) {
				t.Errorf("RECOVERY: the run did not complete after the retry (status %s)", getRun(b).Status)
			}
		})
	}
}
