package contractsuite

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Copied from engine.DefaultTenantUUID (engine/store_interface.go).
const defaultTenantUUID = "00000000-0000-0000-0000-000000000000"

type client struct {
	baseURL, apiKey string
	logs            func() string
}

type runWire struct {
	ID                    string `json:"id"`
	Status                string `json:"status"`
	Result                string `json:"result"`
	Error                 string `json:"error"`
	ErrorCode             string `json:"error_code"`
	DefVersion            int    `json:"def_version"`
	CancellationRequested bool   `json:"cancellation_requested"`
	TenantID              string `json:"tenant_id"`
}

type startOpts struct {
	idempotencyKey, concurrencyKey, entryPoint string
}

func newClient(t *testing.T, baseURL, apiKey string) *client {
	t.Helper()
	if apiKey == "" {
		t.Fatal("contract client requires a bearer key")
	}
	return &client{baseURL: strings.TrimRight(baseURL, "/"), apiKey: apiKey}
}

func newClientForWorker(t *testing.T, baseURL, apiKey string, w *workerProc) *client {
	t.Helper()
	c := newClient(t, baseURL, apiKey)
	c.logs = func() string { return w.logTail(40) }
	return c
}

func (c *client) request(t *testing.T, ctx context.Context, method, path string, input any, idempotencyKey string) (int, []byte, error) {
	t.Helper()
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			t.Fatalf("encoding %s %s: %v", method, path, err)
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		t.Fatalf("creating %s %s: %v", method, path, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	resp, err := localHTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, data, err
}

func (c *client) do(t *testing.T, method, path string, input any, idempotencyKey string) (int, []byte) {
	t.Helper()
	status, body, err := c.request(t, context.Background(), method, path, input, idempotencyKey)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	if status < 200 || status >= 300 {
		t.Logf("%s %s returned %d: %s", method, path, status, body)
	}
	return status, body
}

func decodeReply(t *testing.T, status int, body []byte, out any) {
	t.Helper()
	if status >= 200 && status < 300 {
		if err := json.Unmarshal(body, out); err != nil {
			t.Fatalf("decoding HTTP %d response: %v\n%s", status, err, body)
		}
	}
}

func (c *client) deploy(t *testing.T, name, wasmPath, version string) (int, string) {
	t.Helper()
	wasm, err := os.ReadFile(wasmPath)
	if err != nil {
		t.Fatal(err)
	}
	// encoding/json marshals the wasm byte slice as base64.
	input := map[string]any{"name": name, "wasm_bytes_base64": wasm}
	if version != "" {
		n, err := strconv.Atoi(version)
		if err != nil {
			t.Fatalf("invalid definition version %q: %v", version, err)
		}
		input["version"] = n
	}
	status, body := c.do(t, http.MethodPost, "/api/definitions", input, "")
	var reply struct {
		Version *int `json:"version"`
	}
	decodeReply(t, status, body, &reply)
	if reply.Version == nil {
		return status, ""
	}
	return status, strconv.Itoa(*reply.Version)
}

func (c *client) start(t *testing.T, name string, input any, o startOpts) (status int, runID string, replay bool, body []byte) {
	t.Helper()
	req := struct {
		Input          any    `json:"input"`
		EntryPoint     string `json:"entry_point,omitempty"`
		ConcurrencyKey string `json:"concurrency_key,omitempty"`
	}{input, o.entryPoint, o.concurrencyKey}
	status, body = c.do(t, http.MethodPost, runPath(name)+"/start", req, o.idempotencyKey)
	var reply struct {
		ID     string `json:"id"`
		Replay bool   `json:"idempotent_replay"`
	}
	decodeReply(t, status, body, &reply)
	return status, reply.ID, reply.Replay, body
}

func runPath(id string) string { return "/api/workflows/" + url.PathEscape(id) }

func (c *client) get(t *testing.T, runID string) (int, runWire) {
	t.Helper()
	status, body := c.do(t, http.MethodGet, runPath(runID), nil, "")
	var run runWire
	decodeReply(t, status, body, &run)
	return status, run
}

func (c *client) list(t *testing.T) (int, []runWire) {
	t.Helper()
	status, body := c.do(t, http.MethodGet, "/api/workflows", nil, "")
	var runs []runWire
	decodeReply(t, status, body, &runs)
	return status, runs
}

func (c *client) query(t *testing.T, runID, key string) (int, string) {
	t.Helper()
	status, body := c.do(t, http.MethodGet, runPath(runID)+"/query?key="+url.QueryEscape(key), nil, "")
	var reply struct {
		Value string `json:"value"`
	}
	decodeReply(t, status, body, &reply)
	return status, reply.Value
}

func (c *client) signal(t *testing.T, runID, signalName, payload string) int {
	t.Helper()
	status, _ := c.do(t, http.MethodPost, runPath(runID)+"/signal", map[string]string{
		"signal_name": signalName, "payload": payload,
	}, "")
	return status
}

func (c *client) cancel(t *testing.T, runID, reason string) int {
	t.Helper()
	status, _ := c.do(t, http.MethodPost, runPath(runID)+"/cancel", map[string]string{"reason": reason}, "")
	return status
}

func (c *client) cancelPreemptive(t *testing.T, runID, reason string) int {
	t.Helper()
	status, _ := c.do(t, http.MethodPost, runPath(runID)+"/cancel", map[string]any{"reason": reason, "preemptive": true}, "")
	return status
}

func (c *client) openapi(t *testing.T) (int, []byte) {
	t.Helper()
	return c.do(t, http.MethodGet, "/api/openapi.json", nil, "")
}

func (c *client) waitForTerminal(t *testing.T, runID string, budget time.Duration) runWire {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	var lastBody []byte
	var lastStatus int
	for {
		status, body, err := c.request(t, ctx, http.MethodGet, runPath(runID), nil, "")
		if err == nil {
			lastStatus, lastBody = status, body
			var run runWire
			decodeReply(t, status, body, &run)
			// Keep in sync with isSettledStatus in engine/status_vocabulary.go.
			switch run.Status {
			case "done", "failed", "dead_lettered", "terminated", "cancelled":
				return run
			}
		}
		select {
		case <-ctx.Done():
			var logs string
			if c.logs != nil {
				logs = "\nWorker log tail:\n" + c.logs()
			}
			t.Fatalf("run %s did not settle within %s. Last response HTTP %d: %s (request error: %v)%s",
				runID, budget, lastStatus, lastBody, err, logs)
		case <-tick.C:
		}
	}
}
