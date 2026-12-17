package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/monitoring/prometheus"
	"github.com/cleat-team/cleat/wasm"
)

const (
	heldSignalPollInterval = 3 * time.Second
	// Deliver partway through the interval so the first scheduled poll has
	// time for a database round trip before the delivery-to-recheck bound.
	heldSignalDeliveryPhase = heldSignalPollInterval / 4
)

func heldSignalFixture(t *testing.T) []byte {
	t.Helper()
	path := os.Getenv("CLEAT_TEST_HELD_SIGNAL_WASM")
	if path == "" {
		return buildResidentSleepFixture(t)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(b)) != os.Getenv("CLEAT_TEST_HELD_SIGNAL_WASM_SHA256") {
		t.Fatal("held signal fixture SHA-256 mismatch")
	}
	return b
}

func TestAHeldSignalWaitResumesAfterHTTPDelivery(t *testing.T) {
	db := testutil.SuiteTestDB(t, "cleat_worker")
	var dbName string
	if err := db.QueryRow("SELECT current_database()").Scan(&dbName); err != nil {
		t.Fatal(err)
	}
	dsn := testutil.PostgresTestDSN()
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal("invalid PostgreSQL test URL")
		}
		u.Path = "/" + dbName
		query := u.Query()
		query.Del("dbname")
		u.RawQuery = query.Encode()
		dsn = u.String()
	} else {
		dsn += " dbname=" + dbName
	}
	senderDB, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal("cannot open independent PostgreSQL sender pool")
	}
	t.Cleanup(func() { senderDB.Close() })

	b := heldSignalFixture(t)
	meta, err := wasm.ReadMetadata(b)
	if err != nil {
		t.Fatal(err)
	}
	channel := fmt.Sprintf("held_signal_%d", time.Now().UnixNano())
	store := engine.NewPostgresStore(db)
	sender := &Worker{store: engine.NewPostgresStore(senderDB).WithNotifyChannel(channel)}
	def := &engine.WorkflowDef{
		Name: channel, Version: meta.WorkflowVersion, WASMBytes: b,
		ABIVersion: meta.ABIVersion, MinVersion: meta.MinCompatibleVersion,
	}
	if err := store.DeployWorkflowDef(context.Background(), def); err != nil {
		t.Fatal(err)
	}

	var local, localKeyless, localPoll, remote, remotePoll time.Duration
	t.Run("local", func(t *testing.T) {
		local = sampleHeldSignalDelivery(t, db, store, def, nil, nil, false, "first-delivery")
	})
	t.Run("local_keyless", func(t *testing.T) {
		localKeyless = sampleHeldSignalDelivery(t, db, store, def, nil, nil, false, "")
	})
	t.Run("local_poll", func(t *testing.T) {
		// No listener and this HTTP worker owns no held runs.
		localPoll = sampleHeldSignalDelivery(t, db, store, def, &Worker{store: store}, nil, true, "poll-delivery")
	})

	var resident atomic.Pointer[engine.ResidentSet]
	var hooks atomic.Int64
	dispatch := make(chan struct{}, 1)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	closeListener := sync.OnceFunc(startNotifyListener(dsn, channel, dispatch, func() {
		resident.Load().Nudge()
		hooks.Add(1)
	}, logger))
	t.Cleanup(closeListener)
	if _, err := db.Exec("SELECT pg_notify($1, '')", channel); err != nil {
		t.Fatal(err)
	}
	select {
	case <-dispatch:
	case <-time.After(5 * time.Second):
		t.Fatal("UNMEASURED: PostgreSQL listener did not forward the probe")
	}
	before := hooks.Load()
	t.Run("remote", func(t *testing.T) {
		remote = sampleHeldSignalDelivery(t, db, store, def, sender, resident.Store, false, "")
		select {
		case <-dispatch:
			if hooks.Load() <= before {
				t.Fatal("UNMEASURED: delivery did not reach the listener hook")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("UNMEASURED: delivery did not reach the listener dispatch channel")
		}
	})

	var killed bool
	err = db.QueryRow(`
		SELECT pg_terminate_backend(pid) FROM pg_stat_activity
		WHERE datname = current_database() AND query LIKE 'LISTEN%' AND query LIKE '%' || $1 || '%'
		  AND pid <> pg_backend_pid()
	`, channel).Scan(&killed)
	if err != nil || !killed {
		t.Fatalf("UNMEASURED: listener backend termination failed (terminated=%t, err=%v)", killed, err)
	}
	closeListener()
	t.Log("terminated the holder's LISTEN backend and closed its listener before the fallback run")
	t.Run("listener_killed_poll", func(t *testing.T) {
		remotePoll = sampleHeldSignalDelivery(t, db, store, def, sender, nil, true, "")
	})

	for _, pair := range []struct {
		name       string
		fast, poll time.Duration
	}{{"local keyed and forwarded", local, localPoll}, {"local keyless", localKeyless, localPoll}, {"remote", remote, remotePoll}} {
		if pair.fast == 0 || pair.poll == 0 {
			t.Errorf("UNMEASURED: incomplete %s pair", pair.name)
		} else if pair.fast >= pair.poll/2 || pair.fast >= heldSignalPollInterval {
			t.Errorf("%s hint ended the hold in %v, polling in %v (interval %v); want the hint under half the polling latency", pair.name, pair.fast, pair.poll, heldSignalPollInterval)
		}
	}
}

func sampleHeldSignalDelivery(t *testing.T, db *sql.DB, store *engine.PostgresStore, def *engine.WorkflowDef,
	sender *Worker, attach func(*engine.ResidentSet), pollOnly bool, key string,
) time.Duration {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	id := fmt.Sprintf("held-signal-%d", time.Now().UnixNano())
	input := json.RawMessage(`{"__entry_point":"AwaitGoThenCall","timeout":"8000"}`)
	if _, _, err := store.StartNewRun(ctx, id, def.Name, def.Version, input, "", engine.DefaultTenantUUID, 0); err != nil {
		t.Fatal(err)
	}

	continued := make(chan time.Time, 1)
	var calls atomic.Int64
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/call/work/after_await" {
			http.NotFound(w, r)
			return
		}
		if calls.Add(1) == 1 {
			continued <- time.Now()
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true}`)
	}))
	defer svc.Close()
	oldURL := *benchSvcURL
	*benchSvcURL = svc.URL
	defer func() { *benchSvcURL = oldURL }()

	logs := &syncBuffer{}
	holder := newRealDeferPhaseWorker(t, db, store, logs)
	holder.id = "held-signal-worker"
	holder.egress = &engine.EgressGuard{AllowLoopback: true, TenantOptional: func(context.Context) bool { return true }}
	cfg := engine.DefaultResidencyConfig()
	cfg.MaxRuns = 1
	cfg.RecheckInterval = heldSignalPollInterval
	cfg.Metrics = holder.Metrics
	set, err := engine.NewResidentSet(cfg)
	if err != nil {
		t.Fatal(err)
	}
	holder.resident = set
	if attach != nil {
		attach(set)
		defer attach(nil)
	}
	if sender == nil {
		sender = holder
	}
	addressed := id
	claim := claimOne(t, ctx, store, holder.id, id)
	if key != "" {
		// The keyed pair both deliver through a predecessor, so confusing
		// the addressed ID with the receipt's recipient loses the local hint.
		id, err = store.ContinueAsNew(ctx, id, holder.id, claim.Generation, def.Name, def.Version, input, nil, "", nil, 0)
		if err != nil {
			t.Fatalf("ContinueAsNew: %v", err)
		}
		claim = claimOne(t, ctx, store, holder.id, id)
	}
	holder.inflight.Store(id, claim)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runExecuteWorkflow(holder, claim)
	}()
	defer func() {
		holder.cancel()
		<-done
		if wf, err := store.GetWorkflowByID(ctx, id); err == nil && wf != nil && wf.Status != "done" {
			_ = store.TerminateWorkflow(ctx, id, "held signal test cleanup")
		}
	}()

	empty := observeSignalRecheck(20*time.Second, func() bool {
		return set.Len() == 1 && signalRecheckCount(holder.Metrics, "none", 1)
	})
	if empty.IsZero() {
		t.Fatalf("UNMEASURED: no held run with an empty admission read\n%s", logs.String())
	}
	if sender == holder && key != "" {
		checkUnsuccessfulSignalHints(t, holder, id)
	}
	time.Sleep(time.Until(empty.Add(heldSignalDeliveryPhase)))
	if set.Len() != 1 || !signalRecheckCount(holder.Metrics, "none", 1) {
		t.Fatal("UNMEASURED: run left the initial poll interval before delivery")
	}
	body := fmt.Sprintf(`{"signal_name":"go","payload":%q}`, fmt.Sprintf(`{"arm":%q}`, t.Name()))
	req := httptest.NewRequest(http.MethodPost, "/api/workflows/"+addressed+"/signal", strings.NewReader(body)).WithContext(ctx)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	api := &apiServer{worker: sender, store: sender.store, maxBodySize: 1 << 20}
	rec := httptest.NewRecorder()
	start := time.Now()
	phase := start.Sub(empty)
	if phase > heldSignalDeliveryPhase+heldSignalPollInterval/16 {
		t.Fatalf("UNMEASURED: missed delivery phase (%v)", phase)
	}
	api.handleWorkflows(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("signal returned %d: %s", rec.Code, rec.Body)
	}
	found := observeSignalRecheck(heldSignalPollInterval+time.Second, func() bool {
		return signalRecheckCount(holder.Metrics, "found", 1) && set.Len() == 0
	})
	if found.IsZero() || !signalRecheckCount(holder.Metrics, "none", 1) {
		t.Fatalf("expected the first recheck after delivery to find the signal\n%s", logs.String())
	}
	if pollOnly && (found.Sub(start) > heldSignalPollInterval || found.Sub(empty) < heldSignalPollInterval-heldSignalPollInterval/8) {
		t.Errorf("poll control found the signal %v after delivery, %v after the empty read; want the first scheduled poll", found.Sub(start), found.Sub(empty))
	}
	if addressed != id {
		var receipt struct {
			WorkflowID    string `json:"workflow_id"`
			ForwardedFrom string `json:"forwarded_from"`
		}
		if json.Unmarshal(rec.Body.Bytes(), &receipt) != nil || receipt.WorkflowID != id || receipt.ForwardedFrom != addressed {
			t.Fatalf("expected the receipt to name the successor %q and its predecessor: %s", id, rec.Body)
		}
	}
	var resume time.Duration
	select {
	case at := <-continued:
		resume = at.Sub(start)
	case <-ctx.Done():
		t.Fatalf("guest did not reach after_await\n%s", logs.String())
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("original execution did not finish")
	}
	wf, err := store.GetWorkflowByID(ctx, id)
	var result struct {
		Status  string
		Payload struct{ Arm string }
	}
	if err != nil || wf == nil || wf.Status != "done" || json.Unmarshal([]byte(wf.Result), &result) != nil ||
		result.Status != "signalled" || result.Payload.Arm != t.Name() || calls.Load() != 1 {
		t.Fatalf("expected one guest continuation and its signal payload (calls=%d, err=%v)\n%s", calls.Load(), err, logs.String())
	}
	// The paired assertion times the successful read and exit from the held
	// set. The guest sample also includes claim checks and durable call work.
	t.Logf("interval=%v phase=%v found_by=%v resumed=%v", heldSignalPollInterval, phase, found.Sub(start), resume)
	return found.Sub(start)
}

func observeSignalRecheck(within time.Duration, ready func() bool) time.Time {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if ready() {
			return time.Now()
		}
		time.Sleep(5 * time.Millisecond)
	}
	return time.Time{}
}

func signalRecheckCount(m *prometheus.Metrics, result string, want int) bool {
	rec := httptest.NewRecorder()
	m.ServeHTTP().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if strings.HasPrefix(line, "cleat_resident_rechecks_total{") &&
			strings.Contains(line, `kind="signals"`) && strings.Contains(line, `result="`+result+`"`) {
			return strings.HasSuffix(line, fmt.Sprintf(" %d", want))
		}
	}
	return false
}
