package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/wasm"
)

func TestDeveloperRoutesServeDeclaredKeys(t *testing.T) {
	wf := populatedWireFixture[engine.WorkflowInstance](t)
	wf.ID, wf.Status = "wf-1", "completed"
	event := populatedWireFixture[engine.EventRecord](t)
	promise := populatedWireFixture[engine.PromiseInfo](t)
	promise.PromiseID, promise.Status = "p-1", "resolved"
	schedule := populatedWireFixture[engine.Schedule](t)
	install := populatedWireFixture[engine.InstallLibraryResult](t)
	lp := populatedPluginStatus(t)

	ms := &mockStore{
		getWorkflowByIDFn: func(context.Context, string) (*engine.WorkflowInstance, error) { return &wf, nil },
		getTerminalRunFn:  func(context.Context, string) (*engine.WorkflowInstance, error) { return &wf, nil },
		listWorkflowsFn: func(context.Context, engine.WorkflowFilter) ([]engine.WorkflowInstance, error) {
			return []engine.WorkflowInstance{wf}, nil
		},
		countEventHistoryFn: func(context.Context, string) (int, error) { return 7, nil },
		loadEventHistoryPaginatedFn: func(_ context.Context, _ string, offset, limit int) ([]engine.EventRecord, error) {
			if offset != 2 || limit != 1 {
				return nil, fmt.Errorf("history page offset=%d limit=%d, want 2 and 1", offset, limit)
			}
			return []engine.EventRecord{event}, nil
		},
		listPromisesFn: func(context.Context, string) ([]engine.PromiseInfo, error) {
			return []engine.PromiseInfo{promise}, nil
		},
		listSchedulesFn: func(context.Context) ([]engine.Schedule, error) { return []engine.Schedule{schedule}, nil },
		getQueryStateFn: func(context.Context, string, string) (string, error) { return "v", nil },
	}
	srv := newTestAPIServer(ms)
	srv.store = &wireInstallStore{mockStore: ms, result: install}
	srv.worker.plugList = []*plugin.LoadedPlugin{lp}
	srv.plugins = http.HandlerFunc(srv.servePluginStatuses)

	runKeys := wireTypeKeys[WorkflowInstanceWire]()
	eventKeys := wireTypeKeys[EventRecordWire]()
	promiseKeys := wireTypeKeys[PromiseInfoWire]()
	// The anonymous descriptor is flattened by encoding/json.
	pluginKeys := []string{"author", "database_access", "description", "error", "healthy", "name", "requires", "version"}
	for _, tc := range []struct {
		path    string
		keys    []string
		list    bool
		history bool
	}{
		{path: "/api/workflows", keys: runKeys, list: true},
		{path: "/api/workflows/wf-1", keys: runKeys},
		{path: "/api/workflows/wf-1/terminal", keys: runKeys},
		{path: "/api/instances/wf-1", keys: runKeys},
		{path: "/api/dead-letters", keys: runKeys, list: true},
		{path: "/api/workflows/wf-1/history", keys: eventKeys, list: true, history: true},
		{path: "/api/instances/wf-1/events", keys: eventKeys, list: true, history: true},
		{path: "/api/workflows/wf-1/promises", keys: promiseKeys, list: true},
		{path: "/api/workflows/wf-1/promises/p-1", keys: promiseKeys},
		{path: "/api/schedules", keys: wireTypeKeys[ScheduleWire](), list: true},
		{path: "/api/plugins", keys: pluginKeys, list: true},
		{path: "/api/workflows/wf-1?key=k", keys: []string{"key", "value"}},
	} {
		t.Run(strings.TrimPrefix(tc.path, "/"), func(t *testing.T) {
			target := tc.path
			if tc.history {
				target += "?offset=2&limit=1"
			}
			rec := serveDeveloperWire(srv, http.MethodGet, target, nil)
			requireWireStatus(t, rec, http.StatusOK)
			if tc.history && rec.Header().Get("X-Total-Count") != "7" {
				t.Errorf("X-Total-Count = %q, want 7", rec.Header().Get("X-Total-Count"))
			}
			rows := []json.RawMessage{rec.Body.Bytes()}
			if tc.list {
				rows = decodeWireRows(t, rec.Body.Bytes())
			}
			for _, row := range rows {
				assertWireKeys(t, row, tc.keys)
			}
		})
	}
	t.Run("POST /api/libraries/{library}/install", func(t *testing.T) {
		rec := serveDeveloperWire(srv, http.MethodPost, "/api/libraries/lib-a/install", strings.NewReader(`{"bundle_version":"2.0.0"}`))
		requireWireStatus(t, rec, http.StatusOK)
		fields := assertWireKeys(t, rec.Body.Bytes(), wireTypeKeys[InstallLibraryResultWire]())
		for _, row := range decodeWireRows(t, fields["members"]) {
			assertWireKeys(t, row, wireTypeKeys[InstalledLibraryMemberWire]())
		}
	})
}

func TestRefusalsServeMissingPluginKeys(t *testing.T) {
	ms := &mockStore{}
	srv := newTestAPIServer(ms)
	srv.store = &wireInstallStore{
		mockStore: ms,
		err: &engine.UnmetPluginDepsError{Missing: []engine.MissingPlugin{
			{Name: "wire-fixture", Constraint: ">=1.2", DeclaredBy: "lib-a.member@1"},
		}},
	}
	srv.pluginReg = &recordingPluginSource{}
	bin, err := wasm.WriteMetadata([]byte("\x00asm\x01\x00\x00\x00"), &wasm.Metadata{
		WorkflowName: "w", WorkflowVersion: 1, ABIVersion: 1, MinCompatibleVersion: 1, EntryPoints: []string{"run"},
		PluginDeps: map[string]string{"wire-fixture": ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, body string }{
		{"/api/libraries/lib-a/install", `{"bundle_version":"1.0.0"}`},
		{"/api/definitions", fmt.Sprintf(`{"name":"w","wasm_bytes_base64":%q}`, base64.StdEncoding.EncodeToString(bin))},
	} {
		t.Run(strings.TrimPrefix(tc.path, "/"), func(t *testing.T) {
			rec := serveDeveloperWire(srv, http.MethodPost, tc.path, strings.NewReader(tc.body))
			requireWireStatus(t, rec, http.StatusUnprocessableEntity)
			fields := assertWireKeys(t, rec.Body.Bytes(), []string{"error", "missing_plugins"})
			for _, row := range decodeWireRows(t, fields["missing_plugins"]) {
				assertWireKeys(t, row, []string{"constraint", "declared_by", "name"})
			}
		})
	}
}

type wireInstallStore struct {
	*mockStore
	result engine.InstallLibraryResult
	err    error
}

func (s *wireInstallStore) InstallLibraryBundle(context.Context, engine.InstallLibraryRequest) (engine.InstallLibraryResult, error) {
	return s.result, s.err
}

func serveDeveloperWire(srv *apiServer, method, path string, body io.Reader) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	registerRoutes(mux, srv)
	req := httptest.NewRequest(method, path, body)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func requireWireStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d: %s", rec.Code, want, rec.Body)
	}
}

func decodeWireRows(t *testing.T, raw []byte) []json.RawMessage {
	t.Helper()
	var rows []json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) == 0 {
		t.Fatalf("expected a populated array, got %s: %v", raw, err)
	}
	return rows
}

func wireTypeKeys[T any]() []string {
	return sortedFieldTupleKeys(fieldTuples(reflect.TypeFor[T]()))
}

func assertWireKeys(t *testing.T, raw []byte, want []string) map[string]json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		t.Fatalf("expected object, got %s: %v", raw, err)
	}
	var missing, extra []string
	for _, name := range want {
		if _, present := fields[name]; !present {
			missing = append(missing, name)
		}
	}
	for name := range fields {
		if !slices.Contains(want, name) {
			extra = append(extra, name)
		}
	}
	if len(missing) != 0 || len(extra) != 0 {
		slices.Sort(extra)
		t.Errorf("missing keys %v, extra keys %v", missing, extra)
	}
	return fields
}

func TestWireConvertersPreserveJSON(t *testing.T) {
	wf := populatedWireFixture[engine.WorkflowInstance](t)
	event := populatedWireFixture[engine.EventRecord](t)
	promise := populatedWireFixture[engine.PromiseInfo](t)
	schedule := populatedWireFixture[engine.Schedule](t)
	install := populatedWireFixture[engine.InstallLibraryResult](t)
	lp := populatedPluginStatus(t)
	legacyPluginStatus := struct {
		plugin.PluginInfo
		Healthy bool   `json:"healthy"`
		Error   string `json:"error,omitempty"`
	}{lp.Plugin.Info(), lp.Healthy, lp.Error.Error()}
	for _, tc := range []struct {
		name          string
		wire, storage any
	}{
		{"workflow", workflowInstanceWireFrom(wf), wf},
		{"event", eventRecordWireFrom(event), event},
		{"promise", promiseInfoWireFrom(promise), promise},
		{"schedule", scheduleWireFrom(schedule), schedule},
		{"install", installLibraryResultWireFrom(install), install},
		{"plugin", pluginStatusWireFrom(lp), legacyPluginStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, got := marshalWireFixture(t, tc.storage), marshalWireFixture(t, tc.wire)
			if got != want {
				t.Errorf("JSON changed\n got %s\nwant %s", got, want)
			}
		})
	}
}

func TestWireConvertersPreserveEmptyLists(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		nilInput, emptyInput any
		wantEmpty            string
	}{
		{"workflows", workflowInstanceWiresFrom(nil, false), workflowInstanceWiresFrom([]engine.WorkflowInstance{}, false), "[]"},
		{"events", eventRecordWiresFrom(nil), eventRecordWiresFrom([]engine.EventRecord{}), "[]"},
		{"promises", promiseInfoWiresFrom(nil), promiseInfoWiresFrom([]engine.PromiseInfo{}), "[]"},
		{"schedules", scheduleWiresFrom(nil), scheduleWiresFrom([]engine.Schedule{}), "[]"},
		{"members", installLibraryResultWireFrom(engine.InstallLibraryResult{}).Members,
			installLibraryResultWireFrom(engine.InstallLibraryResult{Members: []engine.InstalledLibraryMember{}}).Members, "[]"},
		{"plugins", pluginStatuses(nil), pluginStatuses([]*plugin.LoadedPlugin{}), "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := marshalWireFixture(t, tc.nilInput); got != "null" {
				t.Errorf("nil input encodes as %s, want null", got)
			}
			if got := marshalWireFixture(t, tc.emptyInput); got != tc.wantEmpty {
				t.Errorf("empty input encodes as %s, want %s", got, tc.wantEmpty)
			}
		})
	}
	if got := marshalWireFixture(t, workflowInstanceWiresFrom(nil, true)); got != "[]" {
		t.Errorf("redacted nil workflow list encodes as %s, want []", got)
	}
}

func marshalWireFixture(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// Set every JSON field, including optional ones. Field-specific sentinels
// distinguish dropped assignments and same-type fields copied from the wrong source.
func populatedWireFixture[T any](t *testing.T) T {
	t.Helper()
	var out T
	fillWireFixture(t, reflect.ValueOf(&out).Elem(), "fixture", 1)
	return out
}

func fillWireFixture(t *testing.T, v reflect.Value, label string, number int64) {
	t.Helper()
	switch v.Type() {
	case reflect.TypeFor[time.Time]():
		v.Set(reflect.ValueOf(time.Unix(number, 0).UTC()))
		return
	case reflect.TypeFor[json.RawMessage]():
		v.SetBytes([]byte(fmt.Sprintf(`{"fixture":%q}`, label)))
		return
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			f := v.Type().Field(i)
			if f.IsExported() && f.Tag.Get("json") != "-" {
				fillWireFixture(t, v.Field(i), f.Name, number+int64(i))
			}
		}
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fillWireFixture(t, v.Elem(), label, number)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillWireFixture(t, v.Index(0), label, number)
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		key, value := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fillWireFixture(t, key, label+"Key", number)
		fillWireFixture(t, value, label+"Value", number)
		v.SetMapIndex(key, value)
	case reflect.String:
		v.SetString(label)
	case reflect.Int, reflect.Int64:
		v.SetInt(number)
	case reflect.Bool:
		v.SetBool(true)
	default:
		t.Fatalf("fixture field %s uses unsupported type %s", label, v.Type())
	}
}

type wireStatusPlugin struct {
	plugin.Plugin
	info plugin.PluginInfo
}

func (p wireStatusPlugin) Info() plugin.PluginInfo { return p.info }

func populatedPluginStatus(t *testing.T) *plugin.LoadedPlugin {
	return &plugin.LoadedPlugin{
		Plugin:  wireStatusPlugin{info: populatedWireFixture[plugin.PluginInfo](t)},
		Healthy: true,
		Error:   errors.New("fixture plugin error"),
	}
}
