package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/wasm"
	"github.com/lib/pq"
)

// cleat#4878 S3: the deploy target interface. Nothing here needs a database or the binary.

func TestADeployTargetIsSelectedByTheDocumentedRules(t *testing.T) {
	cases := []struct {
		name       string
		local      string
		localSet   bool
		global     targetInputs
		want       targetKind
		wantSource string
		wantDBFlag string
	}{
		{"deploy --db X", "X", true, targetInputs{}, targetDatabase, "--db", "X"},
		{"global --db X", "", false, targetInputs{DBFlag: "X", Explicit: map[string]bool{"db": true}}, targetDatabase, "--db", "X"},
		{"deploy --db X over global --db Y", "X", true, targetInputs{DBFlag: "Y", Explicit: map[string]bool{"db": true}}, targetDatabase, "--db", "X"},
		{"deploy --db empty falls through to global --db Y", "", true, targetInputs{DBFlag: "Y", Explicit: map[string]bool{"db": true}}, targetDatabase, "--db", "Y"},
		{"deploy --db empty with CLEAT_DATABASE_URL", "", true, targetInputs{Getenv: env(map[string]string{"CLEAT_DATABASE_URL": "E"})}, targetDatabase, "CLEAT_DATABASE_URL", ""},
		{"deploy --db X with an unrelated explicit global", "X", true, targetInputs{Explicit: map[string]bool{"tenant": true}}, targetDatabase, "--db", "X"},
		{"deploy --db empty alone", "", true, targetInputs{}, targetNone, "", ""},
		{"CLEAT_DATABASE_URL alone", "", false, targetInputs{Getenv: env(map[string]string{"CLEAT_DATABASE_URL": "E"})}, targetDatabase, "CLEAT_DATABASE_URL", ""},
		{"explicit vault provider", "", false, targetInputs{ProviderName: "vault", Explicit: map[string]bool{"db-credential-provider": true}}, targetDatabase, "--db-credential-provider vault", ""},
		{"explicit env provider alone", "", false, targetInputs{ProviderName: "env", Explicit: map[string]bool{"db-credential-provider": true}}, targetNone, "", ""},
		{"nothing", "", false, targetInputs{}, targetNone, "", ""},
		{"CLEAT_API alone", "", false, targetInputs{Getenv: env(map[string]string{"CLEAT_API": "http://w"})}, targetWorker, "CLEAT_API", ""},
		{"CLEAT_API with CLEAT_DATABASE_URL", "", false, targetInputs{Getenv: env(map[string]string{"CLEAT_API": "http://w", "CLEAT_DATABASE_URL": "E"})}, targetDatabase, "CLEAT_DATABASE_URL", ""},
		{"--db with CLEAT_API", "X", true, targetInputs{Getenv: env(map[string]string{"CLEAT_API": "http://w"})}, targetDatabase, "--db", "X"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.global.Getenv == nil {
				c.global.Getenv = env(nil)
			}
			before := map[string]bool{}
			for k, v := range c.global.Explicit {
				before[k] = v
			}
			in := deployTargetInputs(c.local, c.localSet, "", false, c.global)
			var stderr bytes.Buffer
			got, err := selectDeployTarget(in, &stderr)
			wantNote := c.name == "CLEAT_API with CLEAT_DATABASE_URL"
			if strings.Contains(stderr.String(), "CLEAT_API is ignored") != wantNote || (!wantNote && stderr.Len() != 0) {
				t.Errorf("unexpected selection stderr %q", &stderr)
			}
			if err != nil {
				t.Fatalf("selectDeployTarget: %v", err)
			}
			if got.Kind != c.want || got.Source != c.wantSource {
				t.Errorf("got kind=%v source=%q, want kind=%v source=%q", got.Kind, got.Source, c.want, c.wantSource)
			}
			if in.DBFlag != c.wantDBFlag {
				t.Errorf("folded DBFlag = %q, want %q", in.DBFlag, c.wantDBFlag)
			}
			if !reflect.DeepEqual(nonNilMap(c.global.Explicit), before) {
				t.Errorf("the caller's Explicit map was modified: %v, was %v", c.global.Explicit, before)
			}
		})
	}
}

func nonNilMap(m map[string]bool) map[string]bool {
	if m == nil {
		return map[string]bool{}
	}
	return m
}

func TestADeployTargetRefusalNamesTheOption(t *testing.T) {
	cases := []struct {
		name string
		in   targetInputs
		want string
	}{
		{"empty --worker-url", targetInputs{WorkerFlag: "", WorkerFlagName: "--worker-url", Explicit: map[string]bool{"worker-url": true}}, "empty value"},
		{"--db with --worker-url", targetInputs{DBFlag: "X", WorkerFlag: "http://w", WorkerFlagName: "--worker-url", Explicit: map[string]bool{"worker-url": true, "db": true}}, "both name a target"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.in.Getenv = env(nil)
			var stdout, stderr bytes.Buffer
			_, err := selectDeployTarget(c.in, &stderr)
			if !errors.Is(err, errTargetUnsupportedFlag) {
				t.Fatalf("err = %v, want class errTargetUnsupportedFlag", err)
			}
			code := renderDeploy(&stdout, &stderr, deployRequest{}, deployResult{}, err)
			if code != 1 || !strings.Contains(stderr.String(), c.want) ||
				!strings.Contains(stderr.String(), c.in.WorkerFlagName) || stdout.Len() != 0 {
				t.Errorf("code=%d stdout=%q stderr=%q, want refusal naming %q", code, stdout.String(), stderr.String(), c.in.WorkerFlagName)
			}
		})
	}
}

func TestADeployWithNoDestinationIsRefused(t *testing.T) {
	cases := []struct {
		name    string
		kind    targetKind
		connStr string
		dryRun  bool
		refused bool
	}{
		{"none, no connStr", targetNone, "", false, true},
		{"none, no connStr, dry run", targetNone, "", true, false},
		{"database, no connStr", targetDatabase, "", false, true},
		{"database, connStr", targetDatabase, "X", false, false},
		{"none, but a connStr resolved", targetNone, "Y", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := checkDeployDestination(c.connStr, c.dryRun)
			if c.refused != (err != nil) {
				t.Fatalf("err = %v, want refused=%v", err, c.refused)
			}
			if err != nil {
				if !errors.Is(err, errNoDeployDatabase) {
					t.Errorf("err = %v, want errNoDeployDatabase", err)
				}
				var stdout, stderr bytes.Buffer
				code := renderDeploy(&stdout, &stderr, deployRequest{}, deployResult{}, err)
				const want = "Error: no database configured. Set CLEAT_DATABASE_URL or --db to deploy, or pass --dry-run to preview without one.\n"
				if code != 1 || stderr.String() != want || stdout.Len() != 0 {
					t.Errorf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
				}
			}
		})
	}
}

// The expected strings are copied from develop's runDeploy format strings, not from the new code.
func TestDeployOutputIsPinned(t *testing.T) {
	meta := &wasm.Metadata{WorkflowName: "wf", WorkflowVersion: 2, ABIVersion: 1, MinCompatibleVersion: 1}
	metaDigest := &wasm.Metadata{WorkflowName: "wf", WorkflowVersion: 2, ABIVersion: 1, MinCompatibleVersion: 1, SourceDigest: "d1"}
	req := func(m *wasm.Metadata) deployRequest {
		return deployRequest{Name: "wf", WASMBytes: []byte("12345"), Meta: m, TaskQueue: "gpu"}
	}
	boom := errors.New("boom")
	stageErr := func(stage deployStage, class error, advice string) error {
		return &deployError{Class: class, Stage: stage, Cause: boom, Advice: advice}
	}
	const dbAdvice = "Check that CLEAT_DATABASE_URL is correct and the database is running.\n"
	unchanged := &engine.WorkflowDefUnchangedError{Name: "wf", Version: 2, Digest: "d1"}
	inUse := &engine.WorkflowDefInUseError{Name: "wf", Version: 2, OpenRuns: 3}
	prefixErr := &engine.WorkflowNameUnderLibraryPrefixError{Name: "lib/x", Library: "lib"}

	cases := []struct {
		name   string
		req    deployRequest
		res    deployResult
		err    error
		code   int
		stdout string
		stderr string
	}{
		{"success with metadata and digest", req(metaDigest), deployResult{Version: 2, Outcome: deployCreated}, nil, 0,
			"Deployed workflow \"wf\" version 2 (5 bytes) to queue \"gpu\"\n  Metadata: wf v2 (ABI: 1, min ver: 1, plugins: " + formatPluginDeps(metaDigest) + ")\n  Source digest: d1\n", ""},
		{"success with metadata, no digest", req(meta), deployResult{Version: 2, Outcome: deployUpdated}, nil, 0,
			"Deployed workflow \"wf\" version 2 (5 bytes) to queue \"gpu\"\n  Metadata: wf v2 (ABI: 1, min ver: 1, plugins: " + formatPluginDeps(meta) + ")\n", ""},
		{"success replaced", req(meta), deployResult{Version: 2, Outcome: deployUpdated, Replaced: true}, nil, 0,
			"Deployed workflow \"wf\" version 2 (5 bytes) to queue \"gpu\"\n  Replaced the existing definition: version 2 held different bytes.\n  Metadata: wf v2 (ABI: 1, min ver: 1, plugins: " + formatPluginDeps(meta) + ")\n", ""},
		{"success without metadata", req(nil), deployResult{Version: 1, Outcome: deployCreated}, nil, 0,
			"Deployed workflow \"wf\" version 1 (5 bytes) to queue \"gpu\"\n", ""},
		{"unchanged", req(meta), deployResult{Version: 2, Outcome: deployUnchanged, NoOp: unchanged}, nil, 0,
			engine.WorkflowDefUnchangedCLIOutput(unchanged) + "\nPass --force to deploy the new bytes anyway.\n", ""},
		{"connect", req(meta), deployResult{}, stageErr(stageConnect, errTargetUnreachable, deployDBAdvice), 1, "", "Error connecting to database: boom\n" + dbAdvice},
		{"ping", req(meta), deployResult{}, stageErr(stagePing, errTargetUnreachable, deployDBAdvice), 1, "", "Error pinging database: boom\n" + dbAdvice},
		{"schemas", req(meta), deployResult{}, stageErr(stageSchemas, errDeployRefused, ""), 1, "", "Error encoding entry point schemas: boom\n"},
		{"plugin gate unmet", req(meta), deployResult{}, stageErr(stagePluginGate, errDeployRefused, engine.UnmetPluginDepsCLIAdvice), 1, "", "Error: boom\n" + engine.UnmetPluginDepsCLIAdvice + "\n"},
		{"plugin gate other", req(meta), deployResult{}, stageErr(stagePluginGate, errTargetServerFault, ""), 1, "", "Error: boom\n"},
		{"begin", req(meta), deployResult{}, stageErr(stageBegin, errTargetServerFault, ""), 1, "", "Error starting deploy transaction: boom\n"},
		{"tenant context", req(meta), deployResult{}, stageErr(stageTenantContext, errTargetServerFault, ""), 1, "", "Error setting tenant context: boom\n"},
		{"max version", req(meta), deployResult{}, stageErr(stageMaxVersion, errTargetServerFault, ""), 1, "", "Error querying max version: boom\n"},
		{"replacement in use", req(meta), deployResult{}, &deployError{Class: errTargetConflict, Stage: stageReplacementCheck, Cause: inUse}, 1, "",
			"Error: " + inUse.Error() + "\n" + engine.WorkflowDefInUseCLIAdvice + "\n"},
		{"replacement library prefix", req(meta), deployResult{}, &deployError{Class: errTargetConflict, Stage: stageReplacementCheck, Cause: prefixErr}, 1, "",
			"Error: " + prefixErr.Error() + "\n"},
		{"insert", req(meta), deployResult{}, stageErr(stageInsert, errTargetServerFault, ""), 1, "", "Error inserting workflow definition: boom\n"},
		{"commit", req(meta), deployResult{}, stageErr(stageCommit, errTargetServerFault, ""), 1, "", "Error committing deploy transaction: boom\n"},
		{"nil cause does not panic", req(meta), deployResult{}, &deployError{Class: errTargetServerFault, Stage: stageInsert}, 1, "", "Error inserting workflow definition\n"},
		{"a plain error", req(meta), deployResult{}, errors.New("internal error: x"), 1, "", "Error: internal error: x\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := renderDeploy(&stdout, &stderr, c.req, c.res, c.err)
			if code != c.code || stdout.String() != c.stdout || stderr.String() != c.stderr {
				t.Errorf("code=%d\nstdout=%q\nstderr=%q\nwant code=%d\nstdout=%q\nstderr=%q", code, stdout.String(), stderr.String(), c.code, c.stdout, c.stderr)
			}
		})
	}
}

func TestDeployErrorsCarryTheirClassAndCause(t *testing.T) {
	cause := errors.New("cause")
	for _, class := range []error{errTargetUnsupportedFlag, errTargetUnreachable, errTargetAuthRefused, errTargetConflict, errDeployRefused, errTargetServerFault} {
		e := &deployError{Class: class, Stage: stageInsert, Cause: cause}
		if !errors.Is(e, class) || !errors.Is(e, cause) {
			t.Errorf("class %v: errors.Is must reach both the class and the cause", class)
		}
	}
	var target *engine.WorkflowDefInUseError
	if !errors.As(&deployError{Class: errTargetConflict, Stage: stageReplacementCheck, Cause: &engine.WorkflowDefInUseError{}}, &target) {
		t.Error("errors.As must reach the typed cause")
	}
	if got := classifyPingError(&pq.Error{Code: "28P01"}); got != errTargetAuthRefused {
		t.Errorf("28P01 classified %v, want auth refused", got)
	}
	if got := classifyPingError(errors.New("x")); got != errTargetUnreachable {
		t.Errorf("plain error classified %v, want unreachable", got)
	}
	for _, e := range []error{&engine.WorkflowDefInUseError{}, &engine.WorkflowDefIsLibraryMemberError{}, &engine.WorkflowNameUnderLibraryPrefixError{}, fmt.Errorf("wrapped: %w", &engine.WorkflowDefInUseError{})} {
		if got := classifyReplacementError(e); got != errTargetConflict {
			t.Errorf("%T classified %v, want conflict", e, got)
		}
	}
	if got := classifyReplacementError(errors.New("plain")); got != errTargetServerFault {
		t.Errorf("plain classified %v, want server fault", got)
	}
}

func TestThePostgresTargetRefusesANonPostgresDSNBeforeConnecting(t *testing.T) {
	const dsn = "user@tcp(127.0.0.1:1)/db"
	_, openErr := openPostgresDB(dsn)
	if openErr == nil {
		t.Fatal("fixture broken: openPostgresDB accepted a MySQL-shaped DSN")
	}
	_, err := (&postgresTarget{ConnStr: dsn}).Deploy(context.Background(), deployRequest{})
	var de *deployError
	if !errors.As(err, &de) || de.Stage != stageConnect || !errors.Is(err, errTargetUnsupportedFlag) {
		t.Fatalf("err = %v, want a connect-stage unsupported-option error", err)
	}
	if de.Advice != deployDBAdvice {
		t.Errorf("Advice = %q, want %q", de.Advice, deployDBAdvice)
	}
	if want := "Error connecting to database: " + openErr.Error(); err.Error() != want {
		t.Errorf("Error() = %q, want %q", err.Error(), want)
	}
}

func TestThePostgresTargetReadsTheSidecarOnlyAfterAPing(t *testing.T) {
	dir := t.TempDir()
	wasmPath := filepath.Join(dir, "x.wasm")
	if err := os.WriteFile(wasmPath, []byte{0, 'a', 's', 'm', 1, 0, 0, 0}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wasmPath+".schema.json", []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A port that was just free. It could in principle be reused by another process before the
	// dial; connect_timeout=2 keeps the cost of that low.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	var buf bytes.Buffer
	tgt := &postgresTarget{ConnStr: fmt.Sprintf("postgres://u@127.0.0.1:%d/x?sslmode=disable&connect_timeout=2", port), Stderr: &buf}
	_, derr := tgt.Deploy(context.Background(), deployRequest{Name: "x", WASMPath: wasmPath})
	var de *deployError
	if !errors.As(derr, &de) || de.Stage != stagePing || !errors.Is(derr, errTargetUnreachable) {
		t.Fatalf("err = %v, want a ping-stage unreachable error", derr)
	}
	if de.Advice != deployDBAdvice {
		t.Errorf("Advice = %q, want %q", de.Advice, deployDBAdvice)
	}
	if buf.Len() != 0 {
		t.Errorf("the sidecar warning was printed before the ping succeeded: %q", buf.String())
	}
}

func deployTestFlagSet() *flag.FlagSet {
	fs := flag.NewFlagSet("deploy", flag.ContinueOnError)
	fs.String("db", "", "")
	fs.String("name", "", "")
	fs.String("task-queue", "default", "")
	fs.Int("max-history-length", 0, "")
	fs.Int("max-memory-mb", 0, "")
	fs.Bool("dry-run", false, "")
	fs.Bool("allow-missing-plugins", false, "")
	fs.Bool("allow-missing-capabilities", false, "")
	fs.Bool("allow-no-entry-point", false, "")
	fs.String("worker-url", "", "")
	fs.Bool("force", false, "")
	return fs
}

func TestADeployRequestCarriesEachFlagInItsField(t *testing.T) {
	// The test's FlagSet must not drift from runDeploy's: names and value kinds.
	want := subcommandFlagValueKinds(t, "main.go", "runDeploy")
	got := map[string]bool{}
	deployTestFlagSet().VisitAll(func(f *flag.Flag) {
		_, isBool := f.Value.(interface{ IsBoolFlag() bool })
		got[f.Name] = !isBool
	})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the test's flag set %v differs from runDeploy's declarations %v", got, want)
	}

	build := func(t *testing.T, argv []string, tenantFlag string, explicit map[string]bool, getenv func(string) string, metaErr error) deployRequest {
		t.Helper()
		fs := deployTestFlagSet()
		if err := fs.Parse(argv); err != nil {
			t.Fatal(err)
		}
		req, err := buildDeployRequest(fs, "wf", "p.wasm", []byte("b"), &wasm.Metadata{}, metaErr, tenantFlag, explicit, getenv)
		if err != nil {
			t.Fatal(err)
		}
		return req
	}
	none := env(nil)

	r := build(t, []string{"--force"}, "", nil, none, nil)
	if !r.Force || r.AllowMissingPlugins || r.MaxHistory != 0 || r.TaskQueueSet {
		t.Errorf("--force: %+v", r)
	}
	r = build(t, []string{"--allow-missing-plugins"}, "", nil, none, nil)
	if r.Force || !r.AllowMissingPlugins {
		t.Errorf("--allow-missing-plugins: %+v", r)
	}
	r = build(t, []string{"--allow-no-entry-point"}, "", nil, none, nil)
	if r.Force || r.AllowMissingPlugins || !r.AllowNoEntryPoint {
		t.Errorf("--allow-no-entry-point: %+v", r)
	}
	if r = build(t, []string{"--max-history-length", "7"}, "", nil, none, nil); r.MaxHistory != 7 {
		t.Errorf("--max-history-length 7: %+v", r)
	}
	r = build(t, []string{"--task-queue", "gpu"}, "", nil, none, nil)
	if r.TaskQueue != "gpu" || !r.TaskQueueSet {
		t.Errorf("--task-queue gpu: %+v", r)
	}
	r = build(t, nil, "", nil, none, nil)
	if r.TaskQueue != "default" || r.TaskQueueSet {
		t.Errorf("no --task-queue: %+v", r)
	}
	if r = build(t, []string{"--task-queue", "default"}, "", nil, none, nil); !r.TaskQueueSet || r.TaskQueue != "default" {
		t.Errorf("--task-queue default: %+v", r)
	}
	r = build(t, nil, "t1", map[string]bool{"tenant": true}, none, nil)
	if r.Tenant != "t1" || !r.TenantSet {
		t.Errorf("--tenant t1: %+v", r)
	}
	r = build(t, nil, "", nil, env(map[string]string{"CLEAT_TENANT_ID": "t2"}), nil)
	if r.Tenant != "t2" || r.TenantSet {
		t.Errorf("CLEAT_TENANT_ID=t2: %+v", r)
	}
	if r = build(t, nil, "", nil, none, errors.New("no metadata")); r.Meta != nil {
		t.Errorf("metaErr != nil must leave Meta nil: %+v", r)
	}
	if r = build(t, nil, "", nil, none, nil); r.Meta == nil {
		t.Errorf("metaErr == nil must carry Meta")
	}
	if r.Name != "wf" || r.WASMPath != "p.wasm" || string(r.WASMBytes) != "b" {
		t.Errorf("identity fields: %+v", r)
	}

	// A flag set missing a name is an error, not a panic.
	bare := flag.NewFlagSet("deploy", flag.ContinueOnError)
	bare.String("task-queue", "default", "")
	if _, err := buildDeployRequest(bare, "wf", "p", nil, nil, nil, "", nil, none); err == nil {
		t.Error("a FlagSet without --force must be an error")
	}
}

func TestTheDeployDispatchUsesTheSelectedTarget(t *testing.T) {
	var w bytes.Buffer
	for _, sel := range []cliTarget{{Kind: targetDatabase, Source: "--db"}, {Kind: targetNone}} {
		const dsn = "postgres://u:p@h/d"
		tgt, err := newDirectDeployTarget(dsn, &w)
		sc, ok := tgt.(*scrubbingTarget)
		var pg *postgresTarget
		if ok {
			pg, ok = sc.inner.(*postgresTarget)
		}
		if err != nil || !ok || pg.ConnStr != dsn || pg.Stderr != &w {
			t.Errorf("kind %v: got %#v, %v", sel.Kind, tgt, err)
		}
	}
}

func TestReadDeploySchemasKeepsTodaysNormalisation(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "w.wasm")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(p+".schema.json", []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	if b, err := readDeploySchemas(p, &buf); b != nil || err != nil || buf.Len() != 0 {
		t.Errorf("absent: %q %v %q", b, err, buf.String())
	}
	write("{nope")
	b, err := readDeploySchemas(p, &buf)
	wantWarn := fmt.Sprintf("Warning: %s.schema.json is not valid JSON, deploying without entry point schemas: ", p)
	if b != nil || err != nil || !strings.HasPrefix(buf.String(), wantWarn) || !strings.HasSuffix(buf.String(), "\n") {
		t.Errorf("malformed: %q %v %q", b, err, buf.String())
	}
	buf.Reset()
	write("{}")
	if b, err := readDeploySchemas(p, &buf); b != nil || err != nil || buf.Len() != 0 {
		t.Errorf("empty map: %q %v %q", b, err, buf.String())
	}
	raw := "{\n  \"run\" : { \"input\" : {\"type\":\"object\"} }\n}\n"
	write(raw)
	b, err = readDeploySchemas(p, &buf)
	var m map[string]engine.EntryPointSchema
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	want, _ := json.Marshal(m)
	if err != nil || !bytes.Equal(b, want) || bytes.Equal(b, []byte(raw)) {
		t.Errorf("valid: got %q, want the re-marshalled %q (not the raw %q); err=%v", b, want, raw, err)
	}
}

// A static tripwire over the upsert, not the proof: the proof is the column-grant subtest in
// a_postgres_deploy_target_reports_its_outcome_test.go, which runs under a role that can read
// only the columns today's deploy reads.
func TestTheDeployUpsertReadsNoColumnTodaysDeployDoesNot(t *testing.T) {
	q := regexp.MustCompile(`--[^\n]*`).ReplaceAllString(postgresDeployUpsert, "")
	for _, sys := range []string{"xmax", "xmin", "ctid", "cmin", "cmax", "tableoid"} {
		if regexp.MustCompile(`(?i)\b` + sys + `\b`).MatchString(q) {
			t.Errorf("the upsert names system column %s", sys)
		}
	}
	if strings.Contains(q, "RETURNING") {
		t.Error("the upsert uses RETURNING; a BEFORE trigger that suppresses the write returns zero rows, so the created/updated label comes from postgresDeployExistedQuery instead")
	}
	// The existence read, before the write, names only the three columns the replacement
	// check has already read.
	allowed := map[string]bool{"tenant_id": true, "name": true, "version": true}
	for _, col := range regexp.MustCompile(`\b(tenant_id|name|version|wasm_bytes|abi_version|plugin_deps|min_version|entry_points|task_queue|max_history_length|entry_point_schemas|library)\b`).FindAllString(postgresDeployExistedQuery, -1) {
		if !allowed[col] {
			t.Errorf("the existence read names column %s, which today's deploy does not read before the write", col)
		}
	}
	for _, sys := range []string{"xmax", "xmin", "ctid", "cmin", "cmax", "tableoid"} {
		if regexp.MustCompile(`(?i)\b` + sys + `\b`).MatchString(postgresDeployExistedQuery) {
			t.Errorf("the existence read names system column %s", sys)
		}
	}
	// develop's INSERT ... SET (whitespace-normalised), except task_queue on conflict, which
	// keeps the row's queue unless --task-queue was passed (cleat#4878 S5, design §5).
	const develop = `INSERT INTO workflow_defs (name, version, wasm_bytes, abi_version, plugin_deps, min_version, entry_points, task_queue, max_history_length, tenant_id, entry_point_schemas, max_memory_mb)
		 VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7, $8, $9, $10, $11, $13)
		 ON CONFLICT (tenant_id, name, version) DO UPDATE SET
		   wasm_bytes = EXCLUDED.wasm_bytes,
		   abi_version = EXCLUDED.abi_version,
		   plugin_deps = EXCLUDED.plugin_deps,
		   min_version = EXCLUDED.min_version,
		   entry_points = EXCLUDED.entry_points,
		   task_queue = COALESCE($12::text, workflow_defs.task_queue),
		   max_history_length = EXCLUDED.max_history_length,
           max_memory_mb = $13,
		   entry_point_schemas = EXCLUDED.entry_point_schemas`
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	if norm(q) != norm(develop) {
		t.Errorf("the upsert differs from develop's INSERT ... SET:\n%s\nwant\n%s", norm(q), norm(develop))
	}
}

func TestDirectDeployMemoryRefusalPrecedesConnection(t *testing.T) {
	for name, target := range map[string]deployTarget{
		"postgres": &postgresTarget{open: func(string) (*sql.DB, error) {
			t.Error("opened PostgreSQL after invalid memory request")
			return nil, errors.New("unexpected open")
		}},
		"store": &storeTarget{ConnStr: "sqlserver://localhost?database=test", openDB: func(dbDialect, string) (*sql.DB, error) {
			t.Error("opened store target after invalid memory request")
			return nil, errors.New("unexpected open")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := target.Deploy(context.Background(), deployRequest{MaxMemoryMB: -1})
			requireDeployFailure(t, err, errDeployRefused, stageMemoryValidation, "between 0")
		})
	}
}
