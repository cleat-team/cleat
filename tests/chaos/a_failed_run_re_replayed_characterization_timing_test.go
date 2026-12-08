//go:build chaos && timing

package chaos

// cleat#4535: what `re-replay` does to a run that FAILED AFTER ITS GUEST RAN, which the issue says is the operation's usual use and did not measure.
//
// Four cases on PostgreSQL, black box: a real cleat-worker started with --enable-admin-api, a real database, the harness's recording service.
// A3d is the issue's own device (a stored checksum corrupted, then restored) and is the known-positive: if it does not reproduce the issue's
// `expected call, got admin_action`, the other three measured on a moved base. A3a is a run that failed on a recorded call error. A3b is a run an
// administrator force-failed while it was suspended in an await. A3c is built to be a run the wall-clock ceiling stops while a call is in flight; on this head the call completes first (MEASURED, see the A3c test), so its re-replay leg is UNMEASURED.
//
// THESE ARE CHARACTERIZATION TESTS, NOT ENDORSEMENTS. The A3d, A3a and A3b pins assert what re-replay does TODAY. Before the fix for #4535 A3d and A3b pinned a failure that persisted; the fix
// changed them deliberately (see the pins), and A3a still pins the recorded call error replaying. Each pin says which sha it was measured on. A repetition that could not reach the state it
// measures reports UNMEASURED, with the reason, and FAILS: it is never a skip and never a pass. ONE EXCEPTION, declared on the A3c test: its
// all-miss outcome pins the wall-clock ceiling (rrPinCeiling), not re-replay, and logs the re-replay leg as UNMEASURED without failing.
//
// Every repetition gets a fresh queue and a fresh worker, three repetitions per case, and the table of all of them is logged (rrTable) so it can be
// copied verbatim. The admin API key is the test's own and is never printed.

import (
	"bytes"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	rrReps       = 3
	rrAwait      = 60 * time.Second
	rrPark       = 30 * time.Second
	rrHourMs     = 3_600_000
	rrSlowMs     = 20_000
	rrCeiling    = "5s"
	rrInstanceTO = "2s"
)

// rrHistRow is one event_history row. Pending is the write-ahead-intent state: intent_at set and checksum NULL, which is what ReReplay refuses on (READ: engine/callintent.go isPendingIntent, checked in engine/admin_ops.go ReReplay).
type rrHistRow struct {
	Step              int
	Type, Service, Op string
	Err, Pending      bool
}

func (r rrHistRow) String() string {
	s := fmt.Sprintf("%d:%s", r.Step, r.Type)
	if r.Op != "" {
		s += " " + r.Service + "." + r.Op
	}
	if r.Err {
		s += " err"
	}
	if r.Pending {
		s += " PENDING"
	}
	return s
}

func rrHistory(t *testing.T, db *sql.DB, run string) []rrHistRow {
	t.Helper()
	rs, err := db.Query(`SELECT step, event_type, coalesce(service,''), coalesce(operation,''), error IS NOT NULL,
		(intent_at IS NOT NULL AND checksum IS NULL) FROM event_history WHERE workflow_id = $1 ORDER BY step`, run)
	if err != nil {
		t.Fatalf("UNMEASURED: reading the history of %s: %v", run, err)
	}
	defer rs.Close()
	var out []rrHistRow
	for rs.Next() {
		var r rrHistRow
		if err := rs.Scan(&r.Step, &r.Type, &r.Service, &r.Op, &r.Err, &r.Pending); err != nil {
			t.Fatalf("UNMEASURED: scanning the history of %s: %v", run, err)
		}
		out = append(out, r)
	}
	if err := rs.Err(); err != nil {
		t.Fatalf("UNMEASURED: reading the history of %s: %v", run, err)
	}
	return out
}

func rrHistString(rows []rrHistRow) string {
	var s []string
	for _, r := range rows {
		s = append(s, r.String())
	}
	return strings.Join(s, " | ")
}

func rrGeneration(t *testing.T, db *sql.DB, run string) int64 {
	t.Helper()
	var g int64
	if err := db.QueryRow(`SELECT generation FROM workflow_leases WHERE id = $1`, run).Scan(&g); err != nil {
		t.Fatalf("UNMEASURED: reading the lease generation of %s: %v", run, err)
	}
	return g
}

// rrReply is one admin call's outcome. Engine is true only for 200 and 409 (an answer from the admin operation itself): a 404 or 400 from a
// misconfigured harness (route off, wrong id, missing X-Confirm) is not a finding about the engine and makes the repetition UNMEASURED.
type rrReply struct {
	Action string
	Code   int
	Body   string
	Engine bool
	Why    string
}

var rrDetail = regexp.MustCompile(`"(status|detail)":"([^"]*)"`)

// Short is "<action> <code> <status-or-detail>", the part of a reply that is pinned (not the whole body, which names the run and generation).
func (r rrReply) Short() string {
	s := fmt.Sprintf("%s %d", r.Action, r.Code)
	if m := rrDetail.FindStringSubmatch(r.Body); m != nil {
		s += " " + m[2]
	}
	return s
}

func rrAdmin(addr, key, action, path, confirm, body string) rrReply {
	rep := rrReply{Action: action}
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+path, bytes.NewBufferString(body))
	if err != nil {
		rep.Why = "building the request: " + err.Error()
		return rep
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Confirm", confirm)
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		rep.Why = "transport error: " + err.Error()
		return rep
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	rep.Code = resp.StatusCode
	rep.Body = rrRedact(strings.TrimSpace(string(raw)), key)
	switch resp.StatusCode {
	case 200, 409:
		rep.Engine = true
	case 404:
		rep.Why = "404: the admin route is not served, or the id is unknown (a harness fault, not a finding)"
	case 400:
		rep.Why = "400: X-Confirm or the body was refused (a harness fault, not a finding)"
	default:
		rep.Engine = true // an unclassified server fault: reported, and never silently pinned as expected
	}
	return rep
}

func rrReReplay(t *testing.T, env *env, addr, key, run string) rrReply {
	gen := rrGeneration(t, env.db, run)
	return rrAdmin(addr, key, "re-replay", "/api/admin/instances/"+run+"/re-replay", "re-replay", fmt.Sprintf(`{"generation":%d}`, gen))
}

func rrForceFail(t *testing.T, env *env, addr, key, run, msg string) rrReply {
	gen := rrGeneration(t, env.db, run)
	return rrAdmin(addr, key, "force-fail", "/api/admin/instances/"+run+"/force-fail", "force-fail", fmt.Sprintf(`{"generation":%d,"error_message":%q}`, gen, msg))
}

func rrResolve(addr, key, run string, step int, response string) rrReply {
	return rrAdmin(addr, key, "resolve", fmt.Sprintf("/api/admin/instances/%s/steps/%d/resolve", run, step), "resolve-step", fmt.Sprintf(`{"response":%q}`, response))
}

func rrRedact(s, key string) string {
	if key == "" {
		return s
	}
	return strings.ReplaceAll(s, key, "<key>")
}

// rrCount is the requests the recording service answered success, and the ones it failed on purpose, for one op of one run. A delayed request is
// recorded on ARRIVAL (service_test.go), so SLOW=1 means it arrived, not that its effect completed.
func rrCount(svc *service, run, op string) (ok, failed int) {
	for _, r := range svc.requestsOf(run) {
		if r.Op != op {
			continue
		}
		if r.Failed {
			failed++
		} else {
			ok++
		}
	}
	return
}

// rrCalls renders the service's view for the script's own op names in script order, so an op never requested prints as zero: "A=1 B=1 C=0+2f D=0".
// Ops the service saw that are not named are appended, so nothing is hidden.
func rrCalls(svc *service, run string, names ...string) string {
	seen := map[string]bool{}
	var out []string
	one := func(n string) {
		ok, f := rrCount(svc, run, n)
		s := fmt.Sprintf("%s=%d", n, ok)
		if f > 0 {
			s += fmt.Sprintf("+%df", f)
		}
		out = append(out, s)
	}
	for _, n := range names {
		seen[n] = true
		one(n)
	}
	for _, r := range svc.requestsOf(run) {
		if !seen[r.Op] {
			seen[r.Op] = true
			one(r.Op)
		}
	}
	return strings.Join(out, " ")
}

func rrTerminal(s string) bool {
	switch s {
	case "done", "failed", "terminated", "dead_lettered":
		return true
	}
	return false
}

// rrCase is one repetition's worker, queue and run.
type rrCase struct {
	env            *env
	w              *worker
	addr, key, run string
	queue          string
	names          []string // the script's own op names, for rrCalls
}

func rrStart(t *testing.T, env *env, key *string, tag string, rep int, ops []op, extra ...string) *rrCase {
	t.Helper()
	id := fmt.Sprintf("chaos-rr-%s-%d-%d", tag, rep, time.Now().UnixNano())
	c := &rrCase{env: env, addr: freeLoopbackAddr(t), queue: id, run: id}
	deploy(t, env.db, env.wasm, c.queue)
	args := append([]string{"--api-addr", c.addr, "--enable-admin-api"}, residencyOff...)
	args = append(args, extra...)
	c.w = startWorker(t, env.bin, c.queue, env.svc.srv.URL, args...)
	// READ (cmd/cleat-worker): /readyz answers 200 once the worker serves its API; no fixed sleep.
	var last string
	for deadline := time.Now().Add(rrAwait); ; time.Sleep(100 * time.Millisecond) {
		select {
		case <-c.w.exited:
			t.Fatalf("UNMEASURED: the worker exited before its API answered: %s", c.w.exitReason())
		default:
		}
		resp, err := (&http.Client{Timeout: 20 * time.Second}).Get("http://" + c.addr + "/readyz")
		if err == nil {
			resp.Body.Close()
			last = fmt.Sprint(resp.StatusCode)
			if resp.StatusCode == 200 {
				break
			}
		} else {
			last = err.Error()
		}
		if time.Now().After(deadline) {
			t.Fatalf("UNMEASURED: /readyz never answered 200 in %s (last %s)\n%s", rrAwait, last, tail(c.w.output(), 2500))
		}
	}
	if *key == "" {
		*key = apiKey(t, env.bin)
	}
	c.key = *key
	for _, o := range ops {
		if o.Name != "" && o.Op != "await_signal" && o.Op != "sleep" {
			c.names = append(c.names, o.Name)
		}
	}
	startRun(t, env.db, c.run, scriptInput(c.run, scenario{tag, ops, nil}), c.queue)
	return c
}

func (c *rrCase) status() (status, errMsg string) {
	var msg sql.NullString
	if err := c.env.db.QueryRow(`SELECT w.status, p.error_msg FROM workflow_leases w JOIN workflow_payloads p ON p.id = w.id WHERE w.id = $1`, c.run).Scan(&status, &msg); err != nil {
		return "", "status read failed: " + err.Error()
	}
	return status, c.norm(msg.String)
}

// norm replaces the run id, which differs per repetition, so a pinned message is comparable.
func (c *rrCase) norm(s string) string { return strings.ReplaceAll(s, c.run, "<run>") }

func (c *rrCase) calls() string { return rrCalls(c.env.svc, c.run, c.names...) }

func (c *rrCase) hist(t *testing.T) string { return rrHistString(rrHistory(t, c.env.db, c.run)) }

// awaitParked waits until op `first` has a non-failed request AND the run is parked in the store.
func (c *rrCase) awaitParked(first string) bool {
	for d := time.Now().Add(rrPark); time.Now().Before(d); time.Sleep(100 * time.Millisecond) {
		for _, r := range c.env.svc.requestsOf(c.run) {
			if r.Op == first && !r.Failed && parkedNow(c.env.db, c.run) {
				return true
			}
		}
	}
	return false
}

// settle waits until the run is terminal or parked again, and says which. It reports false, with the last status, when neither happened in the budget.
func (c *rrCase) settle(budget time.Duration) (status string, parked, ok bool) {
	for d := time.Now().Add(budget); time.Now().Before(d); time.Sleep(100 * time.Millisecond) {
		status, _ = c.status()
		if rrTerminal(status) {
			return status, false, true
		}
		if parkedNow(c.env.db, c.run) {
			return status, true, true
		}
	}
	return status, false, false
}

// rrResult is one row of the table.
type rrResult struct {
	Case   string
	Rep    int
	Pre    bool
	PreWhy string
	Admin  []rrReply
	Status string
	ErrMsg string
	Before string // calls and history before the first re-replay
	Calls  string
	Hist   string
	Note   string
}

func (r *rrResult) unmeasured(why string, args ...any) *rrResult {
	r.Pre = false
	r.PreWhy = fmt.Sprintf(why, args...)
	return r
}

func (r *rrResult) adminShort() string {
	var s []string
	for _, a := range r.Admin {
		s = append(s, a.Short())
	}
	return strings.Join(s, "; ")
}

// rrPin is what a pin compares: the admin replies ("<action> <code> <status-or-detail>", joined by "; "), the final status, the smallest substring of the
// final error_msg that carries the claim, the service's calls and the history after, and the note.
type rrPin struct{ Admin, Status, ErrHas, Calls, Hist, Note string }

// diff says what differs from the pin, or "" when the row matches it.
func (r *rrResult) diff(p rrPin) string {
	var d []string
	chk := func(name, got, want string) {
		if got != want {
			d = append(d, fmt.Sprintf("%s: measured %q, pinned %q", name, got, want))
		}
	}
	chk("admin", r.adminShort(), p.Admin)
	chk("status", r.Status, p.Status)
	if !strings.Contains(r.ErrMsg, p.ErrHas) {
		d = append(d, fmt.Sprintf("error_msg: measured %q does not contain pinned %q", r.ErrMsg, p.ErrHas))
	}
	chk("calls", r.Calls, p.Calls)
	chk("history", r.Hist, p.Hist)
	chk("note", r.Note, p.Note)
	return strings.Join(d, "\n    ")
}

func rrTable(t *testing.T, name string, rows []*rrResult) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "\n## %s\n| rep | precondition | admin calls | final status | error_msg | calls before | calls after | history before | history after | note |\n|---|---|---|---|---|---|---|---|---|---|\n", name)
	for _, r := range rows {
		pre := "met: " + r.PreWhy
		if !r.Pre {
			pre = "UNMEASURED: " + r.PreWhy
		}
		bodies := ""
		for _, a := range r.Admin {
			bodies += fmt.Sprintf(" %s -> %d %s;", a.Action, a.Code, a.Body)
		}
		before, histBefore := r.Before, ""
		if i := strings.Index(before, " // "); i >= 0 {
			before, histBefore = before[:i], before[i+4:]
		}
		fmt.Fprintf(&b, "| %d | %s |%s | %s | %q | %s | %s | %s | %s | %s |\n", r.Rep, pre, bodies, r.Status, r.ErrMsg, before, r.Calls, histBefore, r.Hist, r.Note)
	}
	t.Log(b.String())
}

// rrAssert logs the table, then fails on every UNMEASURED row, and on every measured row that matches none of the pins. A row that differs
// between repetitions is therefore reported with all of them, never summarised.
func rrAssert(t *testing.T, name string, rows []*rrResult, pins []rrPin) {
	t.Helper()
	rrTable(t, name, rows)
	for _, r := range rows {
		if !r.Pre {
			t.Errorf("UNMEASURED: %s rep %d: %s", name, r.Rep, r.PreWhy)
			continue
		}
		var diffs []string
		for _, p := range pins {
			d := r.diff(p)
			if d == "" {
				diffs = nil
				break
			}
			diffs = append(diffs, d)
		}
		if len(pins) == 0 || diffs != nil {
			t.Errorf("%s rep %d: the measured outcome is not a pinned one (a cleat#4535 characterization; if the fix for #4535 changed it, re-pin deliberately).\n  measured: admin=[%s] status=%s calls=[%s] hist=[%s] note=%q err=%q\n  against %d pin(s):\n    %s", name, r.Rep, r.adminShort(), r.Status, r.Calls, r.Hist, r.Note, r.ErrMsg, len(pins), strings.Join(diffs, "\n    --\n    "))
		}
	}
}

func rrFinal(t *testing.T, c *rrCase, r *rrResult, budget time.Duration) {
	t.Helper()
	status, parked, ok := c.settle(budget)
	r.Status, r.ErrMsg = c.status()
	r.Calls, r.Hist = c.calls(), c.hist(t)
	switch {
	case !ok:
		r.unmeasured("after the re-replay the run was neither terminal nor parked in %s (status %s)\n%s", budget, status, tail(rrRedact(c.w.output(), c.key), 2500))
	case parked:
		r.Note = strings.TrimSpace(r.Note + " re-parked, not terminal")
	}
}

func rrBefore(t *testing.T, c *rrCase, r *rrResult) {
	t.Helper()
	r.Before = c.calls() + " // " + c.hist(t)
}

// ---------------------------------------------------------------------------------------------------------------------------------------------
// A3d: the issue's own device. A stored checksum is corrupted while the run is parked, the run is woken and fails on it with the guest never having
// run past call A, the checksum is restored, and the run is re-replayed. The issue measured `replay divergence at step N: expected call, got
// admin_action`. This is the known-positive: if it does not reproduce, the other cases measured on a moved base.

func rrA3d(t *testing.T, env *env, key *string, shape string, rep int) *rrResult {
	r := &rrResult{Case: "A3d/" + shape, Rep: rep}
	var ops []op
	switch shape {
	case "await_signal":
		ops = []op{{Op: "call", Name: "A"}, {Op: "await_signal", Name: "go", Ms: rrHourMs, Hit: "HIT", Miss: "MISS"}, {Op: "call", Name: "B"}}
	default:
		ops = []op{{Op: "call", Name: "A"}, {Op: "sleep", Ms: 4000}, {Op: "call", Name: "B"}}
	}
	c := rrStart(t, env, key, "a3d-"+shape, rep, ops)
	c.names = []string{"A", "HIT", "MISS", "B"}
	if !c.awaitParked("A") {
		return r.unmeasured("call A never reached the service while the run was parked in the store\n%s", tail(rrRedact(c.w.output(), c.key), 2500))
	}
	var step int
	var sum sql.NullString
	if err := env.db.QueryRow(`SELECT step, checksum FROM event_history WHERE workflow_id = $1 ORDER BY step DESC LIMIT 1`, c.run).Scan(&step, &sum); err != nil || !sum.Valid {
		return r.unmeasured("the last history row has no readable checksum (err %v, null %v)", err, !sum.Valid)
	}
	parkedFor := time.Until(c.parkWake())
	restored := false
	restore := func() {
		if !restored {
			if _, err := env.db.Exec(`UPDATE event_history SET checksum = $3 WHERE workflow_id = $1 AND step = $2`, c.run, step, sum.String); err != nil {
				t.Logf("RESTORE FAILED for run %s step %d: %v", c.run, step, err)
				return
			}
			restored = true
		}
	}
	t.Cleanup(restore) // the checksum is put back on every path, and before ownerDB closes (LIFO)
	res, err := env.db.Exec(`UPDATE event_history SET checksum = 'not-the-checksum' WHERE workflow_id = $1 AND step = $2`, c.run, step)
	if err != nil {
		return r.unmeasured("corrupting the checksum: %v", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		restore()
		return r.unmeasured("the corrupting UPDATE touched %d rows, want 1", n)
	}
	if shape == "await_signal" {
		if err := signalOverHTTP(c.addr, c.key, c.run, "go"); err != nil {
			restore()
			return r.unmeasured("delivering the signal: %v", err)
		}
	}
	status, msg, _, ok := awaitStatus(env.db, c.run, rrAwait, rrTerminal)
	msg = c.norm(msg)
	if !ok || status != "failed" || !strings.Contains(msg, "checksum verification failed") {
		restore()
		return r.unmeasured("the run did not fail on the corrupted checksum: status=%s settled=%v error_msg=%.200q calls=[%s]", status, ok, msg, c.calls())
	}
	if seen := c.calls(); seen != "A=1 HIT=0 MISS=0 B=0" {
		restore()
		return r.unmeasured("the guest ran past call A before failing: calls=[%s]", seen)
	}
	restore()
	var back string
	if err := env.db.QueryRow(`SELECT checksum FROM event_history WHERE workflow_id = $1 AND step = $2`, c.run, step).Scan(&back); err != nil || back != sum.String {
		return r.unmeasured("the checksum was not restored (read %q, err %v)", back, err)
	}
	r.Pre, r.PreWhy = true, fmt.Sprintf("A performed once and the run parked; checksum of step %d corrupted %.1fs before the wake, run failed with %q, checksum restored and re-read", step, parkedFor.Seconds(), msg)
	rrBefore(t, c, r)
	rp := rrReReplay(t, env, c.addr, c.key, c.run)
	r.Admin = append(r.Admin, rp)
	if !rp.Engine {
		return r.unmeasured("re-replay: %s", rp.Why)
	}
	if rp.Code == 200 {
		rrFinal(t, c, r, rrAwait)
	} else {
		r.Status, r.ErrMsg = c.status()
		r.Calls, r.Hist = c.calls(), c.hist(t)
	}
	return r
}

// parkWake is the run's next wake time, read for the report of how long the corruption landed before it (the sleep shape's window is short).
func (c *rrCase) parkWake() time.Time {
	var w sql.NullTime
	if err := c.env.db.QueryRow(`SELECT next_wake_at FROM workflow_leases WHERE id = $1`, c.run).Scan(&w); err != nil || !w.Valid {
		return time.Now()
	}
	return w.Time
}

func TestChaosCharacterizationReReplayOfARunFailedByACorruptedChecksum(t *testing.T) {
	env := newEnv(t)
	key := ""
	for _, shape := range []string{"await_signal", "sleep"} {
		t.Run(shape, func(t *testing.T) {
			var rows []*rrResult
			for rep := 1; rep <= rrReps; rep++ {
				rows = append(rows, rrA3d(t, env, &key, shape, rep))
			}
			rrAssert(t, "A3d/"+shape, rows, rrPinA3d[shape])
		})
	}
}

// ---------------------------------------------------------------------------------------------------------------------------------------------
// A3a: a run that failed on a RECORDED call error, after calls A and B. call_retry is the operation that records a call's error and ends the run in a terminal
// failure (MEASURED: `dead_lettered` on this head, see below): a plain `call` cannot be made to fail (READ: testdata/chaosscript/workflow.go, its request
// body carries no `fail`), and call_retry with its attempts exhausted records a terminal call event with the error set (READ, same file). Fail:2 with Attempts:2 makes two failed arrivals; a third arrival (a re-request of C) would succeed.

func rrA3a(t *testing.T, env *env, key *string, rep int) *rrResult {
	r := &rrResult{Case: "A3a", Rep: rep}
	c := rrStart(t, env, key, "a3a", rep, []op{{Op: "call", Name: "A"}, {Op: "call", Name: "B"}, {Op: "call_retry", Name: "C", Attempts: 2, Fail: 2}, {Op: "call", Name: "D"}})
	status, msg, _, ok := awaitStatus(env.db, c.run, rrAwait, rrTerminal)
	// A call_retry whose attempts are exhausted ends the run `dead_lettered` on this head (measured; see the PR), not `failed`: both are a settled non-done failure.
	if !ok || (status != "failed" && status != "dead_lettered") || msg == "" {
		return r.unmeasured("the run did not fail: status=%s settled=%v error_msg=%.200q calls=[%s]\n%s", status, ok, msg, c.calls(), tail(rrRedact(c.w.output(), c.key), 2500))
	}
	if got := c.calls(); got != "A=1 B=1 C=0+2f D=0" {
		return r.unmeasured("calls before the re-replay are [%s], want [A=1 B=1 C=0+2f D=0]", got)
	}
	hist := rrHistory(t, env.db, c.run)
	var recorded, attempt, dRow bool
	for _, h := range hist {
		switch {
		case h.Type == "call" && h.Op == "C" && h.Err:
			recorded = true
		case h.Type == "call_attempt_failed" && h.Op == "C":
			attempt = true
		case h.Op == "D":
			dRow = true
		}
	}
	if !recorded || !attempt || dRow {
		return r.unmeasured("the history does not hold C's recorded error (terminal call row with an error: %v, call_attempt_failed row: %v, a row for D: %v): %s", recorded, attempt, dRow, rrHistString(hist))
	}
	r.Pre, r.PreWhy = true, fmt.Sprintf("status %s with %q; A and B once, C failed twice, D never; the history holds C's recorded error", status, c.norm(msg))
	rrBefore(t, c, r)
	rep0 := rrReReplay(t, env, c.addr, c.key, c.run)
	r.Admin = append(r.Admin, rep0)
	if !rep0.Engine {
		return r.unmeasured("re-replay: %s", rep0.Why)
	}
	if rep0.Code == 200 {
		rrFinal(t, c, r, rrAwait)
	} else {
		r.Status, r.ErrMsg, r.Calls, r.Hist = status, c.norm(msg), c.calls(), c.hist(t)
	}
	return r
}

func TestChaosCharacterizationReReplayOfARunFailedOnARetriedCallsRecordedError(t *testing.T) {
	env := newEnv(t)
	key := ""
	var rows []*rrResult
	for rep := 1; rep <= rrReps; rep++ {
		rows = append(rows, rrA3a(t, env, &key, rep))
	}
	rrAssert(t, "A3a", rows, rrPinA3a)
}

// ---------------------------------------------------------------------------------------------------------------------------------------------
// A3b: an administrator's force-fail while the run is suspended in an await, then re-replay, then the signal.

func rrA3b(t *testing.T, env *env, key *string, rep int) *rrResult {
	r := &rrResult{Case: "A3b", Rep: rep}
	c := rrStart(t, env, key, "a3b", rep, []op{{Op: "call", Name: "A"}, {Op: "await_signal", Name: "go", Ms: rrHourMs, Hit: "HIT", Miss: "MISS"}, {Op: "call", Name: "B"}})
	c.names = []string{"A", "HIT", "MISS", "B"}
	if !c.awaitParked("A") {
		return r.unmeasured("call A never reached the service while the run was parked in the store\n%s", tail(rrRedact(c.w.output(), c.key), 2500))
	}
	ff := rrForceFail(t, env, c.addr, c.key, c.run, "a3b operator force-fail")
	r.Admin = append(r.Admin, ff)
	if !ff.Engine || ff.Code != 200 {
		return r.unmeasured("force-fail was not accepted: %s %s", ff.Short(), ff.Why+ff.Body)
	}
	status, msg, _, ok := awaitStatus(env.db, c.run, rrAwait, rrTerminal)
	if !ok || status != "failed" {
		return r.unmeasured("after force-fail the run is %s (settled %v)", status, ok)
	}
	r.Pre, r.PreWhy = true, fmt.Sprintf("A performed once; parked in the await; force-fail 200; status failed with %q", c.norm(msg))
	rrBefore(t, c, r)
	rep0 := rrReReplay(t, env, c.addr, c.key, c.run)
	r.Admin = append(r.Admin, rep0)
	if !rep0.Engine {
		return r.unmeasured("re-replay: %s", rep0.Why)
	}
	if rep0.Code != 200 {
		r.Status, r.ErrMsg, r.Calls, r.Hist = status, c.norm(msg), c.calls(), c.hist(t)
		return r
	}
	st, parked, ok := c.settle(rrAwait)
	r.Note = "after re-replay: " + st
	if parked {
		r.Note = "after re-replay: re-parked"
	}
	if !ok {
		return r.unmeasured("after the re-replay the run was neither terminal nor parked (status %s)", st)
	}
	if err := signalOverHTTP(c.addr, c.key, c.run, "go"); err != nil {
		r.Note += "; signal refused: " + err.Error()
	} else {
		r.Note += "; signal accepted"
	}
	rrFinal(t, c, r, rrAwait)
	return r
}

func TestChaosCharacterizationReReplayOfARunForceFailedWhileItAwaitsASignal(t *testing.T) {
	env := newEnv(t)
	key := ""
	var rows []*rrResult
	for rep := 1; rep <= rrReps; rep++ {
		rows = append(rows, rrA3b(t, env, &key, rep))
	}
	rrAssert(t, "A3b", rows, rrPinA3b)
}

// ---------------------------------------------------------------------------------------------------------------------------------------------
// A3c: the case is built so the wall-clock ceiling would stop a run while a call is in flight (on this head it does not; see the A3c note below). The
// worker declares chaos.SLOW write-ahead-intent (a worker flag, not a product
// change), because (READ: engine/callintent.go) without it a plain call writes no pending intent row and the precondition could not hold. The precondition is read TWICE: when the
// status first settles, and after SLOW's delay has elapsed plus 3s, because a late completion could rewrite the row; the second read decides.

func rrA3c(t *testing.T, env *env, key *string, delayMs, rep int) *rrResult {
	r := &rrResult{Case: fmt.Sprintf("A3c/delay%d", delayMs), Rep: rep}
	c := rrStart(t, env, key, "a3c", rep, []op{{Op: "call", Name: "A"}, {Op: "call", Name: "SLOW", Delay: delayMs}, {Op: "call", Name: "D"}},
		"--wasm-instance-timeout", rrInstanceTO, "--wasm-wall-clock-ceiling", rrCeiling, "--write-ahead-intent-ops", "chaos.SLOW")
	status, msg, _, ok := awaitStatus(env.db, c.run, rrAwait, rrTerminal)
	first := c.hist(t)
	var slowAt time.Time
	for _, q := range env.svc.requestsOf(c.run) { // the LAST SLOW request anchors the second read, if the run was retried
		if q.Op == "SLOW" {
			slowAt = q.At
		}
	}
	if slowAt.IsZero() {
		return r.unmeasured("the SLOW call never reached the service (status %s)\n%s", status, tail(rrRedact(c.w.output(), c.key), 2500))
	}
	time.Sleep(time.Until(slowAt.Add(time.Duration(delayMs)*time.Millisecond + 3*time.Second))) // the measurement's own precondition: the delay must have elapsed
	second := rrHistory(t, env.db, c.run)
	status2, msg2 := c.status()
	pending := false
	for _, h := range second {
		if h.Op == "SLOW" && h.Pending {
			pending = true
		}
	}
	r.Note = fmt.Sprintf("first read (status %s, settled %v, error_msg %q): [%s]; second read (status %s): [%s]", status, ok, c.norm(msg), first, status2, rrHistString(second))
	if status2 != "failed" || !pending {
		r.Status, r.ErrMsg, r.Calls, r.Hist = status2, msg2, c.calls(), rrHistString(second)
		return r.unmeasured("the ceiling did not leave SLOW in flight: status %s, SLOW row pending on the second read: %v, history [%s], error_msg %q", status2, pending, rrHistString(second), msg2)
	}
	r.Pre, r.PreWhy = true, fmt.Sprintf("failed at the ceiling with SLOW's intent recorded and no result: [%s]", rrHistString(second))
	rrBefore(t, c, r)
	rep0 := rrReReplay(t, env, c.addr, c.key, c.run)
	r.Admin = append(r.Admin, rep0)
	if !rep0.Engine {
		return r.unmeasured("re-replay: %s", rep0.Why)
	}
	if rep0.Code == 409 {
		var step int
		for _, h := range second {
			if h.Pending {
				step = h.Step
			}
		}
		res := rrResolve(c.addr, c.key, c.run, step, `{"ok":true}`)
		r.Admin = append(r.Admin, res)
		if !res.Engine {
			return r.unmeasured("resolve: %s", res.Why)
		}
		r.Admin = append(r.Admin, rrReReplay(t, env, c.addr, c.key, c.run))
		if last := r.Admin[len(r.Admin)-1]; !last.Engine || last.Code != 200 {
			return r.unmeasured("second re-replay: %s", last.Short())
		}
	}
	rrFinal(t, c, r, rrAwait)
	return r
}

// THE A3c OUTCOME ON THIS HEAD, AND WHAT THIS TEST CLAIMS. MEASURED (see the PR): the ceiling does not end the run with SLOW in flight. The reason is
// READ, not measured: a host call does not get the ceiling's context (engine/executor.go), so the guest's blocked call returns, its result is recorded, and the guest goes on to its next
// call before the run is failed with "execution timed out". SLOW's row is therefore complete on both reads, ReReplay's pending-intent branch is never
// reached, and THE RE-REPLAY LEG OF A3c IS UNMEASURED. This test does not claim to have measured it. In that outcome it pins only what it did
// measure, the ceiling's own result, and logs the UNMEASURED line on every run. The re-replay leg (rrA3c, after its precondition) is kept so that a
// head on which the precondition IS reachable measures it and falls through to rrAssert; no repetition has run that leg on this head.
//
// The one assertion about the engine in the all-miss outcome is a RE-PIN ALARM: it fails if SLOW's row is pending, because that means the precondition
// is now reachable and the re-replay leg must be re-measured and re-pinned (cleat#4535). It is not a correctness assertion.
func TestChaosCharacterizationTheWallClockCeilingRecordsTheCallBeforeTheRunFails(t *testing.T) {
	env := newEnv(t)
	key := ""
	var rows []*rrResult
	for _, delay := range []int{rrSlowMs, rrSlowMs * 2} { // 20 s, then the neighbour's slowCallMs of 40 s
		for rep := 1; rep <= rrReps; rep++ {
			rows = append(rows, rrA3c(t, env, &key, delay, rep))
		}
	}
	reached := false
	for _, r := range rows {
		reached = reached || r.Pre
	}
	if reached {
		rrAssert(t, "A3c", rows, rrPinA3c)
		return
	}
	rrTable(t, "A3c", rows)
	for _, r := range rows {
		t.Logf("UNMEASURED: the re-replay leg of A3c was not reached (%s rep %d): %s; this test pins only the ceiling's outcome", r.Case, r.Rep, r.PreWhy)
		if strings.Contains(r.Hist, "PENDING") {
			t.Errorf("%s rep %d: SLOW's row is pending: A3c's precondition is now reachable on this head; re-measure the re-replay leg and re-pin this test (cleat#4535). history [%s]", r.Case, r.Rep, r.Hist)
			continue
		}
		if r.Status != rrPinCeiling.Status || !strings.Contains(r.ErrMsg, rrPinCeiling.ErrHas) || r.Calls != rrPinCeiling.Calls || r.Hist != rrPinCeiling.Hist {
			t.Errorf("%s rep %d: the ceiling's outcome differs from the pinned one.\n  measured: status=%s err=%q calls=[%s] hist=[%s]\n  pinned:   %+v", r.Case, r.Rep, r.Status, r.ErrMsg, r.Calls, r.Hist, rrPinCeiling)
		}
	}
}

// ---------------------------------------------------------------------------------------------------------------------------------------------
// Pins. Each is the behaviour measured on the base named beside it; the fix for #4535 changes these expectations. They characterize what re-replay
// does today, including a failure that persists, and are not an endorsement of it. (rrPinCeiling pins the ceiling, not re-replay.)

const rrTen = "00000000-0000-0000-0000-000000000000" // the default tenant, which is the `service` column of the audit rows (the operator), beside the operation name re_replay or force_fail

var (
	// A3d and A3b were re-pinned DELIBERATELY by the fix for cleat#4535, which makes replay skip an operator's admin_action rows. Measured 2026-12-02 on the head of
	// that fix over base 2e073edf (PostgreSQL 16.14, CLEAT_CHAOS_GUEST=go; command in the PR body), three of three repetitions identical.
	// WAS (base e98b52368c67, and again on 2e073edf): the run failed AGAIN on `replay divergence at step N: expected call, got admin_action`, with B never run.
	// IS: the run completes (status done) with A once and B once, and the await takes its HIT branch (the signal the run was waiting for).
	// A completed run's history is not read back by this harness (the Hist column is empty), so the history is not pinned.
	rrPinA3d = map[string][]rrPin{
		"await_signal": {{Admin: "re-replay 200 queued_for_replay", Status: "done", ErrHas: "", Calls: "A=1 HIT=1 MISS=0 B=1", Hist: ""}},
		"sleep":        {{Admin: "re-replay 200 queued_for_replay", Status: "done", ErrHas: "", Calls: "A=1 HIT=0 MISS=0 B=1", Hist: ""}},
	}
	// A3a: the recorded call error is replayed (C is not requested again, D never runs), the run fails again with that error, and the audit row is appended last.
	rrPinA3a = []rrPin{{Admin: "re-replay 200 queued_for_replay", Status: "failed", ErrHas: "retries exhausted",
		Calls: "A=1 B=1 C=0+2f D=0", Hist: "0:call chaos.A | 1:call chaos.B | 2:call_attempt_failed chaos.C err | 3:call chaos.C err | 4:admin_action " + rrTen + ".re_replay"}}
	// A3b: WAS the run failing again on the audit row (step 2, `expected call, got admin_action`, B never run); IS completion, re-parked in the await and then
	// answered by the signal, which a failed run accepts. Re-pinned deliberately by the fix for cleat#4535.
	rrPinA3b = []rrPin{{Admin: "force-fail 200 failed; re-replay 200 queued_for_replay", Status: "done", ErrHas: "",
		Calls: "A=1 HIT=1 MISS=0 B=1", Note: "after re-replay: re-parked; signal accepted", Hist: ""}}
	// A3c has no pin for its re-replay leg: it is UNMEASURED on this head (see the test).
	rrPinA3c []rrPin
	// rrPinCeiling is the ceiling's outcome with SLOW at 20 s and at 40 s, measured on base e98b52368c67 (command in the PR body): the run fails, and SLOW and D are both recorded.
	rrPinCeiling = rrPin{Status: "failed", ErrHas: "execution timed out", Calls: "A=1 SLOW=1 D=1", Hist: "0:call chaos.A | 1:call chaos.SLOW | 2:call chaos.D"}
)
