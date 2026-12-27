package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// cleat#3892, on top of cleat#3584/#3581: the dashboard renders plugin_input and
// plugin_output of an llm.chat call, which hold the whole prompt and completion.
// The dashboard does no redaction of its own -- it shows what /history serves --
// so this is the test that says what that is.
//
// WHAT IS AND IS NOT COVERED, measured by the planted values below rather than
// assumed: engine.Redact rewrites a value under a secret-looking JSON KEY, and a
// string value that is WHOLLY a JWT. A secret typed into free prompt text
// ("my key is ...") is under the key `content` and is not rewritten. The planted
// values therefore sit under a key (password, api_key) or are a whole-value JWT
// (a message content, and a plugin_error that is not JSON at all).
//
// The two planted literals are the ones .gitleaks.toml already allowlists by
// exact value (engine/redact_test.go and the egress tests use them), so a
// scanner stays live for every other value.
const (
	plantedKey = "sk-live-SECRET123"
	plantedJWT = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1c2VyMTIzIn0.a1b2c3d4e5f6g7h8i9j0"

	// What the dashboard test (web/src/components/EventTimeline.test.ts) renders.
	// Regenerate with CLEAT_WRITE_PLUGIN_CALL_REDACTION_FIXTURE=1 (see the test).
	// The file is outside this package's directory, so `go test` does not cache
	// on it: after editing it, run with -count=1 or a "(cached)" result is stale.
	pluginCallRedactedFixture = "../../web/src/lib/fixtures/plugin-call-planted.redacted.json"
)

// llmChatInput is the shape plugins/llm records for a chat call.
var llmChatInput = `{"provider":"openai","model":"gpt-4o-mini","messages":[` +
	`{"role":"system","content":"You are an operations agent."},` +
	`{"role":"user","content":"` + plantedJWT + `"}],` +
	`"metadata":{"password":"` + plantedKey + `"}}`

// llmChatOutput is providers.ChatOutput's shape, plus an api_key an echoing
// provider might carry. usage, cost and model are what the dashboard's cost
// panel reads, and must come through redaction untouched.
var llmChatOutput = `{"choices":[{"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}],` +
	`"usage":{"prompt_tokens":120,"completion_tokens":30,"total_tokens":150},` +
	`"cost":0.0123,"model":"gpt-4o-mini","api_key":"` + plantedKey + `"}`

func llmPluginCallRecords() []engine.EventRecord {
	return []engine.EventRecord{
		{
			Step: 0, EventType: engine.EventTypePluginCall, PluginName: "llm", PluginFunc: "chat",
			PluginInput: llmChatInput, PluginOutput: llmChatOutput,
		},
		// A failed call: no output, and an error that is not JSON at all, so it
		// takes the whole-string branch of Redact.
		{
			Step: 1, EventType: engine.EventTypePluginCall, PluginName: "llm", PluginFunc: "chat",
			PluginInput: llmChatInput, PluginError: plantedJWT,
		},
	}
}

func llmHistoryServer() *apiServer {
	ms := &mockStore{}
	ms.getWorkflowByIDFn = func(context.Context, string) (*engine.WorkflowInstance, error) {
		return &engine.WorkflowInstance{ID: "wf-1", Status: "done"}, nil
	}
	ms.countEventHistoryFn = func(context.Context, string) (int, error) { return 2, nil }
	ms.loadEventHistoryPaginatedFn = func(context.Context, string, int, int) ([]engine.EventRecord, error) {
		return llmPluginCallRecords(), nil
	}
	return newTestAPIServer(ms)
}

func TestTheHistoryAPIRedactsAnLLMPluginCall(t *testing.T) {
	// CONTROL: each planted body is one Redact really rewrites. Without this a
	// body redaction leaves alone passes every assertion below for free.
	for name, body := range map[string]string{
		"plugin_input": llmChatInput, "plugin_output": llmChatOutput, "plugin_error (not JSON)": plantedJWT,
	} {
		got := engine.Redact(body)
		if got == body || strings.Contains(got, plantedKey) || strings.Contains(got, plantedJWT) {
			t.Fatalf("CONTROL: engine.Redact does not rewrite the planted value in %s (got %s), so this test would say nothing about redaction", name, got)
		}
	}

	api := llmHistoryServer()
	rec := httptest.NewRecorder()
	api.handleWorkflows(rec, httptest.NewRequest(http.MethodGet, "/api/workflows/wf-1/history", nil))
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}

	// Neither planted value contains a character JSON escapes, so a substring
	// test over the raw body is exact for them.
	raw := rec.Body.String()
	for _, secret := range []string{plantedKey, plantedJWT} {
		if strings.Contains(raw, secret) {
			t.Errorf("the history API served a planted secret in an llm plugin_call:\n%s", raw)
		}
	}
	if !strings.Contains(raw, "[REDACTED]") {
		t.Errorf("the served body shows no [REDACTED] marker, so nothing was redacted:\n%s", raw)
	}

	// Decode before looking inside plugin_output: it is a JSON string inside a
	// JSON document, so its quotes are escaped in the raw bytes.
	var served []engine.EventRecord
	if err := json.Unmarshal(rec.Body.Bytes(), &served); err != nil || len(served) != 2 {
		t.Fatalf("decode: %v (%d records)", err, len(served))
	}
	for _, r := range served {
		if r.PluginName != "llm" || r.PluginFunc != "chat" || r.EventType != engine.EventTypePluginCall {
			t.Errorf("redaction changed the identity of step %d: %s %s.%s", r.Step, r.EventType, r.PluginName, r.PluginFunc)
		}
	}

	var out struct {
		Usage struct {
			PromptTokens int `json:"prompt_tokens"`
		} `json:"usage"`
		Cost  float64 `json:"cost"`
		Model string  `json:"model"`
	}
	if err := json.Unmarshal([]byte(served[0].PluginOutput), &out); err != nil {
		t.Fatalf("the served plugin_output is no longer JSON: %v\n%s", err, served[0].PluginOutput)
	}
	// The cost panel reads exactly these; redaction must not eat them.
	if out.Usage.PromptTokens != 120 || out.Cost != 0.0123 || out.Model != "gpt-4o-mini" {
		t.Errorf("redaction changed what the cost panel reads: %+v", out)
	}
	var in struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal([]byte(served[0].PluginInput), &in); err != nil || in.Model != "gpt-4o-mini" {
		t.Errorf("the served plugin_input lost its model: %v %+v", err, in)
	}
	if served[1].PluginError == plantedJWT || served[1].PluginError == "" {
		t.Errorf("plugin_error = %q, want the JWT redacted but the field kept", served[1].PluginError)
	}
}

// The dashboard's planted-secret test renders THIS served body, so what it shows
// is what the API serves rather than a hand-written approximation of it. A file
// that has drifted from the API fails here, with the command that rewrites it.
func TestTheHistoryAPIRedactsAnLLMPluginCall_ServedBodyMatchesTheDashboardFixture(t *testing.T) {
	api := llmHistoryServer()
	rec := httptest.NewRecorder()
	api.handleWorkflows(rec, httptest.NewRequest(http.MethodGet, "/api/workflows/wf-1/history", nil))
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var served any
	if err := json.Unmarshal(rec.Body.Bytes(), &served); err != nil {
		t.Fatal(err)
	}

	file := filepath.FromSlash(pluginCallRedactedFixture)
	if os.Getenv("CLEAT_WRITE_PLUGIN_CALL_REDACTION_FIXTURE") != "" {
		b, err := json.MarshalIndent(served, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	rawFile, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("no fixture at %s (%v): the dashboard's planted-secret test has nothing to render.\n"+
			"write it: CLEAT_WRITE_PLUGIN_CALL_REDACTION_FIXTURE=1 go test ./cmd/cleat-worker/ -run TestTheHistoryAPIRedactsAnLLMPluginCall", file, err)
	}
	var want any
	if err := json.Unmarshal(rawFile, &want); err != nil {
		t.Fatalf("%s is not valid JSON: %v", file, err)
	}
	if !reflect.DeepEqual(served, want) {
		t.Errorf("%s differs from what /history serves for the planted llm plugin_call records.\n"+
			"rewrite it: CLEAT_WRITE_PLUGIN_CALL_REDACTION_FIXTURE=1 go test ./cmd/cleat-worker/ -run TestTheHistoryAPIRedactsAnLLMPluginCall -count=1", file)
	}
}
