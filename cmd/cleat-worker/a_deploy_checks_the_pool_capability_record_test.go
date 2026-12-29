package main

// cleat#4946 slice 3b: the definition POST's capability-admission gate, over a fake pool record
// and a mock store. Not database-backed: the SQL read and write are tested on every dialect in
// engine/, and this file proves only what the handler does with the answers it is handed.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/wasm"
)

// recordingCapabilityRecord answers from a fixed state map, counts how often it was asked, and
// keeps the overrides written to it (or refuses them when recordErr is set).
type recordingCapabilityRecord struct {
	mu        sync.Mutex
	known     map[string]engine.CapabilityState
	err       error
	calls     int
	overrides []engine.CapabilityOverride
	recordErr error
}

func (r *recordingCapabilityRecord) ServedCapabilities(_ context.Context, ids []string) (map[string]engine.CapabilityState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	out := map[string]engine.CapabilityState{}
	for _, id := range ids {
		if st, ok := r.known[id]; ok {
			out[id] = st
		}
	}
	return out, nil
}

func (r *recordingCapabilityRecord) RecordCapabilityAdmissionOverride(_ context.Context, o engine.CapabilityOverride) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.recordErr != nil {
		return r.recordErr
	}
	r.overrides = append(r.overrides, o)
	return nil
}

func (r *recordingCapabilityRecord) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func (r *recordingCapabilityRecord) recorded() []engine.CapabilityOverride {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]engine.CapabilityOverride(nil), r.overrides...)
}

// ---- a synthetic core module importing the ids a case needs ----

func capLeb(n uint32) []byte {
	var out []byte
	for {
		b := byte(n & 0x7f)
		n >>= 7
		if n != 0 {
			out = append(out, b|0x80)
			continue
		}
		return append(out, b)
	}
}

func capName(s string) []byte { return append(capLeb(uint32(len(s))), []byte(s)...) }

func capImport(name string) []byte {
	out := capName("env")
	out = append(out, capName(name)...)
	out = append(out, 0x00) // function
	return append(out, capLeb(0)...)
}

// capGuest is a core module importing env.<names...>, stamped with a workflow name and version so
// the handler's version rule reads them from the binary.
func capGuest(t *testing.T, name string, imports ...string) []byte {
	t.Helper()
	entries := make([][]byte, 0, len(imports))
	for _, n := range imports {
		entries = append(entries, capImport(n))
	}
	content := capLeb(uint32(len(entries)))
	for _, e := range entries {
		content = append(content, e...)
	}
	mod := append([]byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}, 0x02)
	mod = append(mod, capLeb(uint32(len(content)))...)
	mod = append(mod, content...)
	out, err := wasm.WriteMetadata(mod, &wasm.Metadata{
		WorkflowName: name, WorkflowVersion: 1, ABIVersion: 1, MinCompatibleVersion: 1, EntryPoints: []string{"run"},
	})
	if err != nil {
		t.Fatalf("WriteMetadata: %v", err)
	}
	return out
}

// capComponentHeader is the exact header of a real componentize-py artifact (version 13, layer
// 1); a component's required set is unmeasured at admission.
func capComponentHeader() []byte { return []byte{0x00, 0x61, 0x73, 0x6d, 0x0d, 0x00, 0x01, 0x00} }

func postCapabilityDeploy(t *testing.T, api *apiServer, name string, wasmBytes []byte, allow bool, subject string) (int, []byte) {
	t.Helper()
	body := map[string]any{"name": name, "wasm_bytes_base64": base64.StdEncoding.EncodeToString(wasmBytes)}
	if allow {
		body["allow_missing_capabilities"] = true
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/definitions", strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	if subject != "" {
		req = req.WithContext(auth.WithSubject(req.Context(), subject))
	}
	resp := httptest.NewRecorder()
	api.handleCreateDefinition(resp, req)
	return resp.Code, resp.Body.Bytes()
}

// capAPI builds an apiServer whose store records every deploy attempt, over the given pool record.
func capAPI(t *testing.T, src engine.CapabilityRecordAccess, deployErr error) (*apiServer, *int) {
	t.Helper()
	deploys := 0
	ms := &mockStore{deployWorkflowDefFn: func(context.Context, *engine.WorkflowDef) error {
		if deployErr == nil {
			deploys++
		}
		return deployErr
	}}
	return &apiServer{store: ms, worker: newTestWorker(ms), maxBodySize: 1 << 20, capabilityReg: src}, &deploys
}

// missingCapabilityBody is the declared wire shape, decoded from the bytes a client reads. It is
// deliberately NOT engine.MissingCapability: decoding into the Go type would pass whatever json
// tags the type carries, including none. cleat#4935.
type missingCapabilityBody struct {
	Error   string `json:"error"`
	Missing []struct {
		ID     string `json:"id"`
		Code   string `json:"code"`
		Detail string `json:"detail"`
	} `json:"missing_capabilities"`
}

func TestADeployChecksThePoolCapabilityRecord(t *testing.T) {
	t.Run("a served id deploys", func(t *testing.T) {
		src := &recordingCapabilityRecord{known: map[string]engine.CapabilityState{
			"call.cleat_sleep": {Served: true},
		}}
		api, deploys := capAPI(t, src, nil)
		code, body := postCapabilityDeploy(t, api, "cap-met", capGuest(t, "cap-met", "cleat_sleep"), false, "")
		if code != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body = %s", code, body)
		}
		if *deploys != 1 {
			t.Errorf("%d definition writes, want 1", *deploys)
		}
		if strings.Contains(string(body), "capability_check") {
			t.Errorf("the 201 body %s carries capability_check for a known required set", body)
		}
	})

	t.Run("only disabled rows is a 422 naming the source", func(t *testing.T) {
		src := &recordingCapabilityRecord{known: map[string]engine.CapabilityState{
			"call.cleat_fetch": {Disabled: true, DisabledBy: []string{"--enable-workflow-fetch"}},
		}}
		api, deploys := capAPI(t, src, nil)
		code, body := postCapabilityDeploy(t, api, "cap-disabled", capGuest(t, "cap-disabled", "cleat_fetch"), false, "")
		if code != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422; body = %s", code, body)
		}
		var got missingCapabilityBody
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("decode the refusal body: %v\n%s", err, body)
		}
		if len(got.Missing) != 1 {
			t.Fatalf("missing_capabilities = %+v, want one entry", got.Missing)
		}
		m := got.Missing[0]
		if m.ID != "call.cleat_fetch" || m.Code != engine.CapabilityCodeDisabledByDeployment {
			t.Errorf("missing = %+v, want call.cleat_fetch / %s", m, engine.CapabilityCodeDisabledByDeployment)
		}
		if !strings.Contains(m.Detail, "--enable-workflow-fetch") {
			t.Errorf("detail = %q, want the source named", m.Detail)
		}
		// The KEY NAMES, read as a map, not through a struct: encoding/json matches an object key
		// against a struct tag CASE-INSENSITIVELY, so a struct with `json:"id"` accepts a wire key
		// "ID", and a missing tag would go unnoticed (measured: dropping the tag from
		// MissingCapability left the struct-decoded assertion above green). cleat#4935.
		var asMap struct {
			Missing []map[string]json.RawMessage `json:"missing_capabilities"`
		}
		if err := json.Unmarshal(body, &asMap); err != nil || len(asMap.Missing) != 1 {
			t.Fatalf("missing_capabilities as a map = %v (err %v), want one entry", asMap.Missing, err)
		}
		for _, key := range []string{"id", "code", "detail"} {
			if _, ok := asMap.Missing[0][key]; !ok {
				t.Errorf("missing_capabilities[0] has no %q key: the wire shape is id/code/detail, never Go field names (cleat#4935)", key)
			}
		}
		if !strings.Contains(got.Error, "allow_missing_capabilities") {
			t.Errorf("error = %q, want the way out named", got.Error)
		}
		if *deploys != 0 {
			t.Errorf("%d definition writes for a refused deploy, want 0", *deploys)
		}
	})

	t.Run("an id with no row is a 422 tier-lacks-capability", func(t *testing.T) {
		src := &recordingCapabilityRecord{known: map[string]engine.CapabilityState{}}
		api, deploys := capAPI(t, src, nil)
		code, body := postCapabilityDeploy(t, api, "cap-absent", capGuest(t, "cap-absent", "cleat_sleep"), false, "")
		if code != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422; body = %s", code, body)
		}
		var got missingCapabilityBody
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("decode the refusal body: %v\n%s", err, body)
		}
		if len(got.Missing) != 1 || got.Missing[0].ID != "call.cleat_sleep" || got.Missing[0].Code != engine.CapabilityCodeTierLacks {
			t.Errorf("missing = %+v, want call.cleat_sleep / %s", got.Missing, engine.CapabilityCodeTierLacks)
		}
		if *deploys != 0 {
			t.Errorf("%d definition writes for a refused deploy, want 0", *deploys)
		}
	})

	t.Run("an env import the contract does not define is a 422 tier-lacks-capability", func(t *testing.T) {
		src := &recordingCapabilityRecord{known: map[string]engine.CapabilityState{}}
		api, _ := capAPI(t, src, nil)
		code, body := postCapabilityDeploy(t, api, "cap-unknown-id", capGuest(t, "cap-unknown-id", "test_not_in_registry_xyz"), false, "")
		if code != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422; body = %s", code, body)
		}
		var got missingCapabilityBody
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("decode the refusal body: %v\n%s", err, body)
		}
		if len(got.Missing) != 1 || got.Missing[0].ID != "call.test_not_in_registry_xyz" || got.Missing[0].Code != engine.CapabilityCodeTierLacks {
			t.Errorf("missing = %+v, want call.test_not_in_registry_xyz / %s: no worker can ever serve an id the contract does not define", got.Missing, engine.CapabilityCodeTierLacks)
		}
	})

	t.Run("an unreadable record fails closed with a 501 and writes nothing", func(t *testing.T) {
		var buf bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
		t.Cleanup(func() { slog.SetDefault(prev) })

		src := &recordingCapabilityRecord{err: errors.New("pq: connection refused")}
		api, deploys := capAPI(t, src, nil)
		code, body := postCapabilityDeploy(t, api, "cap-unreadable", capGuest(t, "cap-unreadable", "cleat_sleep"), false, "")
		if code != http.StatusNotImplemented {
			t.Fatalf("status = %d, want 501; body = %s", code, body)
		}
		if *deploys != 0 {
			t.Errorf("%d definition writes after an unreadable record, want 0", *deploys)
		}
		if !strings.Contains(buf.String(), "pq: connection refused") {
			t.Errorf("log = %q, want the driver text logged: the body is a fixed sentence, so this is the only place the cause appears", buf.String())
		}
	})

	t.Run("zero required ids reads the record not at all", func(t *testing.T) {
		src := &recordingCapabilityRecord{err: errors.New("a read here would have answered 501")}
		api, deploys := capAPI(t, src, nil)
		// A valid core module with no imports: the required set is known and empty.
		code, body := postCapabilityDeploy(t, api, "cap-none", []byte("\x00asm\x01\x00\x00\x00"), false, "")
		if code != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body = %s", code, body)
		}
		if n := src.callCount(); n != 0 {
			t.Fatalf("the pool record was read %d time(s) for a zero-id set, want 0", n)
		}
		if *deploys != 1 {
			t.Errorf("%d definition writes, want 1", *deploys)
		}
	})

	t.Run("the override deploys, records once, and warns with the ids and the actor", func(t *testing.T) {
		var buf bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
		t.Cleanup(func() { slog.SetDefault(prev) })

		src := &recordingCapabilityRecord{known: map[string]engine.CapabilityState{}}
		api, deploys := capAPI(t, src, nil)
		code, body := postCapabilityDeploy(t, api, "cap-override", capGuest(t, "cap-override", "cleat_sleep"), true, "alice")
		if code != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body = %s", code, body)
		}
		if *deploys != 1 {
			t.Errorf("%d definition writes, want 1", *deploys)
		}
		got := src.recorded()
		if len(got) != 1 {
			t.Fatalf("%d override records, want exactly one", len(got))
		}
		rec := got[0]
		if rec.Definition != "cap-override" || rec.Version != 1 || rec.Via != "rest" || rec.Actor != "alice" || rec.TenantID != engine.DefaultTenantUUID {
			t.Errorf("record = %+v, want the definition, version 1, rest, alice and the default tenant", rec)
		}
		if len(rec.Missing) != 1 || rec.Missing[0].ID != "call.cleat_sleep" {
			t.Errorf("record.Missing = %+v, want the missing id", rec.Missing)
		}
		logged := buf.String()
		if !strings.Contains(logged, "level=WARN") || !strings.Contains(logged, "call.cleat_sleep") || !strings.Contains(logged, "alice") {
			t.Errorf("log = %q, want a WARN naming the missing id and the actor", logged)
		}
	})

	t.Run("an override whose record cannot be written is a 501 and writes nothing", func(t *testing.T) {
		src := &recordingCapabilityRecord{known: map[string]engine.CapabilityState{}, recordErr: errors.New("table is gone")}
		api, deploys := capAPI(t, src, nil)
		code, body := postCapabilityDeploy(t, api, "cap-override-unwritable", capGuest(t, "cap-override-unwritable", "cleat_sleep"), true, "")
		if code != http.StatusNotImplemented {
			t.Fatalf("status = %d, want 501; body = %s", code, body)
		}
		if *deploys != 0 {
			t.Errorf("%d definition writes after an unwritable override, want 0: there is no override without its record", *deploys)
		}
	})

	t.Run("a component is admitted with capability_check and records nothing", func(t *testing.T) {
		var buf bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
		t.Cleanup(func() { slog.SetDefault(prev) })

		// nil record: an unmeasured set returns before any read, so a read would be a 501.
		api, deploys := capAPI(t, nil, nil)
		code, body := postCapabilityDeploy(t, api, "cap-component", capComponentHeader(), false, "")
		if code != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body = %s", code, body)
		}
		if *deploys != 1 {
			t.Errorf("%d definition writes, want 1: an unmeasured set is admitted", *deploys)
		}
		var got struct {
			CapabilityCheck *struct {
				Status string `json:"status"`
				Reason string `json:"reason"`
			} `json:"capability_check"`
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("decode the 201 body: %v\n%s", err, body)
		}
		if got.CapabilityCheck == nil || got.CapabilityCheck.Status != "unmeasured" || got.CapabilityCheck.Reason == "" {
			t.Errorf("capability_check = %+v, want status unmeasured and a reason; body = %s", got.CapabilityCheck, body)
		}
		logged := buf.String()
		if !strings.Contains(logged, "level=WARN") || !strings.Contains(logged, "cap-component") || !strings.Contains(logged, "version=1") {
			t.Errorf("log = %q, want a WARN naming the definition and version", logged)
		}
	})

	t.Run("an unparseable artefact is admitted with capability_check too", func(t *testing.T) {
		api, deploys := capAPI(t, nil, nil)
		// A core header with a dangling import-section marker: DeriveImports cannot parse it.
		code, body := postCapabilityDeploy(t, api, "cap-truncated", append([]byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}, 0x02), false, "")
		if code != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body = %s", code, body)
		}
		if *deploys != 1 {
			t.Errorf("%d definition writes, want 1: an unparseable artefact is admitted, not refused", *deploys)
		}
		var got struct {
			CapabilityCheck *struct {
				Status string `json:"status"`
				Reason string `json:"reason"`
			} `json:"capability_check"`
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("decode the 201 body: %v\n%s", err, body)
		}
		if got.CapabilityCheck == nil || got.CapabilityCheck.Status != "unmeasured" || got.CapabilityCheck.Reason == "" {
			t.Errorf("capability_check = %+v, want status unmeasured and a reason; body = %s", got.CapabilityCheck, body)
		}
	})

	t.Run("an unmeasured redeploy that is a no-op carries capability_check on its 200 body", func(t *testing.T) {
		api, _ := capAPI(t, nil, &engine.WorkflowDefUnchangedError{Name: "cap-noop", Version: 1, Digest: "d"})
		code, body := postCapabilityDeploy(t, api, "cap-noop", capComponentHeader(), false, "")
		if code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", code, body)
		}
		var got map[string]any
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("decode the 200 body: %v\n%s", err, body)
		}
		cc, ok := got["capability_check"].(map[string]any)
		if !ok || cc["status"] != "unmeasured" {
			t.Errorf("capability_check = %v, want an unmeasured payload on the 200 no-op body; body = %s", got["capability_check"], body)
		}
	})
}
