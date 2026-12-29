package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/internal/jsonschema"
	"github.com/cleat-team/cleat/wasm"
)

// cleat#4878 S2: POST /api/definitions carries task_queue, max_history_length and
// entry_point_schemas, and refuses with a 400 -- before anything is written -- a value
// the store cannot hold. Not database-backed, so it cannot skip: every request goes
// through the real handler into a mock store that captures what would be written.
// The database rows (that each refusal guards a real store error) are in
// a_definition_upload_beyond_a_column_limit_is_refused_on_every_dialect_test.go.

var bareWASM = []byte("\x00asm\x01\x00\x00\x00")

// uploadRaw posts body as the create-definition request and returns the status, the
// response body and the definition the store was asked to write (nil if none).
func uploadRaw(t *testing.T, body []byte) (int, string, *engine.WorkflowDef) {
	t.Helper()
	return uploadRawWithMemoryCap(t, body, 256)
}

func uploadRawWithMemoryCap(t *testing.T, body []byte, capMB int) (int, string, *engine.WorkflowDef) {
	t.Helper()
	var captured *engine.WorkflowDef
	ms := &mockStore{deployWorkflowDefFn: func(_ context.Context, def *engine.WorkflowDef) error {
		captured = def
		return nil
	}}
	api := &apiServer{store: ms, worker: newTestWorker(ms), maxBodySize: 1 << 20}
	t.Cleanup(api.worker.cancel)
	api.worker.wasmMemoryMaxMB = &capMB
	req := httptest.NewRequest(http.MethodPost, "/api/definitions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	api.handleCreateDefinition(resp, req)
	return resp.Code, resp.Body.String(), captured
}

func upload(t *testing.T, fields map[string]any) (int, string, *engine.WorkflowDef) {
	t.Helper()
	if _, ok := fields["name"]; !ok {
		fields["name"] = "n"
	}
	if _, ok := fields["wasm_bytes_base64"]; !ok {
		fields["wasm_bytes_base64"] = base64.StdEncoding.EncodeToString(bareWASM)
	}
	b, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return uploadRaw(t, b)
}

// schemaBody splices a raw JSON value into one entry's field, byte for byte.
func schemaBody(entry, field, rawJSON string) []byte {
	k, _ := json.Marshal(entry)
	return []byte(`{"name":"n","wasm_bytes_base64":"` + base64.StdEncoding.EncodeToString(bareWASM) +
		`","entry_point_schemas":{` + string(k) + `:{"` + field + `":` + rawJSON + `}}}`)
}

func compacted(t *testing.T, raw string) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, []byte(raw)); err != nil {
		t.Fatalf("fixture is not JSON: %v", err)
	}
	return b.String()
}

func TestAnUploadCarriesTheQueueHistoryAndSchemasToTheStore(t *testing.T) {
	schemas := map[string]any{"Run": map[string]any{
		"params": map[string]any{"type": "object"}, "result": map[string]any{"type": "string"}, "exposure": "internal"}}
	code, msg, def := upload(t, map[string]any{"task_queue": "gpu", "max_history_length": 500, "entry_point_schemas": schemas})
	if code != http.StatusCreated || def == nil {
		t.Fatalf("HTTP %d %s", code, msg)
	}
	if def.TaskQueue != "gpu" || def.MaxHistoryLength != 500 {
		t.Errorf("queue %q history %d, want gpu and 500", def.TaskQueue, def.MaxHistoryLength)
	}
	got := def.EntryPointSchemas["Run"]
	if string(got.Params) != `{"type":"object"}` || string(got.Result) != `{"type":"string"}` {
		t.Errorf("schemas not carried: params %s result %s", got.Params, got.Result)
	}
	// Exposure is unchanged: the schemas do not feed it.
	_, _, plain := upload(t, map[string]any{})
	if def.Exposure != plain.Exposure {
		t.Errorf("exposure %q with schemas, %q without: entry_point_schemas must not decide it", def.Exposure, plain.Exposure)
	}
}

func TestAnUploadThatOmitsTheNewFieldsIsStoredAsBefore(t *testing.T) {
	code, msg, def := upload(t, map[string]any{"entry_points": []string{"Run"}})
	if code != http.StatusCreated || def == nil {
		t.Fatalf("HTTP %d %s", code, msg)
	}
	if def.TaskQueue != "" || def.MaxHistoryLength != 0 || def.EntryPointSchemas != nil {
		t.Errorf("omitted fields stored as %q/%d/%v", def.TaskQueue, def.MaxHistoryLength, def.EntryPointSchemas)
	}
	t.Run("explicit_empty_queue", func(t *testing.T) {
		code, msg, def := upload(t, map[string]any{"task_queue": ""})
		if code != http.StatusCreated || def == nil || def.TaskQueue != "" {
			t.Fatalf("HTTP %d %s def %+v", code, msg, def)
		}
	})
}

func TestAnUploadRefusesAHistoryLengthTheColumnCannotHold(t *testing.T) {
	for _, c := range []struct {
		label string
		v     int64
		want  int
	}{{"max_ok", math.MaxInt32, 201}, {"over_400", math.MaxInt32 + 1, 400}, {"neg_400", -1, 400}, {"zero_ok", 0, 201}} {
		t.Run(c.label, func(t *testing.T) {
			code, msg, def := upload(t, map[string]any{"max_history_length": c.v})
			if code != c.want {
				t.Fatalf("HTTP %d %s, want %d", code, msg, c.want)
			}
			if c.want == 400 && (def != nil || !strings.Contains(msg, "max_history_length")) {
				t.Errorf("refused wrongly: written=%v body %s", def != nil, msg)
			}
			if c.want == 201 && int64(def.MaxHistoryLength) != c.v {
				t.Errorf("stored %d, want %d", def.MaxHistoryLength, c.v)
			}
		})
	}
}

func TestAnUploadRefusesAQueueTheColumnCannotHold(t *testing.T) {
	for _, c := range []struct {
		label, q, reason string
		want             int
	}{
		{"a255", strings.Repeat("a", 255), "", 201},
		{"a256", strings.Repeat("a", 256), "UTF-16", 400},
		{"emoji255", strings.Repeat("😀", 127) + "a", "", 201},
		{"emoji256", strings.Repeat("😀", 128), "UTF-16", 400},
		{"e255", strings.Repeat("é", 255), "", 201},
		{"spaces", "  ", "", 201},
		{"nul", "gp\x00u", "NUL", 400},
	} {
		t.Run(c.label, func(t *testing.T) {
			code, msg, def := upload(t, map[string]any{"task_queue": c.q})
			if code != c.want {
				t.Fatalf("HTTP %d %s, want %d", code, msg, c.want)
			}
			if c.want == 400 && (def != nil || !strings.Contains(msg, c.reason)) {
				t.Errorf("written=%v body %s, want a refusal naming %q", def != nil, msg, c.reason)
			}
			if c.want == 201 && def.TaskQueue != c.q {
				t.Errorf("stored %q, want it verbatim", def.TaskQueue)
			}
		})
	}
}

func TestAnUploadTakesItsABIAndMinVersionFromTheBinary(t *testing.T) {
	over := int(int64(math.MaxInt32) + 1) // a variable, so a 32-bit build still compiles
	for _, c := range []struct {
		label                      string
		abi, min, wantABI, wantMin int
		unreadable                 bool
	}{
		{"main", 3, 2, 3, 2, false},
		{"unreadable", 0, 0, 1, 1, true},
		{"at_max", math.MaxInt32, math.MaxInt32, math.MaxInt32, math.MaxInt32, false},
		{"one_past", over, over, 1, 1, false},
		{"not_positive", 0, -1, 1, 1, false},
		{"one_each_way", 4, 0, 4, 1, false},
	} {
		t.Run(c.label, func(t *testing.T) {
			b := bareWASM
			if c.unreadable {
				if _, err := wasm.ReadMetadata(b); err == nil {
					t.Fatal("control: the bare module's metadata is readable")
				}
			} else {
				m := wasm.Metadata{EntryPoints: []string{"run"}, WorkflowName: "stamped", WorkflowVersion: 1, ABIVersion: c.abi, MinCompatibleVersion: c.min}
				var err error
				if b, err = wasm.WriteMetadata(bareWASM, &m); err != nil {
					t.Fatal(err)
				}
				// The control: a stamp that does not read back makes every row exercise
				// the unreadable path while claiming otherwise.
				if back, err := wasm.ReadMetadata(b); err != nil || back.ABIVersion != c.abi || back.MinCompatibleVersion != c.min {
					t.Fatalf("control: stamp reads back %+v, %v", back, err)
				}
			}
			code, msg, def := upload(t, map[string]any{"wasm_bytes_base64": base64.StdEncoding.EncodeToString(b)})
			if code != http.StatusCreated {
				t.Fatalf("HTTP %d %s", code, msg)
			}
			if def.ABIVersion != c.wantABI || def.MinVersion != c.wantMin {
				t.Errorf("stored abi/min %d/%d, want %d/%d", def.ABIVersion, def.MinVersion, c.wantABI, c.wantMin)
			}
		})
	}
}

func TestAnUploadRefusesSchemasTheStartRouteCouldNotRead(t *testing.T) {
	for _, params := range []string{`"x"`, `[1]`, `5`} {
		t.Run(params, func(t *testing.T) {
			code, msg, def := uploadRaw(t, schemaBody("Run", "params", params))
			if code != 400 || def != nil || !strings.Contains(msg, "params must be a JSON Schema object") {
				t.Errorf("HTTP %d written=%v %s", code, def != nil, msg)
			}
		})
	}
	for _, params := range []string{`null`, `{}`} {
		t.Run("control_"+params, func(t *testing.T) {
			if code, msg, _ := uploadRaw(t, schemaBody("Run", "params", params)); code != 201 {
				t.Errorf("HTTP %d %s", code, msg)
			}
		})
	}
	t.Run("missing_params", func(t *testing.T) {
		if code, msg, _ := uploadRaw(t, schemaBody("Run", "result", `{}`)); code != 201 {
			t.Errorf("HTTP %d %s", code, msg)
		}
	})
	t.Run("not_an_object", func(t *testing.T) {
		body := `{"name":"n","wasm_bytes_base64":"AGFzbQEAAAA=","entry_point_schemas":"x"}`
		if code, _, def := uploadRaw(t, []byte(body)); code != 400 || def != nil {
			t.Errorf("HTTP %d written=%v", code, def != nil)
		}
	})
}

func TestAnUploadRefusesSchemaTextTheStoreCouldNotHold(t *testing.T) {
	refused := []struct{ label, entry, field, raw, reason string }{
		{"nul", "Run", "params", `{"description":"\u0000"}`, "NUL"},
		{"nul_dup", "Run", "params", `{"description":"\u0000","description":"ok"}`, "NUL"},
		{"nul_key", "R\x00un", "result", `{}`, "NUL"},
		{"nul_exposure", "Run", "exposure", `"inter\u0000nal"`, "NUL"},
		{"surrogate_hi", "Run", "params", `{"description":"\ud800"}`, "surrogate"},
		{"surrogate_lo", "Run", "params", `{"description":"\udc00"}`, "surrogate"},
		{"surrogate_hi_then_a", "Run", "params", `{"description":"\ud800A"}`, "surrogate"},
		{"surrogate_a_then_hi", "Run", "params", `{"description":"a\ud83d"}`, "surrogate"},
		{"surrogate_in_result", "Run", "result", `{"description":"\ud800"}`, "surrogate"},
		{"utf8_params", "Run", "params", "{\"description\":\"\xff\"}", "UTF-8"},
		{"utf8_result", "Run", "result", "{\"description\":\"\xc3\"}", "UTF-8"},
	}
	for _, c := range refused {
		t.Run(c.label, func(t *testing.T) {
			code, msg, def := uploadRaw(t, schemaBody(c.entry, c.field, c.raw))
			if code != 400 || def != nil || !strings.Contains(msg, c.reason) {
				t.Errorf("HTTP %d written=%v body %s, want a 400 naming %q", code, def != nil, msg, c.reason)
			}
		})
	}
	for _, c := range []struct{ label, field, raw string }{
		{"emoji_in_text", "params", `{"description":"x😀y"}`},
		{"escaped_pair_whole_string", "params", `{"description":"\ud83d\ude00"}`},
		{"raw_emoji", "params", `{"description":"😀"}`},
		{"escaped_backslash_u0000", "params", `{"description":"\\u0000"}`},
		{"escaped_backslash_ud800", "params", `{"description":"\\ud800"}`},
		{"duplicate_member", "params", `{"description":"a","description":"b"}`},
		{"replacement_escape", "params", `{"description":"\ufffd"}`},
		{"replacement_raw", "params", "{\"description\":\"�\"}"},
	} {
		t.Run("control_"+c.label, func(t *testing.T) {
			code, msg, def := uploadRaw(t, schemaBody("Run", c.field, c.raw))
			if code != 201 || def == nil {
				t.Fatalf("HTTP %d %s", code, msg)
			}
			if got := string(def.EntryPointSchemas["Run"].Params); got != compacted(t, c.raw) {
				t.Errorf("stored params %s, want the bytes sent %s", got, c.raw)
			}
		})
	}
	// Known-positive for D10's premise: a decoded copy would hide all three cases.
	t.Run("premise_decoded_copy_hides_it", func(t *testing.T) {
		var decoded map[string]any
		if err := json.Unmarshal([]byte(`{"description":"\u0000","description":"ok"}`), &decoded); err != nil || decoded["description"] != "ok" {
			t.Fatalf("decoded duplicate: %v %v", decoded, err)
		}
		raw := json.RawMessage(`{"description":"\u0000","description":"ok"}`)
		out, _ := json.Marshal(map[string]engine.EntryPointSchema{"Run": {Params: raw}})
		if !strings.Contains(string(out), `\u0000`) {
			t.Errorf("the marshalled text lost the escape: %s", out)
		}
		out, _ = json.Marshal(map[string]engine.EntryPointSchema{"Run": {Params: json.RawMessage("{\"d\":\"\xff\"}")}})
		if utf8.Valid(out) {
			t.Errorf("marshalled text with a raw 0xff is valid UTF-8: %q", out)
		}
	})
}

// sized builds a result string so the marshalled entry_point_schemas text is exactly n bytes.
func sizedResult(t *testing.T, n int) string {
	t.Helper()
	empty, _ := json.Marshal(map[string]engine.EntryPointSchema{"Run": {Result: json.RawMessage(`""`)}})
	if n < len(empty) {
		t.Fatalf("n=%d smaller than the empty document (%d)", n, len(empty))
	}
	return `"` + strings.Repeat("a", n-len(empty)) + `"`
}

func nestedNot(objects int) string {
	return strings.Repeat(`{"not":`, objects-1) + `{}` + strings.Repeat(`}`, objects-1)
}

func zeros(n int) string { return strings.Repeat("0", n) }

func TestAnUploadRefusesSchemasBeyondTheColumnsInputLimits(t *testing.T) {
	// The cap is written out here, not read from maxStoredSchemaBytes: a test sized by the
	// constant would build whatever size a mutated constant asked for.
	const capBytes = 16 << 20
	const (
		argH = "bytes of JSON"
		argA = "deep"
		argG = "object key"
		argE = "above 1073741823"
		argB = "plus its fraction digits"
		argC = "after the decimal point"
		argF = "before the decimal point"
		argD = "range of a double"
	)
	key := func(n int, unit string) string { return strings.Repeat(unit, n) }
	rows := []struct {
		label, entry, field, raw string
		want                     int
		reason                   string // the arm's substring, for a 400
	}{
		{"b_huge", "Run", "result", `{"maximum":1e200000}`, 400, argB},
		{"d_10e308", "Run", "result", `{"maximum":10e308}`, 400, argD},
		{"d_half_e309", "Run", "result", `{"maximum":0.5e309}`, 400, argD},
		{"d_noncanon_max", "Run", "result", `{"maximum":1.7976931348623158e308}`, 400, argD},
		{"d_trailing_zero_max", "Run", "result", `{"maximum":1.79769313486231570e308}`, 400, argD},
		{"d_band", "Run", "result", `{"maximum":1797693134862315500000e287}`, 400, argD},
		{"d_at_bound", "Run", "result", `{"maximum":1.797693134862e308}`, 400, argD},
		{"b_zero", "Run", "result", `{"maximum":0e309}`, 400, argB},
		{"e_zero", "Run", "result", `{"maximum":0e1073741824}`, 400, argE},
		{"c_params", "Run", "params", `{"minimum":1e-16384}`, 400, argC},
		{"c_zero", "Run", "result", `{"minimum":0.0e-16383}`, 400, argC},
		{"f_compensated", "Run", "result", `{"maximum":1` + zeros(309) + `e-308}`, 400, argF},
		{"g_ascii", "Run", "result", `{"properties":{"` + key(65536, "a") + `":{}}}`, 400, argG},
		{"g_utf8", "Run", "result", `{"properties":{"` + key(32768, "é") + `":{}}}`, 400, argG},
		{"g_escaped", "Run", "result", `{"properties":{"` + key(32768, `\u00e9`) + `":{}}}`, 400, argG},
		{"g_deep", "Run", "result", `{"a":[{"b":{"` + key(65536, "a") + `":1}}]}`, 400, argG},
		{"g_entry_name", key(65536, "a"), "result", `{}`, 400, argG},
		{"a_101", "Run", "result", nestedNot(99), 400, argA},
		{"ok_numbers", "Run", "result", `[1e100,1e308,0e308,0.0e309,1e-16383,1.5e-16382,-0,1e-400,1.7976931348619e308]`, 201, ""},
		{"ok_canonical_max", "Run", "result", `{"maximum":1.7976931348623157e+308,"minimum":-1.7976931348623157e308,"exclusiveMaximum":1.7976931348623157E308}`, 201, ""},
		{"ok_int308", "Run", "result", `{"maximum":1` + zeros(307) + `e-300}`, 201, ""},
		{"ok_keys", "Run", "result", `{"` + key(65535, "a") + `":1,"` + key(32767, "é") + `a":1,"` + key(32767, `\u00e9`) + `a":1}`, 201, ""},
		{"ok_depth100", "Run", "result", nestedNot(98), 201, ""},
		{"ok_strings", "Run", "result", `{"s":"` + strings.Repeat("[", 200) + `","t":"1e999","1e999":1}`, 201, ""},
	}
	for _, c := range rows {
		t.Run(c.label, func(t *testing.T) {
			code, msg, def := uploadRaw(t, schemaBody(c.entry, c.field, c.raw))
			if code != c.want {
				t.Fatalf("HTTP %d, want %d: %.300s", code, c.want, msg)
			}
			if c.want == 400 {
				if def != nil {
					t.Error("a refused upload reached the store")
				}
				if !strings.Contains(msg, c.reason) {
					t.Errorf("refused for another reason: want %q in %.300s", c.reason, msg)
				}
				if !json.Valid([]byte(msg)) {
					t.Errorf("the refusal is not valid JSON: %.200s", msg)
				}
				if c.label == "e_zero" && strings.Contains(msg, "fraction digits") {
					t.Errorf("(e)'s row was refused by (b): %s", msg)
				}
				return
			}
			if def == nil {
				t.Fatal("accepted but nothing reached the store")
			}
			if got := string(def.EntryPointSchemas[c.entry].Result); got != compacted(t, c.raw) {
				t.Errorf("stored result differs from the bytes sent (the number text must survive verbatim): %.200s", got)
			}
		})
	}
	// Two entries, each at total depth 100: depth is not summed across siblings.
	t.Run("ok_siblings", func(t *testing.T) {
		body := `{"name":"n","wasm_bytes_base64":"` + base64.StdEncoding.EncodeToString(bareWASM) +
			`","entry_point_schemas":{"A":{"result":` + nestedNot(98) + `},"B":{"result":` + nestedNot(98) + `}}}`
		if code, msg, _ := uploadRaw(t, []byte(body)); code != 201 {
			t.Errorf("HTTP %d %.300s", code, msg)
		}
	})
	t.Run("h_over", func(t *testing.T) {
		code, msg, def := uploadRaw(t, schemaBody("Run", "result", sizedResult(t, capBytes+1)))
		if code != 400 || def != nil || !strings.Contains(msg, argH) {
			t.Errorf("HTTP %d written=%v %.200s", code, def != nil, msg)
		}
	})
	t.Run("ok_at_cap", func(t *testing.T) {
		if code, msg, _ := uploadRaw(t, schemaBody("Run", "result", sizedResult(t, capBytes))); code != 201 {
			t.Errorf("HTTP %d %.200s", code, msg)
		}
	})

	// Known-positive for the premise: without D11, nothing else stands between these
	// rows and the store. D9's probe and the text scan both pass the marshalled bytes.
	for _, label := range []string{"b_huge", "a_101", "f_compensated", "g_ascii"} {
		for _, c := range rows {
			if c.label != label {
				continue
			}
			t.Run("premise_"+label, func(t *testing.T) {
				var schemas map[string]engine.EntryPointSchema
				if err := json.Unmarshal(schemaBody(c.entry, c.field, c.raw), &struct {
					S *map[string]engine.EntryPointSchema `json:"entry_point_schemas"`
				}{&schemas}); err != nil {
					t.Fatal(err)
				}
				if _, err := jsonschema.Validate(schemas[c.entry].Params, json.RawMessage(`{}`)); err != nil {
					t.Errorf("D9's probe refuses it: %v", err)
				}
				raw, _ := json.Marshal(schemas)
				if err := storableJSONText(raw); err != nil {
					t.Errorf("the text scan refuses it: %v", err)
				}
			})
		}
	}
}

func TestStorableJSONShape(t *testing.T) {
	bigKey := func(n int) string { return `{"` + strings.Repeat("a", n) + `":1}` }
	rows := []struct{ label, doc, reason string }{
		{"pg_1e131072", `[1e131072]`, ""}, // PostgreSQL refuses it; the arm that stops it is (d) below
		{"huge_exp", `[1e200000]`, "plus its fraction digits"},
		{"1e309", `[1e309]`, "plus its fraction digits"},
		{"1E+309", `[1E+309]`, "plus its fraction digits"},
		{"1E+308", `[1E+308]`, ""},
		{"1e308", `[1e308]`, ""},
		{"10e308", `[10e308]`, "range of a double"},
		{"0e308", `[0e308]`, ""},
		{"0e309", `[0e309]`, "plus its fraction digits"},
		{"0.0e309", `[0.0e309]`, ""},
		{"0.01e310", `[0.01e310]`, ""},
		{"0.0e310", `[0.0e310]`, "plus its fraction digits"},
		{"c_16383_literal", `[0.` + zeros(16382) + `1]`, ""},
		{"c_16384_literal", `[0.` + zeros(16383) + `1]`, "after the decimal point"},
		{"c_exp_edge", `[1e-16383,1.5e-16382]`, ""},
		{"c_exp_over", `[1e-16384]`, "after the decimal point"},
		{"c_1.5e-16383", `[1.5e-16383]`, "after the decimal point"},
		{"f_compensated", `[1` + zeros(309) + `e-308]`, "before the decimal point"},
		{"f_308_ok", `[1` + zeros(307) + `e-308]`, ""},
		{"f_17977", `[17977` + zeros(304) + `e-308]`, "before the decimal point"},
		{"f_309_no_exp", `[1` + zeros(308) + `]`, "before the decimal point"},
		{"d_band_1", `[1797693134862315500000e287]`, "range of a double"},
		{"d_band_2", `[179769313486231580000000000e282]`, "range of a double"},
		{"d_canon", `[1.7976931348623157e308,-1.7976931348623157E+308]`, ""},
		{"d_noncanon", `[1.7976931348623158e308]`, "range of a double"},
		{"d_below_bound", `[1.797693134861e308]`, ""},
		{"p_exp_overflow", `[1e99999999999999999999]`, "exponent is out of range"},
		{"p_exp_underflow", `[1e-99999999999999999999]`, "exponent is out of range"},
		{"depth_100", strings.Repeat("[", 100) + strings.Repeat("]", 100), ""},
		{"depth_101", strings.Repeat("[", 101) + strings.Repeat("]", 101), "deep"},
		{"siblings", `[` + strings.Repeat("[],", 199) + `[]]`, ""},
		{"key_65535", bigKey(65535), ""},
		{"key_65536", bigKey(65536), "object key"},
		{"key_nested_65536", `{"a":[` + bigKey(65536) + `]}`, "object key"},
		{"value_string_not_a_key", `{"a":"` + strings.Repeat("a", 70000) + `"}`, ""},
		{"string_looks_like_number", `["1e999","[[[["]`, ""},
		{"h_over", `"` + strings.Repeat("a", 16<<20) + `"`, "bytes of JSON"},
		{"h_at_cap", `"` + strings.Repeat("a", 16<<20-2) + `"`, ""},
	}
	for _, c := range rows {
		t.Run(c.label, func(t *testing.T) {
			err := storableJSONShape([]byte(c.doc))
			switch {
			case c.label == "pg_1e131072":
				// Not an arm of its own: any value that large is refused by (b).
				if err == nil {
					t.Error("1e131072 was accepted")
				}
			case c.reason == "" && err != nil:
				t.Errorf("refused: %v", err)
			case c.reason != "" && (err == nil || !strings.Contains(err.Error(), c.reason)):
				t.Errorf("got %v, want a refusal naming %q", err, c.reason)
			}
		})
	}
	// The Go facts the arms rely on.
	t.Run("go_facts", func(t *testing.T) {
		if v, err := strconv.ParseFloat("1"+zeros(309)+"e-308", 64); err != nil || v != 10 {
			t.Errorf("ParseFloat of the compensated token: %v, %v (arm (f) exists because this is 10, nil)", v, err)
		}
		if _, err := strconv.ParseFloat("1e309", 64); err == nil {
			t.Error("1e309 parsed without error")
		}
		if v, err := strconv.ParseFloat("1e-400", 64); err != nil || v != 0 {
			t.Errorf("1e-400: %v, %v", v, err)
		}
		if v, err := strconv.ParseFloat("1.7976931348623158e308", 64); err != nil || v != math.MaxFloat64 {
			t.Errorf("1.7976931348623158e308: %v, %v", v, err)
		}
		if s := strconv.FormatFloat(math.MaxFloat64, 'e', -1, 64); s != "1.7976931348623157e+308" {
			t.Errorf("FormatFloat(MaxFloat64) = %s", s)
		}
	})
}

func TestStorableJSONText(t *testing.T) {
	for _, c := range []struct {
		label, doc string
		refused    bool
	}{
		{"escaped_backslash", `"\\"`, false},
		{"backslash_then_nul", `"\\\u0000"`, true},
		{"backslash_backslash_u0000", `"\\\\u0000"`, false},
		{"nul", `"\u0000"`, true},
		{"lone_high", `"\ud800"`, true},
		{"lone_low", `"\udc00"`, true},
		{"pair", `"\ud83d\ude00"`, false},
		{"truncated_escape", `"\u00`, true},
		{"bad_hex", `"\u00zz"`, true},
	} {
		t.Run(c.label, func(t *testing.T) {
			if err := storableJSONText([]byte(c.doc)); (err != nil) != c.refused {
				t.Errorf("refused=%v, got %v", c.refused, err)
			}
		})
	}
	if r, err := hex4([]byte("00zz")); err == nil || r != 0 {
		t.Errorf("hex4(00zz) = %v, %v: must be an error, not a rune", r, err)
	}
}

func TestNumberTokenArms(t *testing.T) {
	for _, c := range []struct {
		in      string
		i, f, e int64
	}{{"-1.5E+10", 1, 1, 10}, {"0", 1, 0, 0}, {"12.340e-5", 2, 3, -5}} {
		got, err := parseNumberToken(c.in)
		if err != nil || got.intDigits != c.i || got.frac != c.f || got.exp != c.e {
			t.Errorf("parseNumberToken(%s) = %+v, %v; want I=%d F=%d E=%d", c.in, got, err, c.i, c.f, c.e)
		}
	}
	// Count-level rows: the (e) bound needs a token of over 1 GiB to reach on its own.
	for _, c := range []struct {
		label  string
		tok    numberToken
		reason string
	}{
		{"e_gigabyte", numberToken{text: "0", intDigits: 1, frac: 1073741516, consumed: 1073741516, exp: 1073741824}, "above 1073741823"},
		{"e_gigabyte_ok", numberToken{text: "0", intDigits: 1, frac: 1073741515, consumed: 1073741515, exp: 1073741823}, ""},
		{"b_edge", numberToken{text: "0", intDigits: 1, frac: 10, consumed: 10, exp: 319}, "plus its fraction digits"},
		{"b_edge_ok", numberToken{text: "0", intDigits: 1, frac: 10, consumed: 10, exp: 318}, ""},
		{"f_edge", numberToken{text: "1e-300", intDigits: 309}, "before the decimal point"},
		{"f_edge_ok", numberToken{text: "1e-300", intDigits: 308}, ""},
	} {
		t.Run(c.label, func(t *testing.T) {
			err := c.tok.storable()
			if c.reason == "" && err != nil {
				t.Errorf("refused: %v", err)
			}
			if c.reason != "" && (err == nil || !strings.Contains(err.Error(), c.reason)) {
				t.Errorf("got %v, want %q", err, c.reason)
			}
		})
	}
}

func TestDefinitionUploadRejectsMemoryBelowCSharpStartupMinimum(t *testing.T) {
	artifact, err := wasm.WriteMetadata(bareWASM, &wasm.Metadata{
		WorkflowName: "n", WorkflowVersion: 1, ABIVersion: 1, MinCompatibleVersion: 1, Language: "csharp", EntryPoints: []string{"run"},
	})
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]any{"wasm_bytes_base64": base64.StdEncoding.EncodeToString(artifact), "max_memory_mb": 51}
	if code, msg, def := upload(t, fields); code != 400 || def != nil || !strings.Contains(msg, "52 MiB, the measured C# .NET runtime startup minimum") {
		t.Fatalf("expected C# startup refusal before a write, got HTTP %d %s (wrote=%v)", code, msg, def != nil)
	}
	fields["max_memory_mb"] = 52
	if code, msg, def := upload(t, fields); code != 201 || def == nil || def.MaxMemoryMB != 52 {
		t.Fatalf("expected 52 MiB accepted and written, got HTTP %d %s (%+v)", code, msg, def)
	}
	if code, msg, def := upload(t, map[string]any{"max_memory_mb": 4}); code != 201 || def == nil || def.MaxMemoryMB != 4 {
		t.Fatalf("expected core guest below 52 MiB accepted, got HTTP %d %s (%+v)", code, msg, def)
	}
}

func TestDefinitionUploadRejectsMemoryAboveConfiguredDefault(t *testing.T) {
	capMB := 8
	var captured *engine.WorkflowDef
	ms := &mockStore{deployWorkflowDefFn: func(_ context.Context, def *engine.WorkflowDef) error {
		captured = def
		return nil
	}}
	factory := &recordingFactory{store: ms}
	registry := &recordingCapabilityRecord{}
	worker := newTestWorker(ms)
	t.Cleanup(worker.cancel)
	worker.wasmMemoryMaxMB = &capMB
	api := &apiServer{store: ms, worker: worker, maxBodySize: 1 << 20, factory: factory, requireAuth: true, capabilityReg: registry}
	post := func(limit int) (int, string) {
		t.Helper()
		body := `{"name":"n","wasm_bytes_base64":"AGFzbQEAAAA=","max_memory_mb":` + strconv.Itoa(limit) + "}"
		req := asTenant(httptest.NewRequest(http.MethodPost, "/api/definitions", strings.NewReader(body)), tenantSelf)
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		api.handleCreateDefinition(resp, req)
		return resp.Code, resp.Body.String()
	}
	if code, msg := post(9); code != 400 || captured != nil || !strings.Contains(msg, "deploy cap of 8 MiB") {
		t.Fatalf("expected configured cap refusal before a write, got HTTP %d %s (wrote=%v)", code, msg, captured != nil)
	}
	if len(factory.openedTenants()) != 0 || registry.callCount() != 0 || len(registry.recorded()) != 0 {
		t.Fatal("refused upload reached tenant provisioning or capability admission")
	}
	if code, msg := post(8); code != 201 || captured == nil || captured.MaxMemoryMB != 8 {
		t.Fatalf("expected 8 MiB accepted and written, got HTTP %d %s (%+v)", code, msg, captured)
	}
}

func TestDefinitionUploadRejectsMemoryOutsideStorageRange(t *testing.T) {
	for _, value := range []int64{-1, math.MaxInt32 + 1} {
		if code, msg, def := upload(t, map[string]any{"max_memory_mb": value}); code != 400 || def != nil || !strings.Contains(msg, "max_memory_mb") {
			t.Errorf("memory %d: HTTP %d %s (wrote=%v)", value, code, msg, def != nil)
		}
	}
}
