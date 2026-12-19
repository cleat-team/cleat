//go:build chaos && bench

package chaos

// The per-wait cost breakdown row (cleat#4187): one wake split into claim, WASM load, replay and finalize from the instruments that already
// exist, plus a store-side history-load proxy on every dialect, and the two components that cannot be measured today published as UNMEASURED
// with their reason.
//
// What it is for. The resident-latency campaign measured the whole wake (signal to next step) and the whole run, which says how much a wake
// costs but not what the cost is made of. That distinction is the input to every decision about residency: holding a run avoids a claim, a
// load and a replay, and those three do not cost the same. This row publishes each one separately, on the same arms and the same scenarios as
// the rows beside it, so a reader can see which part grows with the history (replay) and which does not.
//
// THE THREE WINDOWS. One signal run per trial, three /metrics scrapes and one log slice:
//
//	S0  after `parked` has returned a path and the store proxy has read the history, immediately before the signal POST
//	S1  when the post-wake step (HIT) reaches the recording service
//	S2  when this run's `workflow completed` line appears in the worker log after S0
//
// S2 keys on the LOG LINE, not on c.done(id). The finalize commits, then its metric is recorded (time.Since(queryStart) at
// cmd/cleat-worker/setup.go:5376), then the line is logged (:5414); waiting for the line orders S2 after the observation by construction. The
// line is unconditional and carries replay_ms and finalize_ms, so no CLEAT_DEBUG_TIMING is needed.
//
// WHAT IS NOT MEASURED, AND WHY IT IS NOT A RESIDUAL. Instantiation is UNMEASURED in every cell: the Go wasip1 branch returns at
// engine/backend_wasmtime.go:1219, before the TIMING-WASMTIME print at :1288-1296 (reachable only from the non-Go fall-through opened at
// :1263), and the component path returns at :930 into a path that emits no timing at all. No campaign guest reaches the print and no
// production edit is allowed here. The worker-path history load is UNMEASURED too: execStore.LoadEventHistory at :4653 has no duration
// instrument, only a count under DebugTiming. Neither is ever published as end-to-end minus the parts: a residual labelled MEASURED is the
// exact green-that-measures-nothing defect this harness is written against.
//
// REPLAY IS NOT A LEAF COMPONENT. cleat_replay_duration_seconds is time.Since(engineStart) around the whole eng.Replay(...) call (:5149,
// :5164), and Engine.Replay (engine/replayer.go:14) compiles, links, instantiates, replays history and runs the guest to the segment's return.
// So replay CONTAINS compile+link+instantiate and the post-wake guest step, the row's replay_includes key says so, and the matrix never reads
// it as the instantiation column's other half.

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// benchBreakdownSeries identifies each component's histogram by a label SUBSET (the exposition also carries worker_id). The def name is the one
// the harness deploys (deploy/dlDeploy), and the two empty-string labels are what the record sites actually pass: RecordClaimLatency(..., "")
// at cmd/cleat-worker/setup.go:10696 and RecordDispatchLatency(..., "") at :4333.
var benchBreakdownSeries = []struct {
	key, metric string
	labels      map[string]string
}{
	{"claim", "cleat_claim_latency_seconds", map[string]string{"workflow_name": ""}},
	{"wasm_load", "cleat_wasm_load_latency_seconds", map[string]string{"def_name": "chaosscript"}},
	{"replay", "cleat_replay_duration_seconds", nil},
	{"fresh", "cleat_fresh_duration_seconds", map[string]string{"def_name": "chaosscript"}},
	{"finalize", "cleat_db_query_latency_seconds", map[string]string{"operation": "finalize"}},
	{"dispatch", "cleat_dispatch_latency_seconds", map[string]string{"task_queue": ""}},
}

// benchBreakdownScrape is one /metrics snapshot, reduced to the histograms this row reads. present and why are per component and are NOT
// derivable from the samples: a series absent from the page must stay distinguishable from a series present at zero.
type benchBreakdownScrape struct {
	samples map[string]promSample
	present map[string]bool
	why     map[string]string
}

// scrapeBenchBreakdown reads the worker's own /metrics (unauthenticated, as residentRuns does) and parses the six histograms this row reads
// out of the one body. One HTTP call per snapshot, never six: a claim read from one page and a WASM read from the next would be two windows
// pretending to be one.
func scrapeBenchBreakdown(addr string) (benchBreakdownScrape, error) {
	body, err := benchMetricsBody(addr)
	if err != nil {
		return benchBreakdownScrape{}, err
	}
	s := benchBreakdownScrape{samples: map[string]promSample{}, present: map[string]bool{}, why: map[string]string{}}
	for _, series := range benchBreakdownSeries {
		sample, found, why := parsePromHistogram(body, series.metric, series.labels)
		s.samples[series.key] = sample
		s.present[series.key] = found
		if why != "" {
			s.why[series.key] = why
		}
	}
	return s, nil
}

// benchMetricsBody fetches /metrics and refuses a page that is not a cleat metrics page. A 200 alone is not enough: another service listening
// on the recycled port would answer one, and every parser below would then report absent series — UNMEASURED, safe, but for a misleading
// reason. The `cleat_` prefix is the same reality check residentRuns makes.
func benchMetricsBody(addr string) (string, error) {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://" + addr + "/metrics")
	if err != nil {
		return "", fmt.Errorf("GET /metrics: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("reading /metrics: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET /metrics: HTTP %d", resp.StatusCode)
	}
	real := false
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "cleat_") {
			real = true
			break
		}
	}
	if !real {
		return "", fmt.Errorf("the page at /metrics carries no cleat_ series, so it is not this worker's metrics")
	}
	return string(raw), nil
}

// breakdownTrial is one measured run, before it is pooled into the rep's sample. values holds the components that were established; whys the
// ones that were not, each with the reading that refused it. A component can be absent from both (dispatch on a held wake: no claim, so no
// dispatch observation), which is neither a value nor a gap.
type breakdownTrial struct {
	path         string
	values       map[string]float64
	counts       map[string]uint64
	whys         map[string]string
	claimedLines int
	replayLogMs  int64
	finalizeMs   int64
	histEvents   int
	histValues   []float64
	claimDerived bool
}

// breakdownWindow takes one component's delta between two scrapes, refusing the two cases a mean over the window would hide: a series absent
// from either page (absence is not a zero) and a counter that went backwards (the two pages are not the same series).
func breakdownWindow(before, after promSample, beforeFound, afterFound bool, what string) (ms float64, count uint64, why string) {
	if !beforeFound || !afterFound {
		return 0, 0, fmt.Sprintf("%s: the series is absent from a scrape; a worker that has never recorded the observation exports nothing, which is not a zero", what)
	}
	n, meanMs, why := delta(before, after)
	return meanMs, n, why
}

// awaitCompletedLine waits for this run's `workflow completed` line in the log slice that starts at from, and returns its replay_ms and
// finalize_ms. It is the row's S2 anchor: the line is logged after the finalize's metric is recorded, unlike c.done(id), which is one store
// query issued before the guest returns.
func (c *benchCtx) awaitCompletedLine(from int, id string, within time.Duration) (replayMs, finalizeMs int64, ok bool, why string) {
	for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		log := c.w.output()
		if len(log) <= from {
			continue
		}
		if _, r, f, done, lwhy := parseWorkerLines(log, from, id); done {
			return r, f, true, lwhy
		}
	}
	return 0, 0, false, fmt.Sprintf("no workflow completed line for %s within %v after the signal", id, within)
}

// rowBreakdown measures one cell at K prior calls: for each trial, the arms' paths, the store proxy, the three scrapes and the log slice, then
// the gates. It publishes medians over the trials that were measured and the raw window counts beside them, because the count is the fact that
// says whether a mean is attributable at all.
func (c *benchCtx) rowBreakdown(cell string, k int, wantPath string, trials int) *benchSample {
	s := c.newSample("breakdown", cell)
	s.Extra = map[string]any{
		"events_prior_calls":           k,
		"history_load_expected_events": k + 3,
		"replay_includes":              "compile, link, instantiate, history replay and the post-wake guest step (setup.go:5149-5164, engine/replayer.go:14)",
		"trials_requested":             trials,
		"history_proxy":                "WorkflowStore.LoadEventHistory(ctx, runID) through the dialect's own store factory, median of 5 reads once `parked` has returned a path (parked or held), not the worker's own read",
		"breakdown_windows":            "S0 immediately before the signal, S1 at the post-wake step, S2 at the workflow completed line",
		"instantiation_status":         "UNMEASURED: engine/backend_wasmtime.go:1219 (Go branch) and :930 (component path) return before the TIMING-WASMTIME print at :1288-1296",
	}
	if c.dialect == "postgres" && guestLanguage() == "go" && c.arm.name == "off" && len(c.cfg.Ks) >= 3 {
		s.Extra["replay_fit"] = "pending: computed after every K of this arm has run"
	} else {
		s.Extra["replay_fit"] = "n/a: gate cell only (Go/PostgreSQL, K=0,10,100,500, suspended arm)"
	}
	if c.breakdownWhy != "" {
		s.Unmeasured = "the breakdown known-positive did not pass: " + c.breakdownWhy
		return c.finish(s)
	}
	if c.w == nil {
		s.Unmeasured = "no worker handle: the row cannot read the worker's log, which is the only per-run claim attribution there is"
		return c.finish(s)
	}

	ops := []op{{Op: "call", Name: "A"}}
	for i := 0; i < k; i++ {
		ops = append(ops, op{Op: "call", Name: "H"})
	}
	ops = append(ops, op{Op: "call", Name: "Z"}, op{Op: "await_signal", Name: "go", Ms: 8000, Hit: "HIT", Miss: "MISS"}, op{Op: "call", Name: "B"})
	sc := scenario{"bench_breakdown", ops, nil}

	var used []breakdownTrial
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
		// The store proxy, BEFORE S0 and outside every wake window. On MySQL and SQL Server the counters are instance-wide and the rows on
		// this path are not the `queries` row, so the reads could not pollute it even if they did land in a window; on PostgreSQL the proxy's
		// role is a different one from the counter's. Keeping it before S0 makes that true by construction rather than by argument.
		histMed, histVals, histEvents, histWhy := c.store.loadHistory(id, k, historyProxyReps)
		time.Sleep(150 * time.Millisecond) // the worker has just finished the step before the wait
		from := len(c.w.output())
		s0, err := scrapeBenchBreakdown(c.addr)
		if err != nil {
			s.Unmeasured = fmt.Sprintf("trial %d: the pre-signal scrape: %v", i, err)
			break
		}
		if err := c.signal(id, "go"); err != nil {
			s.Unmeasured = fmt.Sprintf("trial %d: signal: %v", i, err)
			break
		}
		if _, ok := c.arrival(label, "HIT", 1, 60*time.Second); !ok {
			s.Unmeasured = fmt.Sprintf("trial %d: the guest's next step (HIT) never arrived", i)
			break
		}
		s1, err := scrapeBenchBreakdown(c.addr)
		if err != nil {
			s.Unmeasured = fmt.Sprintf("trial %d: the post-wake scrape: %v", i, err)
			break
		}
		replayLogMs, finalizeLogMs, completed, cwhy := c.awaitCompletedLine(from, id, 60*time.Second)
		if !completed {
			s.Unmeasured = fmt.Sprintf("trial %d: %s", i, cwhy)
			break
		}
		if cwhy != "" {
			s.Unmeasured = fmt.Sprintf("trial %d: %s", i, cwhy)
			break
		}
		s2, err := scrapeBenchBreakdown(c.addr)
		if err != nil {
			s.Unmeasured = fmt.Sprintf("trial %d: the post-completion scrape: %v", i, err)
			break
		}
		claimedLines, _, _, _, _ := parseWorkerLines(c.w.output(), from, id)
		bt := c.breakdownTrialFrom(path, k, claimedLines, replayLogMs, finalizeLogMs,
			s0, s1, s2, histMed, histVals, histEvents, histWhy)
		if i == 0 {
			continue // the first run of the cell compiles the module; every row here discards it
		}
		s.Paths[path]++
		if wantPath != "" && path != wantPath {
			s.Excluded++
			continue
		}
		used = append(used, bt)
	}
	return c.finishBreakdown(s, wantPath, used)
}

// breakdownTrialFrom applies the row's gates to one trial's three scrapes, the two log readings and the store proxy. Every gate is a REFUSAL
// that names its reading: the component is left out of values and its reason is in whys, never averaged in.
func (c *benchCtx) breakdownTrialFrom(path string, k, claimedLines int, replayLogMs, finalizeLogMs int64,
	s0, s1, s2 benchBreakdownScrape, histMed time.Duration, histVals []float64, histEvents int, histWhy string) breakdownTrial {
	bt := breakdownTrial{
		path: path, values: map[string]float64{}, counts: map[string]uint64{}, whys: map[string]string{},
		claimedLines: claimedLines, replayLogMs: replayLogMs, finalizeMs: finalizeLogMs,
		histEvents: histEvents, histValues: histVals,
	}
	held := path == "held"

	// ---- claim. The histogram counts claim CALLS, empty poll ticks included (setup.go:10696 defers the observation around every
	// claimGeneral call), so on a held wake its delta is published raw and is NOT the claim cost. On a suspended wake the gate is
	// delta == 1 AND exactly one `claimed workflow` line for this run: either alone can be satisfied by the wrong thing.
	claimMs, claimCount, claimWhy := breakdownWindow(s0.samples["claim"], s1.samples["claim"], s0.present["claim"], s1.present["claim"], "claim")
	bt.counts["claim"] = claimCount
	switch {
	case claimWhy != "":
		bt.whys["claim"] = claimWhy
	case held:
		if claimedLines > 0 {
			bt.whys["claim"] = fmt.Sprintf("%d claimed workflow line(s) for this run after S0 on a held path: the run was claimed, so this is not a zero-cost wake", claimedLines)
		} else {
			bt.values["claim"] = 0
			bt.claimDerived = true
		}
	case claimCount != 1:
		bt.whys["claim"] = fmt.Sprintf("claim: the window saw %d observation(s) of cleat_claim_latency_seconds, want exactly 1; an idle poll tick is an observation too, so the mean is a number about neither", claimCount)
	case claimedLines != 1:
		bt.whys["claim"] = fmt.Sprintf("claim: %d claimed workflow line(s) for this run after S0, want exactly 1; the single observation cannot be attributed to this run", claimedLines)
	default:
		bt.values["claim"] = claimMs
	}

	// ---- WASM load. A cache revalidation, not a storage read: the same worker executed the same definition earlier in the trial.
	wasmMs, wasmCount, wasmWhy := breakdownWindow(s0.samples["wasm_load"], s1.samples["wasm_load"], s0.present["wasm_load"], s1.present["wasm_load"], "wasm load")
	bt.counts["wasm_load"] = wasmCount
	switch {
	case wasmWhy != "":
		bt.whys["wasm_load"] = wasmWhy
	case held:
		if wasmCount != 0 {
			bt.whys["wasm_load"] = fmt.Sprintf("wasm load: a held wake should not load the module, but the window saw %d observation(s)", wasmCount)
		} else {
			bt.values["wasm_load"] = 0 // measured zero: the series is present and its delta is 0
		}
	default:
		if err := expectDelta(wasmCount, "wasm load"); err != nil {
			bt.whys["wasm_load"] = err.Error()
		} else {
			bt.values["wasm_load"] = wasmMs
		}
	}

	// ---- replay. Suspended only. A held run's wake happens inside the first execution, which records cleat_fresh_duration_seconds
	// (setup.go:5163-5166), so there is no replay observation at all; the completed line's replay_ms is that fresh run's park-spanning
	// engineElapsed and is printed for context only.
	replayPresent := s0.present["replay"] && s2.present["replay"]
	replayMs, replayCount, replayWhy := breakdownWindow(s0.samples["replay"], s2.samples["replay"], s0.present["replay"], s2.present["replay"], "replay")
	bt.counts["replay"] = replayCount
	switch {
	case held:
		// A held wake is not a replay at all: the run never left its first execution, which records cleat_fresh_duration_seconds
		// (setup.go:5163-5166). On a worker that only ever held runs the replay series is therefore ABSENT from the page, and that absence
		// is the finding — not a scrape that could not see. Either way the component is UNMEASURED for the wake, with the reason that makes
		// it legible beside the fresh run's park-spanning replay_log_ms.
		if replayPresent && replayCount != 0 {
			bt.whys["replay"] = fmt.Sprintf("replay: a held wake records no replay observation, but the window saw %d", replayCount)
		} else if replayPresent && replayWhy != "" {
			bt.whys["replay"] = replayWhy
		} else {
			bt.whys["replay"] = "replay: UNMEASURED for a held wake by absence — the initial execution records cleat_fresh_duration_seconds, not cleat_replay_duration_seconds (setup.go:5163-5166); the row's replay_log_ms is that fresh run's park-spanning engineElapsed and is not a wake cost"
		}
	case replayWhy != "":
		bt.whys["replay"] = replayWhy
	default:
		switch {
		case replayCount != 1:
			bt.whys["replay"] = fmt.Sprintf("replay: the window saw %d observation(s), want exactly 1", replayCount)
		case absFloat(replayMs-float64(replayLogMs)) > breakdownAgreementMs:
			bt.whys["replay"] = fmt.Sprintf("replay: the metric's mean is %.3f ms and the run's own replay_ms is %d ms; they differ by more than %.0f ms, so the observation was mis-attributed rather than noisy", replayMs, replayLogMs, breakdownAgreementMs)
		default:
			bt.values["replay"] = replayMs
		}
	}

	// ---- finalize. Both arms: a held wake still finalizes its segment at completion.
	finMs, finCount, finWhy := breakdownWindow(s0.samples["finalize"], s2.samples["finalize"], s0.present["finalize"], s2.present["finalize"], "finalize")
	bt.counts["finalize"] = finCount
	switch {
	case finWhy != "":
		bt.whys["finalize"] = finWhy
	case finCount != 1:
		bt.whys["finalize"] = fmt.Sprintf("finalize: the window saw %d observation(s) of cleat_db_query_latency_seconds{operation=\"finalize\"}, want exactly 1", finCount)
	case absFloat(finMs-float64(finalizeLogMs)) > breakdownAgreementMs:
		// The metric re-reads the clock (time.Since(queryStart) at :5376) rather than using finalizeElapsed (:5343), so whatever ran between
		// the two readings is in it as well. The direction is safe — a preemption over the tolerance loses a trial, never invents a green —
		// and the trial is refused with both numbers printed.
		bt.whys["finalize"] = fmt.Sprintf("finalize: the metric's mean is %.3f ms and the run's own finalize_ms is %d ms; they differ by more than %.0f ms (the metric is a second clock reading, taken after the commit), so the observation was mis-attributed", finMs, finalizeLogMs, breakdownAgreementMs)
	default:
		bt.values["finalize"] = finMs
	}

	// ---- dispatch, published only as a labelled whole-wait figure and only where a claim happened: it is time.Since(wf.CreatedAt), i.e. the
	// run's entire wait, never a wake cost. A held wake claims nothing, so there is nothing to publish.
	dispatchMs, dispatchCount, dispatchWhy := breakdownWindow(s0.samples["dispatch"], s2.samples["dispatch"], s0.present["dispatch"], s2.present["dispatch"], "dispatch")
	bt.counts["dispatch"] = dispatchCount
	if !held && dispatchWhy == "" && dispatchCount == 1 {
		bt.values["dispatch"] = dispatchMs
	}

	// ---- the store-side history proxy. The event count is an INDEPENDENT gate: a read through a connection pointed at the wrong database
	// returns 0 rows with no error on SQL Server's base DSN and on MySQL's base database, so "the call succeeded" would accept it.
	switch {
	case histWhy != "":
		bt.whys["history_load"] = histWhy
	case histEvents != k+3:
		bt.whys["history_load"] = fmt.Sprintf("history load: the proxy loaded %d events, want K+3 = %d (call A, K calls H, call Z and the await); a read through a mis-pointed connection returns 0 with no error", histEvents, k+3)
	default:
		bt.values["history_load"] = float64(histMed.Microseconds()) / 1000
	}
	return bt
}

// addBenchBreakdownHeader writes the breakdown row's provenance into a cell's header. It is called only when the row is selected, and the guard
// requires the keys only then (benchBreakdownHeaderKeys), so a CLEAT_BENCH_ROWS=signal invocation never has to invent them.
//
// replay_fit is a key on EVERY breakdown cell even though only the gate cell computes a fit: a non-gate cell says so, rather than leaving the key
// empty, because an empty value is a key somebody meant to fill in and the guard rightly refuses it.
func addBenchBreakdownHeader(header map[string]any, dialect string, cfg benchConfig) {
	fit := "n/a: gate cell only (Go/PostgreSQL, K=0,10,100,500, suspended arm)"
	if dialect == "postgres" && guestLanguage() == "go" && len(cfg.Ks) >= 3 {
		fit = "taken on the suspended arm over K=0,10,100,500; the gate cell's rows say whether it was measurable"
	}
	header["breakdown_windows"] = "S0 immediately before the signal; S1 when the post-wake step reaches the service; S2 when the run's own workflow completed line is logged"
	header["metrics_source"] = "the worker's own /metrics in Prometheus text: _count and _sum, so a one-observation window's mean is the observation exactly (no bucket interpolation, no quantile)"
	header["history_proxy"] = "WorkflowStore.LoadEventHistory(ctx, runID) through the " + dialect + " store factory the worker itself would use, median of 5 reads once `parked` has returned a path (parked or held); same method on the same rows, from the harness's connection and not the worker's"
	header["history_proxy_events"] = "gated independently: the proxy must return K+3 events, because a read through a mis-pointed connection returns 0 with no error"
	header["replay_includes"] = "compile, link, instantiate, history replay and the post-wake guest step; instantiation is NOT a separate column and replay is not a leaf component"
	header["instantiation_status"] = "UNMEASURED in every cell: engine/backend_wasmtime.go:1219 (Go wasip1 branch) and :930 (component path) return before the TIMING-WASMTIME print at :1288-1296, and no production edit is allowed"
	header["debug_timing"] = "unset: it buys nothing reachable for these guests and would write per-durable-call TIMING lines into the process whose rows are published"
	header["replay_fit"] = fit
}

// breakdownAgreementMs is how far the metric's mean and the run's own log line may differ. Both derive from the same engineElapsed /
// finalizeElapsed (setup.go:5162-5164, :5342, :5376) and the log value is Milliseconds(), truncated, so the legitimate gap is under 1 ms.
// Two is the tolerance; a bucket-width-based tolerance could never refuse (the top finite bucket is 3600 s wide for replay and 10 s for the
// database metric against observations of milliseconds to seconds).
const breakdownAgreementMs = 2.0

// historyProxyReps is how many LoadEventHistory reads one trial's proxy takes. Five is enough for a median to be a median and cheap enough to
// run inside every trial of every cell.
const historyProxyReps = 5

func absFloat(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// finishBreakdown pools one rep's measured trials: the median of each component that was established, the raw window counts, and the reasons for
// each component that was not. It marks the sample UNMEASURED only for a component the arm was supposed to establish — the held arm's replay is
// UNMEASURED by construction and is published as such in `unmeasured` without making the row look like a failed cell.
func (c *benchCtx) finishBreakdown(s *benchSample, wantPath string, used []breakdownTrial) *benchSample {
	vals := map[string][]float64{}
	counts := map[string][]uint64{}
	whys := map[string]string{}
	replayLogs := []float64{}
	finalizeLogs := []float64{}
	claimed := 0
	histEvents := []int{}
	histValues := []float64{}
	derived := false
	for _, bt := range used {
		for k, v := range bt.values {
			vals[k] = append(vals[k], v)
		}
		for k, n := range bt.counts {
			counts[k] = append(counts[k], n)
		}
		for k, w := range bt.whys {
			whys[k] = w
		}
		replayLogs = append(replayLogs, float64(bt.replayLogMs))
		finalizeLogs = append(finalizeLogs, float64(bt.finalizeMs))
		claimed += bt.claimedLines
		histEvents = append(histEvents, bt.histEvents)
		histValues = append(histValues, bt.histValues...)
		if bt.claimDerived {
			derived = true
		}
	}
	medianOf := func(key string) (float64, bool) {
		if len(vals[key]) == 0 {
			return 0, false
		}
		return medianFloat(vals[key]), true
	}
	for key := range whys {
		s.Extra[key+"_unmeasured"] = whys[key]
	}
	for _, key := range []string{"claim", "wasm_load", "replay", "finalize", "dispatch", "history_load"} {
		if v, ok := medianOf(key); ok {
			s.Extra[key+"_ms"] = v
		}
		if n, ok := counts[key]; ok {
			s.Extra[key+"_count"] = n
		}
	}
	if len(histEvents) > 0 {
		s.Extra["history_load_events"] = histEvents[len(histEvents)-1]
	}
	if len(histValues) > 0 {
		s.Extra["history_load_reps"] = historyProxyReps
		s.Extra["history_load_readings"] = len(histValues)
		s.Extra["history_load_values_ms"] = histValues
	}
	if len(replayLogs) > 0 {
		s.Extra["replay_log_ms"] = medianFloat(replayLogs)
	}
	if len(finalizeLogs) > 0 {
		s.Extra["finalize_log_ms"] = medianFloat(finalizeLogs)
	}
	s.Extra["claim_log_lines"] = claimed
	s.Extra["trials_measured"] = len(used)
	s.Extra["trials_excluded_wrong_path"] = s.Excluded
	switch {
	case derived && wantPath == "held":
		s.Extra["claim_attribution"] = "derived zero: no `claimed workflow` line for this run on the held path; the raw claim delta is printed and is not attributable (empty poll calls are observations)"
	case len(vals["claim"]) > 0:
		s.Extra["claim_attribution"] = "measured: exactly one claim observation in the window and exactly one `claimed workflow` line for this run"
	default:
		s.Extra["claim_attribution"] = "UNMEASURED"
	}

	// The components the ARM was supposed to establish. `replay` is one of them only on a suspended wake, where a wake replay is real; on a
	// held wake its absence IS the finding.
	required := []string{"claim", "wasm_load", "finalize", "history_load"}
	if wantPath != "held" {
		required = append(required, "replay")
	}
	var missing []string
	if len(used) == 0 {
		missing = append(missing, "no trial completed on the path this cell is about")
	}
	for _, key := range required {
		if len(vals[key]) > 0 {
			continue
		}
		reason := whys[key]
		if reason == "" {
			reason = "no trial produced an observation"
		}
		if !strings.HasPrefix(reason, key+":") {
			reason = key + ": " + reason
		}
		missing = append(missing, reason)
	}
	if len(missing) > 0 && s.Unmeasured == "" {
		s.Unmeasured = strings.Join(missing, "; ")
	}

	part := func(key, unit string) string {
		if v, ok := medianOf(key); ok {
			return fmt.Sprintf("%.1f %s", v, unit)
		}
		return "UNMEASURED"
	}
	s.Summary = fmt.Sprintf("K=%d claim %s | wasm load %s (warm cache hit) | replay %s [includes compile+link+instantiate and the post-wake step] | finalize %s | store history load %s",
		s.Extra["events_prior_calls"], part("claim", "ms"), part("wasm_load", "ms"), part("replay", "ms"), part("finalize", "ms"), part("history_load", "ms"))
	if n, ok := s.Extra["history_load_events"]; ok {
		s.Summary += fmt.Sprintf(" over %v events", n)
	}
	s.Summary += fmt.Sprintf(" | path %v", s.Paths)
	return c.finish(s)
}

// attachBreakdownFit computes replay_ms against the history length on the gate cell's suspended arm and writes it into that arm's samples.
//
// It is DELIBERATELY confined to the suspended arm: on a held wake the row's replay_log_ms is the initial execution's park-spanning elapsed
// (seconds, not milliseconds), and pooling it into this fit would put one ~8 s point among millisecond ones and define the slope. With fewer
// than 3 distinct event counts there is no fit — never a two-point fit, which is a line through noise.
// breakdownPoint is one (history length, replay ms) pair for the fit.
type breakdownPoint struct{ x, y float64 }

func attachBreakdownFit(samples []*benchSample) {
	var pts []breakdownPoint
	var carriers []*benchSample
	seen := map[float64]bool{}
	for _, s := range samples {
		if s.Row != "breakdown" || s.Arm != "off" || s.Extra == nil {
			continue
		}
		if marker, _ := s.Extra["replay_fit"].(string); !strings.HasPrefix(marker, "pending") {
			continue
		}
		carriers = append(carriers, s)
		y, ok := s.Extra["replay_ms"].(float64)
		if !ok {
			continue
		}
		k, _ := s.Extra["events_prior_calls"].(int)
		x := float64(k + 3) // the run's own history length at its wait
		if seen[x] {
			continue
		}
		seen[x] = true
		pts = append(pts, breakdownPoint{x, y})
	}
	for _, s := range carriers {
		if len(pts) < 3 {
			s.Extra["replay_fit"] = fmt.Sprintf("UNMEASURED: %d distinct event count(s) measured, and a two-point fit is a line through noise", len(pts))
			continue
		}
		s.Extra["replay_fit"] = "computed over the suspended arm"
		s.Extra["replay_fit_points"] = len(pts)
		s.Extra["replay_per_event_us"] = fitSlope(pts) * 1000
		s.Extra["replay_fixed_ms"] = fitIntercept(pts)
		s.Extra["replay_fit_residuals_ms"] = fitResiduals(pts)
	}
}

func fitMeans(pts []breakdownPoint) (float64, float64) {
	var sx, sy float64
	for _, p := range pts {
		sx += p.x
		sy += p.y
	}
	n := float64(len(pts))
	return sx / n, sy / n
}

func fitSlope(pts []breakdownPoint) float64 {
	mx, my := fitMeans(pts)
	var num, den float64
	for _, p := range pts {
		num += (p.x - mx) * (p.y - my)
		den += (p.x - mx) * (p.x - mx)
	}
	if den == 0 {
		return 0
	}
	return num / den
}

func fitIntercept(pts []breakdownPoint) float64 {
	mx, my := fitMeans(pts)
	return my - fitSlope(pts)*mx
}

func fitResiduals(pts []breakdownPoint) []float64 {
	slope, intercept := fitSlope(pts), fitIntercept(pts)
	out := make([]float64, 0, len(pts))
	for _, p := range pts {
		out = append(out, p.y-(intercept+slope*p.x))
	}
	return out
}

// breakdownKnownPositive is the live-scrape control, run once per cell before any published trial: a fresh start-to-completion run must move the
// claim series by at least one observation and the wasm-load, fresh-duration and finalize series by exactly one. If the scrape cannot see
// those, every cell in the invocation is UNMEASURED with this reading — an invocation that measured nothing must not print a matrix.
//
// It returns "" when the control passed and the reason it failed otherwise. The caller carries the answer into every later context (benchCtx
// .breakdownWhy), because each arm gets a fresh context.
func (c *benchCtx) breakdownKnownPositive() string {
	before, err := scrapeBenchBreakdown(c.addr)
	if err != nil {
		return "the pre-run scrape: " + err.Error()
	}
	if c.w == nil {
		return "no worker handle to read the completed line from"
	}
	sc := scenario{"bench_breakdown_known_positive", []op{{Op: "call", Name: "A"}}, nil}
	label := c.label("breakdown-kp", 0)
	from := len(c.w.output())
	id, _, err := c.start(label, sc)
	if err != nil {
		return "starting the known-positive run: " + err.Error()
	}
	if _, ok := c.arrival(label, "A", 1, 60*time.Second); !ok {
		return "the known-positive run's first step never reached the service"
	}
	if _, _, ok, why := c.awaitCompletedLine(from, id, 60*time.Second); !ok {
		return "the known-positive run: " + why
	}
	after, err := scrapeBenchBreakdown(c.addr)
	if err != nil {
		return "the post-run scrape: " + err.Error()
	}
	var problems []string
	rise := func(key, metric string, wantMin uint64) {
		if !after.present[key] {
			problems = append(problems, fmt.Sprintf("the scrape cannot see %s after a fresh run, so it cannot see a wake's either", metric))
			return
		}
		beforeCount := before.samples[key].Count // absent before is 0: this run is the first observation
		if after.samples[key].Count < beforeCount || after.samples[key].Count-beforeCount < wantMin {
			problems = append(problems, fmt.Sprintf("%s rose by %d over the fresh run, want at least %d", metric, after.samples[key].Count-beforeCount, wantMin))
		}
	}
	rise("claim", "cleat_claim_latency_seconds{workflow_name=\"\"}", 1)
	rise("wasm_load", "cleat_wasm_load_latency_seconds{def_name=\"chaosscript\"}", 1)
	rise("fresh", "cleat_fresh_duration_seconds{def_name=\"chaosscript\"}", 1)
	rise("finalize", "cleat_db_query_latency_seconds{operation=\"finalize\"}", 1)
	return strings.Join(problems, "; ")
}
