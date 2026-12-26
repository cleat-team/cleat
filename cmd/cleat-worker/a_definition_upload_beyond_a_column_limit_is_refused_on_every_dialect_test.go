package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4878 S2, on real stores. The handler refuses a schema document one of the
// supported databases would reject, with a 400 and before anything is written (D11).
// This test shows, per dialect, that each bound guards a real store refusal: the
// premise rows hand the same document straight to the store, bypassing the handler,
// and record what that dialect's column does with it.
//
// Where a premise row is not asserted: SQL Server was measured only through
// ISJSON(...), not through its store, and PostgreSQL's nesting limit (r7) has no
// measurement before this test, so those rows record the outcome in the log and
// assert nothing. The refusal and control rows hold on every dialect regardless.
func TestAnUploadBeyondAColumnLimitIsRefusedOnEveryDialect(t *testing.T) {
	type row struct {
		label, field, raw, reason string
	}
	refused := []row{
		{"r1", "result", `{"maximum":1e200000}`, "plus its fraction digits"},
		{"r2", "params", `{"minimum":1e-16384}`, "after the decimal point"},
		{"r3", "result", `{"maximum":10e308}`, "range of a double"},
		{"r4", "result", `{"maximum":0e309}`, "plus its fraction digits"},
		{"r5", "result", `{"maximum":1` + zeros(309) + `e-308}`, "before the decimal point"},
		{"r6", "result", `{"properties":{"` + strings.Repeat("a", 65536) + `":{}}}`, "object key"},
		{"r7", "result", nestedNot(99), "deep"},
		{"r8", "result", `{"maximum":1797693134862315500000e287}`, "range of a double"},
		{"r9", "result", `{"maximum":0.` + zeros(30000) + `1` + zeros(169999) + `e200000}`, "plus its fraction digits"},
		// MySQL reads 100000 zeros + 17 significant digits = 100017 fraction digits here, so
		// its exponent limit is 100325; the 100101 written fraction digits would admit 100409.
		{"r10", "result", `{"maximum":0.` + zeros(100000) + `1` + zeros(100) + `e100400}`, "plus its fraction digits"},
	}
	controls := []row{
		{"c1", "result", `{"maximum":1e308}`, ""},
		{"c2", "result", `{"maximum":1.7976931348623157e308,"minimum":-1.7976931348623157e308}`, ""},
		{"c3", "result", `{"maximum":1` + zeros(307) + `e-300}`, ""},
		{"c4", "result", `{"` + strings.Repeat("a", 65535) + `":1}`, ""},
		{"c5", "result", nestedNot(98), ""},
		{"c6", "result", `{"maximum":0.` + zeros(30000) + `1` + zeros(100) + `e30100}`, ""},
		{"c7", "result", `{"maximum":0.` + zeros(100000) + `1` + zeros(100) + `e100300}`, ""},
	}
	// Controls whose spelling Go's own decoder misreads (ParseFloat stops at a 5-digit
	// exponent, so 0.<zeros>1e30100 decodes to the wrong number): the value read back is
	// compared with the one the spelling means instead.
	meant := map[string]float64{"c6": 1e99, "c7": 1e299}
	// The store's own refusal text, by dialect and row.
	storeError := map[testutil.Dialect]map[string]string{
		testutil.DialectPostgres: {"r1": "value overflows numeric format", "r2": "value overflows numeric format", "r9": "value overflows numeric format"},
		testutil.DialectMySQL: {
			// MySQL reads only the fraction digits it holds in its significand (r9: 30017, so
			// the exponent limit is 30325, below the written 200000), not the written count.
			"r9": "Number too big to be stored in double", "r10": "Number too big to be stored in double",
			"r1": "Number too big to be stored in double", "r3": "Number too big to be stored in double",
			"r4": "Number too big to be stored in double", "r5": "Number too big to be stored in double",
			"r8": "Number too big to be stored in double",
			"r6": "key name that is too long", "r7": "exceeds the maximum depth",
		},
	}
	unassertedPremise := map[testutil.Dialect]map[string]bool{
		testutil.DialectPostgres: {"r7": true},
	}

	// Each dialect opens its own database inside its own subtest, so a dialect whose
	// DSN is set runs without PostgreSQL being reachable (NewPluginTestBackends opens
	// PostgreSQL first and would skip the whole test).
	dialects := []struct {
		name    string
		dialect testutil.Dialect
		env     string
		open    func(*testing.T) *sql.DB
	}{
		{"postgres", testutil.DialectPostgres, "", func(t *testing.T) *sql.DB { return testutil.TestDB(t, testutil.DialectPostgres) }},
		{"mysql", testutil.DialectMySQL, "CLEAT_TEST_MYSQL", testutil.MySQLTestDB},
		{"mssql", testutil.DialectMSSQL, "CLEAT_TEST_MSSQL", testutil.MSSQLTestDB},
	}
	for _, d := range dialects {
		d := d
		t.Run(d.name, func(t *testing.T) {
			if d.env != "" && os.Getenv(d.env) == "" {
				t.Skipf("%s not set", d.env)
			}
			be := testutil.PluginTestBackend{Name: d.name, Dialect: d.dialect, DB: d.open(t)}
			defer be.DB.Close()
			ctx := context.Background()
			testutil.SetupFullSchema(t, be.DB, be.Dialect)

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

			// Every definition name carries this run's suffix: the base database outlives the
			// run, and a name left behind by an earlier one (a bypass mutation writes real
			// rows) would read as a refused upload that wrote something.
			run := "x-" + uuid.New().String()[:8]

			var logs bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(prev) })

			api := &apiServer{store: store, worker: newTestWorker(&mockStore{}), maxBodySize: 1 << 20}
			mux := http.NewServeMux()
			registerRoutes(mux, api)

			// post sends the request and, on an unexpected status, fails with the three
			// things that say what happened: the status and body, the X-Request-Id, and
			// the server's own log line for that id (the handler redacts a store error).
			post := func(t *testing.T, name string, r row, want int) string {
				t.Helper()
				k, _ := json.Marshal("Run")
				body := `{"name":"` + name + `","version":1,"wasm_bytes_base64":"` + base64.StdEncoding.EncodeToString(bareWASM) +
					`","entry_point_schemas":{` + string(k) + `:{"` + r.field + `":` + r.raw + `}}}`
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/definitions", strings.NewReader(body)))
				if rec.Code != want {
					id := rec.Header().Get("X-Request-Id")
					line := "none"
					for _, l := range strings.Split(logs.String(), "\n") {
						if id != "" && strings.Contains(l, "request_id="+id) {
							line = l
						}
					}
					t.Fatalf("status %d, want %d; body %.300s; X-Request-Id %q; server log for that id: %.600s", rec.Code, want, rec.Body.String(), id, line)
				}
				return rec.Body.String()
			}
			count := func(t *testing.T, name string) int {
				t.Helper()
				defs, err := store.ListWorkflowDefs(ctx, name)
				if err != nil {
					t.Fatalf("ListWorkflowDefs(%s): %v", name, err)
				}
				return len(defs)
			}

			for _, r := range refused {
				r := r
				t.Run("refused_"+r.label, func(t *testing.T) {
					name := run + "-" + r.label
					msg := post(t, name, r, http.StatusBadRequest)
					if !strings.Contains(msg, r.reason) {
						t.Errorf("refused for another reason: want %q in %.300s", r.reason, msg)
					}
					if n := count(t, name); n != 0 {
						t.Errorf("%d definition(s) written by a refused upload", n)
					}
				})
			}
			for _, r := range controls {
				r := r
				t.Run("control_"+r.label, func(t *testing.T) {
					name := run + "-" + r.label
					post(t, name, r, http.StatusCreated)
					got, err := store.GetWorkflowDef(ctx, name, 1)
					if err != nil || got == nil {
						t.Fatalf("GetWorkflowDef: %v, %v", got, err)
					}
					readBack := string(got.EntryPointSchemas["Run"].Result)
					if readBack == r.raw {
						// Stored verbatim (SQL Server keeps the text): identical bytes are
						// the strongest round trip, and Go's decoder never has to read them.
						return
					}
					sent, back := decodeNumbers(t, r.raw), decodeNumbers(t, readBack)
					if m, ok := meant[r.label]; ok {
						sent = map[string]any{"maximum": m}
					}
					if !jsonNear(sent, back) {
						t.Errorf("read back a different document: sent %.200s, got %.200s", r.raw, got.EntryPointSchemas["Run"].Result)
					}
				})
			}
			for _, r := range refused {
				r := r
				t.Run("premise_"+r.label, func(t *testing.T) {
					schemas := map[string]engine.EntryPointSchema{}
					var v json.RawMessage = json.RawMessage(r.raw)
					if r.field == "params" {
						schemas["Run"] = engine.EntryPointSchema{Params: v}
					} else {
						schemas["Run"] = engine.EntryPointSchema{Result: v}
					}
					err := store.DeployWorkflowDef(ctx, &engine.WorkflowDef{
						Name: run + "-premise-" + r.label, Version: 1, WASMBytes: bareWASM, ABIVersion: 1, MinVersion: 1,
						EntryPointSchemas: schemas,
					})
					want := storeError[be.Dialect][r.label]
					if unassertedPremise[be.Dialect][r.label] || be.Dialect == testutil.DialectMSSQL {
						t.Logf("MEASURED, not asserted: %s %s -> %v", be.Name, r.label, err)
						return
					}
					switch {
					case want == "" && err != nil:
						t.Errorf("the store refused a document this dialect is expected to hold: %v", err)
					case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
						t.Errorf("store outcome %v, want an error containing %q", err, want)
					}
				})
			}
		})
	}
}

// decodeNumbers decodes JSON with every number as a float64, so two spellings of one
// value compare equal.
func decodeNumbers(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("not JSON: %v: %.200s", err, s)
	}
	return v
}

// jsonNear compares two decoded documents, numbers within 1e-12 relative: MySQL keeps
// some numbers as a double (0.9999999999999998 for 1e0-ish spellings).
func jsonNear(a, b any) bool {
	switch x := a.(type) {
	case float64:
		y, ok := b.(float64)
		if !ok {
			return false
		}
		d := x - y
		if d < 0 {
			d = -d
		}
		m := x
		if m < 0 {
			m = -m
		}
		return d <= 1e-12*m || x == y
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			if !jsonNear(v, y[k]) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !jsonNear(x[i], y[i]) {
				return false
			}
		}
		return true
	default:
		return a == b
	}
}
