package main

// cleat#4544. The Python SDK's CleatClient could not start a workflow (405), signal one (404) or authenticate (no key at all), and nothing noticed:
// it had no test that reached a worker, so it stayed as it was written while the routes moved. This is that test.
//
// It boots the REAL binary on a migrated database under the default --require-auth, mints a real API key, deploys a real guest
// (testdata/clientroundtrip, built with `cleat build`), and runs python-sdk/tests/live/drive_client.py, which drives CleatClient through start, an idempotency
// key, status, published state, list, update (waiting for the handler), a refusing handler, retry on a pending update, a signal, a promise resolved from outside, and
// the error statuses. The worker is not mocked and no route is stubbed: a route the client gets wrong is a 404 or 405 from the worker's own table.
//
// Single dialect (PostgreSQL): the client speaks HTTP, and what differs per database is behind the worker.
//
// THE CONTROLS. The driver's first step asserts a client with no key is refused 401, so every later success is the key working. Its idempotency step needs the key
// to travel in a header (a body field is ignored by the worker, and the repeat would then be a second run). A wrong request shape gets its own refusal, shown below
// against the same worker, so a client edited back to the old shapes would be caught for a reason that can be read.
//
// SKIPS. No Python 3.10 or later on PATH (the SDK's floor), or no PostgreSQL DSN. Both are environmental; the Python one is named in the skip message.

import (
	"bytes"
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

	_ "github.com/lib/pq"
)

// pythonForTheSDK returns a Python interpreter at least 3.10 (the SDK's floor), or "".
func pythonForTheSDK(t *testing.T) string {
	t.Helper()
	candidates := []string{"python3.13", "python3.12", "python3.11", "python3.10", "python3"}
	if v := os.Getenv("CLEAT_TEST_PYTHON"); v != "" {
		candidates = []string{v}
	}
	for _, c := range candidates {
		path, err := exec.LookPath(c)
		if err != nil {
			continue
		}
		out, err := exec.Command(path, "-c", "import sys; print(int(sys.version_info >= (3, 10)))").Output()
		if err == nil && strings.TrimSpace(string(out)) == "1" {
			return path
		}
	}
	return ""
}

func TestAPythonClientWorksAgainstARealWorker(t *testing.T) {
	c := deployDialect{"postgres", "CLEAT_TEST_POSTGRES", "postgres"}
	if c.admin() == "" {
		t.Skip("CLEAT_TEST_POSTGRES not set")
	}
	python := pythonForTheSDK(t)
	if python == "" {
		t.Skip("no Python 3.10 or later on PATH (the Python SDK's floor); set CLEAT_TEST_PYTHON to one")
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

	// The guest, built the way a user builds one.
	wasmDir := t.TempDir()
	cleatBuild := exec.Command("go", "run", "./cmd/cleat", "build", "--target", "go", "-o", wasmDir, "./testdata/clientroundtrip")
	cleatBuild.Dir = repoRoot
	if out, err := cleatBuild.CombinedOutput(); err != nil {
		t.Fatalf("cleat build: %v\n%s", err, out)
	}
	wasmFiles, _ := filepath.Glob(filepath.Join(wasmDir, "*.wasm"))
	if len(wasmFiles) != 1 {
		t.Fatalf("PRECONDITION FAILED: cleat build produced %d .wasm files in %s, want 1", len(wasmFiles), wasmDir)
	}
	wasmBytes, err := os.ReadFile(wasmFiles[0])
	if err != nil {
		t.Fatal(err)
	}

	ownerDSN, owner := deployScratch(t, c)
	if code, out := runWorker(t, bin, nil, "--driver=postgres", "--db="+ownerDSN, "--migrate-only"); code != 0 {
		t.Fatalf("--migrate-only exited %d:\n%s", code, out)
	}
	dsn := pgAppRoleDSN(t, owner, ownerDSN)

	// A real key, minted the way an operator mints one, for the default tenant.
	code, minted := runWorker(t, bin, nil, "--driver=postgres", "--db="+ownerDSN, "--generate-api-key", "00000000-0000-0000-0000-000000000000")
	if code != 0 {
		t.Fatalf("--generate-api-key exited %d:\n%s", code, minted)
	}
	m := regexp.MustCompile(`(?m)^Key:\s*(\S+)`).FindStringSubmatch(minted)
	if m == nil {
		t.Fatalf("PRECONDITION FAILED: --generate-api-key printed no `Key:` line:\n%s", minted)
	}
	apiKey := m[1]

	cmd := exec.Command(bin, "--driver=postgres", "--db="+dsn, "--migrate-db="+ownerDSN, "--api-addr=127.0.0.1:0")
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
		req, err := http.NewRequest(method, base+path, rd)
		if err != nil {
			t.Fatal(err)
		}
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

	const defName = "client-roundtrip"
	payload, _ := json.Marshal(map[string]string{"name": defName, "wasm_bytes_base64": base64.StdEncoding.EncodeToString(wasmBytes)})
	if status, body := do("POST", "/api/definitions", string(payload)); status != http.StatusCreated && status != http.StatusOK {
		t.Fatalf("PRECONDITION FAILED: deploying %s = %d %s", defName, status, body)
	}

	// The request shapes the client used before the fix are refused by this worker, for the reasons the issue records. If a worker ever accepted them the
	// driver below would stop being able to tell a client that regressed to them.
	if status, _ := do("POST", "/api/workflows", `{"workflow_name":"`+defName+`","input":{}}`); status != http.StatusMethodNotAllowed {
		t.Errorf("CONTROL: POST /api/workflows = %d, want 405 (the route is POST /api/workflows/{name}/start)", status)
	}
	if status, _ := do("POST", "/api/workflows/00000000-0000-0000-0000-000000000001/signal/done", `{}`); status != http.StatusNotFound {
		t.Errorf("CONTROL: POST .../signal/{name} = %d, want 404 (the route is POST .../signal with the name in the body)", status)
	}

	// A "/" in a name is ONE segment (cleat#5032): the routes split the ENCODED path, so "a%2Fb" reaches handleStartWorkflow with the name "a/b". Until that fix net/http
	// decoded %2F before the split and the request was read as the segments a, b, which is why the client's CleatClient._seg refuses such a name; that refusal is the SDK's
	// own and is not changed here.
	//
	// THE STATUS ALONE CANNOT SAY IT: both readings are 404. A worker that reaches handleStartWorkflow(..., "a/b") answers 404 "workflow definition not found"; one that splits
	// matches no route and answers 404 "not found". So the body is the discriminator, and the known-positive for it is an unknown name that does reach the start handler,
	// which must say "definition".
	status, plain := do("POST", "/api/workflows/no-such-definition/start", `{"input":{}}`)
	if status != http.StatusNotFound || !strings.Contains(plain, "definition") {
		t.Fatalf("CONTROL: an unknown name that reaches the start handler = %d %q, want 404 naming the definition; the %%2F reading below cannot be told from it otherwise", status, plain)
	}
	if status, body := do("POST", "/api/workflows/a%2Fb/start", `{"input":{}}`); status != http.StatusNotFound || !strings.Contains(body, "definition") {
		t.Errorf("POST /api/workflows/a%%2Fb/start = %d %q, want 404 naming the definition: a %%2F stays inside its segment, so the request reaches the start handler with the name a/b", status, body)
	}

	drive := exec.Command(python, "-I", filepath.Join(repoRoot, "python-sdk", "tests", "live", "drive_client.py"))
	drive.Env = append(os.Environ(),
		"CLEAT_URL="+base,
		"CLEAT_API_KEY="+apiKey,
		"CLEAT_DEF="+defName,
		"CLEAT_TAG=t4544-"+strings.ReplaceAll(time.Now().Format("150405.000"), ".", ""),
	)
	var driven bytes.Buffer
	drive.Stdout, drive.Stderr = &driven, &driven
	runErr := make(chan error, 1)
	go func() { runErr <- drive.Run() }()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("drive_client.py failed: %v\n%s\n--- worker output (tail) ---\n%s", err, driven.String(), tail(out.String(), 4000))
		}
	case <-time.After(3 * time.Minute):
		_ = drive.Process.Kill()
		t.Fatalf("drive_client.py did not finish in 3 minutes:\n%s\n--- worker output (tail) ---\n%s", driven.String(), tail(out.String(), 4000))
	}

	// What the driver reports it checked, by name. A driver that exited 0 having skipped a step would otherwise read as a pass.
	for _, step := range []string{
		"a request without a key is 401",
		"start_workflow, and its idempotency key",
		"get_workflow_status",
		"get_query_state and query",
		"list",
		"list with the state operators and include_state",
		"list_page, oldest first, by cursor",
		"start_workflow_result carries created_at and status",
		"update, and send_update",
		"a handler's refusal raises UpdateRejected",
		"retry_if_pending",
		"send_signal",
		"resolve_promise",
		"an update to a finished run is a 409",
		"a signal to an unknown run is 404",
		"DONE",
	} {
		if !strings.Contains(driven.String(), step) {
			t.Errorf("the driver's output does not mention %q, so that check did not run:\n%s", step, driven.String())
		}
	}
}
