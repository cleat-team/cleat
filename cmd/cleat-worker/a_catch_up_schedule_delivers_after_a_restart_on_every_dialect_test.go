package main

// cleat#4133, on the real binary: a worker that was down across several minute boundaries restarts, and a `catch_up` schedule must deliver what it missed, in
// time. The port test that reported this (dbos-transact-py on SQL Server, `test_a_schedule_set_to_catch_up_delivers_what_it_missed`) allows 40 s from the restart
// to the first delivery, and timed out on that leg only.
//
// The test is also the INSTRUMENT: it times every stage from the restart to the run's completion, per dialect, from the worker's own log and the HTTP API, and
// prints them on every outcome. `-v` shows the table on a pass. The stages, relative to the restarted worker's `/healthz` going 200 (H):
//
//	F  the "Scheduler: fired schedule" line for the catch_up schedule (the schedule loop's first tick creates the run and advances the schedule)
//	D  the "claimed workflow" line for that run id (the dispatch loop picked it up)
//	C  the run's status is done, first seen by a 100 ms poll of GET /api/workflows/{id}
//
// `D - F` is the dispatch wait. It is NOT asserted to be non-negative: on PostgreSQL the run's NOTIFY can wake the dispatch loop before the scheduler logs the
// firing. Attribution is by run id, because both schedules share one definition.
//
// What it measured (2027-01-01, one shared host at load average about 160; SQL Server amd64-emulated, so compare stages across dialects, not with CI): the schedule loop fires
// on time on every dialect (F about 15 s). On SQL Server the run then waits about 23 s for the dispatch loop's idle ladder (D-F), because SQL Server has no NOTIFY and the loop's
// sleep had reached --idle-pass-period (30 s) by the time the run existed; PostgreSQL's NOTIFY and MySQL's per-tick ladder claimed it within about 1.5 s. So the first delivery
// completed about 39 to 49 s after the restart on SQL Server, against the port test's 40 s. That was measured before cleat#4133's fix: scheduleLoop now wakes this worker's idle
// dispatch loop after it creates the run (as cleat#4507 does for a signal), which took D-F on SQL Server to about 1 s. Both bounds are asserted: D-F at most 5 s, and the first
// delivery within the port's 40 s. D-F is the deterministic one: without the wake the measured minimum on SQL Server was 22.32 s, while the 40 s bound alone was met by 2 of 6 runs
// without it (38.87 s and 39.1 s). The rest holds on any correct worker: the first firing is on time, both backlog instants complete within the port's 75 s drain, and the skip
// schedule delivers none of its backlog. To re-derive: read the stage table from `go test -v` with only one dialect's DSN set.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// catchUpLogLine is the subset of the worker's JSON log the stages are read from.
type catchUpLogLine struct {
	Time        time.Time `json:"time"`
	Level       string    `json:"level"`
	Msg         string    `json:"msg"`
	Schedule    string    `json:"schedule"`
	WorkflowID  string    `json:"workflow_id"`
	ScheduledAt string    `json:"scheduled_at"`
	Error       any       `json:"error"`
}

func parseCatchUpLog(s string) []catchUpLogLine {
	var out []catchUpLogLine
	for _, l := range strings.Split(s, "\n") {
		var rec catchUpLogLine
		if strings.HasPrefix(l, "{") && json.Unmarshal([]byte(l), &rec) == nil && rec.Msg != "" {
			out = append(out, rec)
		}
	}
	return out
}

// catchUpWorker is one running worker process and the HTTP client that talks to it.
type catchUpWorker struct {
	cmd     *exec.Cmd
	out     *syncBuffer
	exited  chan struct{}
	base    string
	start   time.Time
	healthy time.Time // when /healthz first answered 200
}

func startCatchUpWorker(t *testing.T, bin, driver, appDSN, ownerDSN string, extra ...string) *catchUpWorker {
	t.Helper()
	args := append([]string{"--driver=" + driver, "--db=" + appDSN, "--migrate-db=" + ownerDSN, "--api-addr=127.0.0.1:0", "--log-level=debug"}, extra...)
	w := &catchUpWorker{cmd: exec.Command(bin, args...), out: &syncBuffer{}, exited: make(chan struct{})}
	w.cmd.Env = os.Environ()
	w.cmd.Stdout, w.cmd.Stderr = w.out, w.out
	w.start = time.Now()
	if err := w.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = w.cmd.Wait(); close(w.exited) }()
	t.Cleanup(func() { w.kill() })
	httpc := &http.Client{Timeout: 5 * time.Second}
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		select {
		case <-w.exited:
			t.Fatalf("worker exited before it was healthy:\n%s", tail(w.out.String(), 4000))
		default:
		}
		if a := boundAPIAddr(w.out.String()); a != "" {
			w.base = "http://" + a
			if resp, err := httpc.Get(w.base + "/healthz"); err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					w.healthy = time.Now()
					return w
				}
			}
		}
	}
	t.Fatalf("worker not healthy in 90s:\n%s", tail(w.out.String(), 4000))
	return nil
}

// stop is SIGTERM, then SIGKILL after 10 s: what the port harness does between the fixture's schedule creation and the outage.
func (w *catchUpWorker) stop() {
	select {
	case <-w.exited:
		return
	default:
	}
	_ = w.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-w.exited:
	case <-time.After(10 * time.Second):
		w.kill()
	}
}

func (w *catchUpWorker) kill() {
	select {
	case <-w.exited:
		return
	default:
	}
	_ = w.cmd.Process.Kill()
	<-w.exited
}

func TestACatchUpScheduleDeliversAfterARestartOnEveryDialect(t *testing.T) {
	dialects := []deployDialect{
		{"postgres", "CLEAT_TEST_POSTGRES", "postgres"},
		{"mysql", "CLEAT_TEST_MYSQL", "mysql"},
		{"mssql", "CLEAT_TEST_MSSQL", "sqlserver"},
	}
	any := false
	for _, c := range dialects {
		any = any || c.admin() != ""
	}
	var bin string
	var wasmBytes []byte
	if any {
		repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
		if err != nil {
			t.Fatal(err)
		}
		bin = filepath.Join(t.TempDir(), "cleat-worker")
		build := exec.Command("go", "build", "-o", bin, "./cmd/cleat-worker")
		build.Dir = repoRoot
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("go build: %v\n%s", err, out)
		}
		wasmDir := t.TempDir()
		cb := exec.Command("go", "run", "./cmd/cleat", "build", "--target", "go", "-o", wasmDir, "./testdata/hello")
		cb.Dir = repoRoot
		if out, err := cb.CombinedOutput(); err != nil {
			t.Fatalf("cleat build: %v\n%s", err, out)
		}
		files, _ := filepath.Glob(filepath.Join(wasmDir, "*.wasm"))
		if len(files) != 1 {
			t.Fatalf("PRECONDITION FAILED: cleat build produced %d .wasm files, want 1", len(files))
		}
		wasmBytes, _ = os.ReadFile(files[0])
	}
	for _, c := range dialects {
		t.Run(c.name, func(t *testing.T) {
			if c.admin() == "" {
				t.Skipf("%s not set", c.env)
			}
			runCatchUpAfterRestart(t, c, bin, wasmBytes)
		})
	}
}

func runCatchUpAfterRestart(t *testing.T, c deployDialect, bin string, wasmBytes []byte) {
	const tenant = "00000000-0000-0000-0000-000000000000"
	ownerDSN, owner := deployScratch(t, c)
	// runWorker's 2-minute bound is shorter than MySQL's migration under load here (measured 99 s to 182 s on a host at load average 160), so this runs it with its own.
	migCtx, migCancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer migCancel()
	if o, err := exec.CommandContext(migCtx, bin, "--driver="+c.name, "--db="+ownerDSN, "--migrate-only").CombinedOutput(); err != nil {
		t.Fatalf("--migrate-only failed (%v):\n%s", err, tail(string(o), 3000))
	}
	appDSN := appRoleDSNFor(t, c, owner, ownerDSN)
	code, minted := runWorker(t, bin, nil, "--driver="+c.name, "--db="+ownerDSN, "--generate-api-key", tenant)
	if code != 0 {
		t.Fatalf("--generate-api-key exited %d:\n%s", code, minted)
	}
	m := regexp.MustCompile(`(?m)^Key:\s*(\S+)`).FindStringSubmatch(minted)
	if m == nil {
		t.Fatalf("PRECONDITION FAILED: no `Key:` line in the mint output")
	}
	apiKey := m[1]
	httpc := &http.Client{Timeout: 10 * time.Second}
	do := func(w *catchUpWorker, method, path, body string) (int, string) {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, _ := http.NewRequest(method, w.base+path, rd)
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpc.Do(req)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(b))
	}
	mustDo := func(w *catchUpWorker, method, path, body string, want ...int) string {
		t.Helper()
		s, b := do(w, method, path, body)
		for _, x := range want {
			if s == x {
				return b
			}
		}
		t.Fatalf("PRECONDITION FAILED: %s %s = %d %s", method, path, s, b)
		return ""
	}

	// MySQL keeps a tenant's rows in a DATABASE of its own that outlives the scratch database (cleat_<tenant>), so a schedule left by an earlier run would be fired by this
	// run's worker and would make the create below a 409. The rows are removed before and after, by name.
	schedTable := "workflow_schedules"
	if c.name == "mysql" {
		schedTable = "`" + engine.MySQLTenantDatabaseName(tenant) + "`.workflow_schedules"
		clean := func() {
			_, _ = owner.Exec("DELETE FROM " + schedTable + " WHERE name IN ('catch-up-4133','skip-4133')")
		}
		clean()
		t.Cleanup(clean)
	}

	// Worker A: deploy the guest and create the two schedules, as the port's fixture does before its outage.
	a := startCatchUpWorker(t, bin, c.name, appDSN, ownerDSN)
	pl, _ := json.Marshal(map[string]string{"name": "hello", "wasm_bytes_base64": base64.StdEncoding.EncodeToString(wasmBytes)})
	mustDo(a, "POST", "/api/definitions", string(pl), http.StatusCreated, http.StatusOK)
	const catchUp, skip = "catch-up-4133", "skip-4133"
	for name, policy := range map[string]string{catchUp: "catch_up", skip: "skip"} {
		body, _ := json.Marshal(map[string]any{"name": name, "cron": "* * * * *", "def_name": "hello", "entry_point": "Greet", "input": "port", "misfire_policy": policy})
		mustDo(a, "POST", "/api/schedules", string(body), http.StatusCreated, http.StatusOK)
	}
	schedules := func(w *catchUpWorker) map[string]ScheduleWire {
		t.Helper()
		var list []ScheduleWire
		if err := json.Unmarshal([]byte(mustDo(w, "GET", "/api/schedules", "", http.StatusOK)), &list); err != nil {
			t.Fatalf("decoding the schedule list: %v", err)
		}
		got := map[string]ScheduleWire{}
		for _, s := range list {
			got[s.Name] = s
		}
		return got
	}
	for _, name := range []string{catchUp, skip} {
		if s, ok := schedules(a)[name]; !ok || !s.NextRunAt.After(time.Now()) {
			t.Fatalf("PRECONDITION FAILED: schedule %q = %+v (present %v); want next_run_at in the future", name, s, ok)
		}
	}
	a.stop()

	// The outage. The port sleeps 135 s across three minute boundaries; this moves both rows back to the same place instead, so the restart finds three missed
	// instants (the minute floor minus two, minus one, and the floor) without waiting. The clock arithmetic is the database's own, so no Go time is bound.
	var backdate string
	switch c.name {
	case "postgres":
		backdate = `UPDATE ` + schedTable + ` SET next_run_at = date_trunc('minute', now()) - interval '2 minutes' WHERE name IN ('` + catchUp + `','` + skip + `')`
	case "mysql":
		backdate = "UPDATE " + schedTable + " SET next_run_at = DATE_SUB(DATE_FORMAT(NOW(6), '%Y-%m-%d %H:%i:00'), INTERVAL 2 MINUTE) WHERE name IN ('" + catchUp + "','" + skip + "')"
	default:
		backdate = `UPDATE ` + schedTable + ` SET next_run_at = DATEADD(minute, -2, DATEADD(minute, DATEDIFF(minute, 0, SYSUTCDATETIME()), 0)) WHERE name IN ('` + catchUp + `','` + skip + `')`
	}
	// SQL Server filters by SESSION_CONTEXT even for the owner login, so the statement runs on one pinned connection that has the tenant set (0 rows otherwise).
	conn, err := owner.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if c.name == "mssql" {
		if _, err := conn.ExecContext(context.Background(), `EXEC sp_set_session_context @key = N'tenant_id', @value = N'00000000-0000-0000-0000-000000000000'`); err != nil {
			t.Fatalf("setting the tenant on the owner connection: %v", err)
		}
	}
	res, err := conn.ExecContext(context.Background(), backdate)
	if err != nil {
		t.Fatalf("backdating the schedules: %v", err)
	}
	if n, _ := res.RowsAffected(); n != 2 {
		var rows []string
		if rs, qerr := conn.QueryContext(context.Background(), `SELECT name FROM `+schedTable); qerr == nil {
			for rs.Next() {
				var nm string
				_ = rs.Scan(&nm)
				rows = append(rows, nm)
			}
			rs.Close()
		}
		t.Fatalf("PRECONDITION FAILED: backdating touched %d rows, want 2 (the table holds %q)", n, rows)
	}

	// Worker B: the restart. Default idle flags, as the port's worker runs.
	b := startCatchUpWorker(t, bin, c.name, appDSN, ownerDSN)
	H := b.healthy
	rel := func(x time.Time) string { return fmt.Sprintf("%6.2fs", x.Sub(H).Seconds()) }
	t.Logf("[%s] worker B: process start -> /healthz 200 took %.2fs", c.name, H.Sub(b.start).Seconds())

	type firing struct {
		run, scheduledAt string
		F, D, C, R       time.Time
	}
	firings := map[string]*firing{}
	var order []string
	var skipAdvancedAt time.Time
	var skipNext time.Time
	var skipMovedAt time.Time
	// skipMoveBound is how long after the logged tick the row may be first seen moved. The schedule loop ticks every 15 s, so a claim that failed on
	// the logged tick and was redone by the next one lands about 15 s later and must fail the control; a claim that committed on the logged tick is seen
	// within a poll or two. 5 s separates them with a wide margin on both sides.
	const skipMoveBound = 5 * time.Second
	observe := func() {
		// D is attributed by run id in a second pass, so it does not depend on which line the log wrote first: on PostgreSQL the run's NOTIFY can make the dispatch
		// loop log "claimed workflow" before the schedule loop logs the firing, and a zero D must mean the run was never claimed.
		lines := parseCatchUpLog(b.out.String())
		for _, l := range lines {
			if l.Msg == "Scheduler: fired schedule" && l.Schedule == catchUp {
				if _, ok := firings[l.WorkflowID]; !ok {
					firings[l.WorkflowID] = &firing{run: l.WorkflowID, scheduledAt: l.ScheduledAt, F: l.Time}
					order = append(order, l.WorkflowID)
				}
			}
		}
		for _, l := range lines {
			if l.Msg == "claimed workflow" {
				if f, ok := firings[l.WorkflowID]; ok && f.D.IsZero() {
					f.D = l.Time
				}
			}
		}
		if skipAdvancedAt.IsZero() {
			for _, l := range parseCatchUpLog(b.out.String()) {
				if l.Msg == "Scheduler: misfire policy is skip; not delivering the backlog" && l.Schedule == skip {
					skipAdvancedAt = l.Time
				}
			}
		}
		// The control: read the skip schedule's next_run_at right after the tick that advanced it, not at the end of the run. The worker logs the
		// "misfire policy is skip" line BEFORE it calls ClaimDueSchedule (setup.go), so a read made the moment the line appears can still see the old,
		// past instant. Keep re-reading, on every observe(), until the row has moved past the logged tick; the row is then read within one 100 ms poll of the
		// advance. If it never moves, the last value read is what the assertion reports. The time the move is first seen is kept and bounded
		// by skipMoveBound in the assertion, so a tick-1 claim that failed and was redone by tick 2 (15 s later) is not read as "right then".
		if !skipAdvancedAt.IsZero() && !skipNext.After(skipAdvancedAt) {
			skipNext = schedules(b)[skip].NextRunAt
			if skipNext.After(skipAdvancedAt) {
				skipMovedAt = time.Now()
			}
		}
		for _, id := range order {
			f := firings[id]
			if f.R.IsZero() || f.C.IsZero() {
				s, body := do(b, "GET", "/api/workflows/"+id, "")
				if s == http.StatusOK {
					if f.R.IsZero() {
						f.R = time.Now()
					}
					var wf struct {
						Status string `json:"status"`
					}
					_ = json.Unmarshal([]byte(body), &wf)
					if (wf.Status == "done" || wf.Status == "completed") && f.C.IsZero() {
						f.C = time.Now()
					}
				}
			}
		}
	}

	// The port's own bounds: 40 s to the first delivery, 75 s in all for the second instant. Wait for both completions, up to the larger.
	// D-F is bounded at 5 s here: the wake after the claim makes it about 1 s on SQL Server, and MySQL's per-tick ladder caps it at 3 s without one.
	const firstTickSeconds, drainSeconds, firstFiringSeconds, dispatchWaitSeconds = 40, 75, 20, 5
	deadline := H.Add(drainSeconds * time.Second)
	for time.Now().Before(deadline) {
		observe()
		done := 0
		for _, id := range order {
			if !firings[id].C.IsZero() {
				done++
			}
		}
		if done >= 2 && !skipAdvancedAt.IsZero() && skipNext.After(skipAdvancedAt) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	observe()

	// The stage table, printed on every outcome.
	table := &strings.Builder{}
	fmt.Fprintf(table, "[%s] stages relative to /healthz 200 (H); D-F may be negative (a NOTIFY can wake dispatch before the firing is logged)\n", c.name)
	for i, id := range order {
		f := firings[id]
		fmt.Fprintf(table, "  firing %d run=%s scheduled_at=%s\n    F=%s  D=%s  C=%s  (D-F=%s, C-D=%s)  first-seen-by-API R=%s\n", i+1, id, f.scheduledAt,
			rel(f.F), stageOrNone(f.D, H), stageOrNone(f.C, H), diffOrNone(f.D, f.F), diffOrNone(f.C, f.D), stageOrNone(f.R, H))
	}
	fmt.Fprintf(table, "  skip schedule: advanced at %s, row first seen moved at %s, next_run_at right after = %s\n", stageOrNone(skipAdvancedAt, H), stageOrNone(skipMovedAt, H), skipNext.UTC().Format(time.RFC3339))
	var problems []string
	for _, l := range parseCatchUpLog(b.out.String()) {
		if l.Level == "ERROR" || l.Level == "WARN" || strings.Contains(l.Msg, "failed to start workflow") || strings.Contains(l.Msg, "definition not found") ||
			strings.Contains(l.Msg, "no store for") || strings.Contains(l.Msg, "claim error") || strings.Contains(l.Msg, "another worker advanced") {
			problems = append(problems, fmt.Sprintf("%s %s %s %v", rel(l.Time), l.Level, l.Msg, l.Error))
		}
	}
	sort.Strings(problems)
	for _, p := range problems {
		fmt.Fprintf(table, "  log: %s\n", p)
	}
	t.Log("\n" + table.String())

	// Assertions. The two that separate a late dispatch (D-F, and the port's 40 s) were added with cleat#4133's fix.
	if len(order) == 0 {
		t.Fatalf("the catch_up schedule never fired within %ds of H\n%s\n--- worker tail ---\n%s", drainSeconds, table, tail(b.out.String(), 3000))
	}
	first := firings[order[0]]
	// F is the schedule loop's own doing: its first tick is 15 s after the loop starts (main.go's scheduleInterval). 20 s leaves 5 s for startup and the due read.
	if first.F.Sub(H) > firstFiringSeconds*time.Second {
		t.Errorf("the catch_up schedule first fired at %s; the schedule loop's first tick is 15 s after launch and the bound is %ds\n%s", rel(first.F), firstFiringSeconds, table)
	}
	if first.C.IsZero() {
		t.Errorf("the first catch-up run never completed within %ds of H\n%s", drainSeconds, table)
	}
	// The dispatch wait. Measured before the fix (2027-01-01), a SQL Server worker waited 22.3 to 23.8 s here for the dispatch loop's idle ladder (6 of 6 runs over 5 s);
	// PostgreSQL's NOTIFY and MySQL's per-tick fallback (idle sleep capped at 3 s; D-F 1.57 s) did not. A negative D-F (a NOTIFY before the firing is logged) passes.
	if !first.C.IsZero() || !first.D.IsZero() {
		if first.D.IsZero() {
			t.Errorf("the first catch-up run was never claimed by the dispatch loop (no \"claimed workflow\" line for run %s)\n%s", first.run, table)
		} else if wait := first.D.Sub(first.F); wait > dispatchWaitSeconds*time.Second {
			t.Errorf("the first catch-up run waited %.2fs between its firing and its claim, more than %ds: it waited for the dispatch loop's idle ladder; scheduleLoop must wake it (cleat#4133)\n%s",
				wait.Seconds(), dispatchWaitSeconds, table)
		}
	}
	// The port's own bound on the first delivery (cleat#4133).
	if !first.C.IsZero() && first.C.Sub(H) > firstTickSeconds*time.Second {
		t.Errorf("the first delivery completed %.2fs after H; the port test allows %ds (dispatch wait D-F = %s)\n%s", first.C.Sub(H).Seconds(), firstTickSeconds, diffOrNone(first.D, first.F), table)
	}
	if len(order) < 2 || firings[order[1]].C.IsZero() {
		t.Errorf("a second catch-up firing did not complete within %ds of H\n%s", drainSeconds, table)
	}
	if skipAdvancedAt.IsZero() || !skipNext.After(skipAdvancedAt) {
		t.Errorf("CONTROL: the skip schedule must log its misfire skip and be moved to a future instant right then (advanced at %s, next_run_at %s)\n%s",
			stageOrNone(skipAdvancedAt, H), skipNext.UTC().Format(time.RFC3339), table)
	} else if lag := skipMovedAt.Sub(skipAdvancedAt); lag > skipMoveBound {
		t.Errorf("CONTROL: the skip schedule's row moved %.2fs after the tick that logged the skip, more than %s; a claim that failed on that tick and was redone by the next would read this way\n%s",
			lag.Seconds(), skipMoveBound, table)
	}
	for _, l := range parseCatchUpLog(b.out.String()) {
		if l.Msg == "Scheduler: fired schedule" && l.Schedule == skip {
			// A skip firing is legal only for an instant AFTER the backlog: once tick 1 moves the row to the next boundary, a later tick fires it on time.
			if at, err := time.Parse(time.RFC3339, l.ScheduledAt); err != nil || !at.After(skipAdvancedAt) {
				t.Errorf("CONTROL: the skip schedule delivered a backlog instant %s (run %s)", l.ScheduledAt, l.WorkflowID)
			}
		}
	}
}

func stageOrNone(x, H time.Time) string {
	if x.IsZero() {
		return "  none "
	}
	return fmt.Sprintf("%6.2fs", x.Sub(H).Seconds())
}

func diffOrNone(a, b time.Time) string {
	if a.IsZero() || b.IsZero() {
		return "none"
	}
	return fmt.Sprintf("%.2fs", a.Sub(b).Seconds())
}
