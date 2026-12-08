package main

// cleat#4546, on the real worker binary, a real guest, and PostgreSQL. The engine-level half (engine/a_resolved_update_promise_means_its_handlers_state_is_stored_test.go)
// proves the ORDER of the two writes against a fake store; this proves what a CLIENT reads.
//
// BEFORE the change, with two updates handled in one wake, 10 of 10 reads made right after the first update's promise resolved returned the PREVIOUS state, and the new state
// appeared 168 to 298 ms later, when the segment ended (measured 2026-11-30 on this guest's predecessor). The first subtest is that measurement, held to "every read is fresh".
//
// The other two are cleat#4662's cases, which nothing pinned: an update whose `update_completed` event cannot be written. The failure is injected by a trigger on
// event_history that refuses only `update_completed` inserts, with a budget counted on a sequence (which survives the rollback of the refused statement), and a message the
// worker reads as a lost connection:
//
//   - the outage covers exactly the flush window (5 attempts): the event is written by the segment-end write;
//   - the outage also covers the segment-end write (6): the run is released and replays, and the event is written then.
//
// In both the caller's promise ends resolved with the first answer, `update_received` stays at 1, `update_completed` reaches 1, the run is not failed, and a second update is
// answered. The promise is settled only after the completion is durable (cleat#4662): every sample reads the promise FIRST and then counts the events, and the first sample that
// sees it settled must see the event. Before that change the promise resolved at about 1.4 s with no event in history (the issue's case B and C').
//
// The third is the issue's case B: every `update_completed` write is refused with a message the worker does not read as a lost connection, so the event is never written. The run
// fails at the segment-end write, and the caller's promise must end REJECTED (the worker's terminal sweep), not resolved with an answer the history does not hold and not pending.
//
// PostgreSQL only: the injection is a trigger, and the HTTP surface is the same on every dialect. A test that cannot establish its preconditions says so (UNMEASURED) rather
// than passing.

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// updateStateEnv is what every subtest shares: the built worker and guest, one migrated scratch database and one API key. Each subtest starts its OWN worker over it, so what
// one case did to the worker (the event flusher moves between a direct and a batched write under load, which changes how an injected outage is retried) cannot decide another.
type updateStateEnv struct {
	bin, dsn, ownerDSN, apiKey string
	owner                      *sql.DB
	wasm                       []byte
	deployed                   bool
}

// The worker's per-IP rate limit for this test's workers: requests a second, and the burst (cleat#4662; see start).
const (
	testRateLimit      = "10000"
	testRateLimitBurst = "20000"
)

type updateStateWorker struct {
	do   func(method, path, body string) (int, string)
	out  *syncBuffer
	kill func() // stops the worker now, as a crash would; also run when the subtest ends
}

func newUpdateStateEnv(t *testing.T) *updateStateEnv {
	t.Helper()
	c := deployDialect{"postgres", "CLEAT_TEST_POSTGRES", "postgres"}
	if c.admin() == "" {
		t.Skip("CLEAT_TEST_POSTGRES not set")
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	e := &updateStateEnv{bin: filepath.Join(t.TempDir(), "cleat-worker")}
	build := exec.Command("go", "build", "-o", e.bin, "./cmd/cleat-worker")
	build.Dir = repoRoot
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	wasmDir := t.TempDir()
	cb := exec.Command("go", "run", "./cmd/cleat", "build", "--target", "go", "-o", wasmDir, "./testdata/updatewindow")
	cb.Dir = repoRoot
	if out, err := cb.CombinedOutput(); err != nil {
		t.Fatalf("cleat build: %v\n%s", err, out)
	}
	files, _ := filepath.Glob(filepath.Join(wasmDir, "*.wasm"))
	if len(files) != 1 {
		t.Fatalf("UNMEASURED: cleat build produced %d .wasm files, want 1", len(files))
	}
	if e.wasm, err = os.ReadFile(files[0]); err != nil {
		t.Fatal(err)
	}
	e.ownerDSN, e.owner = deployScratch(t, c)
	if code, out := runWorker(t, e.bin, nil, "--driver=postgres", "--db="+e.ownerDSN, "--migrate-only"); code != 0 {
		t.Fatalf("--migrate-only exited %d:\n%s", code, out)
	}
	e.dsn = pgAppRoleDSN(t, e.owner, e.ownerDSN)
	code, minted := runWorker(t, e.bin, nil, "--driver=postgres", "--db="+e.ownerDSN, "--generate-api-key", "00000000-0000-0000-0000-000000000000")
	if code != 0 {
		t.Fatalf("--generate-api-key exited %d:\n%s", code, minted)
	}
	m := regexp.MustCompile(`(?m)^Key:\s*(\S+)`).FindStringSubmatch(minted)
	if m == nil {
		t.Fatalf("UNMEASURED: --generate-api-key printed no `Key:` line:\n%s", minted)
	}
	e.apiKey = m[1]
	return e
}

// start boots a worker over the shared database with extra flags, and stops it when the subtest ends. t is the SUBTEST's, so a Fatalf stops the subtest.
func (e *updateStateEnv) start(t *testing.T, extra ...string) *updateStateWorker {
	t.Helper()
	// cleat#4662: this test's own polling (waitSettled reads every 5 ms) is DERIVED to be able to pass the worker's default per-IP limit (--rate-limit 100/s, burst 200:
	// config.go), and a refused read is not what this test measures. MEASURED 2026-12-02 at the default limits, over 40 runs of the two "two updates in one wake" subtests and
	// 3 runs of the rest (command in the PR body): busiest 1 s window 130 requests, 0 refused. The limits below are about 77 times that (rate) and 154 times (burst). They are
	// finite, not 0, so the rate-limit middleware stays in the chain (READ: cmd/cleat-worker/main.go:2909-2914, the chain is built when either limit is above 0), and it refused
	// 0 requests at these limits (MEASURED, the after-runs above). extra comes after, so a subtest can override either flag (READ: flag.Parse at cmd/cleat-worker/main.go:454
	// calls flag.(*FlagSet).Set once per occurrence in order, and each call overwrites the value).
	args := append([]string{"--driver=postgres", "--db=" + e.dsn, "--migrate-db=" + e.ownerDSN, "--api-addr=127.0.0.1:0",
		"--rate-limit=" + testRateLimit, "--rate-limit-burst=" + testRateLimitBurst}, extra...)
	cmd := exec.Command(e.bin, args...)
	cmd.Env = os.Environ()
	out := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	kill := func() { _ = cmd.Process.Kill(); <-exited }
	t.Cleanup(kill)
	httpc := &http.Client{Timeout: 10 * time.Second}
	var base string
	healthy := false
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline) && !healthy; time.Sleep(300 * time.Millisecond) {
		select {
		case <-exited:
			t.Fatalf("worker exited:\n%s", out.String())
		default:
		}
		if a := boundAPIAddr(out.String()); a != "" {
			base = "http://" + a
			if resp, err := httpc.Get(base + "/healthz"); err == nil {
				resp.Body.Close()
				healthy = resp.StatusCode == http.StatusOK
			}
		}
	}
	if !healthy {
		t.Fatalf("UNMEASURED: worker not healthy:\n%s", out.String())
	}
	w := &updateStateWorker{out: out, kill: kill}
	w.do = func(method, path, body string) (int, string) {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = bytes.NewReader([]byte(body))
		}
		req, err := http.NewRequest(method, base+path, rd)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+e.apiKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpc.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(b))
	}
	if !e.deployed {
		payload, _ := json.Marshal(map[string]string{"name": "update-window", "wasm_bytes_base64": base64.StdEncoding.EncodeToString(e.wasm)})
		if status, body := w.do("POST", "/api/definitions", string(payload)); status != http.StatusCreated && status != http.StatusOK {
			t.Fatalf("UNMEASURED: deploying the guest = %d %s", status, body)
		}
		e.deployed = true
	}
	return w
}

func (w *updateStateWorker) startRun(t *testing.T) string {
	t.Helper()
	_, sb := w.do("POST", "/api/workflows/update-window/start", `{"input":{}}`)
	var st map[string]any
	_ = json.Unmarshal([]byte(sb), &st)
	id, _ := st["id"].(string)
	if id == "" {
		t.Fatalf("UNMEASURED: start answered %s", sb)
	}
	// The guest publishes its first state when its first one-second wait ends the segment; the updates below arrive after that.
	for i := 0; i < 400; i++ {
		if readStateKey(w.do, id, "v") == "0" {
			return id
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("UNMEASURED: run %s never published its first state", id)
	return ""
}

func (w *updateStateWorker) sendUpdate(t *testing.T, id, name string) string {
	t.Helper()
	_, b := w.do("POST", "/api/workflows/"+id+"/update/"+name, `{}`)
	var u map[string]any
	_ = json.Unmarshal([]byte(b), &u)
	pid, _ := u["promise_id"].(string)
	if pid == "" {
		t.Fatalf("sending update %q: %s", name, b)
	}
	return pid
}

func (w *updateStateWorker) promise(id, pid string) (status, result string) {
	_, b := w.do("GET", "/api/workflows/"+id+"/promises", "")
	var ps []map[string]any
	_ = json.Unmarshal([]byte(b), &ps)
	for _, p := range ps {
		if p["promise_id"] == pid {
			return fmt.Sprint(p["status"]), fmt.Sprint(p["result"])
		}
	}
	return "absent", ""
}

func (w *updateStateWorker) waitSettled(t *testing.T, id, pid string, within time.Duration) (string, string) {
	t.Helper()
	for t0 := time.Now(); time.Since(t0) < within; time.Sleep(5 * time.Millisecond) {
		if s, r := w.promise(id, pid); s == "resolved" || s == "rejected" {
			return s, r
		}
	}
	t.Fatalf("update promise %s on %s was not settled within %v", pid, id, within)
	return "", ""
}

func (e *updateStateEnv) events(t *testing.T, id, typ string) int {
	t.Helper()
	var n int
	if err := e.owner.QueryRow(`SELECT count(*) FROM event_history WHERE workflow_id = $1 AND event_type = $2`, id, typ).Scan(&n); err != nil {
		t.Fatalf("UNMEASURED: counting %s events: %v", typ, err)
	}
	return n
}

// waitSettledAfterEvent is waitSettled with the order check of cleat#4662, which compares two timestamps the database wrote and samples nothing: the promise's `resolved_at`
// (a real now(), set by the settling statement) against the moment the injected trigger finally ADMITTED the update_completed insert (clock_timestamp(), recorded in zz_admit by
// setOutage). A promise settled before its completion was durable has resolved_at earlier than the admission. It compares two stored values, so it does not depend on when the
// test happens to look.
func (e *updateStateEnv) waitSettledAfterEvent(t *testing.T, w *updateStateWorker, id, pid string, within time.Duration) (string, string, time.Duration) {
	t.Helper()
	began := time.Now()
	for time.Since(began) < within {
		s, r := w.promise(id, pid)
		if s == "resolved" || s == "rejected" {
			took := time.Since(began)
			// On the fixed code the admission precedes the settle; on the old code it follows it, so wait (bounded) for it before comparing.
			var settledBeforeAdmit sql.NullBool
			for t0 := time.Now(); time.Since(t0) < 90*time.Second; time.Sleep(200 * time.Millisecond) {
				err := e.owner.QueryRow(`SELECT (SELECT min(at) FROM zz_admit) > p.resolved_at FROM workflow_promises p WHERE p.promise_id = $1`, pid).Scan(&settledBeforeAdmit)
				if err != nil {
					t.Fatalf("UNMEASURED: comparing the promise's settle time with the admission time: %v", err)
				}
				if settledBeforeAdmit.Valid {
					break
				}
			}
			if !settledBeforeAdmit.Valid {
				t.Errorf("UNMEASURED: the injected trigger never admitted an update_completed insert within 90 s, so there is no admission time to compare")
			} else if settledBeforeAdmit.Bool {
				t.Errorf("cleat#4662: the promise was %s %q before its update_completed insert was admitted: it was settled before its completion was durable", s, r)
			}
			return s, r, took
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("update promise %s on %s was not settled within %v", pid, id, within)
	return "", "", 0
}

// setOutage refuses the first n update_completed inserts with the message msg, and admits the rest, recording the time of each admission in zz_admit.
func (e *updateStateEnv) setOutage(t *testing.T, n int, msg string) {
	t.Helper()
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS zz_budget (n int)`,
		`DELETE FROM zz_budget`,
		fmt.Sprintf(`INSERT INTO zz_budget VALUES (%d)`, n),
		`CREATE TABLE IF NOT EXISTS zz_admit (at timestamptz)`,
		`DELETE FROM zz_admit`,
		`DROP SEQUENCE IF EXISTS zz_seq`,
		`CREATE SEQUENCE zz_seq`,
		`GRANT USAGE ON SEQUENCE zz_seq TO PUBLIC`,
		`GRANT SELECT ON zz_budget TO PUBLIC`,
		fmt.Sprintf(`CREATE OR REPLACE FUNCTION zz_fail_update_completed() RETURNS trigger SECURITY DEFINER AS $$ BEGIN IF nextval('zz_seq') <= (SELECT n FROM zz_budget) THEN RAISE EXCEPTION '%s'; END IF; INSERT INTO zz_admit VALUES (clock_timestamp()); RETURN NEW; END $$ LANGUAGE plpgsql`, msg),
		`DROP TRIGGER IF EXISTS zz_fail ON event_history`,
		`CREATE TRIGGER zz_fail BEFORE INSERT ON event_history FOR EACH ROW WHEN (NEW.event_type = 'update_completed') EXECUTE FUNCTION zz_fail_update_completed()`,
	} {
		if _, err := e.owner.Exec(q); err != nil {
			t.Fatalf("UNMEASURED: setting up the injected outage (%q): %v", q, err)
		}
	}
	t.Cleanup(func() { _, _ = e.owner.Exec(`DROP TRIGGER IF EXISTS zz_fail ON event_history`) })
}

func TestAResolvedUpdatePromiseMeansItsStateIsStoredOnARealWorker(t *testing.T) {
	env := newUpdateStateEnv(t)

	// With residency on (the default since 0.6.0) the worker already held a publisher for the runs it holds; with it off, or for a language that is never held, it had none.
	// The worker installs one either way, and both are held to the same read.
	for _, cfg := range []struct {
		name  string
		extra []string
	}{
		{"residency on, the default", nil},
		{"residency off, --resident-max-runs=0", []string{"--resident-max-runs=0"}},
	} {
		t.Run("two updates in one wake, "+cfg.name+": the first promise resolves and its state is already stored", func(t *testing.T) {
			w := env.start(t, cfg.extra...)
			const rounds = 5
			for r := 1; r <= rounds; r++ {
				id := w.startRun(t)
				p1 := w.sendUpdate(t, id, "first")
				p2 := w.sendUpdate(t, id, "second")
				w.waitSettled(t, id, p1, 20*time.Second)
				if got := readState(w.do, id, "v"); got.value != "1" && got.value != "2" {
					t.Error(afterFirstUpdateMsg(r, got))
				}
				w.waitSettled(t, id, p2, 20*time.Second)
				if final := readState(w.do, id, "v"); final.value != "2" {
					t.Error(afterBothUpdatesMsg(r, final))
				}
				_, _ = w.do("POST", "/api/workflows/"+id+"/signal", `{"signal_name":"done","payload":"x"}`)
			}
		})
	}

	for _, tc := range []struct {
		name    string
		refuse  int
		wantLog string
	}{
		{"cleat#4662 C': the outage covers the flush window and the segment-end write finds the database back", 5, "recorded event could not be written"},
		{"cleat#4662 E: the outage also covers the segment-end write, so the run is released and replays", 6, "DB down finalizing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env.setOutage(t, tc.refuse, "connection refused (injected outage)")
			w := env.start(t)
			id := w.startRun(t)
			p1 := w.sendUpdate(t, id, "bump")
			// 120 s: the promise now waits for recovery (the 5 s suspension, or the release and reclaim), where it used to be settled at once.
			s, r, took := env.waitSettledAfterEvent(t, w, id, p1, 120*time.Second)
			t.Logf("the promise settled as %s %q after %v", s, r, took)
			if s != "resolved" || r != `{"n":1}` {
				t.Fatalf("the promise settled as %s %q; want resolved {\"n\":1} (the handler's answer, once its completion is durable)", s, r)
			}
			if got := readState(w.do, id, "applied"); got.value != "1" {
				t.Errorf("%s right after the promise resolved; want applied=\"1\": the state is stored before the promise settles even when the event write is refused", got)
			}
			// The event reaches history once the database is back (at the segment end, or on the replay after a release).
			var completed int
			for t0 := time.Now(); time.Since(t0) < 90*time.Second; time.Sleep(500 * time.Millisecond) {
				if completed = env.events(t, id, "update_completed"); completed == 1 {
					break
				}
			}
			if completed != 1 {
				t.Fatalf("update_completed events = %d after 90 s; want exactly 1 (the outage was injected for %d inserts, so the budget must have been used: UNMEASURED if it was not)", completed, tc.refuse)
			}
			if !strings.Contains(w.out.String(), tc.wantLog) {
				var seen []string
				for _, l := range strings.Split(w.out.String(), "\n") {
					if strings.Contains(l, "flush") || strings.Contains(l, "update_completed") || strings.Contains(l, "finalize") {
						seen = append(seen, l)
					}
				}
				t.Errorf("the worker never logged %q: the case did not take the path it is named for (UNMEASURED, not a pass). Its flush and finalize lines:\n%s", tc.wantLog, strings.Join(seen, "\n"))
			}
			if got := env.events(t, id, "update_received"); got != 1 {
				t.Errorf("update_received events = %d; want 1 (a replay must not deliver the request again)", got)
			}
			if s, r := w.promise(id, p1); s != "resolved" || r != `{"n":1}` {
				t.Errorf("after recovery the first promise reads %s %q; want it still resolved {\"n\":1}", s, r)
			}
			_, b := w.do("GET", "/api/workflows/"+id, "")
			var run map[string]any
			_ = json.Unmarshal([]byte(b), &run)
			if st := fmt.Sprint(run["status"]); st == "failed" || st == "dead_lettered" {
				t.Errorf("the run is %s after the outage ended; want it still going", st)
			}
			// The run still answers, and the guest's own count shows the handler ran once during the replay and not more.
			p2 := w.sendUpdate(t, id, "bump")
			if s, r := w.waitSettled(t, id, p2, 30*time.Second); s != "resolved" || r != `{"n":2}` {
				t.Errorf("the second update settled as %s %q; want resolved {\"n\":2}", s, r)
			}
			_, _ = w.do("POST", "/api/workflows/"+id+"/signal", `{"signal_name":"done","payload":"x"}`)
		})
	}

	t.Run("cleat#4662 B: every update_completed write is refused, not as a lost connection: the promise is rejected, not resolved and not left pending", func(t *testing.T) {
		env.setOutage(t, 1<<30, "update_completed refused (injected, permanent)")
		w := env.start(t)
		id := w.startRun(t)
		p1 := w.sendUpdate(t, id, "bump")
		var s, r string
		for t0 := time.Now(); time.Since(t0) < 90*time.Second; time.Sleep(250 * time.Millisecond) {
			if s, r = w.promise(id, p1); s == "resolved" {
				break
			}
			if s == "rejected" {
				// The rejection's reason is the promise's error_msg, not its result.
				_, b := w.do("GET", "/api/workflows/"+id+"/promises", "")
				var ps []map[string]any
				_ = json.Unmarshal([]byte(b), &ps)
				for _, p := range ps {
					if p["promise_id"] == p1 {
						r = fmt.Sprint(p["error_msg"])
					}
				}
				break
			}
		}
		if s != "rejected" || !strings.Contains(r, "reached terminal status") {
			t.Errorf("the promise is %s %q after 90 s; want rejected with the terminal-status reason. resolved is the cleat#4662 defect (the caller told an update completed that the history does not hold); pending is the hang a held settle must not cause", s, r)
		}
		if n := env.events(t, id, "update_completed"); n != 0 {
			t.Errorf("update_completed events = %d; want 0: every write was refused (UNMEASURED if the injection did not take)", n)
		}
		var st string
		for t0 := time.Now(); time.Since(t0) < 30*time.Second; time.Sleep(500 * time.Millisecond) {
			_, b := w.do("GET", "/api/workflows/"+id, "")
			var run map[string]any
			_ = json.Unmarshal([]byte(b), &run)
			if st = fmt.Sprint(run["status"]); st == "failed" || st == "dead_lettered" {
				break
			}
		}
		if st != "failed" && st != "dead_lettered" {
			t.Errorf("the run is %q; want failed or dead_lettered (the segment-end write was refused too)", st)
		}
		if !strings.Contains(w.out.String(), "finalize error") {
			t.Errorf("UNMEASURED: the worker never logged \"finalize error\": the case did not take the terminal-failure path it is named for")
		}
	})
}

// stateRead is one reply to GET /api/workflows/<id>/query?key=<key>: its status, its body, and the value decoded from it. value is "" unless the status is 200 and the body
// decodes, so a refusal (the worker's rate limiter answers 429, cleat#4662) is never read as a stored empty value, and String names the status and body of THIS reply.
type stateRead struct {
	key    string
	status int
	body   string
	value  string
}

func (r stateRead) String() string {
	return fmt.Sprintf("%s=%q (HTTP %d %s)", r.key, r.value, r.status, r.body)
}

// readState reads one published query key of a run, once, and keeps the reply's status and body.
func readState(do func(method, path, body string) (int, string), id, key string) stateRead {
	status, b := do("GET", "/api/workflows/"+id+"/query?key="+key, "")
	r := stateRead{key: key, status: status, body: b}
	if status != http.StatusOK {
		return r
	}
	var q struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal([]byte(b), &q); err == nil {
		r.value = strings.Trim(q.Value, `"`)
	}
	return r
}

// readStateKey is readState's value, without the quotes the API wraps a JSON string in; "" when it cannot be read. For the caller that only polls for a value (startRun).
func readStateKey(do func(method, path, body string) (int, string), id, key string) string {
	return readState(do, id, key).value
}

// afterFirstUpdateMsg and afterBothUpdatesMsg are the failure texts of the two reads in the "two updates" loop. They print the reply the assertion judged, status and body
// included, so a refusal reads as a refusal. TestAStateReadRefusedByTheRateLimiterIsNamedNotReadAsEmpty calls the same functions.
func afterFirstUpdateMsg(round int, got stateRead) string {
	return fmt.Sprintf("round %d: the read made right after the first update's promise resolved returned %s; want v=\"1\" (or \"2\" if the second has already finished). "+
		"v=\"0\" with HTTP 200 is the cleat#4546 window: the promise settled in the middle of the segment, before the state its handler set was stored", round, got)
}

func afterBothUpdatesMsg(round int, got stateRead) string {
	return fmt.Sprintf("round %d: after both updates %s; want v=\"2\"", round, got)
}

// cleat#4662: a state read refused by the rate limiter is named as a refusal, with its status and body, and never read as an empty value. No database: do is a stub.
func TestAStateReadRefusedByTheRateLimiterIsNamedNotReadAsEmpty(t *testing.T) {
	const refusal = `{"error":"rate limit exceeded","retry_after_ms":1000}`
	for _, tc := range []struct {
		name       string
		status     int
		body       string
		wantValue  string
		wantInText []string
	}{
		{"429 from the rate limiter", http.StatusTooManyRequests, refusal, "", []string{"HTTP 429", refusal}},
		{"200 with a stored value", http.StatusOK, `{"key":"v","value":"\"2\""}`, "2", []string{`v="2"`, "HTTP 200"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked string
			do := func(method, path, body string) (int, string) {
				asked = method + " " + path
				return tc.status, tc.body
			}
			got := readState(do, "run-1", "v")
			if asked != "GET /api/workflows/run-1/query?key=v" {
				t.Errorf("asked %q", asked)
			}
			if got.status != tc.status || got.body != tc.body || got.value != tc.wantValue {
				t.Errorf("readState = {status %d, body %q, value %q}; want {status %d, body %q, value %q}", got.status, got.body, got.value, tc.status, tc.body, tc.wantValue)
			}
			if v := readStateKey(do, "run-1", "v"); v != tc.wantValue {
				t.Errorf("readStateKey = %q; want %q", v, tc.wantValue)
			}
			for _, text := range []string{afterBothUpdatesMsg(5, got), afterFirstUpdateMsg(5, got)} {
				for _, want := range tc.wantInText {
					if !strings.Contains(text, want) {
						t.Errorf("failure text %q does not carry %q", text, want)
					}
				}
			}
		})
	}
}
