package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/plugins/llm"
)

// cleat#3891. llm.embed used to register Idempotent AND SameValueOnReplay, so
// the replay path discarded the recorded vectors and called the provider again
// on every replay: it paid for the call twice and handed the workflow whatever
// the model said that day.
//
// THE PROVIDER ANSWERS DIFFERENTLY ON EVERY HIT, which is what makes both
// halves of the assertion positive. A provider that returned the same vector
// each time could not tell "served from history" from "re-invoked": the bytes
// would agree either way. Here a re-invoke shows up twice -- as a second hit,
// and as call 2's vector where call 1's was recorded.
//
// THE REAL REGISTRATION is used, through appFuncRegistry, which is the adapter
// the engine hands a plugin. A test that built its own ReplayPolicy would
// assert the engine and say nothing about what llm declares.
type embedProviderFake struct {
	srv  *httptest.Server
	hits atomic.Int64
}

func newEmbedProviderFake(t *testing.T) *embedProviderFake {
	t.Helper()
	f := &embedProviderFake{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := float64(f.hits.Add(1))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data":  []map[string]any{{"embedding": []float64{n, n + 0.5, n + 0.25}, "index": 0}},
			"usage": map[string]int{"prompt_tokens": 1, "total_tokens": 1},
		})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

type embedTestSecrets struct{}

func (embedTestSecrets) Get(_ context.Context, name string) (string, error) {
	if name == "llm.providers.openai.api_key" {
		return "sk-test", nil
	}
	return "", fmt.Errorf("embedTestSecrets: %q not set", name)
}

// newEmbedPlugin initialises a real llm plugin against the fake provider.
func newEmbedPlugin(t *testing.T, f *embedProviderFake) *llm.Plugin {
	t.Helper()
	cfg, err := json.Marshal(llm.Config{Providers: map[string]llm.ProviderConfig{
		"openai": {BaseURL: f.srv.URL, Enabled: true, DefaultModel: "test-model"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	p := &llm.Plugin{}
	if err := p.Init(context.Background(), &plugin.Environment{Config: cfg, DeploymentSecrets: embedTestSecrets{}}); err != nil {
		t.Fatalf("llm Init: %v", err)
	}
	return p
}

const embedTestTenant = "3f2b1c00-0000-4000-8000-00000000e3b1"
const embedTestInput = `{"provider":"openai","model":"m","input":["hello"]}`

// callEmbed runs one llm.embed PluginCall on s and returns the output bytes.
func callEmbed(t *testing.T, s *execSession) string {
	t.Helper()
	buf := make([]byte, 4096)
	ctx := ctxWithMem(context.Background(), buf)
	res := s.PluginCall(ctx, nil, "llm", "embed", embedTestInput, 0, uint32(len(buf)))
	if errCode := byte(res & 0xFF); errCode != 0 {
		t.Fatalf("llm.embed PluginCall failed (errCode %d, output %q), so nothing below measures replay",
			errCode, string(buf[:min(len(buf), int(uint64(res)>>40))]))
	}
	n := int(uint64(res) >> 40)
	return string(buf[:n])
}

func TestAReplayedLLMEmbedMakesNoProviderCall(t *testing.T) {
	f := newEmbedProviderFake(t)
	p := newEmbedPlugin(t, f)

	reg := NewPluginRegistry()
	if err := p.RegisterHostFunctions(&appFuncRegistry{pluginName: "llm", registry: reg}); err != nil {
		t.Fatalf("registering llm: %v", err)
	}

	fresh := newTestExecSession()
	fresh.engine.pluginRegistry = reg
	fresh.tenantID = embedTestTenant
	recordedOut := callEmbed(t, fresh)
	if got := f.hits.Load(); got != 1 {
		t.Fatalf("a fresh embed made %d provider hits, want 1", got)
	}
	if len(fresh.history) != 1 || fresh.history[0].PluginOutput != recordedOut {
		t.Fatalf("the fresh call did not record its output: history=%+v", fresh.history)
	}
	rec := fresh.history[0]
	var out struct {
		Data []struct {
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(recordedOut), &out); err != nil || len(out.Data) == 0 ||
		len(out.Data[0].Embedding) == 0 || out.Data[0].Embedding[0] != 1 {
		t.Fatalf("recorded output %q is not call 1's vector (err %v)", recordedOut, err)
	}

	replay := newTestExecSession()
	replay.engine.pluginRegistry = reg
	replay.tenantID = embedTestTenant
	replay.isReplay = true
	replay.history = []EventRecord{rec}
	got := callEmbed(t, replay)
	if hits := f.hits.Load(); hits != 1 {
		t.Errorf("a replayed embed made %d provider hits in total, want 1 (the original).\n\n"+
			"llm.embed is being re-invoked on replay again: it must not set both Idempotent and "+
			"SameValueOnReplay. cleat#3891.", hits)
	}
	if got != recordedOut {
		t.Errorf("replay returned %q, want the recorded %q", got, recordedOut)
	}

	t.Run("CONTROL both flags re-invokes", func(t *testing.T) {
		// A separate registry: RegisterWithPolicy refuses a duplicate llm/embed.
		// This proves the harness can see a live call at all, so the single hit
		// above is a measurement and not an absence.
		cf := newEmbedProviderFake(t)
		cp := newEmbedPlugin(t, cf)
		creg := NewPluginRegistry()
		if err := creg.RegisterWithPolicy("llm", "embed", cpEmbed(cp), ReplayPolicy{Idempotent: true, SameValueOnReplay: true}, nil); err != nil {
			t.Fatal(err)
		}
		cs := newTestExecSession()
		cs.engine.pluginRegistry = creg
		cs.tenantID = embedTestTenant
		first := callEmbed(t, cs)
		rs := newTestExecSession()
		rs.engine.pluginRegistry = creg
		rs.tenantID = embedTestTenant
		rs.isReplay = true
		rs.history = []EventRecord{cs.history[0]}
		second := callEmbed(t, rs)
		if hits := cf.hits.Load(); hits != 2 {
			t.Errorf("the control made %d hits, want 2: the harness cannot see a live replay call", hits)
		}
		if second == first {
			t.Errorf("the control replay returned the recorded bytes, so it did not re-invoke")
		}
	})
}

// cpEmbed reaches llm's embed through a one-function registry built the real
// way, so the control calls the same function the real registration does.
func cpEmbed(p *llm.Plugin) plugin.PluginFunc {
	var fn plugin.PluginFunc
	_ = p.RegisterHostFunctions(&captureEmbedRegistry{out: &fn})
	return fn
}

type captureEmbedRegistry struct{ out *plugin.PluginFunc }

func (c *captureEmbedRegistry) Register(opts plugin.FuncOptions, fn plugin.PluginFunc) error {
	if opts.Name == "embed" {
		*c.out = fn
	}
	return nil
}
