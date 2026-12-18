//go:build chaos && bench

package chaos

// The signal row of residency_bench_test.go, ported to MySQL and SQL Server (cleat#4507). It asks one question: how long after a signal is committed does a SUSPENDED run that waits for it
// resume, on a dialect with no NOTIFY? On PostgreSQL the worker's NOTIFY listener resets the idle ladder, and the signal row there reads 76 to 90 ms at the median (cleat#4491). On MySQL and
// SQL Server nothing wakes the idle loop, so a signal is claimed at the loop's next empty-claim tick, which is a rung of the idle ladder: the sleep before claim k is min(k, 6) x --poll
// (cmd/cleat-worker/setup.go, idleSleep), so with --poll 500ms the empty claims fall at s = 0, 0.5, 1.5, 3.0, 5.0, 7.5 and then every 3.0 s (s = 0 is the empty claim right after the run suspended).
// On SQL Server, where --idle-pass-period (default 30 s) can replace the top rung, the claims after 7.5 s can be 30 s apart instead.
//
// What is different from the PostgreSQL row, and why:
//
//   - The settle (the wait between "the run is parked" and the signal) is not fixed. A fixed settle samples ONE phase of the ladder, so one value of it can read "not late" for a
//     dialect that is. Here the settles are STRATIFIED over one whole top-rung period W (W = 3 s on MySQL, 30 s on SQL Server): trial k draws its settle from the k-th of n equal strata of
//     [7.6 s, 7.6 s + W), the strata are visited in a seeded random order, and the sample is printed with its phase, its predicted latency and the residual, so a reader can see whether the ladder
//     explains the number. The seed is CLEAT_SW_SEED (the clock if it is unset) and is printed; two runs with one seed use the same settles, which pairs a before run with an after run.
//   - The await_signal timeout is 20 minutes, longer than the worker's dispatch-nudge horizon (15 minutes), so the timer nudge (cleat#4491) schedules nothing for it and cannot wake the loop in
//     a later trial. The ladder, and on the after tree the signal nudge, are then the only things that wake the idle loop in this run.
//   - Residency is OFF (--resident-max-runs 0): every wait suspends, which is the path under test. A held wait is rechecked every --poll and this file cannot show it.
//   - Each trial's path is read, not assumed, and a trial that did not take the suspended path is EXCLUDED and counted, never averaged in.
//
// Why this is a new file and not an edit of residency_bench_test.go: every helper there that touches the database is PostgreSQL-only. The prefix sw marks what is new here.
//
// Run (it needs an owner DSN for each dialect to measure; with neither set it FAILS, it does not skip):
//
//	CLEAT_TEST_MYSQL='root:<pw>@tcp(127.0.0.1:<port>)/mysql?tls=false&parseTime=true&multiStatements=true' \
//	CLEAT_TEST_MSSQL='sqlserver://sa:<pw>@127.0.0.1:<port>?database=master' \
//	CLEAT_SW_SEED=1 CLEAT_CHAOS_TREE=<checkout to build the worker from> \
//	  go test -tags 'chaos bench' ./tests/chaos -run '^TestBenchSignalWakeAcrossDialects$' -count=1 -timeout 60m -v
//
// Knobs: CLEAT_SW_SEED, CLEAT_SW_TRIALS (kept trials per dialect, default 11).

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/microsoft/go-mssqldb"
)

// swAwaitMs is the await_signal timeout: 20 minutes, past the 15-minute dispatch-nudge horizon (cmd/cleat-worker/dispatch_nudge.go), so no timer is scheduled for the wait.
const swAwaitMs = 20 * 60 * 1000

const (
	swFirstRungAt   = 7500 * time.Millisecond // the last short rung of the ladder at --poll 500ms: the claims after it are one period apart
	swSettleFloor   = swFirstRungAt + 100*time.Millisecond
	swGateLate      = 750 * time.Millisecond
	swFitTolerance  = 300 * time.Millisecond
	swDriftBoundMax = time.Second
)

// swDialect and swAllDialects are in residency_bench_dialects_units_test.go (tag `chaos` alone), together with the latency benchmark's own table
// and the test that the two still agree: they are pure values, and the agreement test has to be compiled by a CI job (cleat#4493).

func swDialects(t *testing.T) []swDialect {
	t.Helper()
	var out []swDialect
	for _, d := range swAllDialects {
		if os.Getenv(d.envVar) != "" {
			out = append(out, d)
		}
	}
	if len(out) == 0 {
		t.Fatalf("UNMEASURED: set CLEAT_TEST_MYSQL and/or CLEAT_TEST_MSSQL to an owner DSN on a database server you control. This is a failure of the invocation, not a result.")
	}
	return out
}

var swMSSQLDatabase = regexp.MustCompile(`(?i)([?&]database=)[^&]*`)

// swSwapDatabase returns dsn pointing at database name, keeping every other parameter: a missing query parameter fails with an error that names neither the flag nor the cause.
func swSwapDatabase(d swDialect, dsn, name string) string {
	if d.name == "mssql" {
		return swMSSQLDatabase.ReplaceAllString(dsn, "${1}"+url.QueryEscape(name))
	}
	return swapDatabase(dsn, name)
}

// swFreshDB creates a database with a new name and returns an owner handle OPENED AGAINST THAT NEW DATABASE (not the admin one: swParked queries workflow_instances through it, and a handle left
// on mysql or master fails as "the run never parked" after the bound) and the DSN the worker is given.
func swFreshDB(t *testing.T, d swDialect) (owner *sql.DB, workerDSN string) {
	t.Helper()
	base := os.Getenv(d.envVar)
	name := fmt.Sprintf("sw4507_%d", time.Now().UnixNano())
	if !validDatabaseName.MatchString(name) {
		t.Fatalf("bad database name %q", name)
	}
	admin, err := sql.Open(d.sqlDriver, base)
	if err != nil {
		t.Fatalf("UNMEASURED: opening the %s owner DSN: %v", d.name, err)
	}
	defer admin.Close()
	if err := admin.Ping(); err != nil {
		t.Fatalf("UNMEASURED: the %s server is unreachable (%s is set but does not connect): %v", d.name, d.envVar, err)
	}
	if _, err := admin.Exec(`CREATE DATABASE ` + name); err != nil {
		t.Fatalf("UNMEASURED: creating database %s on %s: %v", name, d.name, err)
	}
	workerDSN = swSwapDatabase(d, base, name)
	owner, err = sql.Open(d.sqlDriver, workerDSN)
	if err != nil {
		t.Fatalf("UNMEASURED: opening the new %s database: %v", d.name, err)
	}
	// Cleanups run last-in-first-out: this one is registered before the worker's kill, so the worker is gone when the database is dropped. Best effort; the container is removed anyway.
	t.Cleanup(func() {
		owner.Close()
		if os.Getenv("CLEAT_SW_KEEP") != "" {
			t.Logf("sw: CLEAT_SW_KEEP is set, database %s is left in place", name)
			return
		}
		a, err := sql.Open(d.sqlDriver, base)
		if err != nil {
			return
		}
		defer a.Close()
		if d.name == "mssql" {
			_, _ = a.Exec(`ALTER DATABASE ` + name + ` SET SINGLE_USER WITH ROLLBACK IMMEDIATE`)
		}
		_, _ = a.Exec(`DROP DATABASE ` + name)
	})
	return owner, workerDSN
}

// swLaunch starts one worker on the dialect's fresh database. No --task-queue (the worker polls "default", which the deploy below uses), no --idle-pass-period and no --claim-across-tenants:
// the shipped defaults are what is measured.
func swLaunch(t *testing.T, d swDialect, bin, workerDSN, svcURL, addr string) *worker {
	t.Helper()
	return swLaunchWith(t, d, bin, workerDSN, svcURL, addr, "--resident-max-runs", "0")
}

// swLaunchWith is swLaunch with flags of the caller's own at the end of the command line, so a caller that names --resident-max-runs itself gets
// the arm it asked for rather than swLaunch's hardcoded 0: this row measures the SUSPENDED path, and swLaunch's 0 is what puts every wait there.
// The latency benchmark (residency_bench_dialects_test.go) passes its arm's flags through this, because it measures residency on and off and must
// not have 0 appended behind its back.
func swLaunchWith(t *testing.T, d swDialect, bin, workerDSN, svcURL, addr string, extra ...string) *worker {
	t.Helper()
	w := &worker{log: &strings.Builder{}}
	args := []string{
		"--driver", d.workerDriver, "--db", workerDSN, "--migrate-on-start",
		"--bench-svc-url", svcURL, "--api-addr", addr,
		"--poll", "500ms", "--concurrency", "1", "--heartbeat", "1s",
	}
	args = append(args, extra...)
	cmd := exec.Command(bin, args...)
	cmd.Dir = tree(t)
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
	t.Cleanup(func() { w.kill() })
	return w
}

// swAPIKey mints an API key through the worker binary, retried while the worker is still migrating. The key is never printed.
func swAPIKey(t *testing.T, d swDialect, bin, workerDSN string, w *worker) string {
	t.Helper()
	var last string
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
		select {
		case <-w.exited:
			t.Fatalf("UNMEASURED: the %s worker exited before an API key could be minted: %v\n%s", d.name, w.exitErr, w.output())
		default:
		}
		out, err := exec.Command(bin, "--driver="+d.workerDriver, "--db="+workerDSN, "--generate-api-key="+defaultTenant).CombinedOutput()
		last = string(out)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(line, "Key:") {
				if f := strings.Fields(line); len(f) == 2 {
					return f[1]
				}
			}
		}
	}
	t.Fatalf("UNMEASURED: no API key could be minted on %s:\n%s\nworker log:\n%s", d.name, redactKeyOutput(last), swTailLines(w.output(), 40))
	return ""
}

func redactKeyOutput(s string) string {
	var keep []string
	for _, l := range strings.Split(s, "\n") {
		if !strings.HasPrefix(l, "Key:") {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n")
}

type swCtx struct {
	t      *testing.T
	addr   string
	key    string
	client *http.Client
	svc    *service
	d      swDialect
	owner  *sql.Conn // pinned: see swPin
	w      *worker
	tag    string
}

func (c *swCtx) request(method, path, body string) (*http.Response, []byte, error) {
	req, err := http.NewRequest(method, "http://"+c.addr+path, bytes.NewBufferString(body))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b, nil
}

// deploy posts the script guest as a definition. No task_queue: the create request has no such field, so the definition keeps its default queue, which is the one the worker polls.
func (c *swCtx) deploy(wasm []byte) {
	c.t.Helper()
	body, _ := json.Marshal(map[string]any{"name": "chaosscript", "wasm_bytes_base64": base64.StdEncoding.EncodeToString(wasm), "entry_points": []string{entryPoints()}})
	resp, raw, err := c.request(http.MethodPost, "/api/definitions", string(body))
	if err != nil {
		c.t.Fatalf("UNMEASURED: deploying the script guest: %v", err)
	}
	if resp.StatusCode/100 != 2 {
		c.t.Fatalf("UNMEASURED: deploying the script guest: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
}

func (c *swCtx) start(label string, sc scenario) (string, error) {
	body, _ := json.Marshal(map[string]any{"input": json.RawMessage(scriptInput(label, sc))})
	resp, raw, err := c.request(http.MethodPost, "/api/workflows/chaosscript/start", string(body))
	if err != nil {
		return "", err
	}
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("POST start: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.ID == "" {
		return "", fmt.Errorf("the start reply carried no run id: %s", strings.TrimSpace(string(raw)))
	}
	return out.ID, nil
}

func (c *swCtx) signal(id, name string) error {
	resp, raw, err := c.request(http.MethodPost, "/api/workflows/"+id+"/signal", fmt.Sprintf(`{"signal_name":%q,"payload":"{}"}`, name))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("POST signal: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (c *swCtx) arrival(label, op string, nth int, within time.Duration) (time.Time, bool) {
	for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		n := 0
		for _, r := range c.svc.requestsOf(label) {
			if r.Op == op && !r.Failed {
				n++
				if n == nth {
					return r.At, true
				}
			}
		}
	}
	return time.Time{}, false
}

// parked waits until the run is asleep and says on which path: "held" (residentRuns >= 1) or "suspended" (the instance row is ready, unassigned and due more than 2 s from now, which is
// parkedNow's definition: the wake-time clause tells a parked run from a ready-and-due one). A query error is returned, never swallowed: it would otherwise read as "not parked yet".
func (c *swCtx) parked(id string, within time.Duration) (path string, err error) {
	q := `SELECT count(*) FROM ` + c.d.instances + ` WHERE id = ` + c.d.ph1 + ` AND status = 'ready' AND assigned_to IS NULL AND next_wake_at > ` + c.d.nowPlus2s
	var lastErr error
	for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if n, ok := residentRuns(c.addr); ok && n >= 1 {
			return "held", nil
		}
		var n int
		if err := c.owner.QueryRowContext(context.Background(), q, id).Scan(&n); err != nil {
			lastErr = err
			continue
		}
		if n > 0 {
			return "suspended", nil
		}
	}
	if lastErr != nil {
		return "", fmt.Errorf("the parked query kept failing: %w", lastErr)
	}
	// Say what the row looked like, so a run that never parked is not read as slowness.
	var status string
	var assigned sql.NullString
	var wake, now string
	row := c.owner.QueryRowContext(context.Background(), `SELECT status, assigned_to, CAST(next_wake_at AS CHAR(40)), CAST(`+c.d.nowExpr+` AS CHAR(40)) FROM `+c.d.instances+` WHERE id = `+c.d.ph1, id)
	if err := row.Scan(&status, &assigned, &wake, &now); err != nil {
		var seen []string
		rows, qerr := c.owner.QueryContext(context.Background(), `SELECT id, status FROM `+c.d.instances)
		if qerr != nil {
			seen = append(seen, "listing error: "+qerr.Error())
		} else {
			defer rows.Close()
			for rows.Next() {
				var id2, st2 string
				if rows.Scan(&id2, &st2) == nil {
					seen = append(seen, id2+"="+st2)
				}
			}
		}
		return "", fmt.Errorf("the run %q did not park within %v, and its row could not be read: %w (instances in this database: %v)", id, within, err, seen)
	}
	return "", fmt.Errorf("the run did not park within %v: status=%s assigned_to=%q next_wake_at=%s now=%s", within, status, assigned.String, wake, now)
}

// done waits for the run to leave ready/running, bounded at 90 s.
func (c *swCtx) done(id string) bool {
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		resp, raw, err := c.request(http.MethodGet, "/api/workflows/"+id, "")
		if err != nil || resp.StatusCode/100 != 2 {
			continue
		}
		var out struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(raw, &out) == nil && out.Status != "" && out.Status != "ready" && out.Status != "running" {
			return true
		}
	}
	return false
}

// swSettles returns n+1 settles for a dialect with period W: index 0 is the discarded warm-up trial (7.6 s + u*W), index 1..n are one per stratum of width W/n, in a seeded random order.
// settle_i = 7.6 s + (pi(i) + u) * W/n, u in [0, 1) drawn once from the seed. The n kept settles span [7.6 + u*W/n, 7.6 + W - (1-u)*W/n]: a gap of W/n is split between the two ends, so the
// largest sample is a lower bound on the true tail.
func swSettles(seed int64, w time.Duration, n int) (settles []time.Duration, u float64) {
	r := rand.New(rand.NewSource(seed))
	u = r.Float64()
	perm := r.Perm(n)
	settles = append(settles, swSettleFloor+time.Duration(u*float64(w)))
	for i := 0; i < n; i++ {
		settles = append(settles, swSettleFloor+time.Duration((float64(perm[i])+u)*float64(w)/float64(n)))
	}
	return settles, u
}

type swTrial struct {
	i        int
	path     string
	settle   time.Duration
	latency  time.Duration
	excluded string
}

// swPhase is the instant of the signal within a period W of the top rung, past the last short rung at 7.5 s.
func swPhase(settle, w time.Duration) time.Duration {
	p := (settle - swFirstRungAt) % w
	if p < 0 {
		p += w
	}
	return p
}

func swPred(settle, w time.Duration) time.Duration { return w - swPhase(settle, w) }

func swMedian(ds []time.Duration) time.Duration { return benchMedian(ds) }

func swAbs(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// swFit tests whether the per-trial latencies follow the prediction P(settle): off = max(0, median(latency - P)) is the claim-time drift, which only ever makes a claim LATE (each query in an idle
// iteration pushes every later claim back), and the fit holds if median |latency - P - off| <= 0.3 s and the drift is within min(1 s, W/3). off is DERIVED (an inference from the sample, not a reading).
func swFit(trials []swTrial, w time.Duration) (fit, off, medP time.Duration, holds bool) {
	var diffs, preds []time.Duration
	for _, tr := range trials {
		diffs = append(diffs, tr.latency-swPred(tr.settle, w))
		preds = append(preds, swPred(tr.settle, w))
	}
	off = max(0, swMedian(diffs))
	var res []time.Duration
	for i := range trials {
		res = append(res, swAbs(diffs[i]-off))
	}
	fit = swMedian(res)
	medP = swMedian(preds)
	bound := min(swDriftBoundMax, w/3)
	return fit, off, medP, fit <= swFitTolerance && off <= bound
}

func swMS(d time.Duration) string { return fmt.Sprintf("%.1f", float64(d.Microseconds())/1000) }

func swSeed(t *testing.T) int64 {
	t.Helper()
	if v := os.Getenv("CLEAT_SW_SEED"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			t.Fatalf("UNMEASURED: CLEAT_SW_SEED=%q is not an integer: %v", v, err)
		}
		return n
	}
	return time.Now().UnixNano()
}

func swTrialCount(t *testing.T) int {
	t.Helper()
	if v := os.Getenv("CLEAT_SW_TRIALS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 3 {
			t.Fatalf("UNMEASURED: CLEAT_SW_TRIALS=%q is not an integer of at least 3", v)
		}
		return n
	}
	return 11
}

func TestBenchSignalWakeAcrossDialects(t *testing.T) {
	dialects := swDialects(t)
	seed := swSeed(t)
	n := swTrialCount(t)
	bin, wasm := build(t)
	sha := ""
	if out, err := exec.Command("git", "-C", tree(t), "rev-parse", "HEAD").Output(); err == nil {
		sha = strings.TrimSpace(string(out))
	}
	t.Logf("sw config tree=%s seed=%d trials=%d kept=%d guest=%s poll=500ms concurrency=1 resident-max-runs=0 await=%dms load_at_start=%.2f", sha, seed, n+1, n, guestLanguage(), swAwaitMs, benchLoad())
	for _, d := range dialects {
		d := d
		t.Run(d.name, func(t *testing.T) { swRun(t, d, bin, wasm, sha, seed, n) })
	}
}

func swRun(t *testing.T, d swDialect, bin string, wasm []byte, sha string, seed int64, n int) {
	db, workerDSN := swFreshDB(t, d)
	owner := swPin(t, d, db)
	svc := newService(t)
	addr := freeLoopbackAddr(t)
	w := swLaunch(t, d, bin, workerDSN, svc.srv.URL, addr)
	fail := func(format string, a ...any) {
		t.Helper()
		t.Fatalf(format+"\nworker log (last 40 lines):\n%s", append(a, swTailLines(w.output(), 40))...)
	}
	benchAwaitAPI(t, addr, w)
	c := &swCtx{t: t, addr: addr, key: swAPIKey(t, d, bin, workerDSN, w), client: &http.Client{Timeout: 30 * time.Second}, svc: svc, d: d, owner: owner, w: w, tag: fmt.Sprintf("%d", time.Now().Unix())}
	c.deploy(wasm)

	settles, u := swSettles(seed, d.period, n)
	sc := scenario{"sw_signal", []op{{Op: "call", Name: "A"}, {Op: "call", Name: "Z"}, {Op: "await_signal", Name: "go", Ms: swAwaitMs, Hit: "HIT", Miss: "MISS"}, {Op: "call", Name: "B"}}, nil}
	loadBefore := benchLoad()
	var kept []swTrial
	excluded := 0
	for i := 0; i <= n; i++ {
		label := fmt.Sprintf("sw-%s-%s-%d", c.tag, d.name, i)
		id, err := c.start(label, sc)
		if err != nil {
			fail("UNMEASURED: trial %d: start: %v", i, err)
		}
		if _, ok := c.arrival(label, "Z", 1, 120*time.Second); !ok {
			fail("UNMEASURED: trial %d: the guest never reached the wait (Z did not arrive within 120 s)", i)
		}
		path, err := c.parked(id, 60*time.Second)
		if err != nil {
			fail("UNMEASURED: trial %d: %v", i, err)
		}
		time.Sleep(settles[i])
		t0 := time.Now()
		if err := c.signal(id, "go"); err != nil {
			fail("UNMEASURED: trial %d: signal: %v", i, err)
		}
		tr := swTrial{i: i, path: path, settle: settles[i]}
		at, ok := c.arrival(label, "HIT", 1, 90*time.Second)
		if !ok {
			tr.excluded = "HIT did not arrive within 90 s"
		} else {
			tr.latency = at.Sub(t0)
			if !c.done(id) {
				fail("UNMEASURED: trial %d: the run did not finish after its signal", i)
			}
		}
		if tr.excluded == "" && path != "suspended" {
			tr.excluded = "path=" + path + ", not suspended"
		}
		line := fmt.Sprintf("sw dialect=%s tree=%s trial=%d path=%s settle=%ss", d.name, sha[:min(8, len(sha))], i, path, strconv.FormatFloat(settles[i].Seconds(), 'f', 3, 64))
		if d.period > 3*time.Second {
			line += fmt.Sprintf(" phase3=%ss pred3=%ss phase30=%ss pred30=%ss", swSec(swPhase(settles[i], 3*time.Second)), swSec(swPred(settles[i], 3*time.Second)), swSec(swPhase(settles[i], d.period)), swSec(swPred(settles[i], d.period)))
		} else {
			line += fmt.Sprintf(" phase3=%ss pred3=%ss", swSec(swPhase(settles[i], 3*time.Second)), swSec(swPred(settles[i], 3*time.Second)))
		}
		switch {
		case tr.excluded != "":
			line += " EXCLUDED(" + tr.excluded + ")"
			if i > 0 {
				excluded++
			}
		default:
			line += fmt.Sprintf(" latency=%ss", swSec(tr.latency))
			if i == 0 {
				line += " discarded(warm-up)"
			}
		}
		t.Log(line)
		if i > 0 && tr.excluded == "" {
			kept = append(kept, tr)
		}
	}
	loadAfter := benchLoad()
	swSummary(t, d, sha, seed, u, n, excluded, kept, loadBefore, loadAfter)
}

func swSec(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', 3, 64) }

func swSummary(t *testing.T, d swDialect, sha string, seed int64, u float64, n, excluded int, kept []swTrial, loadBefore, loadAfter float64) {
	t.Helper()
	if len(kept) == 0 {
		t.Errorf("sw summary dialect=%s tree=%s seed=%d late=UNMEASURED (no trial kept: %d excluded)", d.name, sha[:min(8, len(sha))], seed, excluded)
		return
	}
	var lat []time.Duration
	for _, tr := range kept {
		lat = append(lat, tr.latency)
	}
	s := benchSorted(lat)
	p50 := benchMedian(lat)
	line := fmt.Sprintf("sw summary dialect=%s tree=%s seed=%d u=%.4f n=%d kept=%d excluded=%d p50=%sms p95=%sms max=%sms (p95 is the maximum at this n)",
		d.name, sha[:min(8, len(sha))], seed, u, n, len(kept), excluded, swMS(p50), swMS(benchPercentile(s, 0.95)), swMS(s[len(s)-1]))
	type fitRow struct {
		name       string
		w          time.Duration
		fit, off   time.Duration
		medP       time.Duration
		holds, big bool
	}
	var rows []fitRow
	periods := []time.Duration{3 * time.Second}
	if d.period > 3*time.Second {
		periods = append(periods, d.period)
	}
	for _, w := range periods {
		fit, off, medP, holds := swFit(kept, w)
		rows = append(rows, fitRow{name: fmt.Sprintf("%.0f", w.Seconds()), w: w, fit: fit, off: off, medP: medP, holds: holds, big: medP >= swGateLate})
		line += fmt.Sprintf(" fit%s=%sms off%s=%sms(DERIVED claim-time drift) pred%s_median=%sms holds%s=%v", rows[len(rows)-1].name, swMS(fit), rows[len(rows)-1].name, swMS(off), rows[len(rows)-1].name, swMS(medP), rows[len(rows)-1].name, holds)
	}
	a := p50 >= swGateLate
	b := false
	for _, r := range rows {
		if r.holds && r.big {
			b = true
		}
	}
	gate := map[[2]bool]string{{true, true}: "a+b", {true, false}: "a", {false, true}: "b", {false, false}: "none"}[[2]bool{a, b}]
	late := "no"
	if a || b {
		late = "yes"
	}
	line += fmt.Sprintf(" load_before=%.2f load_after=%.2f late=%s gate=%s", loadBefore, loadAfter, late, gate)
	t.Log(line)
}

// swTailLines is the last n lines of s (tail in chaos_test.go counts bytes).
func swTailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// swPin returns one connection that stays checked out for the test. On SQL Server the instance table is under a row-level security policy keyed on SESSION_CONTEXT('tenant_id'), so a bare
// owner connection reads ZERO rows (even as sa): an empty answer there reads as "not parked yet". The tenant is set on this connection once, as the engine's own pooled connections do
// (engine/mssql_store.go, applyTenantSessionContext), and the connection is pinned because a pool resets the session context when it hands a connection out again. MySQL keeps each tenant's
// instances in a database of its own (cleat_<tenant uuid>, named in swDialect.instances) and needs nothing here.
func swPin(t *testing.T, d swDialect, db *sql.DB) *sql.Conn {
	t.Helper()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatalf("UNMEASURED: pinning an owner connection on %s: %v", d.name, err)
	}
	t.Cleanup(func() { conn.Close() })
	if d.name == "mssql" {
		if _, err := conn.ExecContext(context.Background(), "EXEC sp_set_session_context @key=N'tenant_id', @value=N'"+defaultTenant+"'"); err != nil {
			t.Fatalf("UNMEASURED: setting the tenant on the owner connection on mssql: %v", err)
		}
	}
	return conn
}
