package main

// cleat#5142 D-I task 3. The real worker binary (this test binary re-executed as main, as
// plugin_db_boot_test.go does) against real PostgreSQL databases, the real controller
// package over real mark-writer logins, and the real runtime role (cleat_app).
//
// "Closed" is observed three ways: no admin.workers row on shard 0 (registration), no
// probe file (the zz-plugin-db-probe plugin's Init, which is where the scheduler starts),
// and no "HTTP API listening" line (listeners).
//
// PostgreSQL only: shards and --plugin-db are PostgreSQL-only in the worker. The mark
// layer and the restricted roles also run on SQL Server, in engine/.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sc "github.com/cleat-team/cleat/internal/schedulecoverage"
	"github.com/google/uuid"
)

const coverageTestToken = "coverage-test-token"

// coverageBootDB is one migrated scratch database with its app-role DSN and a real
// cleat_coverage_mark_writer login.
type coverageBootDB struct {
	name     string
	owner    *sql.DB
	ownerDSN string
	appDSN   string
	writer   *sql.DB
	lineage  uuid.UUID
	dest     uuid.UUID
}

func newCoverageBootDB(t *testing.T, prefix string, migrate bool) *coverageBootDB {
	t.Helper()
	pg := deployDialect{"postgres", "CLEAT_TEST_POSTGRES", "postgres"}
	dsn, owner := deployScratchNamed(t, pg, prefix)
	if migrate {
		if code, out := runBootSubprocess(t, []string{"--db=" + dsn, "--migrate-only"}, ""); code != 0 {
			t.Fatalf("scratch database setup exited %d: %s", code, tailLines(out, 8))
		}
	}
	d := &coverageBootDB{owner: owner, ownerDSN: dsn, lineage: uuid.New(), dest: uuid.New()}
	d.name = pluginBootDatabaseName(t, owner)
	setPluginProbeGrant(t, owner, true)
	if !migrate {
		return d // a plugin database: initialised by the worker's own --migrate-only, never marked
	}
	d.appDSN = pgAppRoleDSN(t, owner, dsn)

	login := "cov5142_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	password := "C1!" + uuid.NewString()
	if _, err := owner.Exec("CREATE ROLE " + login + " LOGIN PASSWORD '" + password + "'"); err != nil {
		t.Fatal("could not create the mark-writer login")
	}
	t.Cleanup(func() { _, _ = owner.Exec("DROP ROLE IF EXISTS " + login) })
	if _, err := owner.Exec("GRANT cleat_coverage_mark_writer TO " + login); err != nil {
		t.Fatalf("grant cleat_coverage_mark_writer (is migration 034_schedule_coverage_evidence.sql applied?): %v", err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(login, password)
	w, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal("could not open the mark-writer connection")
	}
	t.Cleanup(func() { w.Close() })
	var who string
	if err := w.QueryRow("SELECT current_user").Scan(&who); err != nil || who != login {
		t.Fatalf("mark-writer connection: user=%q err=%v", who, err)
	}
	d.writer = w
	return d
}

func (d *coverageBootDB) setWriterExecute(t *testing.T, allowed bool) {
	t.Helper()
	if err := d.setWriterExecuteErr(allowed); err != nil {
		t.Fatal(err)
	}
}

// setWriterExecuteErr is setWriterExecute for a goroutine that is not the test's: it
// returns the failure instead of calling t.Fatal, which testing forbids off the test
// goroutine.
func (d *coverageBootDB) setWriterExecuteErr(allowed bool) error {
	stmt := "REVOKE EXECUTE ON FUNCTION admin.record_schedule_coverage_mark(uuid, uuid, boolean, boolean, jsonb, jsonb, uuid) FROM cleat_coverage_mark_writer"
	if allowed {
		stmt = "GRANT EXECUTE ON FUNCTION admin.record_schedule_coverage_mark(uuid, uuid, boolean, boolean, jsonb, jsonb, uuid) TO cleat_coverage_mark_writer"
	}
	if _, err := d.owner.Exec(stmt); err != nil {
		return fmt.Errorf("set mark-writer EXECUTE=%v: %w", allowed, err)
	}
	return nil
}

func (d *coverageBootDB) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	n, err := d.countErr(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// countErr is count for a goroutine that is not the test's (a controller hook runs on
// the httptest server's handler goroutines): it returns the failure for the hook to
// report as a violation.
func (d *coverageBootDB) countErr(query string, args ...any) (int, error) {
	var n int
	if err := d.owner.QueryRow(query, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("%s: %w", query, err)
	}
	return n, nil
}

func (d *coverageBootDB) markCount(t *testing.T) int {
	return d.count(t, "SELECT count(*) FROM admin.schedule_coverage_marks")
}
func (d *coverageBootDB) workerCount(t *testing.T) int {
	return d.count(t, "SELECT count(*) FROM admin.workers")
}

// coverageTestController is the real controller behind an httptest server, with a hook
// that runs INSIDE the handler, after the controller has decided and before the answer
// is written, so an assertion made there is causal rather than a poll that races it.
type coverageTestController struct {
	srv   *httptest.Server
	mu    sync.Mutex
	reqs  []sc.EnrollRequest
	codes []int
	// hook returns a violation message, or "".
	hook       func(n int, req sc.EnrollRequest, code int) string
	violations []string
}

func newCoverageTestController(t *testing.T, regJSON string, dbs []*coverageBootDB, ledgerDir string, hook func(int, sc.EnrollRequest, int) string) *coverageTestController {
	t.Helper()
	regPath := filepath.Join(t.TempDir(), "registry.json")
	if err := os.WriteFile(regPath, []byte(regJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := sc.LoadRegistry(regPath)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := sc.OpenFileLedger(ledgerDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ledger.Close() })
	writers := map[uuid.UUID]sc.MarkWriter{}
	for _, d := range dbs {
		writers[d.lineage] = sc.SQLMarkWriter{DB: d.writer, Dialect: sc.DialectPostgres}
	}
	inner := sc.NewHandler(sc.NewController(reg, ledger, writers), coverageTestToken)
	c := &coverageTestController{hook: hook}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		var req sc.EnrollRequest
		_ = json.Unmarshal(body, &req)
		rec := httptest.NewRecorder()
		inner.ServeHTTP(rec, r)
		c.mu.Lock()
		c.reqs, c.codes = append(c.reqs, req), append(c.codes, rec.Code)
		n := len(c.reqs)
		c.mu.Unlock()
		if c.hook != nil {
			if v := c.hook(n, req, rec.Code); v != "" {
				c.mu.Lock()
				c.violations = append(c.violations, v)
				c.mu.Unlock()
			}
		}
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *coverageTestController) requests() []sc.EnrollRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]sc.EnrollRequest(nil), c.reqs...)
}

func (c *coverageTestController) noViolations(t *testing.T) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, v := range c.violations {
		t.Error(v)
	}
}

func coverageRegistryJSON(h *coverageBootDB, others map[string]*coverageBootDB, plugin, sched uuid.UUID) string {
	var targets []string
	add := func(alias string, d *coverageBootDB) {
		targets = append(targets, fmt.Sprintf(`{"aliases":[%q],"lineage_id":%q,"destination_id":%q,"dialect":"postgres","mark_writer_dsn_env":"UNUSED"}`,
			alias, d.lineage, d.dest))
	}
	add("s0", h)
	for a, d := range others {
		add(a, d)
	}
	return fmt.Sprintf(`{"engine_targets":[%s],"plugin_targets":[{"alias":"plug","destination_id":%q,"scheduler_destination_id":%q}]}`,
		strings.Join(targets, ","), plugin, sched)
}

// liveBoot is a worker subprocess that is expected to keep running or to exit.
type liveBoot struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	done chan struct{}
	code int
}

func (b *liveBoot) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *liveBoot) output() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

func (b *liveBoot) exited() bool {
	select {
	case <-b.done:
		return true
	default:
		return false
	}
}

func startLiveBoot(t *testing.T, args []string, env ...string) *liveBoot {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	cmd := exec.CommandContext(ctx, self, args...)
	cmd.Env = append(os.Environ(), append([]string{envBootRefusalSubprocess + "=1", coverageEnrollmentTokenEnv + "=" + coverageTestToken}, env...)...)
	b := &liveBoot{done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = b, b
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal("could not start the worker subprocess")
	}
	go func() {
		err := cmd.Wait()
		if ee, ok := err.(*exec.ExitError); ok {
			b.code = ee.ExitCode()
		} else if err != nil {
			b.code = -1
		}
		close(b.done)
	}()
	t.Cleanup(func() { cancel(); <-b.done })
	return b
}

// waitFor polls cond until it holds, the worker exits, or the bound passes.
func (b *liveBoot) waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		if b.exited() {
			t.Fatalf("the worker exited (code %d) before %s:\n%s", b.code, what, tailLines(b.output(), 12))
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s:\n%s", what, tailLines(b.output(), 12))
}

func (b *liveBoot) waitExit(t *testing.T) int {
	t.Helper()
	select {
	case <-b.done:
		return b.code
	case <-time.After(60 * time.Second):
		t.Fatalf("the worker did not exit:\n%s", tailLines(b.output(), 12))
		return -1
	}
}

func (b *liveBoot) listening() bool { return strings.Contains(b.output(), "HTTP API listening") }

func requireCoverageDB(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("boots the real worker against a live database")
	}
	if dbTestAdminDSN(t) == "" {
		t.Skip("no PostgreSQL test database configured")
	}
}

// requireClosed fails if any of the three signals of "open" is present.
func requireClosed(t *testing.T, b *liveBoot, shard0 *coverageBootDB, probe string) {
	t.Helper()
	if n := shard0.workerCount(t); n != 0 {
		t.Errorf("a worker row exists on shard 0 (%d): registration happened", n)
	}
	if b.listening() {
		t.Error("the worker is listening")
	}
	if probe != "" {
		if _, err := os.Stat(probe); err == nil {
			t.Error("plugin Init ran (the probe file exists)")
		}
	}
}

func writeShardsFile(t *testing.T, names []string, dsns []string) string {
	t.Helper()
	var shards []map[string]string
	for i := range names {
		shards = append(shards, map[string]string{"name": names[i], "conn_str": dsns[i]})
	}
	b, _ := json.Marshal(shards)
	p := filepath.Join(t.TempDir(), "shards.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCoverageMigrationMissingOnSecondaryPreventsStartup(t *testing.T) {
	requireCoverageDB(t)
	s0 := newCoverageBootDB(t, "cleat_5142_s0_", true)
	s1 := newCoverageBootDB(t, "cleat_5142_s1_", true)
	ctl := newCoverageTestController(t, coverageRegistryJSON(s0, map[string]*coverageBootDB{"s1": s1}, uuid.New(), uuid.New()),
		[]*coverageBootDB{s0, s1}, t.TempDir(), nil)
	shards := writeShardsFile(t, []string{"s0", "s1"}, []string{s0.appDSN, s1.appDSN})
	base := []string{"--db=" + s0.appDSN, "--api-addr=127.0.0.1:0", "--shards-file=" + shards}
	aware := append(append([]string(nil), base...), "--coverage-controller-url="+ctl.srv.URL)
	probe := filepath.Join(t.TempDir(), "probe")
	env := []string{envPluginDBProbe + "=" + probe}

	// Shard 1 lacks migration 034_schedule_coverage_evidence.sql although shard 0 is current. The migration ledger no
	// longer records it, and its tables are gone with it.
	if _, err := s1.owner.Exec("CREATE TABLE zz_saved_migration AS SELECT * FROM schema_migrations WHERE version::int = 34"); err != nil {
		t.Fatal(err)
	}
	if _, err := s1.owner.Exec("DELETE FROM schema_migrations WHERE version::int = 34"); err != nil {
		t.Fatal(err)
	}
	if _, err := s1.owner.Exec("DROP TABLE admin.schedule_coverage_marks, admin.schedule_coverage_state"); err != nil {
		t.Fatal(err)
	}
	t.Run("a pending migration on a secondary refuses before anything opens", func(t *testing.T) {
		b := startLiveBoot(t, aware, env...)
		if code := b.waitExit(t); code != 1 {
			t.Fatalf("exit %d, want 1:\n%s", code, tailLines(b.output(), 8))
		}
		out := b.output()
		if !strings.Contains(out, "shard s1") || !strings.Contains(out, "034_schedule_coverage_evidence") || !strings.Contains(out, "pending") {
			t.Fatalf("the refusal must name the shard and the migration:\n%s", tailLines(out, 8))
		}
		if reqs := ctl.requests(); len(reqs) != 0 {
			t.Fatalf("the worker enrolled (%d requests) despite a pending migration", len(reqs))
		}
		requireClosed(t, b, s0, probe)
	})
	t.Run("control: the same databases boot when registry-aware mode is off", func(t *testing.T) {
		// Its own probe file, and its registration is cleared afterwards (the cleanup is
		// registered first, so it runs after the worker has been killed), so the refusals
		// below are judged against a database this boot did not touch.
		t.Cleanup(func() {
			if _, err := s0.owner.Exec("DELETE FROM admin.workers"); err != nil {
				t.Errorf("clear the control worker's row: %v", err)
			}
		})
		b := startLiveBoot(t, base, envPluginDBProbe+"="+filepath.Join(t.TempDir(), "control-probe"))
		b.waitFor(t, "the ordinary worker to listen", b.listening)
		if n := len(ctl.requests()); n != 0 {
			t.Fatalf("an ordinary worker contacted the controller (%d requests)", n)
		}
	})

	// Migration recorded as applied but the tables unreadable, two ways.
	if _, err := s1.owner.Exec("CREATE TABLE admin.schedule_coverage_state (deployment_id uuid, engine_lineage_id uuid, destination_incarnation_id uuid, generation_id uuid)"); err != nil {
		t.Fatal(err)
	}
	if _, err := s1.owner.Exec("GRANT SELECT ON admin.schedule_coverage_state TO cleat_app"); err != nil {
		t.Fatal(err)
	}
	if _, err := s1.owner.Exec("INSERT INTO schema_migrations SELECT * FROM zz_saved_migration"); err != nil {
		t.Fatal(err)
	}
	t.Run("a recorded migration whose table is absent refuses", func(t *testing.T) {
		b := startLiveBoot(t, aware, env...)
		if code := b.waitExit(t); code != 1 || !strings.Contains(b.output(), "shard s1") || !strings.Contains(b.output(), "admin.schedule_coverage_marks") || !strings.Contains(b.output(), "42P01") {
			t.Fatalf("exit %d:\n%s", code, tailLines(b.output(), 8))
		}
		requireClosed(t, b, s0, probe)
	})
	t.Run("a denied SELECT refuses", func(t *testing.T) {
		if _, err := s1.owner.Exec("CREATE TABLE admin.schedule_coverage_marks (engine_lineage_id uuid, event_id uuid)"); err != nil {
			t.Fatal(err)
		}
		// The runtime role is given nothing on the stand-in table, whatever default
		// privileges the scratch owner carries.
		if _, err := s1.owner.Exec("REVOKE ALL ON admin.schedule_coverage_marks FROM cleat_app"); err != nil {
			t.Fatal(err)
		}
		b := startLiveBoot(t, aware, env...)
		if code := b.waitExit(t); code != 1 || !strings.Contains(b.output(), "shard s1") || !strings.Contains(b.output(), "42501") {
			t.Fatalf("exit %d:\n%s", code, tailLines(b.output(), 8))
		}
		requireClosed(t, b, s0, probe)
	})
	t.Run("an unsharded worker refuses when its own evidence schema is unreadable", func(t *testing.T) {
		// s1 stands in as the engine database of an unsharded worker.
		b := startLiveBoot(t, []string{"--db=" + s1.appDSN, "--api-addr=127.0.0.1:0", "--coverage-controller-url=" + ctl.srv.URL}, env...)
		if code := b.waitExit(t); code != 1 || !strings.Contains(b.output(), "coverage evidence schema") || !strings.Contains(b.output(), "42501") {
			t.Fatalf("exit %d:\n%s", code, tailLines(b.output(), 8))
		}
		if b.listening() {
			t.Fatal("the worker listened")
		}
	})
}

func TestCoverageMarkerRetryBeforeServingOnAShardedWorker(t *testing.T) {
	requireCoverageDB(t)
	s0 := newCoverageBootDB(t, "cleat_5142_r0_", true)
	s1 := newCoverageBootDB(t, "cleat_5142_r1_", true)
	probe := filepath.Join(t.TempDir(), "probe")
	s1.setWriterExecute(t, false) // a real denial by the database
	var restored sync.Once
	// The hook runs on the httptest server's handler goroutines, a new one per connection
	// (the client does not reuse a connection it did not read to EOF), so nothing it
	// touches may be unsynchronised and nothing it calls may use t.
	var incomplete atomic.Int32
	ctl := newCoverageTestController(t, coverageRegistryJSON(s0, map[string]*coverageBootDB{"s1": s1}, uuid.New(), uuid.New()),
		[]*coverageBootDB{s0, s1}, t.TempDir(), func(n int, req sc.EnrollRequest, code int) string {
			if code != http.StatusServiceUnavailable {
				return ""
			}
			if incomplete.Add(1) < 2 {
				return ""
			}
			// The second incomplete answer, before it is sent and before the grant returns:
			// shard 0 is marked, shard 1 is not, and nothing is open.
			var msgs []string
			m0, err0 := s0.countErr("SELECT count(*) FROM admin.schedule_coverage_marks")
			m1, err1 := s1.countErr("SELECT count(*) FROM admin.schedule_coverage_marks")
			w0, errW := s0.countErr("SELECT count(*) FROM admin.workers")
			for _, err := range []error{err0, err1, errW} {
				if err != nil {
					msgs = append(msgs, err.Error())
				}
			}
			if err0 == nil && err1 == nil && (m0 != 1 || m1 != 0) {
				msgs = append(msgs, fmt.Sprintf("marks: shard 0 has %d, shard 1 has %d; want 1 and 0", m0, m1))
			}
			if errW == nil && w0 != 0 {
				msgs = append(msgs, "a worker row exists on shard 0 while the enrollment is incomplete")
			}
			if _, err := os.Stat(probe); err == nil {
				msgs = append(msgs, "plugin Init ran while the enrollment is incomplete")
			}
			restored.Do(func() {
				if err := s1.setWriterExecuteErr(true); err != nil {
					msgs = append(msgs, err.Error())
				}
			})
			return strings.Join(msgs, "; ")
		})
	shards := writeShardsFile(t, []string{"s0", "s1"}, []string{s0.appDSN, s1.appDSN})
	args := []string{"--db=" + s0.appDSN, "--api-addr=127.0.0.1:0", "--shards-file=" + shards, "--coverage-controller-url=" + ctl.srv.URL}
	b := startLiveBoot(t, args, envPluginDBProbe+"="+probe)
	b.waitFor(t, "the admitted worker to listen", b.listening)
	b.waitFor(t, "plugin Init", func() bool { _, err := os.Stat(probe); return err == nil })
	ctl.noViolations(t)
	if n := incomplete.Load(); n < 2 {
		t.Fatalf("the controller answered incomplete %d times; the test needs 2", n)
	}
	if reqs := ctl.requests(); len(reqs) < 3 || reqs[0].EnrollmentID != reqs[len(reqs)-1].EnrollmentID {
		t.Fatalf("a retry must reuse one enrollment id: %+v", reqs)
	}
	if s0.markCount(t) != 1 || s1.markCount(t) != 1 {
		t.Fatalf("after the retry: shard 0 has %d marks, shard 1 has %d; want 1 each", s0.markCount(t), s1.markCount(t))
	}
	if s0.workerCount(t) != 1 {
		t.Fatalf("the admitted worker did not register (%d rows)", s0.workerCount(t))
	}
	if strings.Contains(b.output(), "does not show") {
		t.Fatal("the read-back refused on a correctly mapped registry")
	}

	t.Run("a registry that maps a shard to another database is caught by the read-back", func(t *testing.T) {
		other := newCoverageBootDB(t, "cleat_5142_r2_", true)
		w0 := newCoverageBootDB(t, "cleat_5142_r3_", true) // a fresh shard 0 so its worker table is empty
		w1 := newCoverageBootDB(t, "cleat_5142_r4_", true)
		ctl2 := newCoverageTestController(t, coverageRegistryJSON(w0, map[string]*coverageBootDB{"s1": other}, uuid.New(), uuid.New()),
			[]*coverageBootDB{w0, other}, t.TempDir(), nil)
		shards := writeShardsFile(t, []string{"s0", "s1"}, []string{w0.appDSN, w1.appDSN})
		p := filepath.Join(t.TempDir(), "probe")
		b := startLiveBoot(t, []string{"--db=" + w0.appDSN, "--api-addr=127.0.0.1:0", "--shards-file=" + shards, "--coverage-controller-url=" + ctl2.srv.URL}, envPluginDBProbe+"="+p)
		if code := b.waitExit(t); code != 1 || !strings.Contains(b.output(), "the controller reported a mark this database does not show") || !strings.Contains(b.output(), "shard s1") {
			t.Fatalf("exit %d:\n%s", code, tailLines(b.output(), 8))
		}
		if reqs := ctl2.requests(); len(reqs) != 1 {
			t.Fatalf("want exactly one (committed) enrollment, got %d", len(reqs))
		}
		requireClosed(t, b, w0, p)
	})
}

func TestPluginIdentity42501CannotEnroll(t *testing.T) {
	requireCoverageDB(t)
	engine := newCoverageBootDB(t, "cleat_5142_e_", true)
	plug := newCoverageBootDB(t, "cleat_5142_p_", false)
	appRuntime := replaceDBName(t, engine.appDSN, plug.name)
	if code, out := runBootSubprocess(t, []string{"--db=" + engine.ownerDSN, "--plugin-db=" + appRuntime, "--plugin-migrate-db=" + plug.ownerDSN, "--migrate-only"}, ""); code != 0 {
		t.Fatalf("plugin database initialisation exited %d: %s", code, tailLines(out, 8))
	}
	ctl := newCoverageTestController(t, coverageRegistryJSON(engine, nil, uuid.New(), uuid.New()), []*coverageBootDB{engine}, t.TempDir(), nil)
	probe := filepath.Join(t.TempDir(), "probe")
	setPluginProbeGrant(t, plug.owner, false) // the mandatory identity probe is now denied
	b := startLiveBoot(t, []string{"--db=" + engine.appDSN, "--plugin-db=" + appRuntime, "--api-addr=127.0.0.1:0",
		"--coverage-controller-url=" + ctl.srv.URL, "--coverage-engine-alias=s0", "--coverage-plugin-alias=plug"}, envPluginDBProbe+"="+probe)
	if code := b.waitExit(t); code != 1 || !strings.Contains(b.output(), "--plugin-db: grant EXECUTE on pg_catalog.pg_control_system()") {
		t.Fatalf("exit %d:\n%s", code, tailLines(b.output(), 8))
	}
	if n := len(ctl.requests()); n != 0 {
		t.Fatalf("the worker enrolled (%d requests) after a denied identity probe: there must be no co-location fallback", n)
	}
	if engine.markCount(t) != 0 {
		t.Fatal("a mark was written")
	}
	requireClosed(t, b, engine, probe)
}

// An unsharded split worker names its one engine database with --coverage-engine-alias.
// No other test runs that branch of runCoverageStartup to the end.
func TestAnUnshardedSplitWorkerMarksItsEngineBeforeThePluginStarts(t *testing.T) {
	requireCoverageDB(t)
	engine := newCoverageBootDB(t, "cleat_5142_u_", true)
	plug := newCoverageBootDB(t, "cleat_5142_up_", false)
	appRuntime := replaceDBName(t, engine.appDSN, plug.name)
	if code, out := runBootSubprocess(t, []string{"--db=" + engine.ownerDSN, "--plugin-db=" + appRuntime, "--plugin-migrate-db=" + plug.ownerDSN, "--migrate-only"}, ""); code != 0 {
		t.Fatalf("plugin database initialisation exited %d: %s", code, tailLines(out, 8))
	}
	pluginDest, sched := uuid.New(), uuid.New()
	probe := filepath.Join(t.TempDir(), "probe")
	probeExists := func() bool { _, err := os.Stat(probe); return err == nil }
	ctl := newCoverageTestController(t, coverageRegistryJSON(engine, nil, pluginDest, sched), []*coverageBootDB{engine}, t.TempDir(),
		func(n int, req sc.EnrollRequest, code int) string {
			if probeExists() {
				return fmt.Sprintf("request %d (%s): the plugin had started before its enrollment was answered", n, req.Kind)
			}
			return ""
		})
	b := startLiveBoot(t, []string{"--db=" + engine.appDSN, "--plugin-db=" + appRuntime, "--api-addr=127.0.0.1:0",
		"--coverage-controller-url=" + ctl.srv.URL, "--coverage-engine-alias=s0", "--coverage-plugin-alias=plug"}, envPluginDBProbe+"="+probe)
	b.waitFor(t, "plugin Init", probeExists)
	b.waitFor(t, "the admitted worker to listen", b.listening)
	// A split worker can never hold positive coverage (r4), and says so without calling
	// the controller for an admission (cleat#5142 task 5).
	b.waitFor(t, "the topology readout", func() bool {
		return strings.Contains(b.output(), "schedule coverage withheld") && strings.Contains(b.output(), "(r4)")
	})
	ctl.noViolations(t)
	reqs := ctl.requests()
	if len(reqs) != 1 || reqs[0].Kind != sc.KindPlugin || reqs[0].Sharded || len(reqs[0].EngineAliases) != 1 || reqs[0].EngineAliases[0] != "s0" || reqs[0].PluginAlias != "plug" {
		t.Fatalf("want one unsharded plugin request naming s0 and plug, got %+v", reqs)
	}
	// The mark row is the evidence: split and not sharded, the scheduler destination,
	// and both the engine's and the plugin's destination ids.
	if n := engine.count(t, "SELECT count(*) FROM admin.schedule_coverage_marks WHERE engine_lineage_id = $1 AND is_split AND NOT is_sharded AND scheduler_destination_id = $2 AND destination_ids @> jsonb_build_array($3::text) AND destination_ids @> jsonb_build_array($4::text)",
		engine.lineage, sched, engine.dest.String(), pluginDest.String()); n != 1 {
		t.Fatalf("%d marks carry is_split, not is_sharded, the scheduler destination and both destination ids; want 1", n)
	}
	if engine.markCount(t) != 1 {
		t.Fatalf("the engine database has %d marks, want 1", engine.markCount(t))
	}
}

func TestASplitWorkerMarksItsEnginesBeforeThePluginStarts(t *testing.T) {
	requireCoverageDB(t)
	s0 := newCoverageBootDB(t, "cleat_5142_x0_", true)
	s1 := newCoverageBootDB(t, "cleat_5142_x1_", true)
	plug := newCoverageBootDB(t, "cleat_5142_xp_", false)
	appRuntime := replaceDBName(t, s0.appDSN, plug.name)
	if code, out := runBootSubprocess(t, []string{"--db=" + s0.ownerDSN, "--plugin-db=" + appRuntime, "--plugin-migrate-db=" + plug.ownerDSN, "--migrate-only"}, ""); code != 0 {
		t.Fatalf("plugin database initialisation exited %d: %s", code, tailLines(out, 8))
	}
	pluginDest, sched := uuid.New(), uuid.New()
	probe := filepath.Join(t.TempDir(), "probe")
	probeExists := func() bool { _, err := os.Stat(probe); return err == nil }
	ledgerDir := t.TempDir()
	ctl := newCoverageTestController(t, coverageRegistryJSON(s0, map[string]*coverageBootDB{"s1": s1}, pluginDest, sched),
		[]*coverageBootDB{s0, s1}, ledgerDir, func(n int, req sc.EnrollRequest, code int) string {
			// Causal: checked inside the handler, when the request has arrived and again
			// when its answer is about to be written.
			if req.Kind == sc.KindPlugin && probeExists() {
				return fmt.Sprintf("request %d (%s): the plugin had started before its enrollment was answered", n, req.Kind)
			}
			w, err := s0.countErr("SELECT count(*) FROM admin.workers")
			if err != nil {
				return fmt.Sprintf("request %d (%s): %v", n, req.Kind, err)
			}
			if w != 0 {
				return fmt.Sprintf("request %d (%s): the worker had registered", n, req.Kind)
			}
			return ""
		})
	shards := writeShardsFile(t, []string{"s0", "s1"}, []string{s0.appDSN, s1.appDSN})
	args := []string{"--db=" + s0.appDSN, "--plugin-db=" + appRuntime, "--api-addr=127.0.0.1:0", "--shards-file=" + shards,
		"--coverage-controller-url=" + ctl.srv.URL, "--coverage-plugin-alias=plug"}

	t.Run("an unresolved plugin alias refuses and stays closed", func(t *testing.T) {
		bad := append(append([]string(nil), args[:len(args)-1]...), "--coverage-plugin-alias=no-such-plugin")
		b := startLiveBoot(t, bad, envPluginDBProbe+"="+probe)
		if code := b.waitExit(t); code != 1 || !strings.Contains(b.output(), "HTTP 422") || !strings.Contains(b.output(), "no-such-plugin") {
			t.Fatalf("exit %d:\n%s", code, tailLines(b.output(), 8))
		}
		requireClosed(t, b, s0, probe)
		if reqs := ctl.requests(); len(reqs) != 2 || reqs[1].Kind != sc.KindPlugin {
			t.Fatalf("want a shards then a plugin request, got %+v", reqs)
		}
		if s0.count(t, "SELECT count(*) FROM admin.schedule_coverage_marks WHERE is_split") != 0 {
			t.Fatal("a split mark was written for an unresolved plugin alias")
		}
	})

	before := len(ctl.requests())
	b := startLiveBoot(t, args, envPluginDBProbe+"="+probe)
	b.waitFor(t, "plugin Init", probeExists)
	b.waitFor(t, "the admitted worker to listen", b.listening)
	ctl.noViolations(t)
	reqs := ctl.requests()[before:]
	if len(reqs) != 2 || reqs[0].Kind != sc.KindShards || reqs[1].Kind != sc.KindPlugin || reqs[0].EnrollmentID != reqs[1].EnrollmentID {
		t.Fatalf("want shards then plugin under one enrollment id, got %+v", reqs)
	}
	for name, d := range map[string]*coverageBootDB{"s0": s0, "s1": s1} {
		if n := d.count(t, "SELECT count(*) FROM admin.schedule_coverage_marks WHERE is_split AND is_sharded AND scheduler_destination_id = $1", sched); n != 1 {
			t.Errorf("%s: %d split marks carry the scheduler destination, want 1", name, n)
		}
	}
	// One enrollment id, two kinds: the controller's ledger must still reopen.
	ledger, err := sc.OpenFileLedger(ledgerDir)
	if err != nil {
		t.Fatalf("the ledger of a sharded and split boot does not reopen: %v", err)
	}
	ledger.Close()
}

func TestCoverageConfigRefusals(t *testing.T) {
	const url, tok = "http://127.0.0.1:8480", "t"
	pdsn := "postgres://u@h/plugins"
	for _, tc := range []struct {
		name                                                      string
		driver, shards, plugin, url, token, engine, pluginAl, adm string
		want                                                      string
	}{
		{"off by default", "postgres", "", "", "", "", "", "", "", ""},
		{"off with a plugin database", "postgres", "", pdsn, "", "", "", "", "", ""},
		{"off with shards", "postgres", "s.json", "", "", "", "", "", "", ""},
		{"an alias without a url", "postgres", "", "", "", "", "e", "", "", "--coverage-engine-alias requires --coverage-controller-url"},
		{"a plugin alias without a url", "postgres", "", "", "", "", "", "p", "", "--coverage-plugin-alias requires --coverage-controller-url"},
		{"mysql", "mysql", "", "", url, tok, "", "", "", "not supported with --driver=mysql"},
		{"no token", "postgres", "", "", url, "", "", "", "", coverageTokenHint},
		{"plaintext off loopback", "postgres", "", "", "http://example.com", tok, "", "", "", "plaintext"},
		{"split without a plugin alias", "postgres", "", pdsn, url, tok, "e", "", "", "requires --coverage-plugin-alias"},
		{"unsharded split without an engine alias", "postgres", "", pdsn, url, tok, "", "p", "", "requires --coverage-engine-alias"},
		{"a plugin alias without a plugin database", "postgres", "", "", url, tok, "", "p", "", "requires --plugin-db"},
		{"an engine alias on a sharded worker", "postgres", "s.json", pdsn, url, tok, "e", "p", "", "unsharded"},
		{"an engine alias without a plugin database or a token", "postgres", "", "", url, tok, "e", "", "", "set both or neither"},
		{"an admission token without an alias", "postgres", "", "", url, tok, "", "", "adm", "set both or neither"},
		{"a co-located worker with an alias and a token", "postgres", "", "", url, tok, "e", "", "adm", ""},
		{"a co-located worker on mssql", "mssql", "", "", url, tok, "e", "", "adm", ""},
		{"an admission token equal to the enrollment token", "postgres", "", "", url, tok, "e", "", tok, "must differ"},
		{"an admission token on a sharded worker", "postgres", "s.json", "", url, tok, "", "", "adm", "co-located worker"},
		{"an admission token on a split worker", "postgres", "", pdsn, url, tok, "e", "p", "adm", "co-located worker"},
		{"an admission token without a url is ignored", "postgres", "", "", "", "", "", "", "adm", ""},
		{"sharded, no split", "postgres", "s.json", "", url, tok, "", "", "", ""},
		{"sharded and split", "postgres", "s.json", pdsn, url, tok, "", "p", "", ""},
		{"unsharded split", "postgres", "", pdsn, url, tok, "e", "p", "", ""},
		{"co-located checks only", "mssql", "", "", url, tok, "", "", "", ""},
		{"https anywhere", "postgres", "", "", "https://ctl.example.com", tok, "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateCoverageConfig(tc.driver, tc.shards, tc.plugin, tc.url, tc.token, tc.adm, tc.engine, tc.pluginAl, time.Minute)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("unexpected refusal: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("want a refusal containing %q, got %v", tc.want, err)
			}
			if err != nil && (strings.Contains(err.Error(), tok+"\"") || strings.Contains(err.Error(), "127.0.0.1")) {
				t.Fatalf("the refusal echoes the url or token: %v", err)
			}
		})
	}
	if err := validateCoverageConfig("postgres", "", "", "http://127.0.0.1:1", "t", "", "", "", 0); err == nil {
		t.Fatal("a zero --coverage-enrollment-timeout was accepted")
	}
}

// coverageTokenHint is the text the missing-token refusal carries.
const coverageTokenHint = "requires CLEAT_COVERAGE_ENROLLMENT_TOKEN"
