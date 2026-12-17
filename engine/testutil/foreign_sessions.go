package testutil

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// EngineSuiteLockApplicationName is reserved for the engine TestMain
// connection that only holds or waits for suite serialization.
const EngineSuiteLockApplicationName = "cleat-engine-suite-lock"

// Foreign sessions: who ELSE is connected to this test database.
//
// cleat#982 is four engine-suite failures, all of the shape "an operation that
// needed a workflow row found none", none reproducible in isolation. Five
// mechanisms were proposed and eliminated; two eliminations were later
// withdrawn. The one candidate that has been measured as SUFFICIENT to produce
// the whole family is another process sharing the database -- every
// registeredBackends test calls Setup, which calls a cleanup helper, which is
// an unqualified DELETE FROM across every table. Two processes on one database
// delete each other's fixtures mid-test, and the result reads as an unrelated
// flake in whichever test was unlucky.
//
// So the question that separates "sufficient" from "actually what happened" is
// simply: WAS ANYTHING ELSE CONNECTED? Nobody could answer it, because by the
// time a failure is read the connections are gone. Two sessions on the issue
// independently named capturing it as the next step.
//
// This answers it at the only moment it is both cheap and decisive: when a test
// has already failed. See ReportForeignSessionsOnFailure.
//
// WHY NOT pgrep, which is what the issue proposed. pgrep sees processes on this
// machine, not connections to this database, and the difference already cost
// this investigation a candidate: a concurrent `go test` was observed, assumed
// relevant, and then eliminated because it was pointed at different ports. A
// process list cannot make that distinction and this can -- it asks the server
// who is attached to the database in front of it.

// atStart remembers who was attached the FIRST time this process asked, once
// per dialect, and is reported alongside the at-failure sample.
//
// Two samples rather than one because the probe is a SAMPLER and the damage is
// not: the destructive DELETE runs in another process's setup and teardown, so
// that process can attach, wipe this one's fixtures, and disconnect before the
// failure it caused is ever observed. A single sample taken at failure time
// reports "nobody" for that, which is a false all-clear.
//
// Two samples do not close the gap -- a process that arrives and leaves between
// them is still invisible -- at a cost of one query per dialect per process.
//
// THE PARAGRAPH ABOVE USED TO CLAIM they "cover the common shape, a peer's
// suite running throughout." That was wrong, and it was wrong in the direction
// that makes the probe useless. A peer reproduced cleat#982's signature with a
// known cause -- two short `go test -run` invocations against one database --
// and THIS PROBE FIRED ELEVEN TIMES AND REPORTED "none", at both sample points.
//
// It could not have said anything else. The two sample instants are exactly the
// ones a short-lived interloper falls between: at the first it has not started,
// because a human starts it later reacting to something; by the second it has
// exited. So the sampler is most confident precisely for the SHORTEST-lived
// offenders -- and short-lived is the likely kind, because nobody starts a
// second full suite by accident, but a fifteen-second sanity check does not feel
// like "running the suite."
//
// Hence the gate below. The fix is asymmetry: the incumbent cannot see a process
// that has not started, but a NEWCOMER can always see the incumbent, because a
// suite holds its connections for its whole run. The sampling call already runs
// at the newcomer's first TestDB, so the observation was being taken at the
// right moment and merely not acted on. The two-sample report stays as the
// fallback for the one case the gate cannot cover -- an interloper that attaches
// AFTER this process starts.
var (
	atStartOnce    sync.Map // Dialect -> *sync.Once
	atStartCount   sync.Map // Dialect -> string
	atStartForeign sync.Map // Dialect -> []string
)

// reservedProbeConn holds one connection per dialect, opened once as early as
// this process can manage -- at SampleForeignSessionsAtStart, which already
// runs at this process's first TestDB call -- and kept open for the rest of
// the process's life instead of being closed after each ask.
//
// WHY THIS EXISTS. ForeignSessions used to open a fresh connection on every
// call via openProbeConnection and close it again afterward, including the
// call made AT THE MOMENT OF FAILURE. That is exactly the moment a suite's
// own connections are most likely to have used up the server's connection
// budget, so the probe's attempt to open its OWN new connection to ask "who
// else is attached" failed the same way everything else was failing --
// ForeignSessions correctly reported ok=false ("could not open a connection
// to ask"), which is the honest answer and the least useful one, because
// "could not tell" is exactly what connection exhaustion looks like whether
// or not it is the actual cause of the test failure being investigated.
//
// Reserving a connection before the suite has had any chance to exhaust
// anything removes that blind spot without needing to reserve a slot on the
// SERVER side (no superuser_reserved_connections-style configuration): this
// process simply claims one of its own connections for the probe's exclusive
// use before spending the rest on tests.
var reservedProbeConn sync.Map // Dialect -> *sql.DB

// reserveProbeConnection opens and caches one connection for dialect, once.
// A failure here is not fatal and is not retried: ForeignSessions falls back
// to opening a fresh connection exactly as it did before this existed, so a
// reservation that could not be made -- most plausibly because the budget was
// ALREADY exhausted before this process's first ask -- costs nothing beyond
// returning to the pre-fix behavior for that one dialect.
func reserveProbeConnection(dialect Dialect) {
	if _, exists := reservedProbeConn.Load(dialect); exists {
		return
	}
	db, err := openProbeConnection(dialect)
	if err != nil {
		return
	}
	// One physical connection, held indefinitely: MaxOpenConns(1) is what
	// guarantees database/sql never opens a second connection under this
	// handle to serve a concurrent call, which would defeat the reservation
	// by spending it on ordinary pool growth instead. The Max*Lifetime/IdleTime
	// zeros mean "never recycle for age or idleness" -- the whole point is
	// for this connection to outlive whatever exhausted the rest of the pool.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	db.SetConnMaxIdleTime(0)
	if _, loaded := reservedProbeConn.LoadOrStore(dialect, db); loaded {
		db.Close() // lost the race to a concurrent reservation; that one stands.
	}
}

// probeConnection returns a connection for ForeignSessions to use for one
// ask, preferring the dialect's reservation over opening a fresh one.
// closeAfter reports whether the caller owns this connection and must close
// it when done -- true for a freshly opened one, false for the shared
// reservation, which has to outlive any single call.
//
// The reservation is re-pinged rather than handed out unconditionally: if it
// has died (the server restarted, the connection was reset under it), a
// dead handle would report "could not list ..." indistinguishably from a
// live exhaustion failure, so falling through to a fresh attempt gives a
// connection a chance to succeed rather than reporting a false negative on
// the strength of a stale reservation.
func probeConnection(dialect Dialect) (db *sql.DB, closeAfter bool, err error) {
	if v, ok := reservedProbeConn.Load(dialect); ok {
		if rdb := v.(*sql.DB); rdb.Ping() == nil {
			return rdb, false, nil
		}
	}
	db, err = openProbeConnection(dialect)
	return db, true, err
}

// AllowForeignSessionsEnv names the hazard being accepted, not the check being
// skipped: someone reading a CI file or a shell history should see WHAT was
// waived. A name like SKIP_CHECK records only that somebody got past it.
const AllowForeignSessionsEnv = "CLEAT_TEST_ALLOW_FOREIGN_SESSIONS"

// SampleForeignSessionsAtStart records, once per dialect per process, who else
// was attached before this process did any work.
//
// It waits, bounded, for sessions of a client process that has ALREADY EXITED
// to detach before judging (cleat#4463). Under `go test -p 1` the previous
// package binary has exited by the time this process starts, but the server
// reaps its sessions asynchronously, so a single snapshot taken at once saw
// that package's own corpses as a foreign client and refused every TestDB in
// the process. See sampleAfterExitedClientsDetach for what is and is not waited
// for.
func SampleForeignSessionsAtStart(dialect Dialect) {
	o, _ := atStartOnce.LoadOrStore(dialect, &sync.Once{})
	o.(*sync.Once).Do(func() {
		reserveProbeConnection(dialect)
		recordAtStart(dialect, sampleAfterExitedClientsDetach(dialect))
	})
}

var (
	// cleat#4463 measured the tagged sessions of the previous package binary
	// gone 0.15s after it exited on a quiet back-to-back run, and still visible
	// 1.23s after it in the gate. How long they linger under gate load was not
	// measured; 10s is a bound chosen with room over 1.23s, not a measured
	// maximum.
	exitedClientWaitBound           = 10 * time.Second
	exitedClientWaitPoll            = 100 * time.Millisecond
	exitedClientWaitLog   io.Writer = os.Stderr // the wait prints here; tests swap in a buffer
	// exitedClientWaitHook is a test hook, nil in production. It is called with
	// the 1-based number of the snapshot just taken, AFTER that snapshot has been
	// partitioned and found to hold only exited-process sessions, and BEFORE the
	// bound check and the sleep. So a hook that changes the sessions at snapshot n
	// is first seen by snapshot n+1. It is not called for a snapshot that was
	// clean, could-not-tell, or held someone else; it IS called for the
	// snapshot on which the bound runs out, just before that ends the sample.
	exitedClientWaitHook func(snapshot int)

	// exitedClientPS is the ps binary clientProcessExited runs. A variable for the
	// same reason selfPID is: a test has to be able to make the lookup fail for a
	// reason OTHER than "no such process" and check that it does not grant a wait.
	exitedClientPS = "ps"
)

// clientProcessExited reports whether pid names no process on this machine now.
// True ONLY when ps ran and exited non-zero (an *exec.ExitError): it looked and
// found nothing. Any other error -- ps missing, not executable -- returns false,
// because "could not tell" must not grant a wait. pid <= 0 and pid == selfPID()
// return false. A zombie is still listed by ps, so it reads as alive and is not
// waited for; that direction fails closed.
func clientProcessExited(pid int) bool {
	if pid <= 0 || pid == selfPID() {
		return false
	}
	//nolint:gosec // G204: fixed binary, arguments as an array, no shell. The only
	// variable is strconv.Itoa of an int, so no string reaches the command line.
	_, err := exec.Command(exitedClientPS, "-o", "pid=", "-p", strconv.Itoa(pid)).Output()
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr)
}

type atStartSample struct {
	entries      []foreignSession // the FINAL snapshot -- the one judged
	basis        string
	ok           bool
	snapshots    int      // >= 1
	waited       bool     // at least one sleep happened
	interrupted  bool     // a wait was in progress when someone else attached
	boundReached bool     // still only exited-process sessions when the bound ran out
	elapsed      string   // how long a completed wait took, "" if none happened
	lastLines    []string // the last good snapshot's lines, kept if a later probe failed
}

// sampleAfterExitedClientsDetach takes the at-start snapshot, and while EVERY
// session in it names a pid that ps ran and reported does not exist, polls
// again until they detach, someone else attaches, the probe cannot answer, or
// the bound runs out.
//
// Attribution, and why a foreign client cannot use it:
//   - The wait never removes anything. The judgment is the same predicate over
//     the same lines; the wait only changes WHEN the judged snapshot is taken.
//     A session still attached when the wait ends is refused exactly as before.
//   - A wait is granted only while every foreign session names a pid that is
//     gone. The first snapshot holding an untagged session (pid 0), a live
//     non-sibling process, or a pid that cannot be checked ends it, and the
//     partition is redone on every snapshot, so a newcomer is seen at the next
//     poll.
//   - A deliberately spoofed tag can only cost time: a live client tagged with
//     a dead pid gets at most the bound and is then refused as before.
//   - A reused pid reads as alive, so it is not waited for.
//   - One exception to "refused as before": if the probe itself cannot answer
//     on a LATER snapshot, the wait stops and the sample is stored as "could
//     not tell", as a first-snapshot failure always was. That is printed, and
//     the last good snapshot's sessions are carried into the stored string.
//   - An exited process of a DIFFERENT `go test` invocation is waited for too,
//     since ps cannot tell a dead sibling from a dead stranger. That is safe:
//     the other invocation's next binary is the newcomer and its own gate sees
//     our live sessions.
//
// With AllowForeignSessionsEnv set it takes one snapshot and does not wait.
func sampleAfterExitedClientsDetach(dialect Dialect) atStartSample {
	var s atStartSample
	logf := func(format string, args ...any) {
		fmt.Fprintf(exitedClientWaitLog, "cleat#4463: %s: "+format+"\n", append([]any{dialect}, args...)...)
	}
	start := time.Now()
	for {
		s.entries, s.basis, s.ok = foreignSessionEntries(dialect)
		s.snapshots++
		if os.Getenv(AllowForeignSessionsEnv) != "" {
			return s
		}
		if !s.ok {
			if s.snapshots > 1 {
				logf("stopped waiting: could not tell (%s); the last answer was %d session(s) of exited process(es): %s",
					s.basis, len(s.lastLines), strings.Join(s.lastLines, "; "))
			}
			return s
		}
		if len(s.entries) == 0 {
			if s.waited {
				s.elapsed = time.Since(start).Round(10 * time.Millisecond).String()
				logf("they detached after %s (%d snapshots)", s.elapsed, s.snapshots)
			}
			return s
		}
		// Partition this snapshot. The cache is fresh for each one, so ps runs
		// once per distinct pid, not once per session.
		cache := map[int]bool{}
		var other []foreignSession
		var pids []string
		for _, e := range s.entries {
			gone, seen := cache[e.pid]
			if !seen {
				gone = clientProcessExited(e.pid)
				cache[e.pid] = gone
				if gone {
					pids = append(pids, strconv.Itoa(e.pid))
				}
			}
			if !gone {
				other = append(other, e)
			}
		}
		if len(other) > 0 {
			if s.snapshots > 1 {
				s.interrupted = true
				logf("stopped waiting: %d session(s) not attributable to an exited process attached:", len(other))
				for _, e := range other {
					fmt.Fprintf(exitedClientWaitLog, "  %s\n", e.line)
				}
			}
			return s
		}
		if s.snapshots == 1 {
			logf("waiting up to %s for %d session(s) of exited client process(es) %s to detach before judging who else is attached:",
				exitedClientWaitBound, len(s.entries), strings.Join(pids, ","))
			for _, e := range s.entries {
				fmt.Fprintf(exitedClientWaitLog, "  %s\n", e.line)
			}
		}
		s.lastLines = s.lastLines[:0]
		for _, e := range s.entries {
			s.lastLines = append(s.lastLines, e.line)
		}
		if exitedClientWaitHook != nil {
			exitedClientWaitHook(s.snapshots)
		}
		if time.Since(start) >= exitedClientWaitBound {
			s.boundReached = true
			logf("still attached after %s; judging them foreign", exitedClientWaitBound)
			return s
		}
		time.Sleep(exitedClientWaitPoll)
		s.waited = true
	}
}

// recordAtStart stores what the sample judged: the string
// ForeignSessionsAtStart reports and, if anyone was foreign, the lines
// RefuseIfForeignSessionsAtStart refuses on.
func recordAtStart(dialect Dialect, s atStartSample) {
	switch {
	case !s.ok:
		msg := "could not tell (" + s.basis + ")"
		if s.snapshots > 1 && len(s.lastLines) > 0 {
			msg += fmt.Sprintf("; after waiting, the last answer was %d session(s) of exited process(es): %s",
				len(s.lastLines), strings.Join(s.lastLines, "; "))
		}
		atStartCount.Store(dialect, msg)
	case len(s.entries) == 0:
		if s.waited {
			atStartCount.Store(dialect, fmt.Sprintf("none (after waiting %s for sessions of exited process(es) to detach)", s.elapsed))
		} else {
			atStartCount.Store(dialect, "none")
		}
	default:
		lines := make([]string, 0, len(s.entries))
		for _, e := range s.entries {
			l := e.line
			if s.boundReached {
				l += fmt.Sprintf(" -- client process %d has exited and this session was still attached after waiting %s (cleat#4463)",
					e.pid, exitedClientWaitBound)
			}
			lines = append(lines, l)
		}
		atStartCount.Store(dialect, fmt.Sprintf("%d session(s): %s", len(lines), strings.Join(lines, "; ")))
		atStartForeign.Store(dialect, lines)
	}
}

// ForeignSessionsAtStart reports what SampleForeignSessionsAtStart saw.
func ForeignSessionsAtStart(dialect Dialect) string {
	if v, ok := atStartCount.Load(dialect); ok {
		return v.(string)
	}
	return "not sampled"
}

// selfPID reports this process's id. It is a variable so the tests can claim to
// be a DIFFERENT process and check that this process's own connections are then
// reported as foreign -- the positive control. Without one, "no foreign
// sessions" is what a broken query returns too.
var selfPID = os.Getpid

// selfPPID reports this process's parent. A variable for the same reason
// selfPID is: a test has to be able to claim a different lineage.
var selfPPID = os.Getppid

// isSiblingTestProcess reports whether pid belongs to another package binary of
// the SAME `go test` invocation.
//
// WHY THIS IS NOT AN EXEMPTION HOLE. `go test ./plugins/...` runs each package's
// test binary as a SEPARATE OS PROCESS, up to -p of them at once (default
// NumCPU). Every sibling therefore looks exactly like a foreign client to the
// gate, and whichever starts second is refused -- so `go test ./plugins/...`
// became flaky the moment cleat#1469 landed, with 2 failures in 3 runs on a
// clean develop. `-p 1` passes every time, which is the discriminator:
// package parallelism, not the tests. Found by WS-3, who ran develop three
// times rather than assume it was their branch.
//
// THE ASYMMETRY THAT JUSTIFIED THE NEWCOMER CHECK DOES NOT REACH HERE. "A suite
// holds its connections for the whole run, so the newcomer can always see the
// incumbent" is true of two people sharing a database. It is not true of one
// invocation spanning several packages, where the incumbent is a sibling doing
// exactly what it should.
//
// Siblings share a parent -- the `go` driver -- and have distinct pids;
// measured directly rather than assumed. A second `go test` gets its own driver
// and therefore a different parent, so the case the gate exists for still
// fires.
//
// Fails CLOSED: if the pid cannot be resolved -- a client on another host, a
// process that has already exited -- this returns false and the session counts
// as foreign. That still holds; the at-start sample now waits, bounded, for
// such sessions to detach before judging (cleat#4463). An unresolvable pid is
// the one we know least about, and this gate refuses rather than warns.
func isSiblingTestProcess(pid int) bool {
	if pid <= 0 {
		return false
	}
	if pid == selfPID() {
		return true
	}
	//nolint:gosec // G204: fixed binary ("ps"), arguments as an array, no shell. The
	// only variable is strconv.Itoa of an int, so no string reaches the command
	// line and there is nothing to inject. Same shape as credentials.go's vault
	// and aws providers, with a narrower input than either.
	out, err := exec.Command("ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return false
	}
	ppid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return false
	}
	// Guard against a reparented orphan: init (1) is every orphan's parent, so
	// matching on it would exempt anything whose real parent has died.
	if ppid <= 1 {
		return false
	}
	return ppid == selfPPID()
}

// pidFromTag recovers the pid from a cleat-test-<pid> application_name, or 0.
func pidFromTag(tag string) int {
	const prefix = "cleat-test-"
	if !strings.HasPrefix(tag, prefix) {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimPrefix(tag, prefix))
	if err != nil {
		return 0
	}
	return n
}

// testProcessTag identifies THIS process to the database server. Two `go test`
// invocations on one machine have different OS pids, which is exactly the
// distinction cleat#982 needs.
func testProcessTag() string {
	return fmt.Sprintf("cleat-test-%d", selfPID())
}

// TagPostgresDSN adds the cleat#982 gate's application_name to a PostgreSQL
// DSN, and does nothing else. cleat#1501.
//
// WHY THIS EXISTS SEPARATELY FROM PostgresTestDSN, which also tags. That
// function supplies a localhost FALLBACK when neither environment variable is
// set, so a caller that does its own empty-check cannot use it: swapping one
// for the other makes the DSN never empty and turns "no database configured,
// skip" into an attempt to connect to whatever is on 5432. The site stops
// distinguishing "nobody asked for a database" from "a database was configured
// and is broken" -- scripts/check-skips.sh's case (a) versus case (b), and the
// whole point of the empty-check it would be replacing.
//
// So: use PostgresTestDSN when you want the project's DSN, and this when you
// already have one and only need it to identify us.
//
// Idempotent. A DSN that already carries application_name comes back
// unchanged, and so does anything that is not a postgres:// URL -- a keyword
// DSN ("host=... user=...") is returned as-is rather than mangled.
func TagPostgresDSN(dsn string) string { return tagPostgresDSN(dsn) }

// tagPostgresDSN adds application_name to a PostgreSQL DSN.
//
// PostgreSQL is the one dialect of the three that does NOT hand the client's
// process id to the server. MySQL sends _pid in session_connect_attrs and SQL
// Server exposes host_process_id, both without being asked; pg_stat_activity
// has client_addr and client_port, which identify a CONNECTION rather than a
// process, so a pooled caller looks like several strangers. application_name is
// the one field we can make carry the answer, and it has to go in the DSN
// because database/sql pools connections -- a SET on one of them says nothing
// about the next.
//
// Returns the DSN unchanged if it is not a URL. That is not a silent failure:
// ForeignSessions re-reads the tag from the server and says so when it is
// missing, rather than reporting our own connections as strangers.
func tagPostgresDSN(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return dsn
	}
	q := u.Query()
	if q.Get("application_name") != "" {
		return dsn
	}
	q.Set("application_name", testProcessTag())
	u.RawQuery = q.Encode()
	return u.String()
}

// ForeignSessions returns one line per session on this database that belongs to
// some other client process.
//
// It OPENS ITS OWN CONNECTION rather than borrowing the caller's, and that is
// not tidiness. 53 of the 76 TestDB call sites in engine/ write
// `defer db.Close()`, and a test function's defers run BEFORE the t.Cleanup
// callbacks -- so a probe holding the caller's pool is dead in roughly seventy
// percent of the failures it exists to explain. Measured 2026-09-13: the query
// returned "sql: database is closed" and the report printed "no other client
// process was attached", which is the reassuring answer and was not a
// measurement of anything.
//
// ok is the fix for the other half of that. It is false when the question could
// not be ANSWERED, which is a different thing from answering "nobody" -- and
// they are indistinguishable in an empty slice. Callers must not render a
// not-ok result as an all-clear.
//
// It PREFERS A RESERVED CONNECTION over opening a fresh one -- see
// reserveProbeConnection and probeConnection. Cleat#982's 09-20 CI incident
// showed a fresh connection failing for the same reason everything else in
// the suite was failing: the server's connection budget was already spent, so
// "opens its own connection" at the moment of failure could not answer the
// one question that moment needed answered. A connection claimed before the
// suite could have exhausted anything survives that.
func ForeignSessions(dialect Dialect) (foreign []string, basis string, ok bool) {
	entries, basis, ok := foreignSessionEntries(dialect)
	for _, e := range entries {
		foreign = append(foreign, e.line)
	}
	return foreign, basis, ok
}

// foreignSession is one line of ForeignSessions plus the client pid it was
// attributed to: 0 when the session names no pid we can recover (an untagged
// PostgreSQL session, a MySQL session with no _pid, host_process_id 0).
type foreignSession struct {
	line string
	pid  int
}

// foreignSessionEntries is ForeignSessions with the attributed pid kept. The
// pid is computed ONCE per session and used both for the sibling exemption and
// for the stored value, so the two cannot diverge.
func foreignSessionEntries(dialect Dialect) (foreign []foreignSession, basis string, ok bool) {
	db, closeAfter, err := probeConnection(dialect)
	if err != nil {
		return nil, fmt.Sprintf("could not open a connection to ask (%v)", err), false
	}
	if closeAfter {
		defer db.Close()
	}

	tag := testProcessTag()

	switch dialect {
	case DialectPostgres:
		// Confirm the tag actually reached the server before trusting it to
		// tell our sessions from anyone else's.
		var ourApp string
		if err := db.QueryRow(
			`SELECT application_name FROM pg_stat_activity WHERE pid = pg_backend_pid()`,
		).Scan(&ourApp); err != nil {
			return nil, fmt.Sprintf("could not read pg_stat_activity (%v)", err), false
		}
		if ourApp != tag {
			var total int
			_ = db.QueryRow(
				`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid()`,
			).Scan(&total)
			return nil, fmt.Sprintf(
				"cannot tell our own sessions apart: application_name is %q, expected %q, "+
					"so the DSN was not tagged (not a URL?). %d other session(s) exist on this "+
					"database and this cannot say whose they are",
				ourApp, tag, total), false
		}
		// backend_type = 'client backend' is load-bearing, not tidiness.
		// PostgreSQL's own background workers are rows in pg_stat_activity like
		// anything else, and an autovacuum WORKER running inside a database
		// carries that database's datname, an empty application_name and a NULL
		// client_addr -- so it satisfied every predicate here and was reported
		// as a stranger. The launcher does not, because its datname is NULL,
		// which is why this survived the tests: the false positive exists only
		// while a worker is actually running.
		//
		// That made the gate nondeterministic across every PR, and worst on the
		// suites that create the most schemas -- ANALYZE on pg_catalog.pg_attribute
		// is precisely what a schema-creating test suite provokes. So the failure
		// rate correlated with the suites using this probe most, which reads as
		// "those suites are flaky" rather than "the guard is wrong". Found by
		// WS-2 when it failed an unrelated PR that touches neither testutil nor
		// the plugin it failed in.
		//
		// The predicate keeps every real competitor -- another go test, a psql,
		// a human -- and drops autovacuum, the checkpointer, the walwriter, the
		// background writer and the logical replication launcher, none of which
		// can delete a fixture. Parallel workers go too, correctly: they belong
		// to some client's query rather than being a client.
		//
		// PostgreSQL 10+. On anything older the column does not exist, the query
		// errors, and ForeignSessions returns ok=false -- "could not tell" rather
		// than a refusal, which is the safe direction.
		// A suite-lock connection can share this database when the DSN
		// targets postgres. Its reserved tag covers connection startup,
		// the advisory lock wait and the idle period while holding the lock.
		rows, err := db.Query(
			`SELECT coalesce(application_name,''), coalesce(host(client_addr),''), coalesce(state,''), coalesce(left(query, 120),'')
			   FROM pg_stat_activity
			  WHERE datname = current_database()
			    AND pid <> pg_backend_pid()
			    AND backend_type = 'client backend'
			    AND coalesce(application_name,'') NOT IN ($1, $2)`, tag, EngineSuiteLockApplicationName)
		if err != nil {
			return nil, fmt.Sprintf("could not list pg_stat_activity (%v)", err), false
		}
		defer rows.Close()
		for rows.Next() {
			var app, addr, state, query string
			if err := rows.Scan(&app, &addr, &state, &query); err != nil {
				continue
			}
			// A sibling package binary of this same `go test` is not a
			// stranger. Its tag carries its pid; see isSiblingTestProcess.
			pid := pidFromTag(app)
			if isSiblingTestProcess(pid) {
				continue
			}
			foreign = append(foreign, foreignSession{pid: pid, line: fmt.Sprintf("application_name=%q from %s [%s] %s",
				app, orUnknown(addr), state, oneLine(query))})
		}
		return foreign, fmt.Sprintf("pg_stat_activity, ours identified by application_name=%q", tag), true

	case DialectMySQL:
		// _pid is sent by go-sql-driver/mysql without being asked, and is the
		// client's real OS pid -- verified against os.Getpid() 2026-09-13.
		rows, err := db.Query(
			`SELECT DISTINCT p.ID, coalesce(p.HOST,''), coalesce(p.COMMAND,''), coalesce(a.ATTR_VALUE,'')
			   FROM information_schema.PROCESSLIST p
			   LEFT JOIN performance_schema.session_connect_attrs a
			     ON a.PROCESSLIST_ID = p.ID AND a.ATTR_NAME = '_pid'
			  WHERE p.DB = DATABASE()
			    AND p.ID <> CONNECTION_ID()
			    AND coalesce(a.ATTR_VALUE,'') <> ?`, fmt.Sprint(selfPID()))
		if err != nil {
			return nil, fmt.Sprintf("could not join PROCESSLIST to session_connect_attrs (%v); "+
				"performance_schema may be off, in which case this dialect cannot answer", err), false
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var host, cmd, cpid string
			if err := rows.Scan(&id, &host, &cmd, &cpid); err != nil {
				continue
			}
			n, err := strconv.Atoi(strings.TrimSpace(cpid))
			if err != nil {
				n = 0
			}
			if isSiblingTestProcess(n) {
				continue
			}
			foreign = append(foreign, foreignSession{pid: n, line: fmt.Sprintf("connection %d from %s, client pid %s [%s]",
				id, orUnknown(host), orUnknown(cpid), cmd)})
		}
		return foreign, fmt.Sprintf("information_schema.PROCESSLIST joined to session_connect_attrs._pid, ours is pid %d", selfPID()), true

	case DialectMSSQL:
		// host_process_id is the client's OS pid, reported by the server with
		// no cooperation from the client at all. This is the strongest of the
		// three, and SQL Server is where three of cleat#982's four failures
		// were seen.
		// is_user_process = 1 is NOT enough on its own. SQL Server's own
		// telemetry session reports as a user process -- measured 2026-09-13 on
		// mssql/server:2022-latest:
		//
		//   session 52  program_name=SQLServerCEIP  host_process_id=408
		//               login_name=NT AUTHORITY\SYSTEM
		//
		// It is present on every instance, permanently, so without this filter
		// the probe reports one stranger on every SQL Server failure forever --
		// a signal that is always on is not a signal.
		//
		// The filter is on the LOGIN, not on program_name: 'SQLServerCEIP' is a
		// feature name that can change and says nothing about what the session
		// is, whereas an NT AUTHORITY principal is the server's own service
		// account and never a test client, which authenticates as sa or a SQL
		// login. The cost is that a client genuinely running under a Windows
		// service account would be missed; that direction loses information,
		// and the other direction makes the probe useless.
		rows, err := db.Query(
			`SELECT session_id, coalesce(host_name,''), coalesce(host_process_id,0), coalesce(program_name,''), coalesce(status,'')
			   FROM sys.dm_exec_sessions
			  WHERE database_id = DB_ID()
			    AND session_id <> @@SPID
			    AND is_user_process = 1
			    AND coalesce(login_name,'') NOT LIKE 'NT AUTHORITY\%'
			    AND coalesce(host_process_id,0) <> @p1`, selfPID())
		if err != nil {
			return nil, fmt.Sprintf("could not read sys.dm_exec_sessions (%v)", err), false
		}
		defer rows.Close()
		for rows.Next() {
			var sid, hpid int64
			var host, prog, status string
			if err := rows.Scan(&sid, &host, &hpid, &prog, &status); err != nil {
				continue
			}
			pid := int(hpid)
			if isSiblingTestProcess(pid) {
				continue
			}
			foreign = append(foreign, foreignSession{pid: pid, line: fmt.Sprintf("session %d from %s, client pid %d, program %q [%s]",
				sid, orUnknown(host), hpid, prog, status)})
		}
		return foreign, fmt.Sprintf("sys.dm_exec_sessions, ours identified by host_process_id=%d", selfPID()), true
	}
	return nil, fmt.Sprintf("dialect %s has no foreign-session query", dialect), false
}

// openProbeConnection opens a connection for the probe's own use, resolved the
// same way TestDB resolves one. The PostgreSQL DSN carries the same
// application_name tag, so the probe still recognises this process's sessions
// as its own.
func openProbeConnection(dialect Dialect) (*sql.DB, error) {
	var driver, dsn string
	switch dialect {
	case DialectPostgres:
		driver, dsn = "postgres", tagPostgresDSN(PostgresTestDSN())
	case DialectMySQL:
		driver, dsn = "mysql", os.Getenv("CLEAT_TEST_MYSQL")
	case DialectMSSQL:
		driver, dsn = "sqlserver", os.Getenv("CLEAT_TEST_MSSQL")
	default:
		return nil, fmt.Errorf("unknown dialect %s", dialect)
	}
	if dsn == "" {
		return nil, fmt.Errorf("no DSN configured for %s", dialect)
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func orUnknown(s string) string {
	if s == "" {
		return "<unknown>"
	}
	return s
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// RefuseIfForeignSessionsAtStart stops this process when another client was
// already attached to the test database at its first TestDB call.
//
// THE ASYMMETRY IS THE WHOLE POINT. An incumbent suite cannot see a process that
// has not started yet, so asking it to detect interference is asking for the one
// observation it cannot make. A newcomer can always see an incumbent, because a
// suite holds its connections for its entire run. Checking here converts
// "confusing failures minutes later in the wrong process" into a refusal at the
// moment of the mistake.
//
// WHY REFUSE RATHER THAN WARN. A warning printed into the scrollback of a run
// that then passes is read by nobody; this repo already settled that argument
// when it deleted its "Warn on skipped tests" steps, on the grounds that a
// warning on a green job is not a signal. And the case a warning would be
// gentler on -- "I only ran a quick sanity check while the suite was going" --
// is precisely the case that corrupts the incumbent. There is no safe version of
// it, so there is nothing for a warning to permit.
//
// The interloper almost never needs THIS database specifically; any database
// would do. That is why redirecting it is nearly free and why refusing costs
// less than it looks.
//
// The case the override exists for is the reverse: a CRASHED run's leaked pool
// rather than a live suite. Then the newcomer is the legitimate process and this
// refusal is in its way -- so the message names the sessions, which is what lets
// a reader tell a live peer from a corpse.
//
// Takes an interface rather than *testing.T so the refusal itself can be
// tested. A gate that cannot fire is the same class of defect as a probe that
// cannot report, which is what this replaces -- so "it refuses when it should"
// has to be an assertion, not an assumption.
type foreignSessionReporter interface {
	Helper()
	Logf(format string, args ...any)
	Fatalf(format string, args ...any)
}

func RefuseIfForeignSessionsAtStart(t foreignSessionReporter, dialect Dialect) {
	t.Helper()

	v, ok := atStartForeign.Load(dialect)
	if !ok {
		return // nobody else was attached, or the probe could not tell
	}
	foreign, _ := v.([]string)
	if len(foreign) == 0 {
		return
	}
	if os.Getenv(AllowForeignSessionsEnv) != "" {
		t.Logf("cleat#982: %d foreign session(s) on the %s test database, allowed by %s:\n  %s",
			len(foreign), dialect, AllowForeignSessionsEnv, strings.Join(foreign, "\n  "))
		return
	}

	// Fatal rather than Skip. A skip is a green run, and a green run that
	// silently tested nothing is the outcome this whole file exists to prevent.
	t.Fatalf(`cleat#982: another client is already attached to the %s test database.

%d foreign session(s):
  %s

This process is the NEWCOMER, so it can see the incumbent; the incumbent could
not have seen it. Two processes sharing one test database delete each other's
fixtures -- every registeredBackends Setup runs an unqualified DELETE FROM across
every table -- and the damage surfaces as unreproducible failures in whichever
test was unlucky, usually in the OTHER process.

Point this run at its own database. It almost certainly does not need this one
specifically.

If the sessions above are a crashed run's leaked connections rather than a live
suite, this refusal is in the way of the legitimate process: set %s=1 to proceed.`,
		dialect, len(foreign), strings.Join(foreign, "\n  "), AllowForeignSessionsEnv)
}
