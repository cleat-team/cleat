package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
	"github.com/google/uuid"
)

func TestDeploySortableStateKeysOnEveryDialect(t *testing.T) {
	for _, dialect := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		t.Run(string(dialect), func(t *testing.T) {
			db := testutil.TestDB(t, dialect)
			testutil.SetupFullSchema(t, db, dialect)
			ctx := context.Background()
			var store engine.WorkflowStore
			switch dialect {
			case testutil.DialectPostgres:
				store = engine.NewPostgresStore(db)
			case testutil.DialectMySQL:
				store = engine.NewMySQLStore(db)
			case testutil.DialectMSSQL:
				factory := engine.NewMSSQLStoreFactory(os.Getenv("CLEAT_TEST_MSSQL"))
				opened, closer, err := factory.OpenStore(ctx, engine.DefaultTenantUUID, "default")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = closer.Close() })
				store = opened
			}
			name := "sort-keys-" + uuid.NewString()
			artifact, err := wasm.WriteMetadata(bareWASM, &wasm.Metadata{
				WorkflowVersion: 1, SourceDigest: strings.Repeat("a", 64),
			})
			if err != nil {
				t.Fatal(err)
			}
			api := &apiServer{store: store, worker: newTestWorker(&mockStore{}), maxBodySize: 1 << 20}
			post := func(keys any, stated bool, status int, wantKeys []string) {
				t.Helper()
				fields := map[string]any{"name": name, "version": 1, "wasm_bytes_base64": base64.StdEncoding.EncodeToString(artifact)}
				if stated {
					fields["sortable_state_keys"] = keys
				}
				body, err := json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				rec := httptest.NewRecorder()
				api.handleCreateDefinition(rec, httptest.NewRequest(http.MethodPost, "/api/definitions", bytes.NewReader(body)))
				if rec.Code != status {
					t.Fatalf("keys %v (stated %v): HTTP %d, want %d: %s", keys, stated, rec.Code, status, rec.Body.String())
				}
				if status >= 400 {
					return
				}
				var reply struct {
					Keys []string `json:"sortable_state_keys"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || reply.Keys == nil || !slices.Equal(reply.Keys, wantKeys) {
					t.Fatalf("response must echo stored keys %v: %s (%v)", wantKeys, rec.Body.String(), err)
				}
			}
			for _, invalid := range []any{nil, "rank", []any{1}, []string{"a", "a"}, []string{"bad/key"}} {
				post(invalid, true, http.StatusBadRequest, nil)
			}
			if dialect == testutil.DialectMSSQL {
				post([]string{}, true, http.StatusBadRequest, nil)
				post([]string{"rank"}, true, http.StatusBadRequest, nil)
				post(nil, false, http.StatusCreated, []string{})
				return
			}
			post([]string{"rank", "A"}, true, http.StatusCreated, []string{"A", "rank"})
			if _, _, err := store.StartNewRun(ctx, uuid.NewString(), name, 1, []byte(`{}`), "", engine.DefaultTenantUUID, 0); err != nil {
				t.Fatal(err)
			}
			// A rebuilt artifact can have different bytes with the same source digest.
			artifact, err = wasm.WriteMetadata(bareWASM, &wasm.Metadata{
				WorkflowVersion: 1, ABIVersion: 2, SourceDigest: strings.Repeat("a", 64),
			})
			if err != nil {
				t.Fatal(err)
			}
			post([]string{"A", "rank"}, true, http.StatusOK, []string{"A", "rank"})
			post(nil, false, http.StatusOK, []string{"A", "rank"})
			post([]string{}, true, http.StatusConflict, nil)

			if dialect != testutil.DialectPostgres {
				return
			}
			db.SetMaxOpenConns(1)
			if _, err := db.Exec(`SET default_transaction_isolation = 'repeatable read'`); err != nil {
				t.Fatal(err)
			}
			name = "sort-keys-" + uuid.NewString()
			post([]string{"rank"}, true, http.StatusBadRequest, nil)
			def, err := store.GetWorkflowDef(ctx, name, 1)
			if err != nil || def != nil {
				t.Fatalf("refused declaration left a definition: def=%v, err=%v", def, err)
			}
		})
	}
}

func TestSortableStateIsolationStartupWarning(t *testing.T) {
	db := testutil.TestDB(t, testutil.DialectPostgres)
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	targets := []shardMigrationTarget{{name: "a", db: db}, {name: "b", db: db}}
	for _, isolation := range []string{"read committed", "repeatable read"} {
		if _, err := db.Exec(`SELECT set_config('default_transaction_isolation', $1, false)`, isolation); err != nil {
			t.Fatal(err)
		}
		logs.Reset()
		warnSortableStateIsolation(ctx, logger, targets)
		if isolation == "read committed" {
			if logs.Len() != 0 {
				t.Fatalf("read committed emitted %s", logs.String())
			}
		} else if text := logs.String(); strings.Count(text, "level=WARN") != 1 ||
			!strings.Contains(text, "default_transaction_isolation") || !strings.Contains(text, "55000") ||
			!strings.Contains(text, "a=repeatable read") || !strings.Contains(text, "b=repeatable read") {
			t.Fatalf("unexpected warning: %s", text)
		}
	}
}
