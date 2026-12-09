package testutil

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// SuiteTestDB returns a PostgreSQL connection to a database used only by the
// named suite, creating it and applying the shipped migrations on first use.
//
// This is IMPROVEMENT-PLAN 2.60d's isolation half, and the reason it exists is
// that the cleanup helpers issue unqualified `DELETE FROM` across every table.
// That is correct inside a database only one suite uses and catastrophic in a
// shared one: `go test` runs packages in parallel by default, so one suite's
// teardown deletes another's fixtures mid-test. The failures are
// timing-dependent -- a workflow that vanishes between two statements, a
// foreign key to a definition deleted since it was deployed -- so they read as
// flakes rather than as one cause, and the standing workaround is `-p 1`.
//
// The approach is not new here. tests/crash already had to take a database of
// its own for exactly this reason (see ensureCrashDatabase, which records the
// same diagnosis); this generalises it so other suites do not each reinvent it.
// It makes the ~74 existing cleanup call sites correct without editing any of
// them, which is why it was chosen over tenant-scoping every delete: a call
// site that gets a tenant wrong fails silently, whereas a wrong DSN fails at
// once.
//
// suite names the caller, e.g. "testutil". It becomes part of a database name,
// so it is restricted to characters that need no quoting.
//
// The database is per run, not per suite: its name carries the run's start time
// and a random tag (cleat_test_<suite>_r<unix>_<tag>). It used to be the fixed
// name cleat_test_<suite>, and a long-lived server kept an earlier run's rows
// and deployed definitions in it, so a later run failed on state it never
// created (cleat#4462). A package whose TestMain calls
// DropThisRunsSuiteDatabases drops what its process handed out; every other
// run's database is reclaimed by a sweep, which SuiteTestDB runs once per
// process, once the database is older than suiteDatabaseTTL.
func SuiteTestDB(t *testing.T, suite string) *sql.DB {
	t.Helper()
	if !validSuiteName.MatchString(suite) {
		t.Fatalf("suite name %q must match %s -- it becomes part of a database "+
			"name and is not quoted", suite, validSuiteName)
	}

	admin, base := openSuiteAdmin(t)
	defer admin.Close()

	dbName := suiteDatabaseName(suite)
	if len(dbName) > 63 {
		t.Fatalf("suite database name %q is %d bytes; PostgreSQL truncates identifiers at 63, "+
			"which would merge two runs' databases (suite %q)", dbName, len(dbName), suite)
	}

	sweepOnce.Do(func() { sweepStaleSuiteDatabases(t, admin, time.Now()) })

	ensureDatabase(t, admin, dbName, base)
	handedOut.record(dbName, base)

	dsn, err := swapDatabaseName(base, dbName)
	if err != nil {
		t.Fatalf("building a DSN for %s: %v", dbName, err)
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("opening %s: %v", dbName, err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Ping(); err != nil {
		t.Fatalf("connecting to %s: %v", dbName, err)
	}

	// The migrations are idempotent and keep their own schema_migrations
	// table; the database is new for this run, so they apply once per suite
	// per process and are a no-op on later calls in the same process.
	applyPostgresSchemaFile(t, db)
	return db
}

// openSuiteAdmin skips under -short, then opens and pings the server
// PostgresTestDSN names, with SuiteTestDB's rule: unreachable and nothing
// configured is a skip; unreachable and configured is a failure. Both end the
// test (runtime.Goexit), so a caller that gets a handle back has a live one.
// The caller closes it.
func openSuiteAdmin(t *testing.T) (admin *sql.DB, base string) {
	t.Helper()
	if testing.Short() {
		t.Skip("Skipping database test in short mode")
	}
	base = PostgresTestDSN()

	// An unreachable database is only a reason to skip when nobody asked for
	// one. If a DSN was configured explicitly, failing to connect is a failure
	// of the configuration and skipping hides it -- the Multi-DB workflow once
	// set CLEAT_TEST_POSTGRES for a service container whose port it had not
	// published, and every PostgreSQL subtest skipped itself while the job
	// reported green for its entire existence. Same treatment as TestDB, and
	// the reason scripts/check-skips.sh rejected the t.Skipf this replaced.
	configured := os.Getenv("CLEAT_TEST_POSTGRES") != "" || os.Getenv("CLEAT_TEST_DB") != ""
	unavailable := t.Skipf
	reason := "no PostgreSQL at %s (default DSN, none configured): %v"
	if configured {
		unavailable = t.Fatalf
		reason = "configured PostgreSQL at %s is unreachable: %v"
	}

	admin, err := sql.Open("postgres", base)
	if err != nil {
		unavailable(reason, redactDSN(base), err)
		return nil, base
	}
	if err := admin.Ping(); err != nil {
		admin.Close()
		unavailable(reason, redactDSN(base), err)
		return nil, base
	}
	return admin, base
}

// validSuiteName allows at most 28 characters. The longest database name built
// from it is cleat_test_<28>_r<10 digits>_<8 hex> = 60 bytes, under the 63 at
// which PostgreSQL silently truncates an identifier. ScratchDatabase shares it:
// a scratch name is <prefix>_<pid>_<seq>, which also fits with a 28-character
// prefix, a 10-digit pid and a sequence number under 10^20.
var validSuiteName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,27}$`)

// ensureDatabase creates dbName if it is absent.
//
// Deliberately not "drop and recreate": the migrations are the expensive part,
// and a suite that wants a clean slate has the cleanup helpers for that. It is
// also not an error for the database to already exist. Since cleat#4462 the
// name is per run, so "already exists" means an earlier call in this process
// asked for the same suite, or two calls raced to create it.
func ensureDatabase(t *testing.T, admin *sql.DB, dbName, base string) {
	t.Helper()

	var exists bool
	if err := admin.QueryRow(
		`SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, dbName).Scan(&exists); err != nil {
		t.Fatalf("checking for the %s database: %v", dbName, err)
	}
	if exists {
		return
	}

	// CREATE DATABASE cannot be parameterised. dbName is built from a name
	// this function has already constrained to [a-z0-9_], so there is nothing
	// here to inject.
	if _, err := admin.Exec(`CREATE DATABASE ` + dbName); err != nil {
		// A concurrent binary may have won the race; re-check rather than fail.
		if err2 := admin.QueryRow(
			`SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, dbName).Scan(&exists); err2 != nil || !exists {
			t.Fatalf("creating the %s database: %v\n\n"+
				"This needs a role with CREATEDB. The connection is %s. A suite "+
				"database is how 2.60d keeps one package's unqualified DELETE "+
				"out of another package's fixtures; there is deliberately no "+
				"fallback to the shared database, because falling back silently "+
				"is the failure this is meant to remove.",
				dbName, err, redactDSN(base))
		}
	}
}

// swapDatabaseName replaces the database component of a PostgreSQL DSN.
//
// Handles both URL form (postgres://host/dbname) and keyword form
// (host=... dbname=...), because CLEAT_TEST_DB is set both ways across the
// jobs that run these suites.
func swapDatabaseName(dsn, name string) (string, error) {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return "", err
		}
		u.Path = "/" + name
		return u.String(), nil
	}

	// Keyword form: replace an existing dbname=, or append one.
	fields := strings.Fields(dsn)
	replaced := false
	for i, f := range fields {
		if strings.HasPrefix(f, "dbname=") {
			fields[i] = "dbname=" + name
			replaced = true
		}
	}
	if !replaced {
		fields = append(fields, "dbname="+name)
	}
	return strings.Join(fields, " "), nil
}

// suiteDatabaseName is the single place the database name is constructed.
//
// It started out used only by the test that asserts the name, with SuiteTestDB
// building the same string inline -- which the test-only-code guard flagged,
// correctly: two places deriving one name is how they drift apart, and the test
// would have gone on passing against its own copy of the rule.
func suiteDatabaseName(suite string) string { return suiteDatabaseNameFor(suite, thisRun()) }

func suiteDatabaseNameFor(suite string, r suiteRun) string {
	return fmt.Sprintf("cleat_test_%s_r%d_%s", suite, r.started.Unix(), r.tag)
}

// suiteRun identifies one test process. It carries no pid: pids are small and
// repeat inside containers.
type suiteRun struct {
	started time.Time // UTC, truncated to the second
	tag     string    // 8 lowercase hex characters from crypto/rand
}

var thisRun = sync.OnceValue(func() suiteRun {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("testutil: cannot mint a run tag for the suite database name: " + err.Error())
	}
	return suiteRun{started: time.Now().UTC().Truncate(time.Second), tag: hex.EncodeToString(b[:])}
})

// suiteDatabaseTTL is how old a run's database must be before the sweep may
// drop it. It is above the longest CI deadline (a 180m go test timeout inside a
// 340m job). Known residual: a live run that holds no connection at the instant
// of the sweep relies on the TTL alone, and the TTL relies on one clock; a
// client whose clock is more than the TTL behind could have an idle database
// swept. That is accepted.
const suiteDatabaseTTL = 6 * time.Hour

// runDatabaseName matches exactly the names suiteDatabaseNameFor mints. Nothing
// else is ever swept: not the legacy fixed names, other tests' databases,
// scratch databases or the DSN's own database.
var runDatabaseName = regexp.MustCompile(`^cleat_test_[a-z][a-z0-9_]{0,27}_r([0-9]{10})_[0-9a-f]{8}$`)

// staleSuiteDatabases is pure: given names on the server, it returns those this
// helper minted for a run that started more than ttl before now. A timestamp in
// the future (clock skew) is not stale.
func staleSuiteDatabases(names []string, now time.Time, ttl time.Duration) []string {
	var out []string
	for _, n := range names {
		m := runDatabaseName.FindStringSubmatch(n)
		if m == nil {
			continue
		}
		unix, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			continue
		}
		if now.Sub(time.Unix(unix, 0)) > ttl {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

var sweepOnce sync.Once

// sweepStaleSuiteDatabases drops each stale run database on the server. It is
// best effort: it logs and continues on any error and never fails the test.
//
// What protects a database that has a session is the server: a plain DROP
// DATABASE is refused while another session is connected. The sweep therefore
// issues a plain DROP, with no pg_terminate_backend and no WITH (FORCE), and it
// must stay that way -- scratch_database.go's and DropThisRunsSuiteDatabases'
// terminate-then-drop is right for a database a process owns and wrong here.
// The pg_stat_activity check below is only an optimisation: it skips a DROP the
// server would wait on and then refuse, and gives a clearer log line.
func sweepStaleSuiteDatabases(t *testing.T, admin *sql.DB, now time.Time) {
	t.Helper()
	rows, err := admin.Query(`SELECT datname FROM pg_database WHERE datname LIKE 'cleat\_test\_%'`)
	if err != nil {
		t.Logf("suite database sweep: listing databases: %v", err)
		return
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err == nil {
			names = append(names, n)
		}
	}
	rows.Close()

	for _, n := range staleSuiteDatabases(names, now, suiteDatabaseTTL) {
		var sessions int
		if err := admin.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE datname = $1`, n).Scan(&sessions); err == nil && sessions > 0 {
			t.Logf("suite database sweep: kept %s, %d session(s) attached", n, sessions)
			continue
		}
		// n has passed the anchored runDatabaseName regexp, so it needs no
		// quoting, as in ensureDatabase.
		if _, err := admin.Exec(`DROP DATABASE IF EXISTS ` + n); err != nil {
			t.Logf("suite database sweep: kept %s: %v", n, err)
			continue
		}
		t.Logf("suite database sweep: dropped %s", n)
	}
}

// handedOutSet remembers which suite databases this process asked for.
type handedOutSet struct {
	mu    sync.Mutex
	names map[string]bool
	base  string
}

var handedOut handedOutSet

func (h *handedOutSet) record(name, base string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.names == nil {
		h.names = map[string]bool{}
	}
	h.names[name] = true
	h.base = base
}

// suiteDatabaseAdmin is the one method the drop loop needs from *sql.DB, so a
// test can make a DROP fail without a server.
type suiteDatabaseAdmin interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// DropThisRunsSuiteDatabases drops every suite database SuiteTestDB handed out
// in this process: from a TestMain after m.Run, or a t.Cleanup. It does nothing
// and does not connect if none was handed out. It terminates each database's
// other sessions first (the databases are this process's own), then drops. It
// returns every error, joined; a name whose DROP failed stays handed out, so a
// second call retries it. Callers report the error and do not change the exit
// code for it.
func DropThisRunsSuiteDatabases() error {
	handedOut.mu.Lock()
	var names []string
	for n := range handedOut.names {
		names = append(names, n)
	}
	base := handedOut.base
	handedOut.mu.Unlock()
	if len(names) == 0 {
		return nil
	}
	sort.Strings(names)

	admin, err := sql.Open("postgres", base)
	if err != nil {
		return fmt.Errorf("opening %s to drop suite databases: %w", redactDSN(base), err)
	}
	defer admin.Close()

	return handedOut.dropEach(admin, names)
}

// dropEach terminates each name's other sessions and drops it, removing it
// from h only when the DROP succeeded. A name whose DROP failed stays in h, so
// a later call retries it. It returns every error, joined; nil if none.
func (h *handedOutSet) dropEach(admin suiteDatabaseAdmin, names []string) error {
	var errs []error
	for _, n := range names {
		if !runDatabaseName.MatchString(n) {
			continue // cannot happen; never interpolate a name we did not mint
		}
		// Not fatal to the DROP: a session that survives makes the DROP fail, and that is reported below.
		if _, err := admin.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, n); err != nil {
			errs = append(errs, fmt.Errorf("terminating sessions of %s: %w", n, err))
		}
		if _, err := admin.Exec(`DROP DATABASE IF EXISTS ` + n); err != nil {
			errs = append(errs, fmt.Errorf("dropping %s: %w", n, err))
			continue // keep n in h: it still exists
		}
		h.mu.Lock()
		delete(h.names, n)
		h.mu.Unlock()
	}
	return errors.Join(errs...)
}
