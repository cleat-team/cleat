package main

// cleat#4538, on the real worker binary, a real guest and PostgreSQL: cleat/dagrun's Run, with Done, Cancelled, OnStart and OnComplete, across suspends and a worker
// restart. The package's own tests run it on a recording host; nothing before this ran the executor on a worker.
//
// The guest is testdata/dagrunreal: a decomposition-shaped DAG whose leaves are children of the same definition, started under ParentClosePolicyTerminate.
//
// What the test trusts. The guest reports what Run returned, but every timing claim is read from the DATABASE (the children's workflow_leases and workflow_payloads rows), and
// is a comparison of two stored timestamps, never against the wall clock. The guest's own NowMs is the last recorded event's time, not a start instant, so it is never asserted on.
//
// PostgreSQL only; skips when no PostgreSQL DSN is set (CLEAT_TEST_POSTGRES, or CLEAT_TEST_DB, which test-go/commands sets).

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

type dagRunEnv struct {
	// fixture is the directory under testdata/ the guest is built from, and the name it is deployed under.
	fixture                    string
	bin, dsn, ownerDSN, apiKey string
	owner                      *sql.DB
	wasm                       []byte
	deployed                   bool
}

type dagRunWorker struct {
	do   func(method, path, body string) (int, string)
	out  *syncBuffer
	kill func()
}

// wasmImports returns the function names a module imports, read from its import section.
func wasmImports(t *testing.T, wasm []byte) map[string]bool {
	t.Helper()
	if len(wasm) < 8 || string(wasm[:4]) != "\x00asm" {
		t.Fatalf("UNMEASURED: not a wasm module")
	}
	rd := wasm[8:]
	uleb := func() uint64 {
		v, n := binary.Uvarint(rd)
		if n <= 0 {
			t.Fatalf("UNMEASURED: bad LEB128 in the wasm module")
		}
		rd = rd[n:]
		return v
	}
	name := func() string {
		n := int(uleb())
		s := string(rd[:n])
		rd = rd[n:]
		return s
	}
	out := map[string]bool{}
	for len(rd) > 0 {
		id := rd[0]
		rd = rd[1:]
		size := int(uleb())
		sec := rd[:size]
		rd = rd[size:]
		if id != 2 {
			continue
		}
		rd = sec // parse the import section with the helpers above; nothing after it is read
		count := int(uleb())
		for i := 0; i < count; i++ {
			_ = name() // module
			field := name()
			kind := rd[0]
			rd = rd[1:]
			switch kind {
			case 0: // func: type index
				uleb()
				out[field] = true
			case 1: // table: reftype, limits
				rd = rd[1:]
				flags := uleb()
				uleb()
				if flags&1 != 0 {
					uleb()
				}
			case 2: // memory: limits
				flags := uleb()
				uleb()
				if flags&1 != 0 {
					uleb()
				}
			case 3: // global: valtype, mutability
				rd = rd[2:]
			default:
				t.Fatalf("UNMEASURED: unknown import kind %d", kind)
			}
		}
		return out
	}
	t.Fatalf("UNMEASURED: no import section")
	return nil
}

func newDagRunEnv(t *testing.T) *dagRunEnv {
	t.Helper()
	return newRealWorkerEnv(t, "dagrunreal", "cleat_child_workflow_with_options", "cleat_await_any_child", "cleat_poll_cancellation", "cleat_poll_signal")
}

// newRealWorkerEnv builds the worker and the guest in testdata/<fixture>, checks that the guest imports every host call in wantImports, and prepares a scratch
// PostgreSQL database with an API key. cleat#4691's determinism test shares it with the DAG test.
func newRealWorkerEnv(t *testing.T, fixture string, wantImports ...string) *dagRunEnv {
	t.Helper()
	c := deployDialect{"postgres", "CLEAT_TEST_POSTGRES", "postgres"}
	if c.admin() == "" {
		t.Skip("no PostgreSQL DSN: set CLEAT_TEST_POSTGRES or CLEAT_TEST_DB")
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	e := &dagRunEnv{fixture: fixture, bin: filepath.Join(t.TempDir(), "cleat-worker")}
	build := exec.Command("go", "build", "-o", e.bin, "./cmd/cleat-worker")
	build.Dir = repoRoot
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	wasmDir := t.TempDir()
	cb := exec.Command("go", "run", "./cmd/cleat", "build", "--target", "go", "-o", wasmDir, "./testdata/"+fixture)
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

	// The build must have read the host calls dagrun and the hooks make. cleat_child_workflow_with_options and cleat_await_any_child come from dagrun's directive;
	// cleat_poll_cancellation and cleat_poll_signal are named only inside the fixture's hook closures, so their presence shows the build read calls inside closures. Without the
	// import PollCancellation answers false without saying so, and a cancel scenario would measure an unwired poll.
	imports := wasmImports(t, e.wasm)
	for _, want := range wantImports {
		if !imports[want] {
			t.Fatalf("the built guest does not import %s (it imports %d functions): the hook that needs it would be unwired", want, len(imports))
		}
	}
	// Negative control: a name the fixture never reaches must read as absent, or the list above is not the module's.
	if imports["cleat_create_promise"] {
		t.Fatalf("UNMEASURED: the import reader reports cleat_create_promise, which the fixture never calls")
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

// start boots a worker over the shared database and stops it when the subtest ends. It kills only the process it started.
func (e *dagRunEnv) start(t *testing.T, extra ...string) *dagRunWorker {
	t.Helper()
	args := []string{"--driver=postgres", "--db=" + e.dsn, "--migrate-db=" + e.ownerDSN, "--api-addr=127.0.0.1:0"}
	args = append(args, extra...)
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
	w := &dagRunWorker{out: out, kill: kill}
	w.do = func(method, path, body string) (int, string) {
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
		payload, _ := json.Marshal(map[string]string{"name": e.fixture, "wasm_bytes_base64": base64.StdEncoding.EncodeToString(e.wasm)})
		if status, body := w.do("POST", "/api/definitions", string(payload)); status != http.StatusCreated && status != http.StatusOK {
			t.Fatalf("UNMEASURED: deploying the guest = %d %s", status, body)
		}
		e.deployed = true
	}
	return w
}

func (w *dagRunWorker) startDag(t *testing.T, in map[string]any) string {
	t.Helper()
	in["__entry_point"] = "dag"
	body, _ := json.Marshal(map[string]any{"input": in})
	_, sb := w.do("POST", "/api/workflows/dagrunreal/start", string(body))
	var st map[string]any
	_ = json.Unmarshal([]byte(sb), &st)
	id, _ := st["id"].(string)
	if id == "" {
		t.Fatalf("UNMEASURED: start answered %s", sb)
	}
	return id
}

// childRow is one child of the parent, as stored.
type childRow struct {
	name      string
	created   time.Time
	completed sql.NullTime
	status    string
}

// waitForChild waits until the parent has a child row named name, so a test cancels while that task runs rather than after a guessed delay.
func (e *dagRunEnv) waitForChild(t *testing.T, parent, name string) {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if _, ok := e.children(t, parent)[name]; ok {
			return
		}
	}
	t.Fatalf("UNMEASURED: no child row %q for %s within 60s", name, parent)
}

func (e *dagRunEnv) children(t *testing.T, parent string) map[string]childRow {
	t.Helper()
	rows, err := e.owner.Query(`SELECT p.input->>'name', l.created_at, p.completed_at, l.status
		FROM workflow_leases l JOIN workflow_payloads p ON p.id = l.id WHERE l.parent_workflow_id = $1`, parent)
	if err != nil {
		t.Fatalf("UNMEASURED: reading the children of %s: %v", parent, err)
	}
	defer rows.Close()
	out := map[string]childRow{}
	for rows.Next() {
		var r childRow
		if err := rows.Scan(&r.name, &r.created, &r.completed, &r.status); err != nil {
			t.Fatalf("UNMEASURED: scanning a child row: %v", err)
		}
		if _, dup := out[r.name]; dup {
			t.Errorf("two child rows for %q: a task was started twice", r.name)
		}
		out[r.name] = r
	}
	return out
}

// parentOutcome waits for the parent run to end and returns the guest's report, the parent's lease status and its completed_at.
func (e *dagRunEnv) parentOutcome(t *testing.T, id string, within time.Duration) (rep dagReport, status string, completed time.Time) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		var result sql.NullString
		var done sql.NullTime
		err := e.owner.QueryRow(`SELECT l.status, p.result::text, p.completed_at FROM workflow_leases l JOIN workflow_payloads p ON p.id = l.id WHERE l.id = $1`, id).Scan(&status, &result, &done)
		if err == nil && done.Valid {
			completed = done.Time
			if !result.Valid {
				t.Fatalf("parent %s ended %s with no result", id, status)
			}
			raw := result.String
			var s string
			if json.Unmarshal([]byte(raw), &s) == nil { // a guest's string result is stored as a JSON string
				raw = s
			}
			if err := json.Unmarshal([]byte(raw), &rep); err != nil {
				t.Fatalf("parent %s result %q is not the guest's report: %v", id, raw, err)
			}
			return rep, status, completed
		}
		if time.Now().After(deadline) {
			t.Fatalf("parent %s did not end within %v (status %q, err %v)", id, within, status, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

type dagReport struct {
	Status    map[string]string `json:"status"`
	Stopped   bool              `json:"stopped"`
	Order     []string          `json:"order"`
	StartedMs map[string]int64  `json:"started_ms"`
	Err       string            `json:"err"`
}

var decompositionStatus = map[string]string{
	"slow": "done", "fast": "done", "after_fast": "done", "prior": "done", "after_prior": "done", "join": "done",
	"fails": "failed", "errs": "failed",
	"blocked_a": "blocked", "blocked_b": "blocked", "after_errs": "blocked",
}

// The guest's start order: batch 1 is the roots and the Done root's released dependent, by (priority, name); batch 2 follows fast's end; join follows slow's.
var decompositionOrder = []string{"after_prior", "errs", "fast", "slow", "after_fast", "fails", "join"}

// restarted is true when the run's worker was killed and replaced partway; the level-mate timing check below does not hold after a restart.
func (e *dagRunEnv) assertDecomposition(t *testing.T, rep dagReport, kids map[string]childRow, restarted bool) {
	t.Helper()
	if !equalStrMap(rep.Status, decompositionStatus) {
		t.Errorf("statuses = %v\nwant       %v", rep.Status, decompositionStatus)
	}
	if rep.Stopped || rep.Err != "" {
		t.Errorf("stopped=%v err=%q, want neither", rep.Stopped, rep.Err)
	}
	if strings.Join(rep.Order, ",") != strings.Join(decompositionOrder, ",") {
		t.Errorf("start order = %v, want %v", rep.Order, decompositionOrder)
	}
	// Exactly one row per started task, and none for prior (Done) or the blocked three.
	var names []string
	for n := range kids {
		names = append(names, n)
	}
	sort.Strings(names)
	want := append([]string(nil), decompositionOrder...)
	sort.Strings(want)
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("child rows = %v, want %v", names, want)
	}
	for _, n := range []string{"prior", "blocked_a", "blocked_b", "after_errs"} {
		if _, ok := kids[n]; ok {
			t.Errorf("%s has a child row, but it must never have started", n)
		}
	}
	// Causal checks, on the stored timestamps. Batch 1 = the four roots' starts; batch 2 can only start after fast ends, which comes after every batch-1 insert (the executor starts
	// the whole ready batch before it awaits), so every batch-2 row is created after every batch-1 row.
	batch1 := []string{"after_prior", "errs", "fast", "slow"}
	batch2 := []string{"after_fast", "fails"}
	for _, b2 := range batch2 {
		for _, b1 := range batch1 {
			if !kids[b2].created.After(kids[b1].created) {
				t.Errorf("%s was created at %v, not after %s at %v", b2, kids[b2].created, b1, kids[b1].created)
			}
		}
		if f := kids["fast"]; !f.completed.Valid || !kids[b2].created.After(f.completed.Time) {
			t.Errorf("%s was created before fast completed", b2)
		}
		// slow runs 10 s and fast 1 s: a 9 s margin, not causality. A later edit that shortens slow below fast's end plus the start latency will make this flaky.
		// Only without a restart: after one, both sleeps' deadlines have passed (DurableSleep completes at once when its deadline is behind real time), so slow can complete
		// before the parent processes fast's end and creates batch 2. That is a legal state, not a held level-mate.
		if s := kids["slow"]; !restarted && (!s.completed.Valid || !kids[b2].created.Before(s.completed.Time)) {
			t.Errorf("%s was created after slow completed: it waited for its level-mate", b2)
		}
	}
	for _, p := range []string{"slow", "after_fast", "after_prior"} {
		if c := kids[p]; !c.completed.Valid || !kids["join"].created.After(c.completed.Time) {
			t.Errorf("join was created before its parent %s completed", p)
		}
	}
}

func equalStrMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func (w *dagRunWorker) divergences() int {
	return strings.Count(strings.ToLower(w.out.String()), "diverge")
}

func TestADagRunReportsEveryTaskOnARealWorker(t *testing.T) {
	env := newDagRunEnv(t)

	t.Run("A: a decomposition-shaped DAG", func(t *testing.T) {
		w := env.start(t)
		t0 := time.Now()
		id := w.startDag(t, map[string]any{"scenario": "decomposition", "done": []string{"prior"}})
		rep, _, _ := env.parentOutcome(t, id, 120*time.Second)
		env.assertDecomposition(t, rep, env.children(t, id), false)
		t.Logf("A: ended in %v, divergence lines: %d", time.Since(t0).Round(100*time.Millisecond), w.divergences())
	})

	t.Run("B: the same, with the worker killed partway and a fresh one started", func(t *testing.T) {
		w1 := env.start(t)
		t0 := time.Now()
		id := w1.startDag(t, map[string]any{"scenario": "decomposition", "done": []string{"prior"}})
		time.Sleep(4 * time.Second)
		var claimed, total int
		_ = env.owner.QueryRow(`SELECT count(*) FILTER (WHERE assigned_to IS NOT NULL), count(*) FROM workflow_leases WHERE id = $1 OR parent_workflow_id = $1`, id).Scan(&claimed, &total)
		w1.kill()
		t.Logf("B: at the kill, %d of %d of the parent's runs were claimed (0 means a restart of suspended runs, not a reclaim of claimed ones)", claimed, total)
		w2 := env.start(t)
		// A claimed run cannot be reclaimed faster than about 57 s (the reclaim floor plus a reaper tick), and tests/crash allows 240 s for the same reason.
		rep, _, _ := env.parentOutcome(t, id, 240*time.Second)
		// B's property is the same statuses and order after a restart, and no duplicate start: assertDecomposition checks both (one row per task).
		// It skips the level-mate margin check (restarted=true): the restart expires slow's deadline, see the comment in assertDecomposition.
		env.assertDecomposition(t, rep, env.children(t, id), true)
		t.Logf("B: ended in %v after the restart; divergence lines on the second worker: %d", time.Since(t0).Round(100*time.Millisecond), w2.divergences())
	})

	t.Run("C: a cooperative cancel stops the next start", func(t *testing.T) {
		w := env.start(t)
		id := w.startDag(t, map[string]any{"scenario": "chain", "cancel": "poll"})
		env.waitForChild(t, id, "a")
		if code, b := w.do("POST", "/api/workflows/"+id+"/cancel", `{"reason":"test"}`); code != http.StatusOK {
			t.Fatalf("cancel = %d %s", code, b)
		}
		rep, _, _ := env.parentOutcome(t, id, 120*time.Second)
		kids := env.children(t, id)
		t.Logf("C: statuses=%v stopped=%v err=%q rows=%d", rep.Status, rep.Stopped, rep.Err, len(kids))
		want := map[string]string{"a": "done", "b": "not_started", "c": "not_started"}
		if !equalStrMap(rep.Status, want) || !rep.Stopped {
			t.Errorf("statuses=%v stopped=%v, want %v and stopped", rep.Status, rep.Stopped, want)
		}
		if len(kids) != 1 {
			t.Errorf("%d child rows, want 1 (only a)", len(kids))
		}
	})

	// C2 is the resume hazard of Cancelled written with PollCancellation (cleat#4691, fixed): a fresh poll at the end of history, before any recording call, used to see replay mode and answer false. The same chain, with a durable sleep AFTER Run so the parent resumes once more, is run
	// with both recipes; each subtest asserts what it measured.
	for _, tc := range []struct {
		cancel      string
		extra       []string
		label       string
		wantStopped bool
	}{
		{"poll", nil, "residency on, the default", true},
		{"signal", nil, "residency on, the default", true},
		// MEASURED 2026-12-01, before cleat#4691: with every resume replaying, a cancel that PollCancellation would have reported was not seen at the next start, and the whole chain
		// ran (a, b and c done, 3 child rows, no divergence logged), because the poll at the end of recorded history answered false while the run was still in replay mode. Since
		// cleat#4691 the poll reads the store there, so this row expects the cancel to be seen: stopped, 1 child row, no divergence. The package doc of cleat/dagrun still prefers
		// PollSignal where the parent may be replayed.
		{"poll", []string{"--resident-max-runs=0"}, "residency off, so every resume replays", true},
		{"signal", []string{"--resident-max-runs=0"}, "residency off, so every resume replays", true},
	} {
		cancel := tc.cancel
		t.Run("C2: cancel by "+cancel+", "+tc.label, func(t *testing.T) {
			w := env.start(t, tc.extra...)
			id := w.startDag(t, map[string]any{"scenario": "chain", "cancel": cancel, "sleep_after_ms": 1000})
			env.waitForChild(t, id, "a")
			if cancel == "poll" {
				if code, b := w.do("POST", "/api/workflows/"+id+"/cancel", `{"reason":"test"}`); code != http.StatusOK {
					t.Fatalf("cancel = %d %s", code, b)
				}
			} else if code, b := w.do("POST", "/api/workflows/"+id+"/signal", `{"signal_name":"dag-cancel","payload":"x"}`); code != http.StatusOK {
				t.Fatalf("signal = %d %s", code, b)
			}
			rep, status, _ := env.parentOutcome(t, id, 120*time.Second)
			kids := env.children(t, id)
			t.Logf("C2 (%s, %s): parent=%s statuses=%v stopped=%v err=%q rows=%d divergence lines=%d", cancel, tc.label, status, rep.Status, rep.Stopped, rep.Err, len(kids), w.divergences())
			want, wantRows := map[string]string{"a": "done", "b": "not_started", "c": "not_started"}, 1
			if !tc.wantStopped {
				want, wantRows = map[string]string{"a": "done", "b": "done", "c": "done"}, 3
			}
			if status != "done" || rep.Stopped != tc.wantStopped || !equalStrMap(rep.Status, want) || len(kids) != wantRows {
				t.Errorf("parent=%s stopped=%v statuses=%v rows=%d; want stopped=%v statuses=%v rows=%d", status, rep.Stopped, rep.Status, len(kids), tc.wantStopped, want, wantRows)
			}
			if n := w.divergences(); n != 0 {
				t.Errorf("%d divergence lines in the worker's output", n)
			}
		})
	}

	t.Run("D: Stop leaves the running children to their close policy, which terminates them", func(t *testing.T) {
		w := env.start(t)
		id := w.startDag(t, map[string]any{"scenario": "stop"})
		rep, status, _ := env.parentOutcome(t, id, 120*time.Second)
		want := map[string]string{"trigger": "failed", "long1": "running", "long2": "running", "after_long": "not_started"}
		if !equalStrMap(rep.Status, want) || !rep.Stopped || status != "done" {
			t.Errorf("parent=%s stopped=%v statuses=%v; want done, stopped, %v", status, rep.Stopped, rep.Status, want)
		}
		// The parent has finished; its running children follow ParentClosePolicyTerminate. Read their end states from the engine.
		var seen map[string]childRow
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
			seen = env.children(t, id)
			if seen["long1"].status == "terminated" && seen["long2"].status == "terminated" {
				break
			}
		}
		t.Logf("D-Stop: child end states after the parent finished: long1=%s long2=%s (rows: %d)", seen["long1"].status, seen["long2"].status, len(seen))
		for _, n := range []string{"long1", "long2"} {
			if seen[n].status != "terminated" {
				t.Errorf("%s is %q after the parent finished; want terminated", n, seen[n].status)
			}
		}
		if _, ok := seen["after_long"]; ok {
			t.Error("after_long has a child row, but Stop must start nothing more")
		}
	})

	t.Run("D: Drain awaits every running child and calls OnComplete for each", func(t *testing.T) {
		w := env.start(t)
		id := w.startDag(t, map[string]any{"scenario": "drain"})
		rep, status, parentDone := env.parentOutcome(t, id, 120*time.Second)
		want := map[string]string{"trigger": "failed", "long1": "done", "long2": "done", "after_long": "not_started"}
		if !equalStrMap(rep.Status, want) || !rep.Stopped || status != "done" {
			t.Errorf("parent=%s stopped=%v statuses=%v; want done, stopped, %v", status, rep.Stopped, rep.Status, want)
		}
		kids := env.children(t, id)
		if _, ok := kids["after_long"]; ok {
			t.Error("after_long has a child row, but nothing starts during a drain")
		}
		for _, n := range []string{"long1", "long2"} {
			if c := kids[n]; !c.completed.Valid || !parentDone.After(c.completed.Time) {
				t.Errorf("the parent ended at %v, not after %s completed (%v): it did not wait", parentDone, n, c.completed)
			}
		}
		t.Logf("D-Drain: divergence lines: %d", w.divergences())
		if n := w.divergences(); n != 0 {
			t.Errorf("%d divergence lines in the worker's output", n)
		}
	})

	t.Run("E: MaxParallelism 2 over 4 roots keeps at most two running", func(t *testing.T) {
		w := env.start(t)
		id := w.startDag(t, map[string]any{"scenario": "parallel", "max_parallelism": 2})
		rep, _, _ := env.parentOutcome(t, id, 120*time.Second)
		kids := env.children(t, id)
		if len(kids) != 4 {
			t.Fatalf("%d child rows, want 4", len(kids))
		}
		for n, s := range rep.Status {
			if s != "done" {
				t.Errorf("%s = %s, want done", n, s)
			}
		}
		// At r's creation at most one other child is created and not yet completed. AwaitAnyChild answers one child at a time, so the third start follows the FIRST completion, which
		// may come before or after the second child's: the shape is an invariant, not "started in pairs".
		var rows []childRow
		for _, r := range kids {
			rows = append(rows, r)
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].created.Before(rows[j].created) })
		for _, r := range rows {
			running := 0
			for _, s := range rows {
				if s.name != r.name && !s.created.After(r.created) && (!s.completed.Valid || s.completed.Time.After(r.created)) {
					running++
				}
			}
			if running > 1 {
				t.Errorf("when %s was created, %d other children were running; want at most 1", r.name, running)
			}
		}
		// The first two are both created before any child completed: the parallelism of 2 is used. Each leaf runs 1 s, so this rests on a margin of about a second.
		for _, r := range rows[:2] {
			for _, s := range rows {
				if s.completed.Valid && !s.completed.Time.After(r.created) {
					t.Errorf("%s completed before %s was created: the first two did not run together", s.name, r.name)
				}
			}
		}
	})
}
