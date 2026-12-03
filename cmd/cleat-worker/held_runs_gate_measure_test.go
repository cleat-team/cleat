//go:build heldmeasure

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strconv"
	"sync"
	"time"

	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
)

// cleat#4684, rows R3 (the gate bound) and R4 (the wake delay), run in-process: the real Worker dispatch loop, real wasmtime and a real PostgreSQL, with a counting service
// behind the guest's call. A guest cannot time itself (its clock is virtual), so simultaneity and arrival are observed at the service the guest calls. Build tag heldmeasure: it
// is in no CI build. Run it with CLEAT_TEST_POSTGRES set; it fails, not skips, when that is unset.

type hgRun struct{ kind string }

type hgService struct {
	mu          sync.Mutex
	runs        map[string]hgRun // Idempotency-Key -> kind
	keyRun      map[string]string
	inflight    int
	maxInflight int
	unattrib    int
	arrive      map[string][]time.Time // run id -> arrivals
	sb, sh      time.Duration
}

func (s *hgService) expect(id, kind string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for step := 0; step < 4; step++ {
		k := engine.DurableCallIdempotencyKey(id, id, step)
		s.runs[k] = hgRun{kind: kind}
		s.keyRun[k] = id
	}
}

func (s *hgService) handler(rw http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	key := r.Header.Get("Idempotency-Key")
	now := time.Now()
	s.mu.Lock()
	run, ok := s.runs[key]
	if !ok {
		s.unattrib++
	}
	s.inflight++
	if s.inflight > s.maxInflight {
		s.maxInflight = s.inflight
	}
	if ok && run.kind == "held" {
		s.arrive[s.keyRun[key]] = append(s.arrive[s.keyRun[key]], now)
	}
	s.mu.Unlock()
	d := s.sb
	if ok && run.kind == "held" {
		d = s.sh
	} else if ok && run.kind == "warmup" {
		d = 0
	}
	time.Sleep(d)
	s.mu.Lock()
	s.inflight--
	s.mu.Unlock()
	rw.Header().Set("Content-Type", "application/json")
	fmt.Fprint(rw, `{"ok":true}`)
}

func hgEnvInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return v
	}
	return def
}

func TestHeldRunsGateBoundAndWakeDelayPostgres(t *testing.T) {
	if os.Getenv("CLEAT_TEST_POSTGRES") == "" {
		t.Fatal("CLEAT_TEST_POSTGRES is not set: a measurement that was asked for must not skip")
	}
	for _, mode := range []string{"gate_on", "residency_off"} {
		mode := mode
		t.Run(mode, func(t *testing.T) { hgRunMode(t, mode) })
	}
}

func hgRunMode(t *testing.T, mode string) {
	ctx := context.Background()
	const conc = 10
	K, B := hgEnvInt("HELDMEASURE_HELD", 32), hgEnvInt("HELDMEASURE_BACKLOG", 40)
	const D = 10000
	svc := &hgService{runs: map[string]hgRun{}, keyRun: map[string]string{}, arrive: map[string][]time.Time{}, sb: 3000 * time.Millisecond, sh: 500 * time.Millisecond}
	srv := httptest.NewServer(http.HandlerFunc(svc.handler))
	defer srv.Close()
	old := *benchSvcURL
	*benchSvcURL = srv.URL
	defer func() { *benchSvcURL = old }()

	db := testutil.TestDB(t, testutil.DialectPostgres)
	store := engine.NewPostgresStore(db)
	wasmBytes := buildResidentSleepFixture(t)
	meta, err := wasm.ReadMetadata(wasmBytes)
	if err != nil {
		t.Fatalf("ReadMetadata: %v", err)
	}
	suffix := time.Now().UnixNano()
	defName := fmt.Sprintf("held-gate-%s-%d", mode, suffix)
	if err := store.DeployWorkflowDef(ctx, &engine.WorkflowDef{Name: defName, Version: meta.WorkflowVersion, WASMBytes: wasmBytes, ABIVersion: meta.ABIVersion, MinVersion: meta.MinCompatibleVersion}); err != nil {
		t.Fatalf("DeployWorkflowDef: %v", err)
	}
	var startMu sync.Mutex
	var allIDs []string
	start := func(id, kind, n string) {
		svc.expect(id, kind)
		startMu.Lock()
		allIDs = append(allIDs, id)
		startMu.Unlock()
		in := json.RawMessage(fmt.Sprintf(`{"__entry_point":"SleepMsThenCall","n":%s}`, n))
		if _, _, err := store.StartNewRun(ctx, id, defName, meta.WorkflowVersion, in, "", engine.DefaultTenantUUID, 0); err != nil {
			t.Errorf("StartNewRun %s: %v", id, err)
		}
	}

	logs := &syncBuffer{}
	w := newRealDeferPhaseWorker(t, db, store, logs)
	w.id = fmt.Sprintf("held-gate-%s-%d", mode, suffix)
	w.concurrency = conc
	w.memoryController = NewMemoryController(NewMemoryMonitor(5*time.Second), store, w.id, conc, 1<<40, 1<<40)
	w.slotFreedCh = newSlotFreedChannel()
	w.egress = &engine.EgressGuard{AllowLoopback: true, TenantOptional: func(context.Context) bool { return true }}
	if mode == "gate_on" {
		cfg := engine.DefaultResidencyConfig()
		cfg.MaxRuns = 64
		cfg.WindowFloor, cfg.WindowCap = 15*time.Minute, 15*time.Minute
		set, err := engine.NewResidentSet(cfg)
		if err != nil {
			t.Fatalf("NewResidentSet: %v", err)
		}
		w.resident = set
	}
	w.wg.Add(1)
	loopDone := make(chan struct{})
	go func() { w.dispatchLoop(); close(loopDone) }()
	t.Cleanup(func() {
		w.resident.Drain()
		for _, id := range allIDs {
			_ = store.TerminateWorkflow(ctx, id, "held gate measurement cleanup")
		}
		w.cancel()
		select {
		case <-loopDone:
		case <-time.After(15 * time.Second):
			t.Errorf("the dispatch loop did not stop")
		}
		_, _ = store.DeleteCompletedWorkflows(ctx, time.Now())
	})
	heldLen := func() int {
		if w.resident == nil {
			return 0
		}
		return w.resident.Len()
	}

	// 0. warm-up: compiles the module before the held set exists.
	warm := fmt.Sprintf("hg-%s-%d-warm", mode, suffix)
	start(warm, "warmup", "0")
	for deadline := time.Now().Add(15 * time.Second); statusOf(t, ctx, store, warm) != "done"; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("UNMEASURED: the warm-up run did not finish in 15s (logs:\n%s)", logs.String())
		}
	}

	// skew: database clock minus the midpoint of the test clock around the read.
	var dbNow time.Time
	t0 := time.Now()
	if err := db.QueryRow(`SELECT now()`).Scan(&dbNow); err != nil {
		t.Fatalf("SELECT now(): %v", err)
	}
	t1 := time.Now()
	skewMs := dbNow.Sub(t0.Add(t1.Sub(t0) / 2)).Milliseconds()

	// 1. start the K held runs together, just after a second boundary.
	for time.Now().Nanosecond() < 50_000_000 || time.Now().Nanosecond() > 100_000_000 {
		time.Sleep(time.Millisecond)
	}
	heldIDs := make([]string, K)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := g; i < K; i += 8 {
				heldIDs[i] = fmt.Sprintf("hg-%s-%d-held-%d", mode, suffix, i)
				start(heldIDs[i], "held", strconv.Itoa(D))
			}
		}(g)
	}
	wg.Wait()
	due := make([]time.Time, K)
	var minDue, maxCreated, minCreated time.Time
	perSecond := map[int64]int{}
	for i, id := range heldIDs {
		wf, err := store.GetWorkflowByID(ctx, id)
		if err != nil || wf == nil {
			t.Fatalf("GetWorkflowByID %s: %v", id, err)
		}
		due[i] = wf.CreatedAt.Add(D * time.Millisecond)
		if i == 0 || due[i].Before(minDue) {
			minDue = due[i]
		}
		if i == 0 || wf.CreatedAt.Before(minCreated) {
			minCreated = wf.CreatedAt
		}
		if wf.CreatedAt.After(maxCreated) {
			maxCreated = wf.CreatedAt
		}
		perSecond[due[i].Unix()]++
	}
	maxSame := 0
	for _, n := range perSecond {
		if n > maxSame {
			maxSame = n
		}
	}
	spreadMs := maxCreated.Sub(minCreated).Milliseconds()
	if maxSame < 17 {
		t.Fatalf("UNMEASURED: max_due_same_second=%d, want at least 17 (created_spread_ms=%d)", maxSame, spreadMs)
	}

	// 2. the held set is held (or parked) before the backlog starts.
	r4Unmeasured := ""
	setupDeadline := time.Now().Add(20 * time.Second)
	latest := minDue.Add(-4 * time.Second)
	if latest.Before(setupDeadline) {
		setupDeadline = latest
	}
	if mode == "gate_on" {
		for heldLen() < K {
			if time.Now().After(setupDeadline) {
				t.Fatalf("UNMEASURED: only %d of %d runs held before min(due)-4s", heldLen(), K)
			}
			time.Sleep(20 * time.Millisecond)
		}
	} else {
		// A new run's next_wake_at is its creation time, so "claimed" (generation >= 1) is not yet "suspended": the suspension is what moves next_wake_at to the sleep's deadline.
		for {
			claimed, suspended, worst := 0, 0, time.Duration(0)
			for i, id := range heldIDs {
				wf, _ := store.GetWorkflowByID(ctx, id)
				if wf == nil || wf.Generation < 1 {
					continue
				}
				claimed++
				d := wf.NextWakeAt.Sub(due[i])
				if d < 0 {
					d = -d
				}
				if d <= time.Second {
					suspended++
				} else if d > worst {
					worst = d
				}
			}
			if suspended == K {
				break
			}
			if time.Now().After(setupDeadline) {
				if claimed < K {
					t.Fatalf("UNMEASURED: only %d of %d runs were claimed before min(due)-4s", claimed, K)
				}
				r4Unmeasured = fmt.Sprintf("all %d runs were claimed but only %d had next_wake_at within 1s of created_at+D (worst %v): the anchor is wrong", K, suspended, worst)
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	svc.mu.Lock()
	early := len(svc.arrive)
	svc.mu.Unlock()
	if early != 0 {
		t.Fatalf("UNMEASURED: %d held runs reached their call before the backlog started", early)
	}

	// 3. the backlog starts at min(due) - 4s.
	time.Sleep(time.Until(latest))
	backlogStart := time.Now()
	bl := make([]string, B)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := g; i < B; i += 8 {
				bl[i] = fmt.Sprintf("hg-%s-%d-back-%d", mode, suffix, i)
				start(bl[i], "backlog", "0")
			}
		}(g)
	}
	wg.Wait()
	// 4. inflight at the due instant.
	time.Sleep(time.Until(minDue))
	svc.mu.Lock()
	inflightAtDue := svc.inflight
	svc.mu.Unlock()
	// 5. all done.
	finish := func() (int, int) {
		d := 0
		for _, id := range append(append([]string{}, heldIDs...), bl...) {
			if statusOf(t, ctx, store, id) == "done" {
				d++
			}
		}
		svc.mu.Lock()
		mi := svc.maxInflight
		svc.mu.Unlock()
		return d, mi
	}
	var done, maxIn int
	for deadline := backlogStart.Add(45 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		done, maxIn = finish()
		if done == K+B {
			break
		}
		if time.Now().After(deadline) {
			svc.mu.Lock()
			un := svc.unattrib
			svc.mu.Unlock()
			t.Fatalf("not done in 45s: done=%d of %d held=%d inflight_at_due=%d max_inflight=%d unattributed=%d", done, K+B, heldLen(), inflightAtDue, maxIn, un)
		}
	}

	svc.mu.Lock()
	un := svc.unattrib
	var delays []float64
	multi := 0
	for i, id := range heldIDs {
		a := svc.arrive[id]
		if len(a) != 1 {
			multi++
			if len(a) == 0 {
				continue
			}
		}
		delays = append(delays, float64(a[0].Sub(due[i]).Microseconds())/1000)
	}
	svc.mu.Unlock()
	sort.Float64s(delays)
	pct := func(p float64) float64 {
		if len(delays) == 0 {
			return -1
		}
		return delays[int(float64(len(delays)-1)*p+0.5)]
	}
	status := "R4=MEASURED"
	switch {
	case un > 0 || multi > 0:
		status = fmt.Sprintf("R4=UNMEASURED(unattributed=%d, multi_arrivals=%d)", un, multi)
	case len(delays) > 0 && delays[0] < 0:
		status = fmt.Sprintf("R4=UNMEASURED(min delay %.1f ms < 0: the due anchor is wrong)", delays[0])
	case skewMs > 50 || skewMs < -50:
		status = fmt.Sprintf("R4=UNMEASURED(|skew| %d ms > 50)", skewMs)
	case r4Unmeasured != "":
		status = "R4=UNMEASURED(" + r4Unmeasured + ")"
	}
	min0 := 0.0
	if len(delays) > 0 {
		min0 = delays[0]
	}
	fmt.Printf("HELDMEASURE| mode=%s conc=%d held=%d backlog=%d S_b=3000 S_h=500 D=%d skew_ms=%d created_spread_ms=%d max_due_same_second=%d inflight_at_due=%d max_inflight=%d unattributed=%d wakes=%d delay_ms p50=%.1f p95=%.1f max=%.1f min=%.1f %s\n",
		mode, conc, K, B, D, skewMs, spreadMs, maxSame, inflightAtDue, maxIn, un, len(delays), pct(0.5), pct(0.95), pct(1), min0, status)
	if inflightAtDue < conc {
		t.Errorf("UNMEASURED: inflight_at_due=%d, want at least %d: no executing backlog at the due instant", inflightAtDue, conc)
	}
	if maxIn > conc {
		t.Errorf("max %d simultaneous after-sleep service calls at --concurrency %d (%d backlog in flight at the due instant)", maxIn, conc, inflightAtDue)
	}
}
