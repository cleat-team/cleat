package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cleat-team/cleat/wasm"
)

const deployTestKey = "synthetic-deploy-key"

var deployMinimalFields = []string{"name", "wasm_bytes_base64"}
var deployFullFields = []string{
	"name", "wasm_bytes_base64", "version", "plugin_deps", "task_queue", "max_history_length", "max_memory_mb",
	"entry_point_schemas", "allow_missing_plugins", "allow_missing_capabilities", "allow_no_entry_point",
}

func deploySchemaFixture(t *testing.T, fields []string, omit string) string {
	t.Helper()
	properties := map[string]any{}
	for _, field := range fields {
		if field != omit {
			properties[field] = map[string]string{"type": "string"}
		}
	}
	schemas := map[string]any{}
	if omit != "CreateDefRequest" {
		schemas["CreateDefRequest"] = map[string]any{"properties": properties}
	}
	doc, err := json.Marshal(map[string]any{"components": map[string]any{"schemas": schemas}})
	if err != nil {
		t.Fatal(err)
	}
	return string(doc)
}

func testHTTPDeployTarget(t *testing.T, raw string, stderr io.Writer) *httpDeployTarget {
	t.Helper()
	target, err := prepareWorkerDeploy(cliTarget{Kind: targetWorker, Source: "--worker-url", WorkerURL: raw},
		false, false, false, nil, env(map[string]string{"CLEAT_API_KEY": deployTestKey}), stderr)
	if err != nil {
		t.Fatal(err)
	}
	return target
}

func requireDeployFailure(t *testing.T, err, class error, stage deployStage, details ...string) string {
	t.Helper()
	var de *deployError
	if !errors.Is(err, class) || !errors.As(err, &de) || de.Stage != stage {
		t.Fatalf("got %v, want %v at %s", err, class, stage.prefix())
	}
	var stdout, stderr bytes.Buffer
	if renderDeploy(&stdout, &stderr, deployRequest{}, deployResult{}, err) != 1 || stdout.Len() != 0 {
		t.Fatal("worker failure must exit 1 without stdout")
	}
	for _, detail := range append(details, stage.prefix()) {
		if !strings.Contains(stderr.String(), detail) {
			t.Errorf("diagnostic %q lacks %q", &stderr, detail)
		}
	}
	return stderr.String()
}

func TestDeployWorkerURL(t *testing.T) {
	for _, raw := range []string{
		"ftp://localhost", "http:localhost", "http:///proxy", "http://:123", "http://localhost:abc",
		"http://localhost:65536", "http://localhost:0", "http://localhost:", "https://::1", "https://[bogus]",
		"http://user:secret@localhost", "http://localhost?", "http://localhost?a", "http://localhost#",
		"http://localhost#f", "http://example.com", "https://x..y", "https://x!y",
	} {
		t.Run(raw, func(t *testing.T) {
			_, err := parseDeployWorkerURL(raw, "CLEAT_API")
			stderr := requireDeployFailure(t, err, errTargetUnsupportedFlag, stageSelect, "CLEAT_API")
			if strings.Contains(stderr, raw) {
				t.Fatalf("rejected URL appeared in diagnostic %q", stderr)
			}
		})
	}
	for _, raw := range []string{"http://localhost", "http://127.0.0.1:80", "http://[::1]", "https://example.com/proxy"} {
		if _, err := parseDeployWorkerURL(" \n"+raw+" \n", "--worker-url"); err != nil {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

func TestDeployWorkerThroughTheBinary(t *testing.T) {
	dir := t.TempDir()
	stamp := &wasm.Metadata{WorkflowName: "wf", WorkflowVersion: 4, ABIVersion: 1, MinCompatibleVersion: 1,
		PluginDeps: map[string]string{"mailer": "1.0.0"}}
	wasmBytes, err := wasm.WriteMetadata([]byte("\x00asm\x01\x00\x00\x00"), stamp)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "wf.wasm")
	keyFile := filepath.Join(dir, "fixture-key-file")
	const schemaSidecar = `{"run":{"params":{"type":"object"}}}`
	for file, data := range map[string][]byte{
		path: wasmBytes, path + ".schema.json": []byte(schemaSidecar), keyFile: []byte(" \t" + deployTestKey + "\n"),
	} {
		if err := os.WriteFile(file, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var gets, posts atomic.Int32
	var traceMu sync.Mutex
	var traceparents []string
	schema := deploySchemaFixture(t, deployFullFields, "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		traceMu.Lock()
		traceparents = append(traceparents, r.Header.Get("traceparent"))
		traceMu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+deployTestKey {
			t.Error("request did not use the expected tenant credential")
		}
		switch r.Method + " " + r.URL.EscapedPath() {
		case "GET /proxy%2Ftenant/api/openapi.json":
			gets.Add(1)
			fmt.Fprint(w, schema)
		case "POST /proxy%2Ftenant/api/definitions":
			if gets.Load() != posts.Add(1) {
				t.Error("POST arrived before schema check")
			}
			var got map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Error(err)
			}
			want := map[string]any{
				"name": "wf", "wasm_bytes_base64": wasmBytes, "version": 4,
				"plugin_deps": map[string]string{"mailer": "1.0.0"}, "task_queue": "gpu", "max_history_length": 73, "max_memory_mb": 64,
				"entry_point_schemas": json.RawMessage(`{"run":{"params":{"type":"object"},"result":null}}`), "allow_missing_plugins": true, "allow_missing_capabilities": true, "allow_no_entry_point": true,
			}
			if r.Header.Get("Content-Type") != "application/json" || len(got) != len(want) {
				t.Errorf("unexpected payload keys or content type: %d keys, %s", len(got), r.Header.Get("Content-Type"))
			}
			for field, value := range want {
				encoded, _ := json.Marshal(value)
				var gotValue, wantValue any
				_ = json.Unmarshal(got[field], &gotValue)
				_ = json.Unmarshal(encoded, &wantValue)
				if !reflect.DeepEqual(gotValue, wantValue) {
					t.Errorf("wire field %s differs: got %s, want %s", field, got[field], encoded)
				}
			}
			w.WriteHeader(201)
			fmt.Fprint(w, `{"name":"wf","version":9,"created":true,"capability_check":{"status":"unmeasured","reason":"unknown ABI"}}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(srv.Close)
	base := srv.URL + "/proxy%2Ftenant"
	options := []string{"--task-queue", "gpu", "--max-history-length", "73", "--max-memory-mb", "64", "--allow-missing-plugins", "--allow-missing-capabilities", "--allow-no-entry-point", path}
	for _, c := range []struct {
		name      string
		args, env []string
	}{
		{"local overrides global and ambient database", []string{"--api-addr", "https://wrong.invalid", "deploy", "--worker-url", base + "/"}, []string{"CLEAT_DATABASE_URL=" + markerDSN, "CLEAT_API_KEY_FILE= " + keyFile + " ", "CLEAT_API_KEY=unused-fallback", "CLEAT_TENANT_ID=ambient"}},
		{"global worker", []string{"--worker-url", base, "deploy"}, []string{"CLEAT_API_KEY=" + deployTestKey}},
		{"global alias", []string{"--api-addr", base, "deploy"}, []string{"CLEAT_API_KEY=" + deployTestKey}},
		{"environment", []string{"deploy"}, []string{"CLEAT_API= " + base + "\n", "CLEAT_API_KEY_FILE=   ", "CLEAT_API_KEY= " + deployTestKey + "\n"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			so, se, code := runCleatEnv(t, dir, c.env, append(c.args, options...)...)
			want := fmt.Sprintf("Deployed workflow \"wf\" version 9 (%d bytes) to %s\n", len(wasmBytes), base)
			if code != 0 || so != want || !strings.Contains(se, "capability check is unmeasured: unknown ABI") {
				t.Fatalf("exit %d stdout %q stderr %q, want %q", code, so, se, want)
			}
			if c.env[0] == "CLEAT_DATABASE_URL="+markerDSN && (!strings.Contains(se, "CLEAT_DATABASE_URL is ignored") || !strings.Contains(se, "CLEAT_TENANT_ID is ignored")) {
				t.Errorf("expected ignored environment diagnostics, got %q", se)
			}
			if strings.Contains(se+so, deployTestKey) || strings.Contains(se+so, keyFile) || strings.Contains(se+so, "pw-MARKER-4937") {
				t.Error("deploy printed credential material")
			}
		})
	}
	if gets.Load() != 4 || posts.Load() != 4 {
		t.Fatalf("requests: GET %d POST %d", gets.Load(), posts.Load())
	}
	traceparentPattern := regexp.MustCompile(`^00-([0-9a-f]{32})-[0-9a-f]{16}-[0-9a-f]{2}$`)
	traceIDs := make(map[string]bool)
	traceMu.Lock()
	headers := append([]string(nil), traceparents...)
	traceMu.Unlock()
	if len(headers) != 8 {
		t.Fatalf("received %d request headers, want 8", len(headers))
	}
	for i := 0; i < len(headers); i += 2 {
		schemaTrace := traceparentPattern.FindStringSubmatch(headers[i])
		uploadTrace := traceparentPattern.FindStringSubmatch(headers[i+1])
		if schemaTrace == nil || uploadTrace == nil || schemaTrace[1] != uploadTrace[1] || schemaTrace[1] == strings.Repeat("0", 32) {
			t.Fatal("schema check and upload must share a valid trace ID")
		}
		if traceIDs[schemaTrace[1]] {
			t.Fatal("each deployment must originate a separate trace")
		}
		traceIDs[schemaTrace[1]] = true
	}

	previewArgs := append([]string{"deploy", "--worker-url", base, "--dry-run"}, options...)
	so, se, code := runCleatEnv(t, dir, []string{"CLEAT_API_KEY_FILE=" + keyFile + ".absent"}, previewArgs...)
	if code != 0 || se != "" {
		t.Fatalf("preview exit %d, stderr %q", code, se)
	}
	for _, want := range []string{
		base + " (selected by --worker-url)", fmt.Sprintf("workflow \"wf\" (%d bytes)", len(wasmBytes)),
		"Version: 4", "Plugin deps: mailer", "Task queue: \"gpu\"", "Max history length: 73", "Max memory: 64 MiB",
		"Entry point schemas present: true", "Override: --allow-missing-plugins", "Override: --allow-missing-capabilities", "Override: --allow-no-entry-point",
		"Dry run: no changes were made.",
	} {
		if !strings.Contains(so, want) {
			t.Errorf("preview lacks %q: %q", want, so)
		}
	}

	dsn := "postgres://u:p@127.0.0.1/d"
	direct := []string{"deploy", "--db", dsn, "--dry-run", path}
	directOut, directErr, directCode := runCleatEnv(t, dir, nil, direct...)
	so, se, code = runCleatEnv(t, dir, []string{"CLEAT_API=" + base}, direct...)
	if directCode != 0 || directErr != "" || !strings.Contains(directOut, "Would deploy workflow \"wf\" (version 4)") ||
		code != directCode || so != directOut || se != directErr {
		t.Errorf("explicit database preview changed: exit %d stdout %q stderr %q", code, so, se)
	}
	so, se, code = runCleatEnv(t, dir, []string{"CLEAT_API=" + base, "CLEAT_DATABASE_URL=" + dsn}, "deploy", "--dry-run", path)
	if code != directCode || so != directOut || !strings.Contains(se, "CLEAT_API is ignored: CLEAT_DATABASE_URL selects the database") {
		t.Errorf("ambient database preview: exit %d stdout %q stderr %q", code, so, se)
	}
	if gets.Load() != 4 || posts.Load() != 4 {
		t.Error("preview contacted the worker")
	}
}

func TestDeployWorkerRefusesLocally(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(500)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	blank := filepath.Join(dir, "blank-key-file")
	if err := os.WriteFile(blank, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name                  string
		globals, options, env []string
		want                  string
	}{
		{name: "no key", want: "CLEAT_API_KEY_FILE or CLEAT_API_KEY"},
		{name: "blank env key", env: []string{"CLEAT_API_KEY= \t"}, want: "missing or unusable"},
		{name: "invalid header", env: []string{"CLEAT_API_KEY=one\ntwo"}, want: "missing or unusable"},
		{name: "blank file wins", env: []string{"CLEAT_API_KEY_FILE=" + blank, "CLEAT_API_KEY=" + deployTestKey}, want: "missing or unusable"},
		{name: "missing file wins", env: []string{"CLEAT_API_KEY_FILE=" + blank + ".missing", "CLEAT_API_KEY=" + deployTestKey}, want: "could not read"},
		{name: "directory is unreadable as file", env: []string{"CLEAT_API_KEY_FILE=" + dir, "CLEAT_API_KEY=" + deployTestKey}, want: "could not read"},
		{name: "force", options: []string{"--force"}, want: "--force applies only"},
		{name: "explicit empty tenant", globals: []string{"--tenant", ""}, want: "--tenant does not apply"},
		{name: "explicit empty queue", options: []string{"--task-queue", ""}, want: "--task-queue must not be empty"},
		{name: "explicit empty worker beats global", globals: []string{"--worker-url", srv.URL}, options: []string{"--worker-url", ""}, want: "empty value"},
		{name: "explicit DB conflict", options: []string{"--db", ""}, want: "both name a target"},
		{name: "explicit provider conflict", globals: []string{"--db-credential-provider", "vault"}, want: "both name a target"},
		{name: "invalid URL before missing key", options: []string{"--worker-url", srv.URL + "#"}, want: "must omit userinfo, query and fragment"},
	} {
		t.Run(c.name, func(t *testing.T) {
			argv := append(append([]string{}, c.globals...), "deploy", "--worker-url", srv.URL)
			argv = append(append(argv, c.options...), "absent.wasm")
			so, se, code := runCleatEnv(t, dir, c.env, argv...)
			if code != 1 || so != "" || !strings.Contains(se, c.want) {
				t.Fatalf("exit %d stdout %q stderr %q, want %q", code, so, se, c.want)
			}
			if strings.Contains(se, deployTestKey) || strings.Contains(se, dir) {
				t.Error("credential or file path in diagnostic")
			}
		})
	}
	_, se, code := runCleatEnv(t, dir, []string{"CLEAT_API=" + srv.URL}, "deploy", "--db", "", "--allow-missing-capabilities", "absent.wasm")
	if code != 1 || !strings.Contains(se, "--allow-missing-capabilities requires a worker target") {
		t.Errorf("database-only options: exit %d stderr %q", code, se)
	}
	_, se, code = runCleatEnv(t, dir, []string{"CLEAT_API=" + srv.URL}, "deploy", "--db", "", "--allow-no-entry-point", "absent.wasm")
	if code != 1 || !strings.Contains(se, "--allow-no-entry-point requires a worker target") {
		t.Errorf("--allow-no-entry-point with a database target: exit %d stderr %q", code, se)
	}
	if hits.Load() != 0 {
		t.Errorf("local refusals made %d requests", hits.Load())
	}
	_, err := readDeployWorkerCredential(env(nil))
	requireDeployFailure(t, err, errTargetAuthRefused, stageSelect, "CLEAT_API_KEY")
}

func TestDeployChecksEveryEmittedFieldBeforePost(t *testing.T) {
	req := deployRequest{Name: "wf", WASMPath: filepath.Join(t.TempDir(), "wf.wasm"), WASMBytes: []byte("wasm"),
		Meta:      &wasm.Metadata{WorkflowVersion: 4, PluginDeps: map[string]string{"mailer": "1"}},
		TaskQueue: "gpu", TaskQueueSet: true, MaxHistory: 73, MaxMemoryMB: 64, AllowMissingPlugins: true, AllowMissingCapabilities: true, AllowNoEntryPoint: true}
	if err := os.WriteFile(req.WASMPath+".schema.json", []byte(`{"run":{"params":{"type":"object"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, omit := range append([]string{"CreateDefRequest"}, deployFullFields...) {
		t.Run(omit, func(t *testing.T) {
			schema := deploySchemaFixture(t, deployFullFields, omit)
			var gets, posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					gets.Add(1)
					fmt.Fprint(w, schema)
				} else {
					posts.Add(1)
					w.WriteHeader(500)
				}
			}))
			t.Cleanup(srv.Close)
			_, err := testHTTPDeployTarget(t, srv.URL, io.Discard).Deploy(context.Background(), req)
			requireDeployFailure(t, err, errDeployRefused, stageWorkerSchema, omit, "S2")
			if gets.Load() != 1 || posts.Load() != 0 {
				t.Errorf("GET %d POST %d", gets.Load(), posts.Load())
			}
		})
	}
}

func TestDeployWorkerStatusMapping(t *testing.T) {
	for _, c := range []struct {
		status int
		class  error
		body   string
		want   []string
	}{
		{400, errDeployRefused, `{"error":"invalid base64"}`, []string{"invalid base64"}},
		{401, errTargetAuthRefused, `{"error":"expired key"}`, []string{"expired key", "CLEAT_API_KEY_FILE", "CLEAT_API_KEY"}},
		{403, errTargetAuthRefused, `{"error":"operator key refused"}`, []string{"operator key refused", "tenant API key"}},
		{404, errDeployRefused, `{}`, []string{"/proxy/api/definitions", "base URL"}},
		{405, errDeployRefused, `{}`, []string{"/proxy/api/definitions", "serves this route"}},
		{409, errTargetConflict, `{"error":"workflow has open runs"}`, []string{"workflow has open runs", "higher --version"}},
		{409, errTargetConflict, `{"error":"deploy in progress"}`, []string{"deploy in progress"}},
		{409, errTargetConflict, `{"error":"installed library member"}`, []string{"installed library member"}},
		{409, errTargetConflict, `{"error":"reserved library prefix"}`, []string{"reserved library prefix"}},
		{413, errTargetTooLarge, `{"error":"limit is 12 bytes"}`, []string{"Encoded upload: 44 bytes", "limit is 12 bytes", "--max-definition-body-size", "64 MiB"}},
		{422, errDeployRefused, `{"error":"admission refused","missing_plugins":[{"name":"mailer"},{"name":"http"}],"missing_capabilities":[{"id":"call.work","code":"tier-lacks-capability","detail":"worker cannot serve the call"}]}`, []string{"admission refused", "mailer, http", "call.work", "--allow-missing-plugins", "--allow-missing-capabilities"}},
		{429, errTargetRateLimited, `{}`, []string{"Retry-After: 7"}},
		{500, errTargetServerFault, `{"error":"store failed"}`, []string{"store failed", "Retry-After: 7", "X-Request-Id: sample-id"}},
		{501, errDeployRefused, `{"error":"The capability set could not be derived."}`, []string{"The capability set could not be derived."}},
		{502, errTargetUnreachable, `<html>Bad gateway</html>`, []string{"proxy answered"}},
		{503, errTargetServerFault, `{"error":"unavailable"}`, []string{"unavailable", "Retry-After: 7", "X-Request-Id: sample-id"}},
		{504, errTargetUnreachable, `{}`, []string{"proxy answered"}},
		{418, errDeployRefused, `{"error":"other client error"}`, []string{"other client error"}},
		{507, errTargetServerFault, `{"error":"other server error"}`, []string{"other server error"}},
		{202, errTargetServerFault, `{}`, []string{"unexpected HTTP 202", "write may have completed"}},
		{200, errTargetServerFault, `{"name":"wf","version":1}`, []string{"invalid worker deployment receipt", "write may have completed"}},
		{201, errTargetServerFault, `{"name":"wf","version":1}`, []string{"invalid worker deployment receipt", "write may have completed"}},
		{201, errTargetServerFault, `{"name":"other","version":1,"created":true}`, []string{"invalid worker deployment receipt"}},
		{201, errTargetServerFault, `{"name":"wf","version":0,"created":true}`, []string{"invalid worker deployment receipt"}},
		{201, errTargetServerFault, `null`, []string{"invalid worker deployment receipt"}},
		{201, errTargetServerFault, `[]`, []string{"invalid worker deployment receipt"}},
		{201, errTargetServerFault, `{`, []string{"invalid worker deployment receipt"}},
	} {
		t.Run(fmt.Sprintf("%d-%s", c.status, c.want[0]), func(t *testing.T) {
			schema := deploySchemaFixture(t, deployMinimalFields, "")
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					fmt.Fprint(w, schema)
					return
				}
				var fields map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&fields); err != nil || len(fields) != 2 ||
					string(fields["name"]) != `"wf"` || string(fields["wasm_bytes_base64"]) != `"d2FzbQ=="` {
					t.Errorf("unexpected minimal payload %v (%v)", fields, err)
				}
				w.Header().Set("Retry-After", "7")
				w.Header().Set("X-Request-Id", "sample-id")
				w.WriteHeader(c.status)
				fmt.Fprint(w, c.body)
			}))
			t.Cleanup(srv.Close)
			_, err := testHTTPDeployTarget(t, srv.URL+"/proxy", io.Discard).Deploy(context.Background(),
				deployRequest{Name: "wf", WASMBytes: []byte("wasm")})
			requireDeployFailure(t, err, c.class, stageWorkerUpload, append(c.want, fmt.Sprintf("HTTP %d", c.status))...)
		})
	}
}

func TestDeployWorkerSchemaFailuresStopBeforeUpload(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		class  error
		want   string
	}{
		{403, `{"error":"tenant denied"}`, errTargetAuthRefused, "tenant denied"},
		{413, `{}`, errTargetTooLarge, "no upload body"},
		{502, `{}`, errTargetUnreachable, "proxy answered"},
		{201, `{}`, errTargetServerFault, "unexpected HTTP 201"},
		{200, `null`, errTargetServerFault, "invalid worker OpenAPI document"},
		{200, `{`, errTargetServerFault, "invalid worker OpenAPI document"},
		{200, `{"components":{"schemas":{"CreateDefRequest":[]}}}`, errTargetServerFault, "invalid CreateDefRequest schema"},
	} {
		t.Run(c.want, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error("unexpected upload")
				}
				w.WriteHeader(c.status)
				fmt.Fprint(w, c.body)
			}))
			t.Cleanup(srv.Close)
			_, err := testHTTPDeployTarget(t, srv.URL, io.Discard).Deploy(context.Background(),
				deployRequest{Name: "wf", WASMBytes: []byte("wasm")})
			stderr := requireDeployFailure(t, err, c.class, stageWorkerSchema, c.want)
			if strings.Contains(stderr, "write may have completed") || strings.Contains(stderr, "outcome may be unknown") {
				t.Errorf("schema failure suggests a write: %q", stderr)
			}
		})
	}
}

func TestDeployWorkerUnchangedReceipt(t *testing.T) {
	schema := deploySchemaFixture(t, deployMinimalFields, "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			fmt.Fprint(w, schema)
			return
		}
		fmt.Fprint(w, `{"name":"wf","version":7,"status":"unchanged","task_queue":"effective","capability_check":{"status":"unmeasured","reason":"component"}}`)
	}))
	t.Cleanup(srv.Close)
	req := deployRequest{Name: "wf", WASMBytes: []byte("wasm"), TaskQueue: "should-not-be-printed"}
	res, err := testHTTPDeployTarget(t, srv.URL, io.Discard).Deploy(context.Background(), req)
	var stdout, stderr bytes.Buffer
	code := renderDeploy(&stdout, &stderr, req, res, err)
	const want = "Workflow wf version 7 is unchanged. Build with a higher --version to deploy new bytes.\n  Task queue: \"effective\"\n"
	if code != 0 || res.Outcome != deployUnchanged || res.Version != 7 || stdout.String() != want ||
		stderr.String() != "Warning: worker capability check is unmeasured: component\n" {
		t.Fatalf("exit %d outcome %v version %d stdout %q stderr %q", code, res.Outcome, res.Version, &stdout, &stderr)
	}
}

func TestDeployWorkerRefusesRedirectsAndVerifiesTLS(t *testing.T) {
	var forwarded atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwarded.Add(1)
		w.WriteHeader(500)
	}))
	t.Cleanup(destination.Close)
	schema := deploySchemaFixture(t, deployMinimalFields, "")
	req := deployRequest{Name: "wf", WASMBytes: []byte("wasm")}
	for _, method := range []string{"GET", "POST"} {
		t.Run(method, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == method {
					w.Header().Set("Location", destination.URL+"/"+deployTestKey)
					w.WriteHeader(http.StatusTemporaryRedirect)
				} else {
					fmt.Fprint(w, schema)
				}
			}))
			t.Cleanup(srv.Close)
			_, err := testHTTPDeployTarget(t, srv.URL, io.Discard).Deploy(context.Background(), req)
			stage := stageWorkerSchema
			if method == "POST" {
				stage = stageWorkerUpload
			}
			stderr := requireDeployFailure(t, err, errTargetUnreachable, stage, "redirects are refused", srv.URL)
			if strings.Contains(stderr, destination.URL) || strings.Contains(stderr, deployTestKey) || forwarded.Load() != 0 {
				t.Errorf("redirect was followed or Location appeared in %q", stderr)
			}
		})
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			fmt.Fprint(w, schema)
			return
		}
		w.WriteHeader(201)
		fmt.Fprint(w, `{"name":"wf","version":1,"created":true}`)
	}))
	t.Cleanup(srv.Close)
	target := testHTTPDeployTarget(t, srv.URL, io.Discard)
	_, err := target.Deploy(context.Background(), req)
	requireDeployFailure(t, err, errTargetUnreachable, stageWorkerSchema, "TLS certificate verification failed")
	target.transport = srv.Client().Transport
	res, err := target.Deploy(context.Background(), req)
	if err != nil || res.Outcome != deployCreated {
		t.Fatalf("trusted TLS: %v, %v", res.Outcome, err)
	}
}

type deployTestTransport func(*http.Request) (*http.Response, error)

func (f deployTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDeployWorkerInterruptedUploadIsNeverRetried(t *testing.T) {
	schema := deploySchemaFixture(t, deployMinimalFields, "")
	req := deployRequest{Name: "wf", WASMBytes: []byte("wasm")}
	for _, c := range []struct {
		name   string
		status int
		class  error
		want   string
	}{
		{"connection lost before headers", 0, errTargetUnreachable, "--api-addr"},
		{"success response interrupted", 201, errTargetUnreachable, "response was interrupted"},
		{"failure response interrupted", 429, errTargetRateLimited, "HTTP 429"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					fmt.Fprint(w, schema)
					return
				}
				posts.Add(1)
				conn, b, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				if c.status != 0 {
					fmt.Fprintf(b, "HTTP/1.1 %d %s\r\nContent-Length: 60\r\nConnection: close\r\n\r\n{", c.status, http.StatusText(c.status))
					if err := b.Flush(); err != nil {
						t.Error(err)
					}
				}
			}))
			t.Cleanup(srv.Close)
			_, err := testHTTPDeployTarget(t, srv.URL, io.Discard).Deploy(context.Background(), req)
			want := []string{c.want}
			if c.class == errTargetUnreachable {
				want = append(want, "outcome may be unknown", "64 MiB", "30 s HTTP read timeout")
			}
			requireDeployFailure(t, err, c.class, stageWorkerUpload, want...)
			if posts.Load() != 1 {
				t.Errorf("attempted %d uploads", posts.Load())
			}
		})
	}
	for _, c := range []struct {
		cause error
		want  string
	}{
		{&net.DNSError{Err: "no such host", Name: deployTestKey}, "hostname lookup failed"},
		{context.DeadlineExceeded, "worker request timed out"},
	} {
		t.Run(c.want, func(t *testing.T) {
			target := testHTTPDeployTarget(t, "http://localhost", io.Discard)
			target.transport = deployTestTransport(func(r *http.Request) (*http.Response, error) {
				if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) > 5*time.Minute ||
					time.Until(deadline) < 4*time.Minute {
					t.Error("unexpected worker request deadline")
				}
				return nil, c.cause
			})
			_, err := target.Deploy(context.Background(), req)
			stderr := requireDeployFailure(t, err, errTargetUnreachable, stageWorkerSchema, c.want)
			if strings.Contains(stderr, deployTestKey) {
				t.Error("transport cause leaked")
			}
		})
	}
}

func TestDeployWorkerWithholdsReflectedCredentials(t *testing.T) {
	const key = "marker<token>?\"+"
	const path = "/secrets/key+file<&"
	schema := deploySchemaFixture(t, deployMinimalFields, "")
	for _, c := range []struct {
		name                  string
		key, where, reflected string
		want                  string
	}{
		{"literal key", key, "error", key, workerDetailWithheld},
		{"URL-escaped key", key, "error", url.QueryEscape(key), workerDetailWithheld},
		{"HTML-escaped key", key, "error", "marker&lt;token&gt;?&#34;+", workerDetailWithheld},
		{"quoted file", key, "plugin", strconv.Quote(path), workerDetailWithheld},
		{"JSON-escaped file", key, "header", "/secrets/key+file\\u003c\\u0026", workerDetailWithheld},
		{"file path", key, "header", path, workerDetailWithheld},
		{"short credential", "xy", "error", "uncheckable worker detail", workerDetailUnchecked},
		{"request path", key, "path", path, workerDetailWithheld},
		{"capability reason", key, "receipt", key, workerDetailWithheld},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					fmt.Fprint(w, schema)
					return
				}
				switch c.where {
				case "receipt":
					w.WriteHeader(201)
					_ = json.NewEncoder(w).Encode(map[string]any{"name": "wf", "version": 1, "created": true,
						"capability_check": map[string]string{"status": "unmeasured", "reason": c.reflected}})
				case "plugin":
					w.WriteHeader(422)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "admission refused", "missing_plugins": []map[string]string{{"name": c.reflected}}})
				case "path":
					w.WriteHeader(404)
				case "header":
					w.Header().Set("X-Request-Id", c.reflected)
					w.WriteHeader(500)
				default:
					w.WriteHeader(400)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": c.reflected})
				}
			}))
			t.Cleanup(srv.Close)
			base := srv.URL
			if c.where == "path" || c.where == "receipt" {
				base += (&url.URL{Path: path}).EscapedPath()
			}
			target := testHTTPDeployTarget(t, base, io.Discard)
			target.credential = newDeployWorkerCredential(c.key, path)
			req := deployRequest{Name: "wf", WASMBytes: []byte("wasm")}
			res, err := target.Deploy(context.Background(), req)
			var output string
			if c.where == "receipt" {
				var stdout, stderr bytes.Buffer
				if code := renderDeploy(&stdout, &stderr, req, res, err); code != 0 || !strings.Contains(stderr.String(), c.want) ||
					!strings.Contains(stdout.String(), c.want) {
					t.Fatalf("receipt exit %d stdout %q stderr %q", code, &stdout, &stderr)
				}
				output = stdout.String() + stderr.String()
			} else {
				class := errDeployRefused
				if c.where == "header" {
					class = errTargetServerFault
				}
				output = requireDeployFailure(t, err, class, stageWorkerUpload, c.want)
			}
			for _, secret := range []string{c.key, path, c.reflected, url.QueryEscape(c.key), url.PathEscape(path)} {
				if strings.Contains(output, secret) {
					t.Error("diagnostic contains reflected worker detail")
				}
			}
		})
	}
}

func TestDeployWorkerScrubsLocalArtifactAndPreviewInputs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, deployTestKey)
	const unknownKeyFile = "/synthetic/credential-file"
	target := "http://127.0.0.1" + unknownKeyFile
	settings := []string{"CLEAT_API_KEY=" + deployTestKey}
	so, se, code := runCleatEnv(t, dir, settings, "deploy", "--worker-url", target, path)
	if code != 1 || so != "" || !strings.Contains(se, "Error reading WASM file "+workerDetailWithheld) ||
		strings.Contains(se, deployTestKey) {
		t.Fatalf("artifact error: exit %d stdout %q stderr %q", code, so, se)
	}
	if err := os.WriteFile(path, []byte("wasm"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".schema.json", []byte("{bad schema"), 0o600); err != nil {
		t.Fatal(err)
	}
	so, se, code = runCleatEnv(t, dir, append(settings, "CLEAT_API_KEY_FILE="+unknownKeyFile),
		"deploy", "--worker-url", target, "--dry-run", path)
	if code != 0 || strings.Count(so, workerDetailWithheld) != 2 || !strings.Contains(se, workerDetailWithheld) ||
		strings.Contains(so+se, deployTestKey) || strings.Contains(so+se, unknownKeyFile) {
		t.Fatalf("preview redaction: exit %d stdout %q stderr %q", code, so, se)
	}
	for _, want := range []string{"allocated by the worker", "empty declaration", "worker default for new versions, preserved on redeploy",
		"Max history length: 0", "Entry point schemas present: false"} {
		if !strings.Contains(so, want) {
			t.Errorf("unstamped preview lacks %q: %q", want, so)
		}
	}
}

func TestDeployWorkerMemoryCompatibilityWithOlderSchema(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wf.wasm")
	if err := os.WriteFile(path, []byte("\x00asm\x01\x00\x00\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	schema := deploySchemaFixture(t, deployFullFields, "max_memory_mb")
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			fmt.Fprint(w, schema)
			return
		}
		posts.Add(1)
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if _, present := body["max_memory_mb"]; present {
			t.Error("zero request must be omitted from the wire")
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"name":"wf","version":1,"created":true}`)
	}))
	defer srv.Close()
	for _, flags := range [][]string{nil, {"--max-memory-mb", "0"}} {
		preview := append([]string{"deploy", "--worker-url", srv.URL, "--dry-run"}, flags...)
		if stdout, stderr, code := runCleatEnv(t, dir, nil, append(preview, path)...); code != 0 || !strings.Contains(stdout, "Max memory: 0 MiB (0 uses the worker default)") {
			t.Fatalf("preview %v: exit %d stdout %q stderr %q", flags, code, stdout, stderr)
		}
		args := append([]string{"deploy", "--worker-url", srv.URL}, flags...)
		if _, stderr, code := runCleatEnv(t, dir, []string{"CLEAT_API_KEY=" + deployTestKey}, append(args, path)...); code != 0 {
			t.Fatalf("%v exit %d: %s", flags, code, stderr)
		}
	}
	_, stderr, code := runCleatEnv(t, dir, []string{"CLEAT_API_KEY=" + deployTestKey},
		"deploy", "--worker-url", srv.URL, "--max-memory-mb", "4", path)
	if code == 0 || !strings.Contains(stderr, "max_memory_mb") || posts.Load() != 2 {
		t.Fatalf("nonzero request against older worker: exit %d, POSTs %d, stderr %q", code, posts.Load(), stderr)
	}
}

func TestDeployMemoryFlagRangeAndDirectPreview(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wf.wasm")
	if err := os.WriteFile(path, []byte("\x00asm\x01\x00\x00\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"-1", "2147483648", "999999999999999999999"} {
		_, stderr, code := runCleatEnv(t, dir, nil, "deploy", "--dry-run", "--max-memory-mb", value, path)
		if code == 0 || !strings.Contains(stderr, "max-memory-mb") {
			t.Errorf("%s: exit %d stderr %q", value, code, stderr)
		}
	}
	_, stderr, code := runCleatEnv(t, dir, nil, "deploy", "--dry-run", "--max-memory-mb", "2147483647", path)
	if code == 0 || !strings.Contains(stderr, "deploy cap of 256 MiB") {
		t.Errorf("range endpoint should reach cap validation: exit %d stderr %q", code, stderr)
	}
	for _, value := range []string{"0", "4"} {
		stdout, stderr, code := runCleatEnv(t, dir, nil, "deploy", "--dry-run", "--max-memory-mb", value, path)
		if code != 0 || !strings.Contains(stdout, "Max memory: "+value+" MiB (0 uses the worker default)") {
			t.Errorf("%s: exit %d stdout %q stderr %q", value, code, stdout, stderr)
		}
	}
}
