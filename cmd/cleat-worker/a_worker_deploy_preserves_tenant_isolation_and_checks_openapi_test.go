package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/wasm"
	"github.com/google/go-cmp/cmp"
	"github.com/google/uuid"
)

const workerS6Name = "s6-worker-definition"
const workerS6Version = 7

type workerS6Row struct {
	Tenant, Name, Queue, Exposure     string
	Version, ABI, MinVersion, History int
	WASM                              []byte
	Deps, Schemas                     any
	Disabled                          sql.NullTime
	GC, ValidationDisabled            bool
}

func TestAWorkerDeployPreservesTenantIsolationAndChecksOpenAPI(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the worker binary")
	}
	dialect := deployDialect{"postgres", "CLEAT_TEST_POSTGRES", "postgres"}
	if dialect.admin() == "" {
		t.Skip("PostgreSQL DSN is not set")
	}
	worker, ownerDSN, db := buildWorker(t, dialect)
	appDSN := appLogin3772(t, db, ownerDSN)
	tenants, err := auth.NewTenantStoreForDialect(db, auth.DialectPostgres)
	if err != nil {
		t.Fatal(err)
	}
	a, b := uuid.New(), uuid.New()
	mint := func(tenant uuid.UUID) string {
		t.Helper()
		workerS6Exec(t, db, "INSERT INTO admin.tenants (tenant_id, name) VALUES ($1, $2)", tenant, "s6-"+tenant.String())
		_, key, err := tenants.MintKey(context.Background(), tenant, "deploy verification", nil, nil)
		if err != nil {
			t.Fatal("mint tenant key:", err)
		}
		return key
	}
	keyA, keyB := mint(a), mint(b)
	bin := filepath.Join(t.TempDir(), "cleat")
	buildCtx, cancelBuild := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancelBuild()
	build := exec.CommandContext(buildCtx, "go", "build", "-o", bin, "./cmd/cleat")
	build.Dir = "../.."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, out)
	}
	addr, stop := startAPIWorker(t, worker, nil, appDSN, ownerDSN, "127.0.0.1:0")
	defer stop()
	base := "http://" + addr
	workerS6WaitHealthy(t, base)

	pathB, wantB := workerS6Artifact(t, b, "s6-b", 1)
	capture, err, _ := workerS6Deploy(t, bin, base, keyB, pathB, wantB, false)
	workerS6CheckWire(t, capture, wantB)
	if err != nil || capture.Status != http.StatusCreated {
		t.Fatalf("deploy B: HTTP %d, CLI %v", capture.Status, err)
	}
	workerS6Versions(t, base, keyB, workerS6Version)
	workerS6Versions(t, base, keyA)

	pathA, wantA := workerS6Artifact(t, a, "s6-a", 2)
	capture, err, _ = workerS6Deploy(t, bin, base, keyA, pathA, wantA, false)
	if err != nil || capture.Status != http.StatusCreated {
		t.Fatalf("deploy A: HTTP %d, CLI %v", capture.Status, err)
	}
	workerS6CheckRow(t, db, "initial A", wantA)
	workerS6CheckRow(t, db, "initial B", wantB)

	seeded := workerS6SeedLifecycle(t, db, wantA)
	workerS6CheckRow(t, db, "seeded A", seeded)
	pathA, wantA = workerS6Artifact(t, a, "s6-updated", 3)
	capture, err, _ = workerS6Deploy(t, bin, base, keyA, pathA, wantA, false)
	if err != nil || capture.Status != http.StatusCreated {
		t.Fatalf("replace A: HTTP %d, CLI %v", capture.Status, err)
	}
	workerS6CheckRow(t, db, "replaced A with HTTP lifecycle values", wantA)
	workerS6CheckRow(t, db, "B after A replacement", wantB)

	// The three PostgreSQL run rows model an open run whose wake is in the future.
	// Its custom queue and wake time keep execution out of this deploy test.
	runID := uuid.NewString()
	workerS6Exec(t, db, "INSERT INTO workflow_instances (id, tenant_id) VALUES ($1, $2)", runID, a)
	workerS6Exec(t, db, "INSERT INTO workflow_payloads (id, tenant_id, def_name, def_version) VALUES ($1, $2, $3, $4)", runID, a, workerS6Name, workerS6Version)
	workerS6Exec(t, db, `INSERT INTO workflow_leases (id, tenant_id, task_queue, status, next_wake_at)
  VALUES ($1, $2, $3, 'ready', now() + interval '1 hour')`, runID, a, wantA.Queue)
	seeded = workerS6SeedLifecycle(t, db, wantA)
	workerS6CheckRow(t, db, "A before refusal", seeded)
	workerS6CheckRow(t, db, "B before refusal", wantB)
	refusedPath, refused := workerS6Artifact(t, a, "s6-refused", 4)
	capture, err, out := workerS6Deploy(t, bin, base, keyA, refusedPath, refused, false)
	if err == nil || capture.Status != http.StatusConflict || !strings.Contains(out, "open run") || !strings.Contains(out, "higher --version") {
		t.Fatalf("changed deploy with open run: HTTP %d, CLI %v, want conflict and higher-version diagnostic", capture.Status, err)
	}
	workerS6CheckRow(t, db, "A after refusal", seeded)
	workerS6CheckRow(t, db, "B after refusal", wantB)

	t.Run("missing schema property prevents upload", func(t *testing.T) {
		capture, err, out := workerS6Deploy(t, bin, base, keyB, pathB, wantB, true)
		if err == nil || capture.SchemaReads != 1 || capture.Posts != 0 ||
			!strings.Contains(out, "CreateDefRequest properties: task_queue") {
			t.Fatalf("expected missing task_queue diagnostic before upload: CLI %v, schema GETs %d, POSTs %d", err, capture.SchemaReads, capture.Posts)
		}
	})
}

func workerS6WaitHealthy(t *testing.T, base string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/healthz", nil)
		if err != nil {
			t.Fatal(err)
		}
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("worker did not become healthy")
		case <-ticker.C:
		}
	}
}

func workerS6Artifact(t *testing.T, tenant uuid.UUID, queue string, revision int) (string, workerS6Row) {
	t.Helper()
	deps := map[string]string{"s6_unregistered": fmt.Sprintf("%d.0.0", revision)}
	data, err := wasm.WriteMetadata([]byte("\x00asm\x01\x00\x00\x00"), &wasm.Metadata{
		WorkflowName: workerS6Name, WorkflowVersion: workerS6Version, ABIVersion: 5 + revision, MinCompatibleVersion: 1 + revision,
		EntryPoints: []string{"run"}, PluginDeps: deps, Exposure: "auth",
	})
	if err != nil {
		t.Fatal(err)
	}
	schema := []byte(fmt.Sprintf(`{"run":{"params":{"type":"object","title":"input %d"},"result":{"type":"integer"}}}`, revision))
	path := filepath.Join(t.TempDir(), workerS6Name+".wasm")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".schema.json", schema, 0600); err != nil {
		t.Fatal(err)
	}
	return path, workerS6Row{
		Tenant: tenant.String(), Name: workerS6Name, Version: workerS6Version, Queue: queue,
		Exposure: "auth", ABI: 5 + revision, MinVersion: 1 + revision, History: 400 + revision, WASM: data,
		Deps: map[string]any{"s6_unregistered": deps["s6_unregistered"]}, Schemas: workerS6JSON(t, schema),
	}
}

func workerS6JSON(t *testing.T, data []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatalf("decode verification JSON: %v", err)
	}
	return v
}

func workerS6Exec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	n, err := db.ExecContext(ctx, query, args...)
	if err != nil {
		t.Fatal(err)
	}
	if count, err := n.RowsAffected(); err != nil || count != 1 {
		t.Fatalf("fixture changed %d rows, want one: %v", count, err)
	}
}

func workerS6SeedLifecycle(t *testing.T, db *sql.DB, row workerS6Row) workerS6Row {
	t.Helper()
	row.Exposure, row.GC, row.ValidationDisabled = "internal", true, true
	row.Disabled = sql.NullTime{Valid: true, Time: time.Date(2024, 2, 3, 4, 5, 6, 0, time.UTC)}
	workerS6Exec(t, db, `UPDATE workflow_defs SET exposure = 'internal', gc_eligible = true, input_validation_disabled = true,
  disabled_at = $4 WHERE tenant_id = $1 AND name = $2 AND version = $3`, row.Tenant, row.Name, row.Version, row.Disabled.Time)
	return row
}

func workerS6CheckRow(t *testing.T, db *sql.DB, label string, want workerS6Row) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var got workerS6Row
	var deps, schemas []byte
	err := db.QueryRowContext(ctx, `SELECT tenant_id, name, version, task_queue, exposure, abi_version, min_version,
  max_history_length, wasm_bytes, plugin_deps, entry_point_schemas, disabled_at, gc_eligible, input_validation_disabled
  FROM workflow_defs WHERE tenant_id = $1 AND name = $2 AND version = $3`, want.Tenant, want.Name, want.Version).
		Scan(&got.Tenant, &got.Name, &got.Version, &got.Queue, &got.Exposure, &got.ABI, &got.MinVersion,
			&got.History, &got.WASM, &deps, &schemas, &got.Disabled, &got.GC, &got.ValidationDisabled)
	if err != nil {
		t.Fatalf("%s: read persisted row: %v", label, err)
	}
	got.Deps, got.Schemas = workerS6JSON(t, deps), workerS6JSON(t, schemas)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("%s: persisted definition mismatch (-want +got):\n%s", label, diff)
	}
}

func workerS6Versions(t *testing.T, base, key string, versions ...int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/versions/"+workerS6Name, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tenant versions: HTTP %d", resp.StatusCode)
	}
	var rows []WorkflowDefWire
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		t.Fatal(err)
	}
	if rows == nil || len(rows) != len(versions) {
		t.Fatalf("tenant versions: got %d rows (array=%v), want %d", len(rows), rows != nil, len(versions))
	}
	for i, row := range rows {
		if row.Name != workerS6Name || row.Version != versions[i] {
			t.Fatalf("tenant version %d: got %s v%d, want %s v%d", i, row.Name, row.Version, workerS6Name, versions[i])
		}
	}
}

type workerS6Capture struct {
	Request, Schema            []byte
	Posts, SchemaReads, Status int
}

func workerS6Deploy(t *testing.T, bin, base, key, path string, want workerS6Row, removeQueue bool) (workerS6Capture, error, string) {
	t.Helper()
	upstream, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	var mu sync.Mutex
	var capture workerS6Capture
	proxy.ModifyResponse = func(resp *http.Response) error {
		mu.Lock()
		defer mu.Unlock()
		switch resp.Request.URL.Path {
		case "/api/definitions":
			if resp.Request.Method == http.MethodPost {
				capture.Status = resp.StatusCode
			}
		case "/api/openapi.json":
			if resp.Request.Method != http.MethodGet || resp.StatusCode != http.StatusOK {
				return nil
			}
			data, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				return err
			}
			capture.SchemaReads++
			capture.Schema = data
			if removeQueue {
				var doc map[string]any
				if err := json.Unmarshal(data, &doc); err != nil {
					return err
				}
				properties := workerS6Properties(doc)
				if _, ok := properties["task_queue"]; !ok {
					return fmt.Errorf("generated schema lacked task_queue before mutation")
				}
				delete(properties, "task_queue")
				data, err = json.Marshal(doc)
				if err != nil {
					return err
				}
			}
			resp.Body = io.NopCloser(bytes.NewReader(data))
			resp.ContentLength = int64(len(data))
			resp.Header.Set("Content-Length", fmt.Sprint(len(data)))
		}
		return nil
	}
	forwarder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/definitions" {
			data, err := io.ReadAll(r.Body)
			r.Body.Close()
			if err != nil {
				http.Error(w, "read upload", http.StatusBadGateway)
				return
			}
			mu.Lock()
			capture.Posts++
			capture.Request = data
			mu.Unlock()
			r.Body = io.NopCloser(bytes.NewReader(data))
		}
		proxy.ServeHTTP(w, r)
	}))
	defer forwarder.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "deploy", "--worker-url", forwarder.URL, "--name", want.Name,
		"--task-queue", want.Queue, "--max-history-length", fmt.Sprint(want.History),
		"--allow-missing-plugins", "--allow-missing-capabilities", path)
	cmd.Dir = filepath.Dir(path)
	cmd.Env = append(os.Environ(), "CLEAT_DATABASE_URL=", "CLEAT_API=", "CLEAT_TENANT_ID=", "CLEAT_API_KEY_FILE=", "CLEAT_API_KEY="+key)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("worker CLI exceeded its deadline: %v", ctx.Err())
	}
	mu.Lock()
	defer mu.Unlock()
	return capture, err, string(out)
}

func workerS6Properties(doc map[string]any) map[string]any {
	components, _ := doc["components"].(map[string]any)
	schemas, _ := components["schemas"].(map[string]any)
	create, _ := schemas["CreateDefRequest"].(map[string]any)
	properties, _ := create["properties"].(map[string]any)
	return properties
}

func workerS6CheckWire(t *testing.T, capture workerS6Capture, want workerS6Row) {
	t.Helper()
	if capture.SchemaReads != 1 || capture.Posts != 1 {
		t.Fatalf("want one generated schema GET and one upload, got %d GETs and %d POSTs", capture.SchemaReads, capture.Posts)
	}
	body, _ := workerS6JSON(t, capture.Request).(map[string]any)
	doc, _ := workerS6JSON(t, capture.Schema).(map[string]any)
	properties := workerS6Properties(doc)
	expected := map[string]any{
		"name": want.Name, "wasm_bytes_base64": base64.StdEncoding.EncodeToString(want.WASM), "version": float64(want.Version),
		"plugin_deps": want.Deps, "task_queue": want.Queue, "max_history_length": float64(want.History),
		"entry_point_schemas": want.Schemas, "allow_missing_plugins": true, "allow_missing_capabilities": true,
	}
	for field, value := range expected {
		if diff := cmp.Diff(value, body[field]); diff != "" {
			t.Errorf("upload field %s differs (-want +got):\n%s", field, diff)
		}
	}
	for field := range body {
		if properties[field] == nil {
			t.Errorf("generated CreateDefRequest lacks emitted field %q", field)
		}
	}
}
