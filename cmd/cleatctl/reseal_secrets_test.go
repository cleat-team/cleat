package main

// cleatctl reseal-secrets (cleat#1991), driven the way an operator drives it, on
// all three dialects: env in, report and exit status out.
//
// The engine's a_secret_rotation_test.go covers ResealSecrets itself. This covers
// what the command does WITH it -- the dry run that reports and writes nothing,
// the exit status a loop can trust, and the refusals -- which the engine tests
// cannot see because they never go through flag parsing, the environment or exit.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/internal/tenantctx"
	"github.com/google/uuid"
)

func ringKeyB64(fill byte) string {
	k := make([]byte, 32)
	for i := range k {
		k[i] = fill
	}
	return base64.StdEncoding.EncodeToString(k)
}

func ringKeyRaw(fill byte) []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = fill
	}
	return k
}

// setRingEnv sets all four ring variables, blanking the ones not given, so a
// value left by an earlier test cannot leak into this one.
func setRingEnv(t *testing.T, cur, curVer, prev, prevVer string) {
	t.Helper()
	t.Setenv("CLEAT_SECRET_MASTER_KEY", cur)
	t.Setenv("CLEAT_SECRET_MASTER_KEY_VERSION", curVer)
	t.Setenv("CLEAT_SECRET_MASTER_KEY_PREVIOUS", prev)
	t.Setenv("CLEAT_SECRET_MASTER_KEY_PREVIOUS_VERSION", prevVer)
}

// runCapturingExit runs fn with stdout, stderr and osExit intercepted, and
// returns what was printed and the exit status (0 when fn returned normally).
// withExitPanicOutput does the same interception and discards the status, which
// is the one thing these tests are about.
func runCapturingExit(t *testing.T, fn func()) (stdout, stderr string, code int) {
	t.Helper()
	rOut, wOut, _ := os.Pipe()
	rErr, wErr, _ := os.Pipe()
	oldOut, oldErr, origExit := os.Stdout, os.Stderr, osExit
	os.Stdout, os.Stderr = wOut, wErr
	type exitSignal struct{ code int }
	osExit = func(c int) { panic(exitSignal{c}) }

	outCh, errCh := make(chan string), make(chan string)
	go func() { var b bytes.Buffer; io.Copy(&b, rOut); outCh <- b.String() }()
	go func() { var b bytes.Buffer; io.Copy(&b, rErr); errCh <- b.String() }()

	func() {
		defer func() {
			if r := recover(); r != nil {
				if es, ok := r.(exitSignal); ok {
					code = es.code
					return
				}
				panic(r)
			}
		}()
		fn()
	}()

	osExit, os.Stdout, os.Stderr = origExit, oldOut, oldErr
	wOut.Close()
	wErr.Close()
	return <-outCh, <-errCh, code
}

type resealFixture struct {
	dialect testutil.Dialect
	db      *sql.DB
	tenants []uuid.UUID
}

func newResealFixture(t *testing.T, dialect testutil.Dialect) *resealFixture {
	t.Helper()
	db := testutil.TestDB(t, dialect)
	t.Cleanup(func() { db.Close() })
	testutil.SetupFullSchema(t, db, dialect)
	f := &resealFixture{dialect: dialect, db: db, tenants: []uuid.UUID{uuid.MustParse(engine.DefaultTenantUUID)}}

	// cleat#3945: BEFORE anything is written. A live admin.workers row this test did not
	// create makes PutSecret refuse, which is correct and unreadable ("h (pid 1) has no
	// master key configured" names no test). Say what it is instead.
	if err := f.isolationError(context.Background()); err != nil {
		resealIsolationFatal(t, err)
	}

	if dialect != testutil.DialectMySQL { // MySQL is single-tenant by constraint
		suspended := uuid.New()
		ins := map[testutil.Dialect]string{
			testutil.DialectPostgres: `INSERT INTO admin.tenants (tenant_id, name, suspended) VALUES ($1, $2, true)`,
			testutil.DialectMSSQL:    `INSERT INTO admin.tenants (tenant_id, name, suspended) VALUES (@p1, @p2, 1)`,
		}[dialect]
		if _, err := db.Exec(ins, suspended.String(), "cleat-1991-ctl-"+suspended.String()[:8]); err != nil {
			t.Fatalf("seed a suspended tenant: %v", err)
		}
		f.tenants = append(f.tenants, suspended)
		del := map[testutil.Dialect]string{
			testutil.DialectPostgres: `DELETE FROM admin.tenants WHERE tenant_id = $1`,
			testutil.DialectMSSQL:    `DELETE FROM admin.tenants WHERE tenant_id = @p1`,
		}[dialect]
		t.Cleanup(func() { db.Exec(del, suspended.String()) }) //nolint:errcheck // best-effort cleanup
	}
	// cleat#2126: the retired-secret test leaves one row behind on SQL Server. Reseal is
	// global, so it would sit in every report and force a non-zero exit. Remove
	// THAT ONE, by name, so a NEW leak still shows up as a failure here instead of being
	// hidden. Delete this line when #2126 is fixed.
	f.deleteRow(t, uuid.MustParse(engine.DefaultTenantUUID), "cleat-1989-retirement-check")
	return f
}

// deleteRow removes one secret row. On SQL Server the row is invisible unless
// SESSION_CONTEXT('tenant_id') carries its tenant, and the setting and the
// DELETE must share one connection or the DELETE affects zero rows and reports
// success.
func (f *resealFixture) deleteRow(t *testing.T, tenant uuid.UUID, name string) {
	t.Helper()
	ctx := context.Background()
	conn, err := f.db.Conn(ctx)
	if err != nil {
		t.Errorf("cleanup: acquire a connection: %v", err)
		return
	}
	defer conn.Close()
	if f.dialect == testutil.DialectMSSQL {
		if _, err := conn.ExecContext(ctx, `EXEC sp_set_session_context @key = N'tenant_id', @value = @p1`, tenant.String()); err != nil {
			t.Errorf("cleanup: scope the connection: %v", err)
			return
		}
	}
	q := map[testutil.Dialect]string{
		testutil.DialectPostgres: `DELETE FROM tenant_secrets WHERE tenant_id = $1 AND name = $2`,
		testutil.DialectMySQL:    `DELETE FROM tenant_secrets WHERE tenant_id = ? AND name = ?`,
		testutil.DialectMSSQL:    `DELETE FROM tenant_secrets WHERE tenant_id = @p1 AND name = @p2`,
	}[f.dialect]
	if _, err := conn.ExecContext(ctx, q, tenant.String(), name); err != nil {
		t.Errorf("cleanup: delete %q: %v", name, err)
	}
}

func (f *resealFixture) claim(t *testing.T, tenant uuid.UUID, name string) {
	t.Helper()
	f.deleteRow(t, tenant, name)
	t.Cleanup(func() { f.deleteRow(t, tenant, name) })
}

func (f *resealFixture) storeFor(cur engine.VersionedKey, prev ...engine.VersionedKey) *engine.SecretStore {
	ring, err := engine.NewKeyRing(cur, prev...)
	if err != nil {
		panic(err)
	}
	return engine.NewSecretStoreWithRing(f.db, string(f.dialect), ring)
}

func (f *resealFixture) put(t *testing.T, s *engine.SecretStore, tenant uuid.UUID, name, value string) {
	t.Helper()
	if err := s.PutSecret(tenantctx.With(context.Background(), tenant), tenant.String(), name, value); err != nil {
		t.Fatalf("PutSecret %q: %v", name, err)
	}
}

func (f *resealFixture) get(s *engine.SecretStore, tenant uuid.UUID, name string) (string, error) {
	return s.GetSecret(tenantctx.With(context.Background(), tenant), tenant.String(), name)
}

func (f *resealFixture) run(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	return runCapturingExit(t, func() {
		runResealSecrets(context.Background(), f.db, dialect{name: string(f.dialect)}, args)
	})
}

// resealWorkersTable mirrors WorkerRegistry.table(), which is unexported.
func resealWorkersTable(d testutil.Dialect) string {
	if d == testutil.DialectMySQL {
		return "workers"
	}
	return "admin.workers"
}

// resealHeartbeat is the ONE formatting of a heartbeat, used by the message and by
// its test, so the two cannot disagree. UTC, because drivers return the column in
// different locations (SQL Server's datetimeoffset).
func resealHeartbeat(ts time.Time) string { return ts.UTC().Format(time.RFC3339) }

// leakedWorkerMessage names every live worker row. It is pure so it can be tested
// without a database. window is the live window the rows were selected with; the
// caller passes engine.SecretKeyLiveWindow so the text cannot drift from the refusal.
func leakedWorkerMessage(table string, live []engine.WorkerRegistration, window time.Duration) string {
	var b strings.Builder
	fmt.Fprintf(&b, "reseal test isolation (cleat#3945): %d live worker row(s) in %s that this test did not create:\n", len(live), table)
	for _, w := range live {
		fmt.Fprintf(&b, "  - worker_id=%s hostname=%q pid=%d last_heartbeat_at=%s\n",
			w.WorkerID, w.Hostname, w.PID, resealHeartbeat(w.LastHeartbeatAt))
	}
	fmt.Fprintf(&b, "The reseal tests register no worker, so another test in this job registered this row and did not\n"+
		"remove it, or is still running against this database. A row stays live for\n"+
		"engine.SecretKeyLiveWindow (%v) after its last heartbeat. This check stops on ANY live row and\n"+
		"does not read which key versions the row can open: PutSecret refuses only when a live worker\n"+
		"cannot open the version being written, so without this check the symptom would be a PutSecret\n"+
		"refusal if this worker lacks that version, and none if it holds it. Find the registering test by\n"+
		"the worker_id and hostname above.", window)
	return b.String()
}

// isolationError reads the live workers with the SAME window the refusal uses. nil
// means there is no live row. A failed read is an error, never "clean".
func (f *resealFixture) isolationError(ctx context.Context) error {
	table := resealWorkersTable(f.dialect)
	reg := &engine.WorkerRegistry{DB: f.db, Dialect: engine.Dialect(string(f.dialect))}
	live, err := reg.ListLive(ctx, engine.SecretKeyLiveWindow)
	if err != nil {
		return fmt.Errorf("reseal test isolation (cleat#3945): could not read live workers from %s, and that is not treated as clean: %w", table, err)
	}
	if len(live) == 0 {
		return nil
	}
	return errors.New(leakedWorkerMessage(table, live, engine.SecretKeyLiveWindow))
}

// resealIsolationFatal is how newResealFixture stops a test on a leaked live worker.
// It is a variable so TestResealSecretsFixtureRefusesALeakedLiveWorker can watch the
// call in process: TestDB takes *testing.T, so a recorder cannot stand in for t, and
// a re-executed child is refused by TestDB's own foreign-session gate because the
// parent is attached to the same database. Safe only because no test in this package
// is parallel (git grep -n 't.Parallel' cmd/cleatctl/ finds none).
var resealIsolationFatal = func(t *testing.T, err error) { t.Helper(); t.Fatal(err) }

// recordIsolationFailures runs fn with resealIsolationFatal recording instead of
// failing, and returns what it recorded. The defer restores the hook even if fn
// skips or fails (runtime.Goexit runs defers).
func recordIsolationFailures(fn func()) (got []error) {
	orig := resealIsolationFatal
	resealIsolationFatal = func(_ *testing.T, err error) { got = append(got, err) }
	defer func() { resealIsolationFatal = orig }()
	fn()
	return got
}

func forEachResealDialect(t *testing.T, fn func(t *testing.T, f *resealFixture)) {
	for _, d := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		t.Run(string(d), func(t *testing.T) { fn(t, newResealFixture(t, d)) })
	}
}

var (
	ctlV1 = engine.VersionedKey{Version: 1, Key: ringKeyRaw(0x41)}
	ctlV2 = engine.VersionedKey{Version: 2, Key: ringKeyRaw(0x42)}
	ctlV3 = engine.VersionedKey{Version: 3, Key: ringKeyRaw(0x43)}
)

// The operator's happy path: a dry run that finds work reports it, writes nothing
// and exits non-zero; the real run converts everything and exits zero; a second
// run has nothing to do and exits zero.
func TestResealSecretsCommandConvergesAndIsIdempotent(t *testing.T) {
	forEachResealDialect(t, func(t *testing.T, f *resealFixture) {
		before := f.storeFor(ctlV1)
		var names []string
		for i, tn := range f.tenants {
			name := fmt.Sprintf("cleat-1991-ctl-%c", 'a'+i)
			f.claim(t, tn, name)
			f.put(t, before, tn, name, "value-"+name)
			names = append(names, name)
		}
		setRingEnv(t, ringKeyB64(0x42), "2", ringKeyB64(0x41), "1")
		newOnly := f.storeFor(ctlV2)

		// Dry run: reports the work, exits non-zero, writes nothing.
		out, errOut, code := f.run(t, "--dry-run")
		if code != 1 {
			t.Fatalf("a dry run that found work exited %d, want 1\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
		}
		if !strings.Contains(out, "would reseal:") || strings.Contains(out, "would reseal:         0") {
			t.Errorf("a dry run must say what it WOULD do; got:\n%s", out)
		}
		for i, tn := range f.tenants {
			if _, err := f.get(newOnly, tn, names[i]); err == nil {
				t.Fatalf("a DRY RUN made %q readable under the new key alone: it wrote", names[i])
			}
		}

		// The real run.
		out, errOut, code = f.run(t)
		if code != 0 {
			t.Fatalf("reseal-secrets exited %d, want 0\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
		}
		for _, want := range []string{"key ring:", "current key_version 2", "resealed:", "unreadable:            0"} {
			if !strings.Contains(out, want) {
				t.Errorf("the report should contain %q; got:\n%s", want, out)
			}
		}
		for i, tn := range f.tenants {
			if got, err := f.get(newOnly, tn, names[i]); err != nil || got != "value-"+names[i] {
				t.Errorf("%q under the NEW key alone: %q, %v", names[i], got, err)
			}
		}

		// Idempotent: nothing left to do, and it says so.
		out, errOut, code = f.run(t)
		if code != 0 || !strings.Contains(out, "resealed:              0") {
			t.Fatalf("a second run: exit %d, want 0 with nothing resealed\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
		}
	})
}

// A row the ring cannot open is REPORTED by tenant, name and version, left
// exactly as it was, and forces a non-zero exit -- so a loop does not declare the
// rotation finished while a secret is still under a key that is about to go.
func TestResealSecretsCommandReportsAnUnreadableRowAndExitsNonZero(t *testing.T) {
	forEachResealDialect(t, func(t *testing.T, f *resealFixture) {
		tn := f.tenants[0]
		const name = "cleat-1991-ctl-unreadable"
		f.claim(t, tn, name)
		f.put(t, f.storeFor(ctlV3), tn, name, "sealed-under-a-key-this-ring-lacks")

		setRingEnv(t, ringKeyB64(0x42), "2", ringKeyB64(0x41), "1")
		out, errOut, code := f.run(t)
		if code != 1 {
			t.Fatalf("exit = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
		}
		line := ""
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, "UNREADABLE") && strings.Contains(l, name) {
				line = l
			}
		}
		if line == "" || !strings.Contains(line, "key_version=3") || !strings.Contains(line, "tenant="+tn.String()) {
			t.Fatalf("the row must be reported with its tenant, name and key_version; got:\n%s", out)
		}
		if got, err := f.get(f.storeFor(ctlV3), tn, name); err != nil || got != "sealed-under-a-key-this-ring-lacks" {
			t.Errorf("the unreadable row was TOUCHED: %q, %v", got, err)
		}
	})
}

// The refusals need no database, so they run once.
func TestResealSecretsCommandRefusals(t *testing.T) {
	for _, tc := range []struct {
		name     string
		env      [4]string
		args     []string
		wantCode int
		wantErr  string
	}{
		{"no key configured", [4]string{"", "", "", ""}, nil, 1, "CLEAT_SECRET_MASTER_KEY is not set"},
		{"a previous key with no version", [4]string{ringKeyB64(0x42), "2", ringKeyB64(0x41), ""}, nil, 1, "CLEAT_SECRET_MASTER_KEY_PREVIOUS_VERSION is not"},
		{"the same key under two versions", [4]string{ringKeyB64(0x42), "2", ringKeyB64(0x42), "1"}, nil, 1, "carry the same key"},
		{"a stray argument", [4]string{ringKeyB64(0x42), "2", ringKeyB64(0x41), "1"}, []string{"extra"}, 2, "takes no arguments"},
		{"an unknown flag", [4]string{ringKeyB64(0x42), "2", ringKeyB64(0x41), "1"}, []string{"--nonsense"}, 2, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setRingEnv(t, tc.env[0], tc.env[1], tc.env[2], tc.env[3])
			_, errOut, code := runCapturingExit(t, func() {
				// A nil *sql.DB is enough: every case here stops before the first query,
				// and a case that did not would panic, which is a louder failure than a skip.
				runResealSecrets(context.Background(), nil, dialect{name: "postgres"}, tc.args)
			})
			if code != tc.wantCode {
				t.Fatalf("exit = %d, want %d\nstderr:\n%s", code, tc.wantCode, errOut)
			}
			if tc.wantErr != "" && !strings.Contains(errOut, tc.wantErr) {
				t.Errorf("stderr should contain %q; got:\n%s", tc.wantErr, errOut)
			}
		})
	}
}

// cleat#3945, T1: the message names the row. No database, so it never skips.
func TestResealIsolationMessageNamesTheLeakedWorker(t *testing.T) {
	// Deliberately not UTC: the literal below proves the conversion.
	ts := time.Date(2026, 12, 9, 9, 3, 11, 0, time.FixedZone("x", -5*3600))
	// A window that is not the production constant, so the assertion can disagree with
	// a message that hardcodes "5m0s".
	const window = 7 * time.Minute
	one := []engine.WorkerRegistration{{WorkerID: "real-worker-ab12", Hostname: "h", PID: 1, LastHeartbeatAt: ts}}
	msg := leakedWorkerMessage("admin.workers", one, window)
	for _, want := range []string{
		"worker_id=real-worker-ab12",
		`hostname="h"`,
		"pid=1",
		"last_heartbeat_at=2026-12-09T14:03:11Z",
		"last_heartbeat_at=" + resealHeartbeat(ts),
		"admin.workers",
		"another test in this job",
		"cleat#3945",
		"(" + window.String() + ")",
		"does not read which key versions",
		"1 live worker row(s)",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message should contain %q; got:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "PutSecret refuses to write") {
		t.Errorf("the message must not claim an unconditional PutSecret refusal; got:\n%s", msg)
	}

	two := append(one, engine.WorkerRegistration{WorkerID: "real-worker-cd34", Hostname: "", PID: 2, LastHeartbeatAt: ts})
	msg = leakedWorkerMessage("workers", two, window)
	for _, want := range []string{"real-worker-ab12", "real-worker-cd34", `hostname=""`, "2 live worker row(s)", "in workers "} {
		if !strings.Contains(msg, want) {
			t.Errorf("two-row message should contain %q; got:\n%s", want, msg)
		}
	}

	if got := resealWorkersTable(testutil.DialectMySQL); got != "workers" {
		t.Errorf("mysql table = %q, want workers", got)
	}
	for _, d := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMSSQL} {
		if got := resealWorkersTable(d); got != "admin.workers" {
			t.Errorf("%s table = %q, want admin.workers", d, got)
		}
	}
}

// cleat#3945, T3: a registry that cannot be read is never an all-clear. A closed
// *sql.DB fails QueryContext whatever the dialect, so no server is needed.
func TestResealIsolationProbeFailsWhenItCannotRead(t *testing.T) {
	db, err := sql.Open("postgres", "postgres://cleat-3945@127.0.0.1:1/none?sslmode=disable")
	if err != nil {
		t.Fatalf("sql.Open: %v", err) // does not connect, so only a missing driver fails here
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	for _, d := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		f := &resealFixture{dialect: d, db: db}
		err := f.isolationError(context.Background())
		if err == nil {
			t.Fatalf("%s: an unreadable registry was reported as clean", d)
		}
		for _, want := range []string{"could not read live workers", "not treated as clean", "cleat#3945", resealWorkersTable(d)} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error should contain %q; got: %v", d, want, err)
			}
		}
	}
}

// cleat#3945, T2: a leaked live row fails the fixture by name, and the production
// refusal is untouched.
func TestResealSecretsFixtureRefusesALeakedLiveWorker(t *testing.T) {
	for _, d := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		t.Run(string(d), func(t *testing.T) {
			ctx := context.Background()

			// 1. Clean case: the probe passes and the fixture is built.
			var f *resealFixture
			errs := recordIsolationFailures(func() { f = newResealFixture(t, d) })
			if len(errs) != 0 {
				t.Fatalf("precondition: the isolation probe failed before this test registered anything:\n%v", errs[0])
			}
			t.Logf("clean case (%s): newResealFixture's probe reported nothing", d)

			// 2. Plant the leak. nil SecretKeyVersions is stored as "", not NULL, so the
			// row reads Known with no versions: the shape #3945 reports.
			reg := &engine.WorkerRegistry{DB: f.db, Dialect: engine.Dialect(string(d))}
			id := "cleat-3945-leak-" + uuid.NewString()[:8]
			const host = "cleat-3945-T2"
			if err := reg.Register(ctx, engine.WorkerRegistration{WorkerID: id, Hostname: host, PID: 1}); err != nil {
				t.Fatalf("plant the leaked row: %v", err)
			}
			// #3944's shape: a defer, which runs before t.Cleanup closes the pool, and
			// its error is reported rather than discarded.
			defer func() {
				if err := reg.Deregister(context.Background(), id); err != nil {
					t.Errorf("cleanup: deregister %s: %v", id, err)
				}
			}()

			// 3. The probe names the row.
			err := f.isolationError(ctx)
			if err == nil {
				t.Fatalf("a live leaked worker %s was not reported", id)
			}
			for _, want := range []string{"worker_id=" + id, `hostname="` + host + `"`, "pid=1", resealWorkersTable(d), "another test in this job", "cleat#3945"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("probe error should contain %q; got:\n%v", want, err)
				}
			}
			t.Logf("synthetic leak (%s):\n%v", d, err)

			// 4. The real fixture's call site fires.
			errs = recordIsolationFailures(func() { newResealFixture(t, d) })
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), "worker_id="+id) {
				t.Fatalf("newResealFixture did not report a live leaked worker (got %d reports): %v", len(errs), errs)
			}

			// 5. The production behaviour is unchanged: PutSecret still refuses.
			const name = "cleat-3945-refused"
			tn := f.tenants[0]
			f.claim(t, tn, name)
			perr := f.storeFor(ctlV1).PutSecret(tenantctx.With(ctx, tn), tn.String(), name, "v")
			if perr == nil {
				t.Fatalf("PutSecret succeeded with a live worker that holds no key")
			}
			var gate *engine.SecretKeyGateError
			if !errors.As(perr, &gate) || gate.Version != 1 {
				t.Fatalf("want a *SecretKeyGateError for version 1; got %T: %v", perr, perr)
			}
			var found *engine.WorkerKeys
			var others []string
			for i := range gate.Blocking {
				if gate.Blocking[i].WorkerID == id {
					found = &gate.Blocking[i]
				} else {
					others = append(others, gate.Blocking[i].WorkerID)
				}
			}
			if found == nil {
				t.Fatalf("the refusal does not name worker %s; it names %v", id, others)
			}
			if found.Hostname != host || found.PID != 1 || !found.Known || len(found.Versions) != 0 {
				t.Errorf("blocking entry = %+v, want hostname %q pid 1 Known with no versions", *found, host)
			}
			for _, want := range []string{"refusing to write key version 1", "has no master key configured", host + " (pid 1,"} {
				if !strings.Contains(perr.Error(), want) {
					t.Errorf("refusal should contain %q; got: %v", want, perr)
				}
			}

			// 6. Clean case after removal: the refusal was caused by the live row.
			if err := reg.Deregister(ctx, id); err != nil {
				t.Fatalf("deregister the planted row: %v", err)
			}
			if err := f.isolationError(ctx); err != nil {
				t.Fatalf("after removal the probe still reports: %v", err)
			}
			f.put(t, f.storeFor(ctlV1), tn, name, "v")
			if got, err := f.get(f.storeFor(ctlV1), tn, name); err != nil || got != "v" {
				t.Errorf("after removal: %q, %v", got, err)
			}
		})
	}
}
