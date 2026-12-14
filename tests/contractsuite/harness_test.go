package contractsuite

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"
	_ "github.com/microsoft/go-mssqldb"
)

type dialect struct {
	name, env, sqlDriver string
}

var contractDialects = []dialect{
	{"postgres", "CLEAT_TEST_POSTGRES", "postgres"},
	{"mysql", "CLEAT_TEST_MYSQL", "mysql"},
	{"mssql", "CLEAT_TEST_MSSQL", "sqlserver"},
}

type scratch struct {
	once         sync.Once
	owner, serve string
}

var (
	databases              = map[string]*scratch{"postgres": {}, "mysql": {}, "mssql": {}}
	drops                  []func() error
	buildDir, workerBinary string
	workerBuildErr         error
	guestBuilds            = map[struct {
		fixture string
		version int
	}]string{}
	localHTTP = &http.Client{Timeout: 3 * time.Second}
)

func TestMain(m *testing.M) {
	root, err := filepath.Abs("../..")
	if err == nil {
		buildDir, err = os.MkdirTemp("", "cleat-contract-")
	}
	if err == nil {
		workerBinary = filepath.Join(buildDir, "cleat-worker")
		cmd := exec.Command("go", "build", "-o", workerBinary, "./cmd/cleat-worker")
		cmd.Dir = root
		if out, buildErr := cmd.CombinedOutput(); buildErr != nil {
			err = fmt.Errorf("%w\n%s", buildErr, out)
		}
	}
	workerBuildErr = err

	code := m.Run()
	for i := len(drops) - 1; i >= 0; i-- {
		if err := drops[i](); err != nil {
			fmt.Fprintln(os.Stderr, "contract suite cleanup:", err)
			code = 1
		}
	}
	if buildDir != "" {
		if err := os.RemoveAll(buildDir); err != nil {
			fmt.Fprintln(os.Stderr, "contract suite cleanup:", err)
			code = 1
		}
	}
	os.Exit(code)
}

// repoRoot follows tests/crash/harness_test.go.
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatalf("resolving repo root: %v", err)
	}
	return root
}

func requireWorker(t *testing.T) {
	t.Helper()
	if workerBuildErr != nil {
		t.Fatalf("worker build failed (run make wasmtime-archive): %v", workerBuildErr)
	}
}

func randomSuffix() string {
	var b [12]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read always fills the buffer or terminates.
	return hex.EncodeToString(b[:])
}

func scratchDB(t *testing.T, d dialect) string {
	t.Helper()
	base := os.Getenv(d.env)
	if base == "" && d.name == "postgres" {
		base = os.Getenv("CLEAT_TEST_DB")
	}
	if base == "" {
		return ""
	}
	if d.name == "stub" {
		stubGate(t, d)
	}
	requireWorker(t)
	db := databases[d.name]
	db.once.Do(func() { prepareScratch(t, d, db, base) })
	if db.serve == "" {
		t.Fatalf("%s scratch database initialization failed earlier", d.name)
	}
	return db.serve
}

func ownerDSN(t *testing.T, d dialect) string {
	t.Helper()
	if scratchDB(t, d) == "" {
		return ""
	}
	return databases[d.name].owner
}

// Database creation and DSN rewriting follow
// cmd/cleat-worker/a_migration_is_a_deploy_step_test.go.
func prepareScratch(t *testing.T, d dialect, db *scratch, base string) {
	t.Helper()
	if d.name == "stub" {
		prepareStubScratch(t, d, db)
		return
	}
	name := "cleat_contract_" + randomSuffix()
	admin, err := sql.Open(d.sqlDriver, base)
	if err != nil {
		t.Fatalf("opening %s: %v", d.env, err)
	}
	drops = append(drops, admin.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("creating %s scratch database via %s: %v", d.name, d.env, err)
	}
	drops = append(drops, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		switch d.name {
		case "postgres":
			_, _ = admin.ExecContext(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1", name)
		case "mssql":
			if _, err := admin.ExecContext(ctx, "ALTER DATABASE "+name+" SET SINGLE_USER WITH ROLLBACK IMMEDIATE"); err != nil {
				return err
			}
		case "mysql":
			// The default tenant's database name is shared across sessions.
			// Drop only the base database created by this process.
		}
		_, err := admin.ExecContext(ctx, "DROP DATABASE IF EXISTS "+name)
		return err
	})

	if d.name == "mysql" {
		cfg, err := mysql.ParseDSN(base)
		if err != nil {
			t.Fatal(err)
		}
		cfg.DBName = name
		db.owner = cfg.FormatDSN()
	} else {
		u, err := url.Parse(base)
		if err != nil {
			t.Fatal(err)
		}
		if d.name == "postgres" {
			u.Path = "/" + name
		} else {
			q := u.Query()
			q.Set("database", name)
			u.RawQuery = q.Encode()
		}
		db.owner = u.String()
	}

	// Standalone migration also provisions the MySQL tenant database and plugins.
	runWorkerMode(t, d, db.owner, "--migrate-only")
	if d.name == "postgres" {
		db.serve = pgServeDSN(t, admin, db.owner)
	} else {
		db.serve = db.owner
	}
}

// The per-run login follows
// cmd/cleat-worker/a_worker_on_a_connection_that_bypasses_rls_refuses_to_serve_two_tenants_test.go.
// Changing the cluster-wide cleat_app password breaks concurrent suites.
func pgServeDSN(t *testing.T, admin *sql.DB, owner string) string {
	t.Helper()
	login, password := "cleat_contract_"+randomSuffix(), randomSuffix()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := admin.ExecContext(ctx, "CREATE ROLE "+login+" LOGIN PASSWORD '"+password+
		"' NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE IN ROLE cleat_app"); err != nil {
		t.Fatalf("creating PostgreSQL serve login: %v", err)
	}
	drops = append(drops, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, err := admin.ExecContext(ctx, "DROP ROLE IF EXISTS "+login)
		return err
	})
	u, err := url.Parse(owner)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(login, password)
	dsn := u.String()
	app, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	var exempt bool
	if err := app.QueryRowContext(ctx, "SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user").Scan(&exempt); err != nil {
		t.Fatalf("checking PostgreSQL serve login: %v", err)
	}
	if exempt {
		t.Fatalf("PostgreSQL serve login %s bypasses row-level security", login)
	}
	return dsn
}

func runWorkerMode(t *testing.T, d dialect, dsn, mode string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binaryFor(d), "--driver="+d.name, "--db="+dsn, mode)
	cmd.Dir = repoRoot(t)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s failed: %v\n%s", d.name, mode, err, out)
	}
	return out
}

var keyLine = regexp.MustCompile(`(?m)^Key:\s*(\S+)`)

func mintKey(t *testing.T, d dialect, tenantUUID string) string {
	t.Helper()
	dsn := ownerDSN(t, d)
	if dsn == "" {
		t.Fatalf("no DSN configured for %s; call skipDialect first", d.name)
	}
	out := runWorkerMode(t, d, dsn, "--generate-api-key="+tenantUUID)
	match := keyLine.FindSubmatch(out)
	if match == nil {
		t.Fatalf("worker output contained no Key line:\n%s", out)
	}
	return string(match[1])
}

func buildGuest(t *testing.T, fixtureRelDir string, version int) string {
	t.Helper()
	requireWorker(t)
	key := struct {
		fixture string
		version int
	}{fixtureRelDir, version}
	if path := guestBuilds[key]; path != "" {
		return path
	}
	outDir, err := os.MkdirTemp(buildDir, "guest-")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "run", "./cmd/cleat", "build", "--target", "go",
		"--version", strconv.Itoa(version), "-o", outDir, "./tests/contractsuite/"+fixtureRelDir)
	cmd.Dir = repoRoot(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building %s version %d: %v\n%s", fixtureRelDir, version, err, out)
	}
	paths, err := filepath.Glob(filepath.Join(outDir, "*.wasm"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("building %s version %d: expected one wasm, got %v (%v)", fixtureRelDir, version, paths, err)
	}
	guestBuilds[key] = paths[0]
	return paths[0]
}

func skipDialect(t *testing.T, d dialect, reason string) {
	t.Helper()
	t.Skipf("%s: %s", d.name, reason)
}

type workerOpts struct {
	poll            time.Duration
	residentMaxRuns int // Pass -1 for the worker default. Zero disables residency.
	benchSvcURL     string
	extraArgs       []string
}

type workerProc struct {
	cmd     *exec.Cmd
	addr    string
	exited  chan struct{}
	exitErr error // written before exited closes
	mu      sync.Mutex
	logs    string
}

func (w *workerProc) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	const limit = 128 << 10
	w.logs += string(p)
	if len(w.logs) > limit {
		w.logs = w.logs[len(w.logs)-limit:]
	}
	return len(p), nil
}

func (w *workerProc) logTail(n int) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	lines := strings.Split(strings.TrimSuffix(w.logs, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

func (w *workerProc) apiURL(path string) string { return "http://" + w.addr + path }
func (w *workerProc) process() *os.Process      { return w.cmd.Process }

func (w *workerProc) kill() error {
	select {
	case <-w.exited:
		return nil
	default:
	}
	err := syscall.Kill(-w.process().Pid, syscall.SIGKILL)
	if err != nil && err != syscall.ESRCH {
		return err
	}
	<-w.exited
	return nil
}

// boundAPIAddr follows cmd/cleat-worker/a_migration_is_a_deploy_step_test.go.
func boundAPIAddr(logs string) string {
	for _, line := range strings.Split(logs, "\n") {
		var record struct {
			Msg  string `json:"msg"`
			Addr string `json:"addr"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Msg == "HTTP API listening" {
			return record.Addr
		}
	}
	return ""
}

func startWorker(t *testing.T, d dialect, opts workerOpts) *workerProc {
	t.Helper()
	serve := scratchDB(t, d)
	if serve == "" {
		t.Fatalf("no DSN configured for %s; call skipDialect first", d.name)
	}
	args := []string{"--driver=" + d.name, "--db=" + serve, "--migrate-db=" + ownerDSN(t, d), "--api-addr=127.0.0.1:0"}
	if opts.poll != 0 {
		args = append(args, "--poll="+opts.poll.String())
	}
	if opts.residentMaxRuns != -1 {
		args = append(args, "--resident-max-runs="+strconv.Itoa(opts.residentMaxRuns))
	}
	if opts.benchSvcURL != "" {
		args = append(args, "--bench-svc-url="+opts.benchSvcURL)
	}
	cmd := exec.Command(binaryFor(d), append(args, opts.extraArgs...)...)
	cmd.Dir = repoRoot(t)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	w := &workerProc{cmd: cmd, exited: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = w, w
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting %s worker: %v", d.name, err)
	}
	go func() {
		w.exitErr = cmd.Wait()
		close(w.exited)
	}()
	t.Cleanup(func() {
		if err := w.kill(); err != nil {
			t.Errorf("stopping %s worker: %v", d.name, err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	// Watch for early exit as in cmd/cleat-worker/a_dag_run_reports_every_task_on_a_real_worker_test.go.
	for {
		select {
		case <-w.exited:
			t.Fatalf("%s worker exited before becoming healthy: %v\n%s", d.name, w.exitErr, w.logTail(40))
		case <-ctx.Done():
			t.Fatalf("%s worker did not become healthy:\n%s", d.name, w.logTail(40))
		case <-tick.C:
			if w.addr == "" {
				w.addr = boundAPIAddr(w.logTail(200))
			}
			if w.addr == "" {
				continue
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.apiURL("/healthz"), nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := localHTTP.Do(req)
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return w
				}
			}
		}
	}
}
