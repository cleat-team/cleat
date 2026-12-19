//go:build chaos

// Package chaos is the fault-injection harness (cleat#4169). It runs a real cleat-worker subprocess against a real PostgreSQL, drives one
// scripted workflow (testdata/chaosscript) fault-free to get a GOLDEN record, then runs the same script again with a fault injected at each
// step boundary and compares what the recording service received against the golden record.
//
// It is BLACK BOX on purpose: it imports no engine internals, only the worker binary and the database, so it can be pointed at a build from
// before a fix (CLEAT_CHAOS_TREE) to prove it finds the defect the fix closed, and it does not move when the replay logic is refactored.
//
// Run (opt-in: every file here carries the `chaos` build tag, so no ordinary `go test ./...` or `go vet ./...` touches it):
//
//	CLEAT_CRASH_DB='postgres://cleat:cleat@localhost:55432/cleat?sslmode=disable' go test -tags chaos ./tests/chaos -count=1 -timeout 60m -v
//
// CLEAT_CRASH_DB is the same variable tests/crash reads: an owner DSN on a PostgreSQL the caller controls (the harness creates its own database
// in it). CLEAT_CHAOS_TREE names another checkout to build the worker, the guest and read the migrations from (copy testdata/chaosscript into
// it first). CLEAT_CHAOS_SCENARIO runs one scenario; CLEAT_CHAOS_DBHOLD sets how long the event-write fault lasts. See README.md.
//
// SIMULATED RECLAIM. After a SIGKILL the harness ages the dead worker's heartbeat in the database instead of waiting for the reclaim window.
// That window cannot go below ~37 s (cmd/cleat-worker refuses a --reclaim-timeout under minimumReclaimAfter, whose largest term is a fixed
// 30 s), which at 10 s per run would make the sweep unaffordable. The row ends up in the state the wait would have left it in; what is NOT
// exercised is the reaper's timing, which is not what this harness asks about.
package chaos

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/migration"
)

const (
	appPassword   = "cleat-app-test-pw" // must match tests/crash and engine/flush_rls_test.go: one role, one database
	defaultTenant = "00000000-0000-0000-0000-000000000000"
	chaosDatabase = "cleat_chaos"
	startBudget   = 60 * time.Second
)

var validDatabaseName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,50}$`)

func ownerDSN() string {
	if dsn := os.Getenv("CLEAT_CRASH_DB"); dsn != "" {
		return dsn
	}
	return "postgres://cleat:cleat@localhost:5433/cleat?sslmode=disable"
}

func swapDatabase(dsn, name string) string {
	q := ""
	if i := strings.Index(dsn, "?"); i >= 0 {
		q = dsn[i:]
		dsn = dsn[:i]
	}
	if i := strings.LastIndex(dsn, "/"); i >= 0 {
		dsn = dsn[:i]
	}
	return dsn + "/" + name + q
}

func redact(dsn string) string {
	if i := strings.Index(dsn, "@"); i >= 0 {
		if j := strings.Index(dsn, "://"); j >= 0 && j+3 < i {
			return dsn[:j+3] + "***" + dsn[i:]
		}
	}
	return dsn
}

// tree is the checkout the worker, the guest and the migrations come from: this one unless CLEAT_CHAOS_TREE says otherwise.
func tree(t *testing.T) string {
	t.Helper()
	if d := os.Getenv("CLEAT_CHAOS_TREE"); d != "" {
		return d
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func appDSN(t *testing.T) string {
	t.Helper()
	owner := ownerDSN()
	at, scheme := strings.Index(owner, "@"), strings.Index(owner, "://")
	if at < 0 || scheme < 0 {
		t.Fatalf("cannot derive the cleat_app DSN from %s", redact(owner))
	}
	return swapDatabase(owner[:scheme+3]+"cleat_app:"+appPassword+owner[at:], chaosDatabase)
}

// ownerDB returns an owner connection to the harness database, creating and migrating it.
func ownerDB(t *testing.T) *sql.DB {
	t.Helper()
	base := ownerDSN()
	admin, err := sql.Open("postgres", base)
	if err != nil {
		t.Fatalf("opening %s: %v", redact(base), err)
	}
	defer admin.Close()
	if err := admin.Ping(); err != nil {
		t.Fatalf("database unreachable at %s: %v (set CLEAT_CRASH_DB to a PostgreSQL you control)", redact(base), err)
	}
	if !validDatabaseName.MatchString(chaosDatabase) {
		t.Fatalf("bad database name %q", chaosDatabase)
	}
	var exists bool
	if err := admin.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, chaosDatabase).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		if _, err := admin.Exec(`CREATE DATABASE ` + chaosDatabase); err != nil {
			t.Fatalf("creating %s: %v", chaosDatabase, err)
		}
	}
	dsn := swapDatabase(base, chaosDatabase)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := migration.NewRunner(db, migration.DialectPostgres, filepath.Join(tree(t), "migrations")).Run(context.Background()); err != nil {
		t.Fatalf("applying %s's migrations: %v", tree(t), err)
	}
	if _, err := db.Exec(fmt.Sprintf(`ALTER ROLE cleat_app LOGIN PASSWORD '%s'`, appPassword)); err != nil {
		t.Fatalf("granting cleat_app a login: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// Build the stock worker and the script guest lazily, once each per test binary.
var (
	workerOnce     sync.Once
	workerBuildErr error
	buildOnce      sync.Once
	workerBin      string
	guestWasm      []byte
	buildErr       error
	// buildDir is where the worker and the guest were built, removed by TestMain when the run ends normally. A run that is killed or times out
	// removes nothing; the next run's OwnedTempDir sweeps what such a run left (cleat#4226).
	buildDir string
)

func TestMain(m *testing.M) {
	code := m.Run()
	stopWarmReaper()
	if buildDir != "" {
		os.RemoveAll(buildDir)
	}
	os.Exit(code)
}

func buildWorker(t *testing.T) string {
	t.Helper()
	workerOnce.Do(func() {
		root := tree(t)
		dir, err := testutil.OwnedTempDir("chaos-build-")
		if err != nil {
			workerBuildErr = err
			return
		}
		buildDir = dir
		workerBin = filepath.Join(dir, "cleat-worker")
		// CGO at its default: CGO_ENABLED=0 removes the only WASM backend, and a result from that worker would not be about the engine that ships.
		cmd := exec.Command("go", "build", "-o", workerBin, "./cmd/cleat-worker")
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			workerBuildErr = fmt.Errorf("building cleat-worker in %s: %v\n%s", root, err, out)
			return
		}
	})
	if workerBuildErr != nil {
		t.Fatal(workerBuildErr)
	}
	return workerBin
}

func build(t *testing.T) (string, []byte) {
	t.Helper()
	checkGuestOverride(t)
	bin := buildWorker(t)
	buildOnce.Do(func() {
		root, dir := tree(t), buildDir
		// A PREBUILT guest, when one was passed in: see guestWasmOverride. It is read before anything is built, because the reason to pass one is
		// usually that this host cannot build it.
		if p := os.Getenv("CLEAT_CHAOS_GUEST_WASM"); p != "" {
			guestWasm, buildErr = os.ReadFile(p)
			if buildErr != nil {
				buildErr = fmt.Errorf("CLEAT_CHAOS_GUEST_WASM=%s could not be read: %w", p, buildErr)
				return
			}
			if len(guestWasm) == 0 {
				buildErr = fmt.Errorf("CLEAT_CHAOS_GUEST_WASM=%s is empty: it is not a built guest, and an empty module would be deployed and fail at the first step rather than here", p)
			}
			return
		}
		guestDir := filepath.Join(dir, "guest")
		_ = os.MkdirAll(guestDir, 0o755)
		cmd := exec.Command("go", "run", "./cmd/cleat", "build", "--target", "go", "-o", guestDir, "./testdata/chaosscript")
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("building the chaosscript guest in %s: %v\n%s", root, err, out)
			return
		}
		if guestLanguage() == "python" {
			guestWasm, buildErr = buildPythonGuest(root, dir)
			return
		}
		if guestLanguage() == "csharp" {
			guestWasm, buildErr = buildCSharpGuest(root, dir)
			return
		}
		guestWasm, buildErr = os.ReadFile(filepath.Join(guestDir, "workflow.wasm"))
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return bin, guestWasm
}

// guestWasmOverride is CLEAT_CHAOS_GUEST_WASM: the path to an already built guest (a core module or a component) that build() uses instead of
// building one. It exists because componentize-py is not on PATH by default here (system python3 is 3.9, and the pinned version is
// componentize-py==0.25.1): the component can be built in a python3.12 venv with that version (measured working on macOS 2026-12-18) or in the
// cleat-py-toolchain container (testdata/idle-scale/build.sh, WORKSTREAM.md) and passed in. A path that cannot be read, or an empty file, is a
// Fatal: it is a failure of the invocation and never a reason to skip.
//
// It is a PAIR with CLEAT_CHAOS_GUEST, and checkGuestOverride says so: the override builds nothing, so it cannot say what it built, and everything
// that records a language — the raw row's `guest` field, the deploy's entry point, the script guest's own dispatch — reads CLEAT_CHAOS_GUEST. A
// run that sets only the path would write a raw row saying `guest: go` over a Python component, which is a false provenance label on exactly the
// artefact this override exists to produce.
func checkGuestOverride(t *testing.T) {
	t.Helper()
	// An unknown name used to fall through every branch below and build the GO guest while every raw row it produced said
	// `guest: <whatever was typed>` — a false provenance label on exactly the artefact this harness publishes. The set is the
	// languages this file can build, not a list of every language cleat runs.
	switch g := os.Getenv("CLEAT_CHAOS_GUEST"); g {
	case "", "go", "python", "csharp":
	default:
		t.Fatalf("CLEAT_CHAOS_GUEST=%q is not a guest this harness builds (go, python, csharp): a name it does not know would run the Go guest "+
			"under a row that says %q, which is a false provenance label rather than a smaller matrix.", g, g)
	}
	if os.Getenv("CLEAT_CHAOS_GUEST_WASM") != "" && os.Getenv("CLEAT_CHAOS_GUEST") == "" {
		t.Fatalf("CLEAT_CHAOS_GUEST_WASM is set but CLEAT_CHAOS_GUEST is not: the prebuilt guest says nothing about which language it was built from, " +
			"and a raw row recording the default `guest: go` over a Python component is a false label. Set both (for example " +
			"CLEAT_CHAOS_GUEST=python CLEAT_CHAOS_GUEST_WASM=/path/chaos_script.wasm).")
	}
}

// guestLanguage is the language of the script guest under test: "go" (the default, a core module), "python" (a component) or "csharp"
// (a component), chosen with CLEAT_CHAOS_GUEST. The scenarios and the oracles are the same for all: that is the point of a guest that
// interprets a list.
func guestLanguage() string {
	if g := os.Getenv("CLEAT_CHAOS_GUEST"); g != "" {
		return g
	}
	return "go"
}

// buildPythonGuest compiles testdata/chaosscript_py to a component with componentize-py (through cleat build --target python). The toolchain
// must be on PATH; when the Python guest is asked for and it is not, that is a failure, never a skip.
func buildPythonGuest(root, dir string) ([]byte, error) {
	src := filepath.Join(root, "testdata", "chaosscript_py", "chaosscript.py")
	out := filepath.Join(dir, "guest-py")
	_ = os.MkdirAll(out, 0o755)
	cmd := exec.Command("go", "run", "./cmd/cleat", "build", "--target", "python", "--entry", src+":chaos_script", "-o", out, src)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "PYTHONPATH="+filepath.Join(root, "python-sdk"))
	if b, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("building the Python script guest (CLEAT_CHAOS_GUEST=python needs componentize-py on PATH): %v\n%s", err, b)
	}
	return os.ReadFile(filepath.Join(out, "chaos_script.wasm"))
}

func entryPoints() string {
	if guestLanguage() == "python" || guestLanguage() == "csharp" {
		return "chaos_script"
	}
	return "script"
}

// guestBuildPlatform is the platform the C# guest is built for: CLEAT_CS_PLATFORM when the caller named one, else the host's. The pinned
// SDK image is a multi-arch manifest and packages/cleat-csharp/build.sh makes the same choice itself, so asking for it explicitly changes
// nothing about the build — it is named here so the raw row records the platform that produced its bytes rather than one inferred after
// the fact. A caller who asked for linux/amd64 on an arm64 host gets that recorded, because it is what build.sh built.
func guestBuildPlatform() string {
	if p := strings.TrimSpace(os.Getenv("CLEAT_CS_PLATFORM")); p != "" {
		return p
	}
	if runtime.GOARCH == "arm64" {
		return "linux/arm64"
	}
	return "linux/amd64"
}

// buildCSharpGuest compiles testdata/chaosscript_cs to a component with the pinned .NET SDK in its container (`cleat build --target
// csharp`). docker, the image and the toolchain are environmental preconditions, and the caller ASKED for this guest by name: a
// failure is a Fatal, never a skip (this package has no skip path at all).
func buildCSharpGuest(root, dir string) ([]byte, error) {
	out := filepath.Join(dir, "guest-cs")
	_ = os.MkdirAll(out, 0o755)
	cmd := exec.Command("go", "run", "./cmd/cleat", "build", "--target", "csharp", "-o", out, "./testdata/chaosscript_cs")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "CLEAT_CS_PLATFORM="+guestBuildPlatform())
	if b, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("building the C# script guest (CLEAT_CHAOS_GUEST=csharp needs docker and the pinned .NET SDK image, platform %s): %v\n%s",
			guestBuildPlatform(), err, b)
	}
	return os.ReadFile(filepath.Join(out, "chaos_script.wasm"))
}

// csharpSDKImage is the image and digest the C# toolchain is pinned to, read from packages/cleat-csharp/toolchain.env — the same
// lock the build runs under. An empty answer is UNMEASURED, and the header guard refuses the row: a C# row nobody can attribute to a
// toolchain is a number without a provenance. Parsed here rather than written down so a re-pin cannot leave a raw row naming the
// previous image.
func csharpSDKImage(root string) string {
	b, err := os.ReadFile(filepath.Join(root, "packages", "cleat-csharp", "toolchain.env"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "CLEAT_CS_SDK_IMAGE="); ok {
			return strings.Trim(v, `"'`)
		}
	}
	return ""
}

// guestToolchainProvenance is what a raw row records about the guest's TOOLCHAIN: the keys the header guard requires for guest=csharp
// only, because Go and Python rows are built by the checkout's own toolchain and have nothing of their own to name.
//
// A guest passed in with CLEAT_CHAOS_GUEST_WASM is NOT built by this run, so neither key can be filled from anything this process knows:
// claiming the host's platform for bytes somebody else compiled is the false label the pair-check in checkGuestOverride exists to
// prevent, one key further out. Both keys say so instead, and stay non-empty so the header guard still sees them carried.
func guestToolchainProvenance(root string) (platform, image string) {
	if guestLanguage() != "csharp" {
		return "n/a", "n/a"
	}
	if os.Getenv("CLEAT_CHAOS_GUEST_WASM") != "" {
		const prebuilt = "n/a (prebuilt guest: CLEAT_CHAOS_GUEST_WASM, not built by this run)"
		return prebuilt, prebuilt
	}
	return guestBuildPlatform(), csharpSDKImage(root)
}

func deploy(t *testing.T, db *sql.DB, wasm []byte, taskQueue string) {
	t.Helper()
	deployGuest(t, db, wasm, taskQueue, "chaosscript", entryPoints())
}

func deployGuest(t *testing.T, db *sql.DB, wasm []byte, taskQueue, name, entry string) {
	t.Helper()
	if _, err := db.Exec(`
		INSERT INTO workflow_defs
			(name, version, wasm_bytes, entry_points, min_version,
			 max_history_length, dag_spec, task_queue, abi_version, plugin_deps, tenant_id)
		VALUES ($5, 1, $1, ARRAY[$4], 1, 10000, NULL, $2, 1, '{}', $3)
		ON CONFLICT (tenant_id, name, version) DO UPDATE SET
			wasm_bytes = EXCLUDED.wasm_bytes, entry_points = EXCLUDED.entry_points, min_version = EXCLUDED.min_version,
			max_history_length = EXCLUDED.max_history_length, dag_spec = EXCLUDED.dag_spec, task_queue = EXCLUDED.task_queue,
			abi_version = EXCLUDED.abi_version, plugin_deps = EXCLUDED.plugin_deps`,
		wasm, taskQueue, defaultTenant, entry, name); err != nil {
		t.Fatalf("deploying definition %s: %v", name, err)
	}
}

type worker struct {
	cmd *exec.Cmd
	log *strings.Builder
	mu  sync.Mutex
	// exited is closed when the process has exited, by anyone: the harness's kill or the worker's own refusal to start. exitErr is what Wait said,
	// valid once exited is closed. A worker the harness did not kill that has exited has failed (cleat#4291): workers run until they are killed.
	exited  chan struct{}
	exitErr error
}

type syncWriter struct {
	w  *strings.Builder
	mu *sync.Mutex
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// residencyOff is what a caller passes when residency being OFF is part of what it measures (a run parked in the store, a control arm): the knob below must not turn it on.
var residencyOff = []string{"--resident-max-runs", "0"}

// residencyFlags is the harness's residency knob (cleat#4162, PR 3). CLEAT_CHAOS_RESIDENT_MAX_RUNS=N starts every worker with --resident-max-runs N, so the fault suite can
// run the way 0.6.0 ships; UNSET, it passes nothing and a worker runs at the PRODUCT'S default, whatever that is when the test runs, so the default moves with the product and
// is not a choice made here. A caller that names --resident-max-runs itself (the held rows, the off arms) is never overridden: opting out is explicit, per scenario.
func residencyFlags(extra []string) []string {
	v := os.Getenv("CLEAT_CHAOS_RESIDENT_MAX_RUNS")
	if v == "" {
		return nil
	}
	for _, a := range extra {
		if a == "--resident-max-runs" {
			return nil
		}
	}
	return []string{"--resident-max-runs", v}
}

// startWorker launches a worker with a 1s heartbeat. The reclaim window cannot be shortened below ~37s (cmd/cleat-worker refuses a
// --reclaim-timeout under minimumReclaimAfter, whose largest term is a fixed 30s), so a kill is followed by ageLease, which ages the dead
// worker's heartbeat in the database: the lease EXPIRES the way it would after the wait, without spending the wait on every boundary.
func startWorker(t *testing.T, bin, taskQueue, svcURL string, extra ...string) *worker {
	t.Helper()
	w := launchWorker(t, bin, taskQueue, svcURL, extra...)
	t.Cleanup(func() { w.kill() })
	return w
}

// launchWorker is startWorker without the cleanup: the caller owns the process and must kill it (the warm reaper, which outlives every test but is killed by TestMain).
func launchWorker(t *testing.T, bin, taskQueue, svcURL string, extra ...string) *worker {
	t.Helper()
	return launchWorkerWithEnv(t, bin, taskQueue, svcURL, nil, extra...)
}

func launchWorkerWithEnv(t *testing.T, bin, taskQueue, svcURL string, env []string, extra ...string) *worker {
	t.Helper()
	ownerDB := ownerDSN()
	w := &worker{log: &strings.Builder{}}
	args := []string{
		"--db", appDSN(t),
		"--migrate-db", swapDatabase(ownerDB, chaosDatabase),
		"--task-queue", taskQueue,
		"--bench-svc-url", svcURL,
		"--poll", "100ms",
		// No --idle-pass-period: the suite runs the shipped default (30 s). cleat#3552 pinned it to 0 because a reclaim woke no loop.
		// READ: cmd/cleat-worker/setup.go reapOnce, since cleat#4719, wakes the idle loop of ITS OWN worker (cmd/cleat-worker/setup.go, reclaimWakeCh). Here the reclaimer is the warm reaper
		// (warmReaper in this package), and the worker that must execute the run is a different one, which is not woken. So a case that reclaims starts that worker
		// only after reclaimedAfter has seen the reclaim; READ: cmd/cleat-worker/setup.go idleSleep, a freshly started worker claims on its first tick (the idle ladder starts at --poll), not after a period.
		// Cases that seed a run straight into the database (testutil.SeedRun: plain INSERTs, no pg_notify) wake no idle worker, so they can wait up to one period at the default: UNMEASURED, a full-sweep run would measure it.
		// A case can still override the period through extra, which comes later.
		"--concurrency", "1",
		"--heartbeat", "1s",
		"--migrate-on-start",
	}
	cmd := exec.Command(bin, append(append(args, residencyFlags(extra)...), extra...)...)
	cmd.Dir = tree(t)
	cmd.Env = append(cmd.Environ(), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdout = &syncWriter{w: w.log, mu: &w.mu}
	cmd.Stderr = &syncWriter{w: w.log, mu: &w.mu}
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting the worker: %v", err)
	}
	w.cmd = cmd
	w.exited = make(chan struct{})
	go func() {
		w.exitErr = cmd.Wait()
		close(w.exited)
	}()
	return w
}

func (w *worker) kill() {
	if w.cmd == nil || w.cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-w.cmd.Process.Pid, syscall.SIGKILL)
	// startWorker's goroutine is the one Wait; waiting here too would be a second Wait on the same process. A group kill that leaves a descendant
	// holding the output pipe can keep Wait from returning, so this is bounded and does not hang a test on it.
	select {
	case <-w.exited:
	case <-time.After(10 * time.Second):
	}
}

// exitReason says why the worker is gone, in the words a reader needs: the exit status and the last ERROR line the worker logged, which for a worker
// that refused to start is the whole story ("refusing to start: ... pq: remaining connection slots are reserved ... (53300)"). Call it only once exited
// is closed.
func (w *worker) exitReason() string {
	status := "exit status 0"
	if w.exitErr != nil {
		status = w.exitErr.Error()
	}
	last := ""
	for _, line := range strings.Split(w.output(), "\n") {
		if strings.Contains(line, `"level":"ERROR"`) {
			last = line
		}
	}
	if last == "" {
		return status + "; it logged no ERROR line"
	}
	var rec struct {
		Msg   string `json:"msg"`
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(last), &rec) == nil && rec.Msg != "" {
		last = rec.Msg
		if rec.Error != "" {
			last += ": " + rec.Error
		}
	}
	if len(last) > 600 {
		last = last[:600] + "..."
	}
	return status + "; last ERROR: " + last
}

func (w *worker) output() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.log.String()
}

func startRun(t *testing.T, db *sql.DB, id, input, taskQueue string) {
	t.Helper()
	testutil.SeedRun(t, db, testutil.RunSeed{ID: id, DefName: "chaosscript", TenantID: defaultTenant, Input: input, TaskQueue: taskQueue})
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM event_history WHERE workflow_id = $1`, id)
		_, _ = db.Exec(`DELETE FROM workflow_instances WHERE id = $1`, id)
	})
}

func eventCount(db *sql.DB, id string) int {
	var n int
	_ = db.QueryRow(`SELECT count(*) FROM event_history WHERE workflow_id = $1`, id).Scan(&n)
	return n
}

// awaitStatus polls until done(status) holds. ok is false if the run was still in another state after the budget.
func awaitStatus(db *sql.DB, id string, budget time.Duration, done func(string) bool) (status, errMsg, result string, ok bool) {
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		var msg, res sql.NullString
		err := db.QueryRow(`SELECT w.status, p.error_msg, p.result::text FROM workflow_leases w
			JOIN workflow_payloads p ON p.id = w.id WHERE w.id = $1`, id).Scan(&status, &msg, &res)
		if err == nil && done(status) {
			return status, msg.String, res.String, true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return status, "", "", false
}

// reclaimState reads the run's reclaim_count and lease status. A failed read is an error and never a zero: a zero would read as "not reclaimed yet".
// READ: reclaim_count is incremented only by the reap UPDATE, engine/store_lifecycle.go ReapStaleInstances (PostgreSQL), whose predicate is status = 'running'.
func reclaimState(db *sql.DB, id string) (count int, status string, err error) {
	err = db.QueryRow(`SELECT reclaim_count, status FROM workflow_leases WHERE id = $1`, id).Scan(&count, &status)
	return
}

// reclaimObserveBudget bounds how long a case waits to SEE the warm reaper's reclaim. The lease is aged, so the reclaim comes at the next
// reaper tick (10 s); 60 s is six ticks and well inside runBudget. (READ: the reaper tick is 10 s, max(heartbeat, 10s) at cmd/cleat-worker/setup.go reapOnce's caller;
// UNMEASURED here: no full-sweep run of this wait has been made.)
const reclaimObserveBudget = 60 * time.Second

// reclaimedAfter waits until a reclaim has made the run claimable, and says how long that took after `since`. It returns true when reclaim_count rose above
// `before`, OR when the lease is no longer 'running': a run the worker itself suspended, released or failed (a refused event write, a terminate) is not 'running'
// and the reaper's predicate never matches it (READ: engine/store_lifecycle.go ReapStaleInstances, status = 'running'; ReleaseWorkflow's doc, "UNREACHABLE BY THE REAPER"),
// so waiting for reclaim_count there would burn the whole budget for a reclaim that cannot come. If neither happens within reclaimObserveBudget it returns false and the caller
// starts its worker anyway. The wait exists (READ: cmd/cleat-worker/setup.go idleSleep, reclaimWakeCh) because the worker that executes a reclaimed run is not the reclaimer (cleat#4719): started early, it would be idle on the
// 30 s period when the reaper of the warm worker makes the run ready. A read error is logged as UNMEASURED and the wait goes on.
func reclaimedAfter(t *testing.T, db *sql.DB, id string, before int, since time.Time) (time.Duration, bool) {
	t.Helper()
	deadline := time.Now().Add(reclaimObserveBudget)
	logged := false
	for time.Now().Before(deadline) {
		n, status, err := reclaimState(db, id)
		switch {
		case err != nil:
			if !logged {
				t.Logf("UNMEASURED: reading reclaim_count and status of %s: %v", id, err)
				logged = true
			}
		case n > before || status != "running":
			return time.Since(since), true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return 0, false
}

// ageLease makes the run's lease look expired: the killed worker's last heartbeat is moved an hour into the past. This is what the passing of
// the reclaim window does to the row, so the next worker's reaper takes the run over at once instead of after ~40s per boundary.
func ageLease(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	res, err := db.Exec(`UPDATE workflow_leases SET heartbeat_at = now() - interval '1 hour' WHERE id = $1`, id)
	if err != nil {
		t.Fatalf("ageing the lease of %s: %v", id, err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("ageing the lease of %s touched %d rows, want 1", id, n)
	}
}

// denyEventWrites makes every event write by the worker's role fail, the way a full disk, a revoked grant or a failing primary does to the
// worker: the database answers an INSERT with an error. grantEventWrites undoes it.
func denyEventWrites(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`REVOKE INSERT ON event_history FROM cleat_app, cleat_tenant_00000000_0000_0000_0000_000000000000`); err != nil {
		t.Fatalf("revoking INSERT on event_history: %v", err)
	}
}

func grantEventWrites(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`GRANT INSERT ON event_history TO cleat_app, cleat_tenant_00000000_0000_0000_0000_000000000000`); err != nil {
		t.Fatalf("restoring INSERT on event_history: %v", err)
	}
}

// deliverSignal sends a signal to the run the way the API does: a row in workflow_signals and the lease's signal sequence advanced.
func deliverSignal(t *testing.T, db *sql.DB, id, name string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO workflow_signals (workflow_id, signal_name, payload, tenant_id) VALUES ($1, $2, '{}'::jsonb, $3)`, id, name, defaultTenant); err != nil {
		t.Fatalf("delivering signal %q to %s: %v", name, id, err)
	}
	if _, err := db.Exec(`UPDATE workflow_leases SET signal_seq = signal_seq + 1 WHERE id = $1`, id); err != nil {
		t.Fatalf("advancing the signal sequence of %s: %v", id, err)
	}
}

// resolveWhenSuspended resolves the run's promise once the run has parked on it (a parked run reads status 'ready' with its wake time at the
// await's deadline, well in the future), the way the API does: the promise row, the lease's promise
// sequence advanced, and the wake time brought forward.
//
// It returns "" always, and that is deliberate and not an oversight: it acts whether or not it saw the run park (a timed-out wait falls through
// to the resolve), and the promise scenarios are judged by promiseViolations, which reads the rows themselves. Reporting a timeout here would turn
// scenarios that pass today into UNMEASURED ones, which is a change to those scenarios and not to this fix. The cron hooks report; see Scenario.Drive.
func resolveWhenSuspended(db *sql.DB, run string) string {
	deadline := time.Now().Add(runBudget)
	for time.Now().Before(deadline) {
		var n int
		_ = db.QueryRow(`SELECT count(*) FROM workflow_promises p JOIN workflow_leases l ON l.id = p.workflow_id
			WHERE p.workflow_id = $1 AND p.status = 'pending' AND l.status = 'ready' AND l.next_wake_at > now() + interval '5 seconds'`, run).Scan(&n)
		if n > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	_, _ = db.Exec(`UPDATE workflow_promises SET status = 'resolved', result = '"ok"'::jsonb, resolved_at = now() WHERE workflow_id = $1`, run)
	_, _ = db.Exec(`UPDATE workflow_leases SET promise_seq = promise_seq + 1,
		next_wake_at = CASE WHEN status IN ('ready', 'suspended') THEN now() ELSE next_wake_at END WHERE id = $1`, run)
	return ""
}

func ownerExec(t *testing.T, db *sql.DB, q string) {
	t.Helper()
	if _, err := db.Exec(q); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
}
