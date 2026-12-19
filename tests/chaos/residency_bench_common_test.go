//go:build chaos && bench

package chaos

// The dialect-agnostic machinery of the resident-run latency benchmark (cleat#4187): the arms, the row bodies, the sample record, the report, and
// the small store interface the two database-specific files implement.
//
// Why this is an extraction and not a second copy. The row bodies are ~150 lines and the report and separation path ~130 more, and both encode
// decisions that a second copy would drift from: which path each cell is about, that trial 0 of every cell is discarded, that the arms are rotated
// across reps, that a cell above the load threshold is marked NOISY, and that a row which cannot establish its precondition is UNMEASURED and not a
// zero. Two copies of that are two chances to measure different things and call them the same row. tests/chaos/residency_bench_test.go keeps its
// PostgreSQL implementation (pgBenchStore) and every SQL literal it ran before this file existed, byte-identical, so the rows it publishes stay
// comparable with the 2026-11-26 ones; tests/chaos/residency_bench_dialects_test.go implements the same interface for MySQL and SQL Server.
//
// The interface is deliberately small and one-way: the rows ask the store questions and never learn which dialect is answering. What a dialect has
// to be able to say is
//
//   - which path a run is on, and WHY it could not say (a probe that fails must not read as "not parked yet", which is a slowness reading);
//   - whether a run has finished, and its row's state when it reports that it never parked;
//   - how many statements (or batches) the store executed, with the quantity NAMED, since a batch may carry more than one statement and the two
//     are never equated;
//   - whether that quantity is filtered to the worker's own role, which is the difference between a per-wake cost and a figure that includes
//     everyone else's statements on the instance.
//
// What it must NOT do is decide the row. The `queries` row is here, not in a store, because no store can own it: it drives c.start, c.arrival,
// c.parked, c.signal and c.done, so a `queries(waits)` method would have to re-implement the whole row context to be implementable.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// benchStore is the database side of one cell. Every method is dialect-specific; nothing above it is.
type benchStore interface {
	// suspendedNow is one probe: is the run PARKED in the store right now (ready, unassigned, due more than 2 s from now)? A non-empty why is a
	// probe that could not answer, which the caller must not read as "not parked yet": a wrong DSN parameter or a refused statement would
	// otherwise be reported as a slow wake.
	suspendedNow(id string) (ok bool, why string)
	// dueNow is the same probe without the slack, for a wait inside the residency window that is short by design.
	dueNow(id string) (ok bool, why string)
	// state describes the run's row, for the message a run that never parked needs.
	state(id string) string
	// done reports whether the run has left ready/running.
	done(id string) bool
	// forget deletes the run's rows. It is a no-op where an arm start already cleared them.
	forget(id string)
	// resetCounter zeroes the counter where the source supports it, and returns why not where it does not (a cumulative counter is measured by
	// deltas, which is what this row uses, so "no reset" is not a failure).
	resetCounter() string
	// counterRead reads the counter and names the quantity and the source it came from.
	counterRead() (val float64, quantity, counter, why string)
	// roleFiltered says the quantity is filtered to the worker's own role, i.e. the harness's own polling is excluded.
	roleFiltered() bool
	// probe issues n statements with a known count, on a connection already established (a connection handshake's own statements would
	// otherwise be inside the known-positive's delta).
	probe(n int) string
	// predecessor returns what this dialect's earlier row published, as extra keys and a line of text; nil and "" where there is no earlier
	// row. Those numbers are a different quantity over a different window and are never comparable with the per-wake figure beside them.
	predecessor(q benchQueries) (extra map[string]any, text string)
	// loadHistory times the REAL WorkflowStore.LoadEventHistory(ctx, id) through this dialect's own store factory, reps times, and returns the
	// median, the individual readings, the number of events the history holds, and why it could not answer. It is the store-side proxy for the
	// worker-path history load, which has no duration instrument at all (cmd/cleat-worker/setup.go:4653). The caller gates the event count
	// independently (it must be K+3), because a read through a mis-pointed connection returns 0 rows with NO error.
	loadHistory(id string, k, reps int) (median time.Duration, values []float64, events int, why string)
}

// benchCycle is one wake window: the counter read immediately before the signal and again at the guest's next step, with the window's own length.
// The raw values are kept so a reader can recompute the median and see a single wild cycle for what it is, rather than only its median.
type benchCycle struct {
	Before  float64 `json:"before"`
	After   float64 `json:"after"`
	Delta   float64 `json:"delta"`
	Seconds float64 `json:"seconds"` // the window itself: first read to second read
}

// benchQueries is one `queries` rep before it is written: what was counted, over which window, and the numbers.
type benchQueries struct {
	Quantity, Counter string
	Waits             int
	PerWake, Raw, Net float64 // the per-wake figure with the counter's own reads subtracted, the same without them, and that net of the idle rate
	Overhead, Idle    float64
	Total, Wall       float64
	Cycles            []benchCycle
	KP                benchKP
	InstanceWide      bool
	ResetWhy          string
}

// benchKP is the queries source's known-positive for one cell: two back-to-back reads of the counter measure what a read of it costs (r), then n
// statements with a known count are issued and the counter must rise by n to n+2r. The bound is a range because whether the counter's reported
// value includes the statement that reads it is the source's own business and this measures it rather than assuming it. A source that fails is
// UNMEASURED with the reading that failed it — never a zero, and never a silent substitution.
type benchKP struct {
	Readable          bool
	Overhead          float64
	Delta, Want       float64
	Quantity, Counter string
	Why               string
}

// benchKPStatements is the known count the known-positive issues. Twenty is enough to separate a statement counter from a page-read counter (the
// tree's other SQL Server precedent counts 1.2 to 1.3 packets per request) and small enough to run before every cell.
const benchKPStatements = 20

// benchKnownPositive measures one cell's counter against a known number of statements, once, before the arms: it is the control that decides
// whether the `queries` row may be published at all. A source whose known-positive fails is reported UNMEASURED naming the counter and the reading,
// and the cell's queries row says so rather than printing a number.
func benchKnownPositive(st benchStore, n int) benchKP {
	kp := benchKP{Want: float64(n)}
	_ = st.resetCounter()
	v1, quantity, counter, why := st.counterRead()
	if why != "" {
		kp.Why = "reading the counter: " + why
		return kp
	}
	v2, _, _, why := st.counterRead()
	if why != "" {
		kp.Why = "reading the counter twice: " + why
		return kp
	}
	kp.Quantity, kp.Counter = quantity, counter
	kp.Overhead = v2 - v1
	if kp.Overhead < 0 {
		kp.Why = fmt.Sprintf("the counter went BACKWARDS between two back-to-back reads (%.0f then %.0f): it is not a cumulative counter this row can use", v1, v2)
		return kp
	}
	if why := st.probe(n); why != "" {
		kp.Why = "issuing the known statements: " + why
		return kp
	}
	v3, _, _, why := st.counterRead()
	if why != "" {
		kp.Why = "reading the counter after the known statements: " + why
		return kp
	}
	kp.Delta = v3 - v2
	if kp.Delta < float64(n) || kp.Delta > float64(n)+2*kp.Overhead {
		kp.Why = fmt.Sprintf("the known-positive failed: %d statements were issued and %s rose by %.0f, want %d to %.0f (a read of the counter costs %.0f)",
			n, counter, kp.Delta, n, float64(n)+2*kp.Overhead, kp.Overhead)
		return kp
	}
	kp.Readable = true
	return kp
}

func loadBenchConfig(t *testing.T) benchConfig {
	t.Helper()
	c, err := parseBenchConfig(os.Getenv)
	if err != nil {
		t.Fatalf("UNMEASURED: %v. This is a failure of the invocation, not a result.", err)
	}
	return c
}

// benchArm is one worker configuration. nil flags leave the product default in force: that is what "on" means.
type benchArm struct {
	name  string
	flags []string
}

var benchArms = []benchArm{{"on", nil}, {"off", residencyOff}, {"on2", nil}}

// benchSample is one cell of one rep of one arm.
type benchSample struct {
	Row, Cell, Arm string
	Rep            int
	Durations      []time.Duration `json:"-"`
	MS             []float64       `json:"samples_ms,omitempty"`
	Excluded       int             `json:"excluded_wrong_path"`
	Paths          map[string]int  `json:"paths,omitempty"`
	LoadBefore     float64         `json:"load_before"`
	LoadAfter      float64         `json:"load_after"`
	Noisy          bool            `json:"noisy"`
	Unmeasured     string          `json:"unmeasured,omitempty"`
	// Summary is the line reportBench prints for this rep where the row has no durations to pool (the `queries` row's quantity is the store's
	// counter). It exists so that a dialect's number reaches the log: a printer hard-coded to PostgreSQL's per-cycle keys printed nothing for a row
	// whose keys are per-wake, and the run then had a row in its raw file that nobody saw. The row body renders it, from what was counted.
	Summary string         `json:"summary,omitempty"`
	Extra   map[string]any `json:"extra,omitempty"`
}

var loadRe = regexp.MustCompile(`load averages?: *([0-9]+[.,]?[0-9]*)`)

func benchLoad() float64 {
	out, err := exec.Command("uptime").Output()
	if err != nil {
		return -1
	}
	m := loadRe.FindSubmatch(out)
	if m == nil {
		return -1
	}
	f, _ := strconv.ParseFloat(strings.Replace(string(m[1]), ",", ".", 1), 64)
	return f
}

// benchCtx is one worker, one arm, one rep. It holds no *env: a dialect cell has no PostgreSQL DSN and must not need one, so everything it uses
// from the harness is the recording service (svc), the store underneath, and the worker's own address.
type benchCtx struct {
	t       *testing.T
	svc     *service
	store   benchStore
	addr    string
	key     string
	arm     benchArm
	rep     int
	cfg     benchConfig
	tag     string
	client  *http.Client
	dialect string
	kp      benchKP // the cell's known-positive, measured once before the arms
	// w is the worker this context drives. The breakdown row needs its own JSON log: the `claimed workflow` and `workflow completed` lines
	// carry the per-run attribution the metrics cannot (the claim histogram counts idle polls too), and the completed line is the only
	// ordering point after the finalize's own observation.
	w *worker
	// breakdownWhy is the cell's live-scrape known-positive result, measured once on the first arm and carried into every later context.
	// A non-empty value makes every breakdown row UNMEASURED with that reason: a scrape that cannot see a fresh run's wasm load, replay and
	// finalize cannot measure a wake's either.
	breakdownWhy string
}

// envOr records an environment knob in a header, with unset standing in for a knob that is not set. An empty string is not usable here: it is
// indistinguishable from a key somebody meant to fill in, and benchHeaderMissing rightly reports that as missing provenance. "unset" is the fact.
func envOr(name, unset string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return unset
}

// benchAwaitAPI waits until the worker's API answers /metrics with real cleat series: a start sent before that is refused, and the cell would
// measure the wait for the listener. A worker that EXITED while we waited is reported with its last lines: on a busy host a migration can outlast
// the budget, and "the API never came up" without the worker's own log is a dead end (the signal-wake precedent's fail closure carries it for the
// same reason).
func benchAwaitAPI(t *testing.T, addr string, w *worker) {
	t.Helper()
	// The budget is 300 s, not the 90 s the other harness paths use: each arm starts a worker with --migrate-on-start, so every arm replays the
	// whole migration chain before it serves, and a contended host (measured: 30 migrations over 30 s of wall clock at load 27) can outlast a
	// minute without anything being wrong. An arm that cannot come up in five minutes is a failure and says so with the worker's log.
	for deadline := time.Now().Add(benchAPIWait); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		select {
		case <-w.exited:
			t.Fatalf("UNMEASURED: the worker exited before its API came up: %s\n%s", w.exitReason(), swTailLines(w.output(), 30))
		default:
		}
		if _, ok := residentRuns(addr); ok {
			return
		}
	}
	t.Fatalf("UNMEASURED: the worker's API at %s never came up within %v. Last lines of its log:\n%s", addr, benchAPIWait, swTailLines(w.output(), 30))
}

// benchAPIWait bounds how long a worker gets to migrate and open its API. It is a constant with the reason above rather than a knob: the cells
// are already run one per invocation with their knobs written in a shell script, and a knob nobody sets is a knob that hides the default.
const benchAPIWait = 300 * time.Second

func (c *benchCtx) request(method, path, body string) (*http.Response, []byte, error) {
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

// startRun starts the script through the worker's API, the way a client does, and returns the run's id and the instant just BEFORE the request was sent.
func (c *benchCtx) start(label string, sc scenario) (id string, t0 time.Time, err error) {
	body, _ := json.Marshal(map[string]any{"input": json.RawMessage(scriptInput(label, sc))})
	t0 = time.Now()
	resp, raw, err := c.request(http.MethodPost, "/api/workflows/chaosscript/start", string(body))
	if err != nil {
		return "", t0, err
	}
	if resp.StatusCode/100 != 2 {
		return "", t0, fmt.Errorf("POST start: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.ID == "" {
		return "", t0, fmt.Errorf("the start reply carried no run id: %s", strings.TrimSpace(string(raw)))
	}
	c.t.Cleanup(func() { c.store.forget(out.ID) })
	return out.ID, t0, nil
}

func (c *benchCtx) signal(id, name string) error {
	resp, raw, err := c.request(http.MethodPost, "/api/workflows/"+id+"/signal", fmt.Sprintf(`{"signal_name":%q,"payload":"{}"}`, name))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("POST signal: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

// arrival is when the nth successful request of op reached the service, polled at 1 ms.
func (c *benchCtx) arrival(label, op string, nth int, within time.Duration) (time.Time, bool) {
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

// parked waits until the run is asleep and says on which path: "held" (the worker holds it in memory) or "suspended" (it is parked in the store
// and the worker holds nothing). why is what the store said when it could not answer, which is NOT "not parked yet" and is reported as such.
func (c *benchCtx) parked(id string, within time.Duration) (path string, ok bool, why string) {
	var lastWhy string
	for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if n, ok := residentRuns(c.addr); ok && n >= 1 {
			return "held", true, ""
		}
		if parked, w := c.store.suspendedNow(id); w != "" {
			lastWhy = w
			continue
		} else if parked {
			return "suspended", true, ""
		}
	}
	if lastWhy != "" {
		return "", false, fmt.Sprintf("the parked probe kept failing within %v: %s (the run's row: %s)", within, lastWhy, c.store.state(id))
	}
	return "", false, fmt.Sprintf("the run did not park within %v: %s", within, c.store.state(id))
}

// pathNow says which path a run that has just reached its wait is on, as soon as it is on one: "held" (the worker has it in memory) or "suspended" (the store row is ready, unassigned and due
// later). A sleep inside the window is short, so unlike parked this does not wait for a wake time more than 2 s away.
func (c *benchCtx) pathNow(id string, within time.Duration) (path string, ok bool, why string) {
	var lastWhy string
	for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if n, ok := residentRuns(c.addr); ok && n >= 1 {
			return "held", true, ""
		}
		if due, w := c.store.dueNow(id); w != "" {
			lastWhy = w
			continue
		} else if due {
			return "suspended", true, ""
		}
	}
	if lastWhy != "" {
		return "", false, fmt.Sprintf("the path probe kept failing within %v: %s (the run's row: %s)", within, lastWhy, c.store.state(id))
	}
	return "", false, fmt.Sprintf("the run was neither held nor suspended within %v: %s", within, c.store.state(id))
}

func (c *benchCtx) done(id string) bool { return c.store.done(id) }

// newSample starts a cell: the load before is read here, the load after in finish.
func (c *benchCtx) newSample(row, cell string) *benchSample {
	return &benchSample{Row: row, Cell: cell, Arm: c.arm.name, Rep: c.rep, Paths: map[string]int{}, LoadBefore: benchLoad()}
}

func (c *benchCtx) finish(s *benchSample) *benchSample {
	s.LoadAfter = benchLoad()
	s.Noisy = s.LoadBefore > c.cfg.NoisyLoad || s.LoadAfter > c.cfg.NoisyLoad
	for _, d := range s.Durations {
		s.MS = append(s.MS, float64(d.Microseconds())/1000)
	}
	return s
}

func (c *benchCtx) label(cell string, trial int) string {
	return fmt.Sprintf("bench-%s-%s-%s-r%d-%d", c.tag, c.arm.name, cell, c.rep, trial)
}

// rows runs every selected row for this context and returns the samples. The row set, the trial counts and the path each cell is about are the
// same on every dialect, which is what makes the rows comparable at all; only the store underneath differs.
func (c *benchCtx) rows() []*benchSample {
	var out []*benchSample
	fast := c.cfg.Trials
	if c.cfg.Rows["start"] {
		out = append(out, c.rowStart())
	}
	// want says which path a cell is about for this arm: residency off suspends every wait, residency on holds one inside the window and suspends
	// one past it.
	want := func(inWindow bool) string {
		if c.arm.name == "off" || !inWindow {
			return "suspended"
		}
		return "held"
	}
	if c.cfg.Rows["signal"] {
		out = append(out, c.rowSignal("signal", "signal to resume, 8 s wait (inside the 10 s window)", 0, 8000, want(true), fast))
		out = append(out, c.rowSignal("signal", "signal to resume, 20 s wait (past the window)", 0, 20000, want(false), fast))
	}
	if c.cfg.Rows["timer"] {
		out = append(out, c.rowTimer("timer lateness, sleep 2 s (inside the window)", 2*time.Second, want(true), min(fast, 15)))
		out = append(out, c.rowTimer("timer lateness, sleep 12 s (past the window)", 12*time.Second, want(false), min(fast, 5)))
	}
	if c.cfg.Rows["history"] {
		for _, k := range c.cfg.Ks {
			out = append(out, c.rowSignal("history", fmt.Sprintf("signal to resume, 8 s wait, K=%d prior calls", k), k, 8000, want(true), min(fast, 10)))
		}
	}
	if c.cfg.Rows["queries"] {
		out = append(out, c.rowQueries(min(fast, 10)))
	}
	if c.cfg.Rows["breakdown"] {
		// One cell per K, as the history row does, because the breakdown's tuning input is replay against the history it replayed. Five
		// measured trials after the discarded first is the cap: this row takes three scrapes and a store-proxy series per trial, so it is
		// the most expensive row here per run.
		for _, k := range c.cfg.Ks {
			out = append(out, c.rowBreakdown(fmt.Sprintf("per-wait breakdown at K=%d prior calls", k), k, want(true), min(fast, 5)))
		}
		attachBreakdownFit(out)
	}
	return out
}

// ---- row: start

func (c *benchCtx) rowStart() *benchSample {
	s := c.newSample("start", "start to first step")
	sc := scenario{"bench_start", []op{{Op: "call", Name: "A"}}, nil}
	for i := 0; i <= c.cfg.Trials; i++ {
		label := c.label("start", i)
		id, t0, err := c.start(label, sc)
		if err != nil {
			s.Unmeasured = "start: " + err.Error()
			break
		}
		at, ok := c.arrival(label, "A", 1, 60*time.Second)
		if !ok {
			s.Unmeasured = fmt.Sprintf("trial %d: the guest's first step never arrived", i)
			break
		}
		if !c.done(id) {
			s.Unmeasured = fmt.Sprintf("trial %d: the run did not finish", i)
			break
		}
		if i > 0 {
			s.Durations = append(s.Durations, at.Sub(t0))
		}
	}
	return c.finish(s)
}

// ---- row: signal (and history, which is the same row with K calls before the wait)

// waitCell is the signal row at one wait length with K calls in the history. wantPath(arm) says which path the cell is about for the arm: a trial
// that took another is excluded.
func (c *benchCtx) rowSignal(row, cell string, k int, waitMs int64, wantPath string, trials int) *benchSample {
	s := c.newSample(row, cell)
	ops := []op{{Op: "call", Name: "A"}}
	for i := 0; i < k; i++ {
		ops = append(ops, op{Op: "call", Name: "H"})
	}
	ops = append(ops, op{Op: "call", Name: "Z"}, op{Op: "await_signal", Name: "go", Ms: waitMs, Hit: "HIT", Miss: "MISS"}, op{Op: "call", Name: "B"})
	sc := scenario{"bench_signal", ops, nil}
	for i := 0; i <= trials; i++ {
		label := c.label(cell, i)
		id, _, err := c.start(label, sc)
		if err != nil {
			s.Unmeasured = "start: " + err.Error()
			break
		}
		if _, ok := c.arrival(label, "Z", 1, 120*time.Second); !ok {
			s.Unmeasured = fmt.Sprintf("trial %d: the guest never reached the wait", i)
			break
		}
		path, ok, why := c.parked(id, 60*time.Second)
		if !ok {
			s.Unmeasured = fmt.Sprintf("trial %d: %s", i, why)
			break
		}
		time.Sleep(150 * time.Millisecond) // the worker has just finished the step before the wait: the window the poll tick used to cover
		t0 := time.Now()
		if err := c.signal(id, "go"); err != nil {
			s.Unmeasured = fmt.Sprintf("trial %d: signal: %v", i, err)
			break
		}
		at, ok := c.arrival(label, "HIT", 1, 60*time.Second)
		if !ok {
			s.Unmeasured = fmt.Sprintf("trial %d: the guest's next step (HIT) never arrived", i)
			break
		}
		if !c.done(id) {
			s.Unmeasured = fmt.Sprintf("trial %d: the run did not finish", i)
			break
		}
		if i == 0 {
			continue
		}
		s.Paths[path]++
		if wantPath != "" && path != wantPath {
			s.Excluded++
			continue
		}
		s.Durations = append(s.Durations, at.Sub(t0))
	}
	return c.finish(s)
}

// ---- row: timer

func (c *benchCtx) rowTimer(cell string, d time.Duration, wantPath string, trials int) *benchSample {
	s := c.newSample("timer", cell)
	sc := scenario{"bench_timer", []op{{Op: "call", Name: "A"}, {Op: "sleep", Ms: d.Milliseconds()}, {Op: "call", Name: "B"}}, nil}
	for i := 0; i <= trials; i++ {
		label := c.label(cell, i)
		id, _, err := c.start(label, sc)
		if err != nil {
			s.Unmeasured = "start: " + err.Error()
			break
		}
		a, ok := c.arrival(label, "A", 1, 120*time.Second)
		if !ok {
			s.Unmeasured = fmt.Sprintf("trial %d: the first step never arrived", i)
			break
		}
		path, ok, why := c.pathNow(id, 5*time.Second)
		if !ok {
			s.Unmeasured = fmt.Sprintf("trial %d: %s", i, why)
			break
		}
		b, ok := c.arrival(label, "B", 1, d+60*time.Second)
		if !ok {
			s.Unmeasured = fmt.Sprintf("trial %d: the step after the sleep never arrived", i)
			break
		}
		if !c.done(id) {
			s.Unmeasured = fmt.Sprintf("trial %d: the run did not finish", i)
			break
		}
		if i == 0 {
			continue
		}
		s.Paths[path]++
		if wantPath != "" && path != wantPath {
			s.Excluded++
			continue
		}
		s.Durations = append(s.Durations, b.Sub(a)-d)
	}
	return c.finish(s)
}

// ---- row: queries

// rowQueries measures the cost of one wake in the store's own quantity: statements on PostgreSQL (role-filtered, so the harness's own polling is
// excluded) and MySQL, batches on SQL Server. It is measured over the WAKE WINDOW — the counter is read immediately before the signal and again at
// the guest's next step — because the harness's parked probe polls the store every 10 ms and on an instance-wide counter that would swamp a
// whole-run figure. The harness issues no database statement inside the window: `arrival` polls the in-memory recording service.
//
// The per-cycle deltas are published raw as well as in the median, so a reader can recompute the one and see a single wild cycle for what it is.
// A per-wake figure at or below zero, or one the idle rate accounts for entirely, is UNMEASURED with the numbers beside it: it is never published
// as a cheap wake.
func (c *benchCtx) rowQueries(waits int) *benchSample {
	s := c.newSample("queries", "store cost per wake (8 s wait, signalled)")
	kp := c.kp
	if !kp.Readable {
		s.Unmeasured = "the queries counter's known-positive did not pass: " + kp.Why
		return c.finish(s)
	}
	read := func() (float64, bool) {
		v, quantity, counter, why := c.store.counterRead()
		if why != "" {
			s.Unmeasured = "reading " + kp.Counter + ": " + why
			return 0, false
		}
		kp.Quantity, kp.Counter = quantity, counter
		return v, true
	}
	// The idle rate first: the heartbeat, the poll and the reaper execute statements whether or not a wait is in flight, so a per-wake total
	// without it is not a per-wake cost.
	resetWhy := c.store.resetCounter()
	idleFor := 10 * time.Second
	i0, ok := read()
	if !ok {
		return c.finish(s)
	}
	time.Sleep(idleFor)
	i1, ok := read()
	if !ok {
		return c.finish(s)
	}
	idle := (i1 - i0 - kp.Overhead) / idleFor.Seconds()
	if idle < 0 {
		idle = 0
	}
	_ = c.store.resetCounter()

	sc := scenario{"bench_queries", []op{{Op: "call", Name: "A"}, {Op: "call", Name: "Z"}, {Op: "await_signal", Name: "go", Ms: 8000, Hit: "HIT", Miss: "MISS"}, {Op: "call", Name: "B"}}, nil}
	cycle := func(label string) (benchCycle, bool) {
		id, _, err := c.start(label, sc)
		if err != nil {
			s.Unmeasured = "start: " + err.Error()
			return benchCycle{}, false
		}
		if _, ok := c.arrival(label, "Z", 1, 120*time.Second); !ok {
			s.Unmeasured = "the guest never reached the wait"
			return benchCycle{}, false
		}
		if _, ok, why := c.parked(id, 60*time.Second); !ok {
			s.Unmeasured = why
			return benchCycle{}, false
		}
		time.Sleep(150 * time.Millisecond)
		// Read just before the signal: this is the window's opening value, and the clock starts with it.
		t0 := time.Now()
		before, ok := read()
		if !ok {
			return benchCycle{}, false
		}
		if err := c.signal(id, "go"); err != nil {
			s.Unmeasured = "signal: " + err.Error()
			return benchCycle{}, false
		}
		if _, ok := c.arrival(label, "HIT", 1, 60*time.Second); !ok {
			s.Unmeasured = "the guest's next step never arrived"
			return benchCycle{}, false
		}
		after, ok := read()
		if !ok {
			return benchCycle{}, false
		}
		cy := benchCycle{Before: before, After: after, Delta: after - before, Seconds: time.Since(t0).Seconds()}
		if !c.done(id) {
			s.Unmeasured = "the run did not finish"
			return benchCycle{}, false
		}
		return cy, true
	}
	// One discarded cycle first (it compiles the module), then the measured ones in one stretch.
	if _, ok := cycle(c.label("queries", 0)); !ok {
		return c.finish(s)
	}
	v0, ok := read()
	if !ok {
		return c.finish(s)
	}
	t0 := time.Now()
	q := benchQueries{Quantity: kp.Quantity, Counter: kp.Counter, Waits: waits, Overhead: kp.Overhead, Idle: idle, KP: kp, InstanceWide: !c.store.roleFiltered(), ResetWhy: resetWhy}
	for i := 1; i <= waits; i++ {
		cy, ok := cycle(c.label("queries", i))
		if !ok {
			return c.finish(s)
		}
		q.Cycles = append(q.Cycles, cy)
	}
	v1, ok := read()
	if !ok {
		return c.finish(s)
	}
	wall := time.Since(t0)
	q.Wall = wall.Seconds()
	q.Total = v1 - v0
	var corrected, raw, net []float64
	for _, cy := range q.Cycles {
		raw = append(raw, cy.Delta)
		corrected = append(corrected, cy.Delta-kp.Overhead)
		net = append(net, cy.Delta-kp.Overhead-idle*cy.Seconds)
	}
	q.Raw = medianFloat(raw)
	q.PerWake = medianFloat(corrected)
	q.Net = medianFloat(net)
	s.Extra = q.extra()
	// The dialect rows have no earlier row; the PostgreSQL one does, and its per-run-cycle figures are published beside the per-wake figure
	// with the text that says they are a different quantity. A text nobody prints is a warning that reaches the raw file only.
	legacyText := ""
	if legacy, text := c.store.predecessor(q); legacy != nil {
		for k, v := range legacy {
			s.Extra[k] = v
		}
		legacyText = text
	}
	s.Summary = counterSummary(q, idle)
	if legacyText != "" {
		s.Summary += " | " + legacyText
	}
	switch {
	case len(q.Cycles) == 0:
		s.Unmeasured = "no wake cycle completed inside the stretch, so there is no per-wake figure"
	case q.PerWake <= 0:
		s.Unmeasured = fmt.Sprintf("the per-wake delta is %.1f after subtracting the counter's own read (%.0f per read); the cycles are in the row and none of them measures a wake",
			q.PerWake, kp.Overhead)
	case q.Net <= 0:
		s.Unmeasured = fmt.Sprintf("the idle rate accounts for the whole wake window: %.1f per wake, %.1f after %.2f/s idle, so this row cannot tell a wake's cost from the idle traffic",
			q.PerWake, q.Net, idle)
	}
	return c.finish(s)
}

// extra is the raw row for a queries rep: what was counted, over which window, and every number a reader needs to recompute the median.
func (q benchQueries) extra() map[string]any {
	return map[string]any{
		"quantity":             q.Quantity,
		"measured_over":        "wake window (counter read before the signal, again at the guest's next step)",
		"counter":              q.Counter,
		"waits":                q.Waits,
		"per_wake":             q.PerWake,
		"per_wake_uncorrected": q.Raw,
		"per_wake_minus_idle":  q.Net,
		"read_overhead":        q.Overhead,
		"idle_per_second":      q.Idle,
		"wall_seconds":         q.Wall,
		"counter_total":        q.Total,
		"cycles":               q.Cycles,
		"known_positive_delta": q.KP.Delta,
		"known_positive_want":  q.KP.Want,
		"instance_wide":        q.InstanceWide,
		"counter_reset":        q.ResetWhy,
	}
}

// counterSummary renders a queries rep for the log: the quantity, the per-wake figure with the correction stated beside it, and the counter. A
// dialect's row has no durations to pool, so without this line its number never reaches the run's output.
func counterSummary(q benchQueries, idle float64) string {
	unit := q.Quantity + "/wake"
	scope := "role-filtered"
	if q.InstanceWide {
		scope = "INSTANCE-WIDE"
	}
	return fmt.Sprintf("%s %.1f (%s %.1f raw, minus %.0f per read) | %.1f net of %.2f/s idle | %d waits, %s",
		unit, q.PerWake, q.Quantity, q.Raw, q.Overhead, q.Net, idle, len(q.Cycles), scope)
}

// benchHardware is the host's own description, for the header.
func benchHardware() map[string]string {
	h := map[string]string{"go": runtime.Version(), "goos": runtime.GOOS, "goarch": runtime.GOARCH, "ncpu": strconv.Itoa(runtime.NumCPU())}
	for k, args := range map[string][]string{"cpu": {"sysctl", "-n", "machdep.cpu.brand_string"}, "mem_bytes": {"sysctl", "-n", "hw.memsize"}, "os": {"sw_vers", "-productVersion"}} {
		if out, err := exec.Command(args[0], args[1:]...).Output(); err == nil {
			h[k] = strings.TrimSpace(string(out))
		}
	}
	return h
}

// ---- report

type benchKey struct{ row, cell, arm string }

func reportBench(t *testing.T, cfg benchConfig, header map[string]any, results []*benchSample) (unmeasured int) {
	var out *os.File
	if cfg.Out != "" {
		f, err := os.Create(cfg.Out)
		if err != nil {
			t.Errorf("CLEAT_BENCH_OUT %s: %v", cfg.Out, err)
		} else {
			out = f
			defer f.Close()
			b, _ := json.Marshal(header)
			fmt.Fprintln(out, string(b))
		}
	}
	var order []benchKey
	seen := map[benchKey]bool{}
	pooled := map[benchKey][]*benchSample{}
	for _, r := range results {
		k := benchKey{r.Row, r.Cell, r.Arm}
		if !seen[k] {
			seen[k] = true
			order = append(order, k)
		}
		pooled[k] = append(pooled[k], r)
		if out != nil {
			b, _ := json.Marshal(r)
			fmt.Fprintln(out, string(b))
		}
	}
	ms := func(d time.Duration) string { return fmt.Sprintf("%.1f", float64(d.Microseconds())/1000) }
	cells := map[string][]benchKey{}
	var cellOrder []string
	for _, k := range order {
		ck := k.row + "|" + k.cell
		if _, ok := cells[ck]; !ok {
			cellOrder = append(cellOrder, ck)
		}
		cells[ck] = append(cells[ck], k)
	}
	for _, ck := range cellOrder {
		first := cells[ck][0]
		t.Logf("BENCH [%s] %s", first.row, first.cell)
		medians := map[string]time.Duration{}
		repMeds := map[string][]time.Duration{}
		for _, k := range cells[ck] {
			reps := pooled[k]
			var all []time.Duration
			var repMed []time.Duration
			excluded, noisy := 0, 0
			loadMax := 0.0
			paths := map[string]int{}
			var why []string
			for _, r := range reps {
				all = append(all, r.Durations...)
				if len(r.Durations) > 0 {
					repMed = append(repMed, benchMedian(r.Durations))
				}
				excluded += r.Excluded
				if r.Noisy {
					noisy++
				}
				loadMax = max(loadMax, r.LoadBefore, r.LoadAfter)
				for p, n := range r.Paths {
					paths[p] += n
				}
				if r.Unmeasured != "" {
					why = append(why, fmt.Sprintf("rep %d: %s", r.Rep, r.Unmeasured))
					unmeasured++
				}
			}
			// A row whose reps carry a Summary and no durations pools nothing: the `queries` row's quantity is the store's counter, and the
			// `breakdown` row's numbers are per-component figures taken over windows of their own. Each rep's line is the row body's own
			// summary, printed whether or not the rep is also partly UNMEASURED (a breakdown rep can publish three components and say why the
			// fourth is unavailable, and hiding the three would be the opposite of what the note beside it is for).
			summarised := false
			for _, r := range reps {
				if r.Summary == "" {
					continue
				}
				summarised = true
				t.Logf("BENCH   %-4s rep %d  %s  load %.2f→%.2f%s", k.arm, r.Rep, r.Summary, r.LoadBefore, r.LoadAfter,
					map[bool]string{true: "  NOISY", false: ""}[r.Noisy])
			}
			if summarised {
				for _, w := range why {
					t.Logf("BENCH   %-4s UNMEASURED %s", k.arm, w)
				}
				continue
			}
			if len(all) == 0 {
				t.Logf("BENCH   %-4s UNMEASURED  %s", k.arm, strings.Join(why, "; "))
				continue
			}
			s := benchSorted(all)
			medians[k.arm] = benchMedian(all)
			repMeds[k.arm] = repMed
			lo, hi := benchSorted(repMed)[0], benchSorted(repMed)[len(repMed)-1]
			note := ""
			if len(all) < 100 {
				note = "  (p99 is the maximum at this N)"
			}
			if excluded > 0 {
				note += fmt.Sprintf("  EXCLUDED %d trial(s) on the wrong path", excluded)
			}
			if noisy > 0 {
				note += fmt.Sprintf("  NOISY in %d of %d reps", noisy, len(reps))
			}
			if len(why) > 0 {
				note += "  PARTLY UNMEASURED: " + strings.Join(why, "; ")
			}
			t.Logf("BENCH   %-4s N=%-4d p50 %8s  p90 %8s  p99 %8s  min %8s  max %8s ms | rep medians %s..%s | paths %v | max load %.2f%s",
				k.arm, len(all), ms(benchMedian(all)), ms(benchPercentile(s, 0.90)), ms(benchPercentile(s, 0.99)), ms(s[0]), ms(s[len(s)-1]), ms(lo), ms(hi), paths, loadMax, note)
		}
		if on, ok1 := medians["on"]; ok1 {
			if on2, ok2 := medians["on2"]; ok2 {
				// Descriptive only. on and on2 are the same configuration, so this is how far two runs of one thing differ here; it is NOT a threshold for a real effect, because under no effect off and
				// on2 are exchangeable too, and |on-off| > |on-on2| then happens about half the time.
				t.Logf("BENCH   spread of one configuration (on vs on2, descriptive, not a threshold): medians differ by %s ms (%.1f%% of on)", ms(on2-on), 100*float64(on2-on)/float64(max(on, 1)))
			}
			if off, ok3 := medians["off"]; ok3 {
				t.Logf("BENCH   off minus on: %s ms (off is %.2fx on)", ms(off-on), float64(off)/float64(max(on, 1)))
			}
		}
		// The separation line compares rep MEDIANS of pooled samples. A row that pooled nothing (the `queries` and `breakdown` rows, and any
		// row that came back UNMEASURED) has nothing to separate, and printing a claim about an empty set is worse than printing none.
		if k0 := cells[ck][0]; k0.row != "queries" && len(repMeds["off"])+len(repMeds["on"])+len(repMeds["on2"]) > 0 {
			if line, ok := separation(repMeds["off"], append(append([]time.Duration(nil), repMeds["on"]...), repMeds["on2"]...)); ok {
				t.Logf("BENCH   %s", line)
			} else {
				t.Logf("BENCH   separation: CANNOT SAY (needs 3 or more reps with every arm measured; got %d off, %d on, %d on2); no claim of a difference or of none", len(repMeds["off"]), len(repMeds["on"]), len(repMeds["on2"]))
			}
		}
	}
	return unmeasured
}
