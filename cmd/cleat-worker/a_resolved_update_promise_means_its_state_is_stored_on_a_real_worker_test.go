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
// In both the caller's promise stays resolved with the first answer, `update_received` stays at 1, `update_completed` reaches 1, the run is not failed, and a second update is
// answered. Publishing the query state before settling puts one more write ahead of the settle, which is why these run against the change and not only against the old code.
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
	args := append([]string{"--driver=postgres", "--db=" + e.dsn, "--migrate-db=" + e.ownerDSN, "--api-addr=127.0.0.1:0"}, extra...)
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

// setOutage refuses the first n update_completed inserts, with a message the worker reads as a lost connection, and admits the rest.
func (e *updateStateEnv) setOutage(t *testing.T, n int) {
	t.Helper()
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS zz_budget (n int)`,
		`DELETE FROM zz_budget`,
		fmt.Sprintf(`INSERT INTO zz_budget VALUES (%d)`, n),
		`DROP SEQUENCE IF EXISTS zz_seq`,
		`CREATE SEQUENCE zz_seq`,
		`GRANT USAGE ON SEQUENCE zz_seq TO PUBLIC`,
		`GRANT SELECT ON zz_budget TO PUBLIC`,
		`CREATE OR REPLACE FUNCTION zz_fail_update_completed() RETURNS trigger SECURITY DEFINER AS $$ BEGIN IF nextval('zz_seq') <= (SELECT n FROM zz_budget) THEN RAISE EXCEPTION 'connection refused (injected outage)'; END IF; RETURN NEW; END $$ LANGUAGE plpgsql`,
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
				got := readStateKey(w.do, id, "v")
				if got != "1" && got != "2" {
					t.Errorf("round %d: the read made right after the first update's promise resolved returned v=%q; want \"1\" (or \"2\" if the second has already finished). "+
						"\"0\" is the cleat#4546 window: the promise settled in the middle of the segment, before the state its handler set was stored", r, got)
				}
				w.waitSettled(t, id, p2, 20*time.Second)
				if final := readStateKey(w.do, id, "v"); final != "2" {
					t.Errorf("round %d: after both updates v=%q; want \"2\"", r, final)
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
			env.setOutage(t, tc.refuse)
			w := env.start(t)
			id := w.startRun(t)
			p1 := w.sendUpdate(t, id, "bump")
			if s, r := w.waitSettled(t, id, p1, 30*time.Second); s != "resolved" || r != `{"n":1}` {
				t.Fatalf("the promise settled as %s %q; want resolved {\"n\":1} (the handler's answer, whatever the event write did)", s, r)
			}
			if got := readStateKey(w.do, id, "applied"); got != "1" {
				t.Errorf("applied=%q right after the promise resolved; want \"1\": the state is stored before the promise settles even when the event write is refused", got)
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
}

// readStateKey reads one published query key of a run and returns its value without the quotes the API wraps a JSON string in; "" when it cannot be read.
func readStateKey(do func(method, path, body string) (int, string), id, key string) string {
	_, b := do("GET", "/api/workflows/"+id+"/query?key="+key, "")
	var q struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal([]byte(b), &q); err != nil {
		return ""
	}
	return strings.Trim(q.Value, `"`)
}
