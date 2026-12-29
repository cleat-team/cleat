package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// cleat#5318: the deploy body (POST /api/definitions) is decoded strictly. Before it,
// a misspelt override name (a dropped letter in "capabilities") decoded cleanly as
// false, and the caller saw a 422 that contradicted what they had asked for.
//
// These tests call handleCreateDefinition directly over a mockStore, so no database
// and no toolchain is needed and nothing here skips.

// misspeltCapabilities is "capabilities" missing an "i": the typo this test sends on purpose,
// built from halves so the spell-check linter does not flag the test file itself.
const misspeltCapabilities = "capabil" + "ites"

// postRawDeploy is postCapabilityDeploy taking the raw request text, so a case
// controls key spelling and the bytes after the object.
func postRawDeploy(t *testing.T, api *apiServer, raw string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/definitions", strings.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	api.handleCreateDefinition(resp, req)
	return resp.Code, resp.Body.Bytes()
}

// deployErrorText is the decoded "error" field of a refusal: the text a client reads,
// not the raw bytes, in which quotes are JSON-escaped.
func deployErrorText(t *testing.T, body []byte) string {
	t.Helper()
	var e struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("response is not JSON: %v\n%s", err, body)
	}
	return e.Error
}

// deployObject is a minimal valid body, as JSON text, with extra top-level members
// (already encoded, "key":value) appended.
func deployObject(t *testing.T, name string, extra ...string) string {
	t.Helper()
	wasmBytes := capGuest(t, name)
	members := append([]string{
		`"name":"` + name + `"`,
		`"wasm_bytes_base64":"` + base64.StdEncoding.EncodeToString(wasmBytes) + `"`,
	}, extra...)
	return "{" + strings.Join(members, ",") + "}"
}

func TestADeployBodyWithAnUnknownFieldIsRefused(t *testing.T) {
	t.Run("an unknown field is a 400 naming it and nothing is stored", func(t *testing.T) {
		rec := &recordingCapabilityRecord{}
		api, deploys := capAPI(t, rec, nil)
		code, body := postRawDeploy(t, api, deployObject(t, "unk", `"bogus":1`))
		if code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body = %s", code, body)
		}
		if got := deployErrorText(t, body); !strings.Contains(got, `unknown field "bogus"`) {
			t.Errorf("error = %q, want it to name the field as unknown field \"bogus\"", got)
		}
		if *deploys != 0 || rec.callCount() != 0 || len(rec.recorded()) != 0 {
			t.Errorf("stored something: %d writes, %d capability reads, %d overrides", *deploys, rec.callCount(), len(rec.recorded()))
		}
	})

	t.Run("a misspelt allow_missing_capabilities is a 400, not a silent false", func(t *testing.T) {
		// cleat_sleep is served by nobody, so the correct spelling deploys with an
		// override and the misspelling, read as false, used to be a 422.
		wasmBytes := capGuest(t, "misspelt", "cleat_sleep")
		wasmJSON := `"wasm_bytes_base64":"` + base64.StdEncoding.EncodeToString(wasmBytes) + `"`
		for _, tc := range []struct {
			key  string
			code int
		}{
			{"allow_missing_" + misspeltCapabilities, http.StatusBadRequest},
			{"allow_missing_capabilities", http.StatusCreated}, // the known-positive control
		} {
			rec := &recordingCapabilityRecord{}
			api, deploys := capAPI(t, rec, nil)
			code, body := postRawDeploy(t, api, `{"name":"misspelt",`+wasmJSON+`,"`+tc.key+`":true}`)
			if code != tc.code {
				t.Fatalf("%s: status = %d, want %d; body = %s", tc.key, code, tc.code, body)
			}
			if tc.code == http.StatusBadRequest {
				if got := deployErrorText(t, body); !strings.Contains(got, `unknown field "`+tc.key+`"`) {
					t.Errorf("%s: error = %q, want it to name the field", tc.key, got)
				}
				if *deploys != 0 || len(rec.recorded()) != 0 {
					t.Errorf("%s: stored something: %d writes, %d overrides", tc.key, *deploys, len(rec.recorded()))
				}
				continue
			}
			if *deploys != 1 || len(rec.recorded()) != 1 {
				t.Errorf("%s: %d writes and %d overrides, want 1 and 1", tc.key, *deploys, len(rec.recorded()))
			}
		}
	})

	t.Run("an unknown key inside an entry point schema is a 400 naming it", func(t *testing.T) {
		rec := &recordingCapabilityRecord{}
		api, deploys := capAPI(t, rec, nil)
		code, body := postRawDeploy(t, api, deployObject(t, "nested",
			`"entry_point_schemas":{"Run":{"params":{"type":"object"},"expose":"internal"}}`))
		if code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body = %s", code, body)
		}
		if got := deployErrorText(t, body); !strings.Contains(got, `unknown field "expose"`) {
			t.Errorf("error = %q, want it to name \"expose\"", got)
		}
		if *deploys != 0 {
			t.Errorf("%d writes, want 0", *deploys)
		}
	})
}

func TestADeployBodyWithEveryDeclaredFieldIsAccepted(t *testing.T) {
	t.Run("every declared field", func(t *testing.T) {
		// The key set comes from createDefRequest's json tags, so a field added to it
		// fails here until this body sends it.
		declared := map[string]bool{}
		typ := reflect.TypeOf(createDefRequest{})
		for i := 0; i < typ.NumField(); i++ {
			name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			if name != "" && name != "-" {
				declared[name] = true
			}
		}
		values := map[string]any{
			"name":                       "every-field",
			"version":                    1,
			"wasm_bytes_base64":          base64.StdEncoding.EncodeToString(capGuest(t, "every-field")),
			"entry_points":               []string{"Run"},
			"plugin_deps":                map[string]string{},
			"task_queue":                 "gpu",
			"max_history_length":         500,
			"max_memory_mb":              0,
			"entry_point_schemas":        map[string]any{"Run": map[string]any{"params": map[string]any{"type": "object"}, "result": map[string]any{"type": "string"}, "exposure": "internal"}},
			"sortable_state_keys":        []string{"rank", "A"},
			"allow_missing_plugins":      true,
			"allow_missing_capabilities": true,
			"allow_no_entry_point":       true,
		}
		var sent, want []string
		for k := range values {
			sent = append(sent, k)
		}
		for k := range declared {
			want = append(want, k)
		}
		sort.Strings(sent)
		sort.Strings(want)
		if !reflect.DeepEqual(sent, want) {
			t.Fatalf("this body sends %v but createDefRequest declares %v: update the body", sent, want)
		}
		raw, err := json.Marshal(values)
		if err != nil {
			t.Fatal(err)
		}
		api, deploys := capAPI(t, &recordingCapabilityRecord{}, nil)
		code, body := postRawDeploy(t, api, string(raw))
		if code != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body = %s", code, body)
		}
		if *deploys != 1 {
			t.Errorf("%d writes, want 1", *deploys)
		}
	})

	t.Run("entry_points is declared and ignored, so it stays accepted", func(t *testing.T) {
		api, deploys := capAPI(t, &recordingCapabilityRecord{}, nil)
		code, body := postRawDeploy(t, api, deployObject(t, "entry-points", `"entry_points":["Run"]`))
		if code != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body = %s", code, body)
		}
		if *deploys != 1 {
			t.Errorf("%d writes, want 1", *deploys)
		}
	})

	t.Run("a schema's params and result content is not checked", func(t *testing.T) {
		api, deploys := capAPI(t, &recordingCapabilityRecord{}, nil)
		code, body := postRawDeploy(t, api, deployObject(t, "schema-content",
			`"entry_point_schemas":{"Run":{"params":{"type":"object","x-anything":1}}}`))
		if code != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body = %s", code, body)
		}
		if *deploys != 1 {
			t.Errorf("%d writes, want 1", *deploys)
		}
	})
}

func TestADeployBodyWithDataAfterTheObjectIsRefused(t *testing.T) {
	t.Run("a second object is a 400 and nothing is stored", func(t *testing.T) {
		api, deploys := capAPI(t, &recordingCapabilityRecord{}, nil)
		code, body := postRawDeploy(t, api, deployObject(t, "trailing")+`{"x":1}`)
		if code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body = %s", code, body)
		}
		if got := deployErrorText(t, body); !strings.Contains(got, "unexpected data after the request object") {
			t.Errorf("error = %q, want it to say unexpected data after the request object", got)
		}
		if *deploys != 0 {
			t.Errorf("%d writes, want 0", *deploys)
		}
	})

	t.Run("trailing whitespace is accepted", func(t *testing.T) {
		api, deploys := capAPI(t, &recordingCapabilityRecord{}, nil)
		code, body := postRawDeploy(t, api, deployObject(t, "newline")+"\n")
		if code != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body = %s", code, body)
		}
		if *deploys != 1 {
			t.Errorf("%d writes, want 1", *deploys)
		}
	})
}

func TestADeployBodyOverTheLimitIs413(t *testing.T) {
	const slack = 10
	obj := func(t *testing.T) string { return deployObject(t, "limit") }

	t.Run("an oversize object", func(t *testing.T) {
		api, deploys := capAPI(t, &recordingCapabilityRecord{}, nil)
		api.maxDefinitionBodySize = int64(len(obj(t)) / 2)
		code, body := postRawDeploy(t, api, obj(t))
		if code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413; body = %s", code, body)
		}
		if got := deployErrorText(t, body); !strings.Contains(got, "request body too large") {
			t.Errorf("error = %q, want the limit named", got)
		}
		if *deploys != 0 {
			t.Errorf("%d writes, want 0", *deploys)
		}
	})

	t.Run("whitespace after the object that crosses the limit is a 413", func(t *testing.T) {
		// The object fits; the limit is reached while the trailing-data check skips
		// whitespace, so the 413 arm has to be taken from that error too.
		api, deploys := capAPI(t, &recordingCapabilityRecord{}, nil)
		api.maxDefinitionBodySize = int64(len(obj(t)) + slack)
		code, body := postRawDeploy(t, api, obj(t)+strings.Repeat(" ", 4*slack))
		if code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413; body = %s", code, body)
		}
		if got := deployErrorText(t, body); !strings.Contains(got, "request body too large") {
			t.Errorf("error = %q, want the limit named", got)
		}
		if *deploys != 0 {
			t.Errorf("%d writes, want 0", *deploys)
		}
	})

	t.Run("data after the object, past the limit, is a 400 for the data", func(t *testing.T) {
		// Intended: the object ended inside the limit and what follows is data, which
		// is what the message says. The body is not drained to find the limit.
		api, deploys := capAPI(t, &recordingCapabilityRecord{}, nil)
		api.maxDefinitionBodySize = int64(len(obj(t)) + slack)
		code, body := postRawDeploy(t, api, obj(t)+`{"x":1}`+strings.Repeat(" ", 4*slack))
		if code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body = %s", code, body)
		}
		if got := deployErrorText(t, body); !strings.Contains(got, "unexpected data after the request object") {
			t.Errorf("error = %q, want unexpected data after the request object", got)
		}
		if *deploys != 0 {
			t.Errorf("%d writes, want 0", *deploys)
		}
	})
}
