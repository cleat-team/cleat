package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/contract"
	"github.com/cleat-team/cleat/engine"
)

// fixedDialectFactory reports the dialect a test needs. Only Dialect is called by
// the capabilities route, so the embedded interface stays nil.
type fixedDialectFactory struct {
	engine.StoreFactory
	dialect engine.Dialect
}

func (f *fixedDialectFactory) Dialect() engine.Dialect { return f.dialect }

// enableAdminAPIFor flips the deployment-wide gate for one test.
func enableAdminAPIFor(t *testing.T, enabled bool) {
	t.Helper()
	old := enableAdminAPI
	v := enabled
	enableAdminAPI = &v
	t.Cleanup(func() { enableAdminAPI = old })
}

// capabilitiesServer builds a server with a fake change-feed switch reader and
// returns a counter of how many times the reader was invoked.
func capabilitiesServer(t *testing.T, dialect engine.Dialect, sharded bool, switchValue bool, switchErr error, workflowFetch bool) (*apiServer, *http.ServeMux, *int) {
	t.Helper()
	ms := &mockStore{}
	api := newTestAPIServer(ms)
	api.factory = &fixedDialectFactory{dialect: dialect}
	if sharded {
		api.store = &engine.ShardedStore{}
	}
	api.worker.workflowFetch = workflowFetch
	reads := 0
	api.readChangeFeedSwitch = func(context.Context) (bool, error) {
		reads++
		if switchErr != nil {
			return false, switchErr
		}
		return switchValue, nil
	}
	enableAdminAPIFor(t, true)
	mux := http.NewServeMux()
	registerRoutes(mux, api)
	return api, mux, &reads
}

func getCapabilities(t *testing.T, mux *http.ServeMux) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/admin/capabilities", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// TestCapabilitiesRouteServesTheDeclaredWireType asserts the json NAMES, not the Go
// field names (#4935/E9), and that an empty state is [] and never null.
func TestCapabilitiesRouteServesTheDeclaredWireType(t *testing.T) {
	_, mux, _ := capabilitiesServer(t, engine.DialectPostgres, false, false, nil, false)
	rec := getCapabilities(t, mux)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.Bytes()

	var wire map[string]json.RawMessage
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatalf("body is not a JSON object: %v", err)
	}
	for _, key := range []string{"schema_version", "deployment_tier", "implementation", "registry_version", "capabilities", "disabled", "unavailable", "limits"} {
		if _, ok := wire[key]; !ok {
			t.Errorf("body has no %q field; got keys %v", key, mapKeys(wire))
		}
	}
	for _, goName := range []string{"SchemaVersion", "DeploymentTier", "Capabilities", "Disabled", "Unavailable", "MaxBodySize"} {
		if strings.Contains(string(body), `"`+goName+`"`) {
			t.Errorf("body carries the Go field name %q; the wire contract is the json tag", goName)
		}
	}

	// Limits carries the closed vocabulary by its json names.
	var limits map[string]json.RawMessage
	if err := json.Unmarshal(wire["limits"], &limits); err != nil {
		t.Fatalf("limits is not an object: %v", err)
	}
	for _, key := range []string{"max-body-size", "max-priority-magnitude", "wasm-memory-max-mb", "wasm-instance-timeout", "max-queued"} {
		if _, ok := limits[key]; !ok {
			t.Errorf("limits has no %q field; got %v", key, mapKeys(limits))
		}
	}

	// Unavailable is empty on unsharded postgres and must marshal as [], not null.
	if got := strings.TrimSpace(string(wire["unavailable"])); got != "[]" {
		t.Errorf("unavailable = %s, want [] (an empty state is an empty array, never null)", got)
	}

	// A disabled entry names its source by json names.
	var disabled []map[string]json.RawMessage
	if err := json.Unmarshal(wire["disabled"], &disabled); err != nil {
		t.Fatalf("disabled is not an array of objects: %v", err)
	}
	if len(disabled) != 2 {
		t.Fatalf("disabled = %s, want the flag row and the database-setting row", wire["disabled"])
	}
	for _, e := range disabled {
		if _, ok := e["by"]; !ok {
			t.Errorf("disabled entry has no by: %v", e)
			continue
		}
		var by map[string]string
		if err := json.Unmarshal(e["by"], &by); err != nil {
			t.Fatalf("by is not an object: %v", err)
		}
		if by["kind"] == "" || by["name"] == "" {
			t.Errorf("by = %v, want kind and name", by)
		}
	}
}

func mapKeys(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func decodeServed(t *testing.T, body []byte) contract.ServedAdvertisement {
	t.Helper()
	var s contract.ServedAdvertisement
	if err := json.Unmarshal(body, &s); err != nil {
		t.Fatalf("decode served: %v", err)
	}
	return s
}

// TestCapabilitiesRouteReflectsTheWorkflowFetchFlag is the assertion the flag-off
// case cannot make: a wired field and a zero value look identical when the flag is
// off.
func TestCapabilitiesRouteReflectsTheWorkflowFetchFlag(t *testing.T) {
	for _, tc := range []struct {
		name          string
		workflowFetch bool
		wantState     string
	}{
		{"off", false, "disabled"},
		{"on", true, "capabilities"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, mux, _ := capabilitiesServer(t, engine.DialectPostgres, false, true, nil, tc.workflowFetch)
			served := decodeServed(t, getCapabilities(t, mux).Body.Bytes())
			if got := stateOfServed(served, contract.IDWorkflowFetch); got != tc.wantState {
				t.Errorf("call.cleat_fetch state = %q, want %q", got, tc.wantState)
			}
		})
	}
}

func stateOfServed(s contract.ServedAdvertisement, id string) string {
	for _, c := range s.Capabilities {
		if c == id {
			return "capabilities"
		}
	}
	for _, e := range s.Disabled {
		if e.ID == id {
			return "disabled"
		}
	}
	for _, e := range s.Unavailable {
		if e.ID == id {
			return "unavailable"
		}
	}
	return "absent"
}

// TestCapabilitiesRouteReadsTheSwitchOnlyWhereItApplies asserts the reader's CALL
// COUNT, not just its result: an eager implementation would pass a result-only
// assertion on mysql by returning the same disabled state.
func TestCapabilitiesRouteReadsTheSwitchOnlyWhereItApplies(t *testing.T) {
	for _, tc := range []struct {
		name          string
		dialect       engine.Dialect
		sharded       bool
		wantReads     int
		wantState     string
		wantByNameHas string
	}{
		{"postgres reads once", engine.DialectPostgres, false, 1, "disabled", "change-feed switch"},
		{"mysql never reads", engine.DialectMySQL, false, 0, "unavailable", "mysql"},
		{"mssql never reads", engine.DialectMSSQL, false, 0, "unavailable", "mssql"},
		{"sharded never reads", engine.DialectPostgres, true, 0, "unavailable", "sharded worker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, mux, reads := capabilitiesServer(t, tc.dialect, tc.sharded, false, nil, true)
			served := decodeServed(t, getCapabilities(t, mux).Body.Bytes())
			if *reads != tc.wantReads {
				t.Errorf("switch reader invoked %d times, want %d", *reads, tc.wantReads)
			}
			if got := stateOfServed(served, contract.IDChangeFeed); got != tc.wantState {
				t.Errorf("change-feed state = %q, want %q", got, tc.wantState)
			}
			var byName string
			for _, e := range served.Disabled {
				if e.ID == contract.IDChangeFeed {
					byName = e.By.Name
				}
			}
			for _, e := range served.Unavailable {
				if e.ID == contract.IDChangeFeed {
					byName = e.By.Name
				}
			}
			if !strings.Contains(byName, tc.wantByNameHas) {
				t.Errorf("change-feed by.name = %q, want it to contain %q", byName, tc.wantByNameHas)
			}
		})
	}
}

func TestCapabilitiesRouteAnswers501WhenTheSwitchIsUnreadable(t *testing.T) {
	_, mux, _ := capabilitiesServer(t, engine.DialectPostgres, false, false, errors.New("password authentication failed for user cleat"), false)
	rec := getCapabilities(t, mux)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, want 501", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "change-feed switch state could not be read") {
		t.Errorf("body %q does not name the cause generically", body)
	}
	for _, leak := range []string{"change_feed_meta", "password", "cleat", "SELECT"} {
		if strings.Contains(body, leak) {
			t.Errorf("body %q leaks %q; the driver error belongs in the log", body, leak)
		}
	}
}

func TestCapabilitiesRouteRefusesANonGetMethod(t *testing.T) {
	_, mux, _ := capabilitiesServer(t, engine.DialectPostgres, false, true, nil, false)
	req := httptest.NewRequest(http.MethodPost, "/api/admin/capabilities", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	if got := rec.Header().Get("Allow"); got != http.MethodGet {
		t.Errorf("Allow = %q, want GET", got)
	}
}

func TestCapabilitiesRouteIsAbsentUntilTheAdminAPIEnabled(t *testing.T) {
	ms := &mockStore{}
	api := newTestAPIServer(ms)
	api.readChangeFeedSwitch = func(context.Context) (bool, error) { return false, nil }
	enableAdminAPIFor(t, false)
	mux := http.NewServeMux()
	registerRoutes(mux, api)
	rec := getCapabilities(t, mux)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want the admin gate's 404", rec.Code)
	}
}

// TestCapabilitiesRouteServesEffectiveLimitsNotDefaults: a non-default process must
// report what it runs, not the file form's defaults.
func TestCapabilitiesRouteServesEffectiveLimitsNotDefaults(t *testing.T) {
	api, mux, _ := capabilitiesServer(t, engine.DialectPostgres, false, true, nil, false)
	api.maxBodySize = 4096
	api.maxPriorityMagnitude = 17
	mem := 512
	api.worker.wasmMemoryMaxMB = &mem
	api.worker.wasmInstanceTimeout = 45 * time.Second
	api.worker.maxQueued = 7

	served := decodeServed(t, getCapabilities(t, mux).Body.Bytes())
	want := contract.Limits{
		MaxBodySize:          4096,
		MaxPriorityMagnitude: 17,
		WasmMemoryMaxMB:      512,
		WasmInstanceTimeout:  "45s",
		MaxQueued:            7,
	}
	if served.Limits != want {
		t.Errorf("limits = %+v, want the effective %+v", served.Limits, want)
	}
}

func TestEffectiveLimitsNeverPutsZeroOnTheWire(t *testing.T) {
	w := &Worker{} // zero memory limit and zero timeout: both mean "engine default"
	got := effectiveLimits(w, 1<<20, 1000)
	if got.WasmInstanceTimeout != engine.DefaultWasmtimeExecutionTimeout.String() {
		t.Errorf("wasm-instance-timeout = %q, want the engine default %q", got.WasmInstanceTimeout, engine.DefaultWasmtimeExecutionTimeout.String())
	}
	if got.WasmMemoryMaxMB != int(engine.DefaultWasmtimeMemoryLimitBytes>>20) {
		t.Errorf("wasm-memory-max-mb = %d, want the engine default %d", got.WasmMemoryMaxMB, int(engine.DefaultWasmtimeMemoryLimitBytes>>20))
	}
	if got.WasmInstanceTimeout == "0s" {
		t.Error("a zero timeout reached the wire as 0s")
	}
}
