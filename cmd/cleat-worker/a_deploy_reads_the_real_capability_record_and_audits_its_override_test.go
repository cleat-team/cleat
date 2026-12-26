package main

// cleat#4946 slice 3b: the deploy route reading the REAL pool capability record, not a fake,
// on all three dialects, because the table name and its SQL are per dialect. A registration-
// shaped write makes one id served and one disabled; the override writes a real audit row.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

func TestADeployReadsTheRealCapabilityRecordAndAuditsItsOverride(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			defer be.Cleanup()
			ctx := context.Background()
			testutil.SetupFullSchema(t, be.DB, be.Dialect)
			d := engine.Dialect(be.Dialect)

			var store engine.WorkflowStore
			switch be.Dialect {
			case testutil.DialectPostgres:
				store = engine.NewPostgresStore(be.DB)
			case testutil.DialectMySQL:
				store = engine.NewMySQLStore(be.DB)
			case testutil.DialectMSSQL:
				factory := engine.NewMSSQLStoreFactory(os.Getenv("CLEAT_TEST_MSSQL"))
				s, closer, err := factory.OpenStore(ctx, engine.DefaultTenantUUID, "default")
				if err != nil {
					t.Fatalf("OpenStore on %s: %v", be.Name, err)
				}
				t.Cleanup(func() { _ = closer.Close() })
				store = s
			default:
				t.Fatalf("unhandled dialect %s", be.Dialect)
			}

			// No fake: the route reads be.DB, the way a worker's --db is read in production.
			api := &apiServer{store: store, worker: newTestWorker(&mockStore{}), maxBodySize: 1 << 20,
				db: be.DB, factory: dialectOnlyFactory{d: d}}
			mux := http.NewServeMux()
			registerRoutes(mux, api)

			suffix := uuid.New().String()[:8]
			served := "test-served-" + suffix
			disabled := "test-disabled-" + suffix
			absent := "test-absent-" + suffix
			workerID := "cap-worker-" + suffix
			capTable, ovTable := "admin.registered_capabilities", "admin.capability_admission_overrides"
			if d == engine.DialectMySQL {
				capTable, ovTable = "registered_capabilities", "capability_admission_overrides"
			}
			ph := func(n int) string {
				switch d {
				case engine.DialectPostgres:
					return fmt.Sprintf("$%d", n)
				case engine.DialectMSSQL:
					return fmt.Sprintf("@p%d", n)
				default:
					return "?"
				}
			}
			// A defer, not t.Cleanup: registered after `defer be.Cleanup()` so LIFO runs it
			// FIRST, while be.DB is still open. Every error is reported -- a cleanup that runs
			// against a closed pool fails silently and leaves a live worker row that fails
			// cmd/cleatctl's reseal test minutes later (cleat#3942/#3945).
			defer func() {
				if _, err := be.DB.Exec(`DELETE FROM `+capTable+` WHERE capability_id IN (`+ph(1)+`, `+ph(2)+`, `+ph(3)+`)`, "call."+served, "call."+disabled, "call."+absent); err != nil {
					t.Errorf("cleanup: delete capability rows: %v", err)
				}
				if _, err := be.DB.Exec(`DELETE FROM `+ovTable+` WHERE definition_name LIKE `+ph(1), "%"+suffix); err != nil {
					t.Errorf("cleanup: delete override rows: %v", err)
				}
				if err := (&engine.WorkerRegistry{DB: be.DB, Dialect: d}).Deregister(context.Background(), workerID); err != nil {
					t.Errorf("cleanup: deregister %s: %v", workerID, err)
				}
			}()

			// A real registration, the call a worker makes at startup, records the rows the
			// deploy check reads.
			if err := (&engine.WorkerRegistry{DB: be.DB, Dialect: d}).Register(ctx,
				engine.WorkerRegistration{WorkerID: workerID, Hostname: "h", PID: 1, Capabilities: []engine.CapabilityRow{
					{ID: "call." + served, State: engine.CapabilityServed},
					{ID: "call." + disabled, State: engine.CapabilityDisabled, DisabledBy: "--test-flag"},
				}}); err != nil {
				t.Fatalf("Register: %v", err)
			}

			upload := func(t *testing.T, name string, ids []string, allow bool) (int, map[string]any) {
				t.Helper()
				wasmBytes := capGuest(t, name, ids...)
				body := map[string]any{"name": name, "wasm_bytes_base64": base64.StdEncoding.EncodeToString(wasmBytes)}
				if allow {
					body["allow_missing_capabilities"] = true
				}
				raw, _ := json.Marshal(body)
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/definitions", strings.NewReader(string(raw))))
				var resp map[string]any
				_ = json.Unmarshal(rec.Body.Bytes(), &resp)
				return rec.Code, resp
			}
			rows := func(name string) int {
				defs, err := store.ListWorkflowDefs(ctx, name)
				if err != nil {
					t.Fatalf("ListWorkflowDefs(%s): %v", name, err)
				}
				return len(defs)
			}
			auditRows := func(name string) int {
				var n int
				if err := be.DB.QueryRow(`SELECT count(*) FROM `+ovTable+` WHERE definition_name = `+ph(1), name).Scan(&n); err != nil {
					t.Fatalf("count audit rows: %v", err)
				}
				return n
			}

			t.Run("an id a real worker registered as served lets the deploy pass", func(t *testing.T) {
				name := "cap-real-ok-" + suffix
				code, resp := upload(t, name, []string{served}, false)
				if code != http.StatusCreated {
					t.Fatalf("status = %d, want 201; body = %v", code, resp)
				}
				if rows(name) != 1 {
					t.Errorf("%d rows, want 1", rows(name))
				}
				if auditRows(name) != 0 {
					t.Error("an audit row exists for a deploy that needed no override")
				}
			})

			t.Run("an id a real worker registered as disabled is a 422 naming the source, and nothing is written", func(t *testing.T) {
				name := "cap-real-disabled-" + suffix
				code, resp := upload(t, name, []string{disabled}, false)
				if code != http.StatusUnprocessableEntity {
					t.Fatalf("status = %d, want 422; body = %v", code, resp)
				}
				list, _ := resp["missing_capabilities"].([]any)
				if len(list) != 1 {
					t.Fatalf("missing_capabilities = %v, want one entry", resp["missing_capabilities"])
				}
				m, _ := list[0].(map[string]any)
				if m["id"] != "call."+disabled || m["code"] != engine.CapabilityCodeDisabledByDeployment {
					t.Errorf("missing = %v, want call.%s / %s", m, disabled, engine.CapabilityCodeDisabledByDeployment)
				}
				if detail, _ := m["detail"].(string); !strings.Contains(detail, "--test-flag") {
					t.Errorf("detail = %q, want the disabling source named", detail)
				}
				if rows(name) != 0 || auditRows(name) != 0 {
					t.Errorf("a refused deploy left %d definition rows and %d audit rows, want none", rows(name), auditRows(name))
				}
			})

			t.Run("an id the pool has never recorded is a 422 tier-lacks-capability", func(t *testing.T) {
				name := "cap-real-absent-" + suffix
				code, resp := upload(t, name, []string{"never-" + suffix}, false)
				if code != http.StatusUnprocessableEntity {
					t.Fatalf("status = %d, want 422; body = %v", code, resp)
				}
				list, _ := resp["missing_capabilities"].([]any)
				if len(list) != 1 {
					t.Fatalf("missing_capabilities = %v, want one entry", resp["missing_capabilities"])
				}
				m, _ := list[0].(map[string]any)
				if m["id"] != "call.never-"+suffix || m["code"] != engine.CapabilityCodeTierLacks {
					t.Errorf("missing = %v, want call.never-%s / %s", m, suffix, engine.CapabilityCodeTierLacks)
				}
			})

			t.Run("the override deploys and writes one real audit row", func(t *testing.T) {
				name := "cap-real-override-" + suffix
				code, resp := upload(t, name, []string{absent}, true)
				if code != http.StatusCreated {
					t.Fatalf("status = %d, want 201; body = %v", code, resp)
				}
				if rows(name) != 1 {
					t.Errorf("%d definition rows, want 1", rows(name))
				}
				var tenant, via, missingJSON string
				var version int
				if err := be.DB.QueryRow(`SELECT for_tenant_id, definition_version, via, missing_capabilities FROM `+ovTable+` WHERE definition_name = `+ph(1), name).
					Scan(&tenant, &version, &via, &missingJSON); err != nil {
					t.Fatalf("read the audit row: %v (no row means the override was not recorded)", err)
				}
				if tenant != engine.DefaultTenantUUID || version != 1 || via != "rest" || !strings.Contains(missingJSON, "call."+absent) {
					t.Errorf("audit row = tenant %q version %d via %q missing %q, want the default tenant, version 1, rest and call.%s", tenant, version, via, missingJSON, absent)
				}
				if auditRows(name) != 1 {
					t.Errorf("%d audit rows, want exactly 1", auditRows(name))
				}
			})
		})
	}
}
