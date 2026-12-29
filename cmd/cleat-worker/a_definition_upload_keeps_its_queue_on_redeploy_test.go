package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
)

// cleat#4878 S2, queue mapping through a real PostgreSQL store, over HTTP. The handler
// has no empty/non-empty queue rule of its own: it hands the request's value to the
// store's upsert, which is S1's helper. An empty queue on a redeploy keeps the stored
// one; a non-empty one replaces it; a new definition with none gets "default".
//
// Steps are sequential named subtests: each depends on the row the one before left.
func TestARedeployOverHTTPKeepsTheStoredQueueUnlessOneIsSent(t *testing.T) {
	// SuiteTestDB skips when no PostgreSQL DSN is set and fails when one is set but
	// unreachable, so there is no os.Getenv guard here.
	db := testutil.SuiteTestDB(t, "cleat_worker")
	rlsDB := testutil.OpenPostgresRLSTestDB(t, db)
	factory := engine.NewPostgresStoreFactory(rlsDB, "public")

	const tenant = "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa"
	ctx := context.Background()
	defaultStore, _, err := factory.OpenStore(ctx, engine.DefaultTenantUUID)
	if err != nil {
		t.Fatalf("open default store: %v", err)
	}
	api := &apiServer{store: defaultStore, worker: newTestWorker(&mockStore{}), maxBodySize: 1 << 20, factory: factory, requireAuth: true}
	mux := http.NewServeMux()
	registerRoutes(mux, api)
	store, _, err := factory.OpenStore(ctx, tenant)
	if err != nil {
		t.Fatalf("open tenant store: %v", err)
	}

	deployRaw := func(body []byte) (int, string) {
		t.Helper()
		req := asTenant(httptest.NewRequest(http.MethodPost, "/api/definitions", strings.NewReader(string(body))), tenant)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	deploy := func(payload map[string]any) (int, string) {
		t.Helper()
		if _, ok := payload["version"]; !ok {
			payload["version"] = 1
		}
		b, _ := json.Marshal(payload)
		return deployRaw(b)
	}
	bin := func(tail byte) string {
		return base64.StdEncoding.EncodeToString([]byte("\x00asm\x01\x00\x00\x00\x00" + string(rune(tail))))
	}
	state := func(t *testing.T, name string) (q string, hist int, schemas bool, abi, min int) {
		t.Helper()
		d, err := store.GetWorkflowDef(ctx, name, 1)
		if err != nil || d == nil {
			t.Fatalf("GetWorkflowDef(%s): %v, %v", name, d, err)
		}
		h, err := store.LoadWorkflowConfig(ctx, name, 1)
		if err != nil {
			t.Fatalf("LoadWorkflowConfig(%s): %v", name, err)
		}
		return d.TaskQueue, h, len(d.EntryPointSchemas) > 0, d.ABIVersion, d.MinVersion
	}
	absent := func(t *testing.T, name string) {
		t.Helper()
		if defs, err := store.ListWorkflowDefs(ctx, name); err != nil || len(defs) != 0 {
			t.Fatalf("%s: %d definition(s), err %v; a refused upload must write nothing", name, len(defs), err)
		}
	}
	want := func(t *testing.T, code int, body string, wantCode int) {
		t.Helper()
		if code != wantCode {
			t.Fatalf("HTTP %d, want %d: %.300s", code, wantCode, body)
		}
	}

	const def = "q-def"
	oneSchema := map[string]any{"Run": map[string]any{"params": map[string]any{"type": "object"}, "result": map[string]any{"type": "string"}}}

	t.Run("s01_new_definition_carries_queue_history_schemas", func(t *testing.T) {
		code, body := deploy(map[string]any{"name": def, "wasm_bytes_base64": bin(1), "task_queue": "gpu", "max_history_length": 250, "entry_point_schemas": oneSchema})
		want(t, code, body, 201)
		q, h, s, abi, min := state(t, def)
		if q != "gpu" || h != 250 || !s || abi != 1 || min != 1 {
			t.Errorf("queue %q history %d schemas %v abi/min %d/%d, want gpu 250 true 1/1", q, h, s, abi, min)
		}
	})
	t.Run("s02_redeploy_omitting_queue_keeps_it_and_writes_no_history_or_schemas", func(t *testing.T) {
		code, body := deploy(map[string]any{"name": def, "wasm_bytes_base64": bin(1)})
		want(t, code, body, 201)
		q, h, s, _, _ := state(t, def)
		if q != "gpu" || h != 0 || s {
			t.Errorf("queue %q history %d schemas %v, want gpu 0 false (omitted history and schemas write none: the upsert's existing behaviour)", q, h, s)
		}
	})
	t.Run("s03_redeploy_with_empty_queue_keeps_it", func(t *testing.T) {
		code, body := deploy(map[string]any{"name": def, "wasm_bytes_base64": bin(1), "task_queue": ""})
		want(t, code, body, 201)
		if q, _, _, _, _ := state(t, def); q != "gpu" {
			t.Errorf("queue %q, want gpu", q)
		}
	})
	t.Run("s04_redeploy_with_a_queue_replaces_it", func(t *testing.T) {
		code, body := deploy(map[string]any{"name": def, "wasm_bytes_base64": bin(1), "task_queue": "batch"})
		want(t, code, body, 201)
		if q, _, _, _, _ := state(t, def); q != "batch" {
			t.Errorf("queue %q, want batch", q)
		}
	})
	t.Run("s04b_redeploy_with_changed_bytes_and_no_queue_keeps_the_queue", func(t *testing.T) {
		code, body := deploy(map[string]any{"name": def, "wasm_bytes_base64": bin(2)})
		want(t, code, body, 201)
		d, _ := store.GetWorkflowDef(ctx, def, 1)
		if q, _, _, _, _ := state(t, def); q != "batch" || d == nil || d.WASMBytes[len(d.WASMBytes)-1] != 2 {
			t.Errorf("queue %q, new bytes stored: %v; want batch and true", q, d != nil && d.WASMBytes[len(d.WASMBytes)-1] == 2)
		}
	})
	t.Run("s05_new_definition_without_queue_gets_default", func(t *testing.T) {
		code, body := deploy(map[string]any{"name": "q-new", "wasm_bytes_base64": bin(1)})
		want(t, code, body, 201)
		if q, _, _, _, _ := state(t, "q-new"); q != "default" {
			t.Errorf("queue %q, want default", q)
		}
	})
	t.Run("s06_stamped_binary_sets_abi_and_min", func(t *testing.T) {
		b, err := wasm.WriteMetadata([]byte("\x00asm\x01\x00\x00\x00"), &wasm.Metadata{EntryPoints: []string{"run"}, WorkflowName: "q-stamped", WorkflowVersion: 1, ABIVersion: 3, MinCompatibleVersion: 2})
		if err != nil {
			t.Fatal(err)
		}
		code, body := deploy(map[string]any{"name": "q-stamped", "wasm_bytes_base64": base64.StdEncoding.EncodeToString(b)})
		want(t, code, body, 201)
		if _, _, _, abi, min := state(t, "q-stamped"); abi != 3 || min != 2 {
			t.Errorf("abi/min %d/%d, want 3/2", abi, min)
		}
	})
	t.Run("s07_history_over_int32_is_400", func(t *testing.T) {
		code, body := deploy(map[string]any{"name": "q-hist", "wasm_bytes_base64": bin(1), "max_history_length": 2147483648})
		want(t, code, body, 400)
		absent(t, "q-hist")
	})
	t.Run("s08_unreadable_params_is_400", func(t *testing.T) {
		code, body := deploy(map[string]any{"name": "bad-params", "wasm_bytes_base64": bin(1), "entry_point_schemas": map[string]any{"Run": map[string]any{"params": "x"}}})
		want(t, code, body, 400)
		absent(t, "bad-params")
	})
	t.Run("s09_stamp_past_int32_is_stored_as_1", func(t *testing.T) {
		over := int(int64(2147483647) + 1)
		b, err := wasm.WriteMetadata([]byte("\x00asm\x01\x00\x00\x00"), &wasm.Metadata{EntryPoints: []string{"run"}, WorkflowName: "q-over", WorkflowVersion: 1, ABIVersion: over, MinCompatibleVersion: over})
		if err != nil {
			t.Fatal(err)
		}
		code, body := deploy(map[string]any{"name": "q-over", "wasm_bytes_base64": base64.StdEncoding.EncodeToString(b)})
		want(t, code, body, 201)
		if _, _, _, abi, min := state(t, "q-over"); abi != 1 || min != 1 {
			t.Errorf("abi/min %d/%d, want 1/1", abi, min)
		}
	})
	t.Run("s10_queue_with_nul_is_400", func(t *testing.T) {
		code, body := deploy(map[string]any{"name": "q-nul", "wasm_bytes_base64": bin(1), "task_queue": "gp\x00u"})
		want(t, code, body, 400)
		absent(t, "q-nul")
	})
	raw := func(name, params string) (int, string) {
		return deployRaw([]byte(`{"name":"` + name + `","version":1,"wasm_bytes_base64":"` + bin(1) +
			`","entry_point_schemas":{"Run":{"params":` + params + `}}}`))
	}
	for _, c := range []struct{ step, name, params string }{
		{"s11_nul_escape_in_params_is_400", "q-t1", `{"description":"\u0000"}`},
		{"s12_nul_in_a_duplicate_member_is_400", "q-t2", `{"description":"\u0000","description":"ok"}`},
		{"s13_lone_surrogate_is_400", "q-t3", `{"description":"\ud800"}`},
		{"s14_invalid_utf8_is_400", "q-t4", "{\"description\":\"\xff\"}"},
	} {
		c := c
		t.Run(c.step, func(t *testing.T) {
			code, body := raw(c.name, c.params)
			want(t, code, body, 400)
			absent(t, c.name)
		})
	}
	t.Run("s15_controls_are_stored", func(t *testing.T) {
		code, body := raw("dup-ok", `{"description":"a","description":"b"}`)
		want(t, code, body, 201)
		d, _ := store.GetWorkflowDef(ctx, "dup-ok", 1)
		t.Logf("MEASURED: PostgreSQL keeps %s for the duplicate member", d.EntryPointSchemas["Run"].Params)
		code, body = raw("pair-ok", `{"description":"😀"}`)
		want(t, code, body, 201)
		d, _ = store.GetWorkflowDef(ctx, "pair-ok", 1)
		var got struct{ Description string }
		if err := json.Unmarshal(d.EntryPointSchemas["Run"].Params, &got); err != nil || got.Description != "😀" {
			t.Errorf("the pair did not round-trip as U+1F600: %s (%v)", d.EntryPointSchemas["Run"].Params, err)
		}
	})
	t.Run("s16_negative_history_is_400", func(t *testing.T) {
		code, body := deploy(map[string]any{"name": "q-neg", "wasm_bytes_base64": bin(1), "max_history_length": -1})
		want(t, code, body, 400)
		absent(t, "q-neg")
	})
}
