package schedulecoverage

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestCoverageEvidenceEncodingIsCanonical(t *testing.T) {
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	upper := uuid.MustParse(strings.ToUpper(a.String())) // same value, parsed from upper case
	want := NewEvidence(true, false, []uuid.UUID{a, b, c}, []uuid.UUID{c, b, a}, nil)
	got := NewEvidence(true, false, []uuid.UUID{c, upper, b, a, a, b}, []uuid.UUID{a, a, b, c, c}, nil)
	if want != got {
		t.Fatalf("not canonical:\n%+v\n%+v", want, got)
	}
	if strings.ContainsAny(got.Affected, " \n\t") || got.Affected != strings.ToLower(got.Affected) {
		t.Fatalf("not compact lowercase: %q", got.Affected)
	}
	var back []string
	if err := json.Unmarshal([]byte(got.Affected), &back); err != nil || len(back) != 3 {
		t.Fatalf("not a 3-element array: %q %v", got.Affected, err)
	}
	if split := NewEvidence(false, true, []uuid.UUID{a}, []uuid.UUID{a}, &b); split.Scheduler != b.String() {
		t.Fatalf("scheduler %q", split.Scheduler)
	}
}

func TestCoverageEnrollmentRejectsAnUnresolvedAliasBeforeAnyWrite(t *testing.T) {
	f := newFixture(t)
	resp, err := f.ctl.Enroll(context.Background(), shardsReq(uuid.NewString(), "shard-0", "no-such-shard"))
	if err != nil || resp.Status != StatusRejected || !strings.Contains(resp.Reason, "no-such-shard") {
		t.Fatalf("got %+v %v", resp, err)
	}
	if f.writer.count() != 0 || countEnrolled(t, f.dir) != 0 {
		t.Fatalf("a rejected enrollment wrote: marks=%d enrolled=%d", f.writer.count(), countEnrolled(t, f.dir))
	}
	// An unknown plugin alias is the same.
	req := EnrollRequest{EnrollmentID: uuid.NewString(), Kind: KindPlugin, EngineAliases: []string{"shard-0"}, PluginAlias: "nope", Sharded: true}
	if resp, _ := f.ctl.Enroll(context.Background(), req); resp.Status != StatusRejected || f.writer.count() != 0 {
		t.Fatalf("got %+v marks=%d", resp, f.writer.count())
	}
}

type failingLedger struct{ Ledger }

func (failingLedger) Append(Event) error { return context.DeadlineExceeded }

func TestALedgerFailureAttemptsNoMarksOnTheReferenceController(t *testing.T) {
	f := newFixture(t)
	c := NewController(f.reg, failingLedger{f.ledger}, map[uuid.UUID]MarkWriter{f.lineages[0]: f.writer, f.lineages[1]: f.writer})
	_, err := c.Enroll(context.Background(), shardsReq(uuid.NewString(), "shard-0", "shard-1"))
	var le *LedgerError
	if !asLedgerError(err, &le) {
		t.Fatalf("want a LedgerError, got %v", err)
	}
	if f.writer.count() != 0 {
		t.Fatalf("%d marks attempted after a ledger failure", f.writer.count())
	}
}

func asLedgerError(err error, target **LedgerError) bool {
	le, ok := err.(*LedgerError)
	*target = le
	return ok
}

func TestAnEnrollmentRetryReplaysItsRecordedEvidence(t *testing.T) {
	f := newFixture(t)
	f.writer.fail[f.lineages[1]] = true
	id := uuid.NewString()
	req := shardsReq(id, "shard-0", "shard-1")
	first, err := f.ctl.Enroll(context.Background(), req)
	if err != nil || first.Status != StatusIncomplete || !first.Marks[0].Committed || first.Marks[1].Committed {
		t.Fatalf("first attempt: %+v %v", first, err)
	}
	// The registry changes between attempts: shard-0's destination moves.
	f.reg.Engines[0].Destination = uuid.New()
	delete(f.writer.fail, f.lineages[1])
	second, err := f.ctl.Enroll(context.Background(), req)
	if err != nil || second.Status != StatusCommitted || second.EventID != first.EventID {
		t.Fatalf("second attempt: %+v %v", second, err)
	}
	byLineage := map[uuid.UUID][]stubCall{}
	for _, c := range f.writer.calls {
		byLineage[c.lineage] = append(byLineage[c.lineage], c)
	}
	for l, calls := range byLineage {
		for _, c := range calls[1:] {
			if c.ev != calls[0].ev || c.eventID != calls[0].eventID {
				t.Fatalf("lineage %s: retry changed its evidence or event id", l)
			}
		}
	}
	// A different request under the same identity is refused, not replayed.
	if resp, _ := f.ctl.Enroll(context.Background(), shardsReq(id, "shard-0")); resp.Status != StatusRejected {
		t.Fatalf("different request, same identity: %+v", resp)
	}
	// And it survives a controller restart.
	f.ledger.Close()
	f.open(t)
	again, err := f.ctl.Enroll(context.Background(), req)
	if err != nil || again.Status != StatusCommitted || again.EventID != first.EventID {
		t.Fatalf("after reopen: %+v %v", again, err)
	}
}

func TestAShardedAndSplitBootEnrollsTwiceUnderOneIdentity(t *testing.T) {
	f := newFixture(t)
	id := uuid.NewString()
	s, err := f.ctl.Enroll(context.Background(), shardsReq(id, "shard-0", "shard-1"))
	if err != nil || s.Status != StatusCommitted {
		t.Fatalf("shards: %+v %v", s, err)
	}
	p, err := f.ctl.Enroll(context.Background(), EnrollRequest{EnrollmentID: id, Kind: KindPlugin, WorkerID: "w", Hostname: "h",
		EngineAliases: []string{"shard-0", "shard-1"}, PluginAlias: "plug", Sharded: true})
	if err != nil || p.Status != StatusCommitted {
		t.Fatalf("plugin under the same enrollment id: %+v %v", p, err)
	}
	if s.EventID == p.EventID {
		t.Fatal("the two kinds must carry different event ids: their evidence differs")
	}
	// The plugin mark carries the split flag, the scheduler and the plugin destination.
	var sawSplit bool
	for _, c := range f.writer.calls {
		if c.ev.IsSplit {
			sawSplit = true
			if c.ev.Scheduler != f.sched.String() || !c.ev.IsSharded || !strings.Contains(c.ev.Destinations, f.plugin.String()) {
				t.Fatalf("plugin evidence: %+v", c.ev)
			}
		}
	}
	if !sawSplit {
		t.Fatal("no split mark was written")
	}
	// The ledger holds two enrolled events for one enrollment_id and reopens.
	f.ledger.Close()
	f.open(t)
	if n := countEnrolled(t, f.dir); n != 2 {
		t.Fatalf("want 2 enrolled events, got %d", n)
	}
	if _, ok := f.ledger.Lookup(shardsReq(id, "x").Key()); !ok {
		t.Fatal("shards event lost on reopen")
	}
}

func TestTwoAliasesForOneLineageAreMarkedOnce(t *testing.T) {
	f := newFixture(t)
	resp, err := f.ctl.Enroll(context.Background(), shardsReq(uuid.NewString(), "shard-1", "db-a"))
	if err != nil || resp.Status != StatusCommitted || len(resp.Marks) != 2 || f.writer.count() != 1 {
		t.Fatalf("%+v %v marks=%d", resp, err, f.writer.count())
	}
	if resp.Marks[0].LineageID != resp.Marks[1].LineageID {
		t.Fatalf("aliases resolved to different lineages: %+v", resp.Marks)
	}
}

func TestTheControllerRefusesABadTokenAndHasNoOtherRoute(t *testing.T) {
	f := newFixture(t)
	srv := httptest.NewServer(NewHandler(f.ctl, "tok"))
	defer srv.Close()
	do := func(method, path, auth, body string) int {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	body := `{"enrollment_id":"` + uuid.NewString() + `","kind":"shards","engine_aliases":["shard-0"],"sharded":true}`
	for _, auth := range []string{"", "Bearer wrong", "tok", "Bearer "} {
		if got := do("POST", EnrollPath, auth, body); got != http.StatusUnauthorized {
			t.Errorf("auth %q: %d", auth, got)
		}
	}
	if countEnrolled(t, f.dir) != 0 || f.writer.count() != 0 {
		t.Fatal("an unauthenticated request wrote")
	}
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{"GET", EnrollPath, 405}, {"DELETE", EnrollPath, 405}, {"PUT", EnrollPath, 405},
		{"DELETE", "/v1/marks", 404}, {"POST", "/v1/marks/clear", 404}, {"GET", "/", 404},
	} {
		if got := do(c.method, c.path, "Bearer tok", body); got != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, got, c.want)
		}
	}
	if got := do("POST", EnrollPath, "Bearer tok", body+" {}"); got != http.StatusBadRequest {
		t.Errorf("trailing data: %d", got)
	}
	if got := do("POST", EnrollPath, "Bearer tok", `{"enrollment_id":"x","bogus":1}`); got != http.StatusBadRequest {
		t.Errorf("unknown field: %d", got)
	}
	if got := do("POST", EnrollPath, "Bearer tok", body); got != http.StatusOK {
		t.Errorf("good request: %d", got)
	}
}

func TestTheEnrollmentClientKeepsItsToken(t *testing.T) {
	const secret = "s3cr3t-token-sentinel"
	for _, bad := range []string{"http://example.com:8480", "ftp://127.0.0.1", "http://user:pw@127.0.0.1:1", "://x", ""} {
		_, err := NewClient(bad, secret)
		if err == nil {
			t.Errorf("NewClient(%q) accepted", bad)
		} else if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "pw@") {
			t.Errorf("error leaks: %v", err)
		}
	}
	for _, ok := range []string{"http://127.0.0.1:1", "http://localhost:1", "http://[::1]:1", "https://example.com"} {
		if _, err := NewClient(ok, secret); err != nil {
			t.Errorf("NewClient(%q): %v", ok, err)
		}
	}
	if _, err := NewClient("http://127.0.0.1:1", ""); err == nil {
		t.Error("an empty token was accepted")
	}

	var hits atomic.Int32
	var status atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(int(status.Load()))
		_, _ = w.Write([]byte(`{"status":"rejected","reason":"nope"}`))
	}))
	defer srv.Close()
	c, err := NewClient(srv.URL, secret)
	if err != nil {
		t.Fatal(err)
	}
	c.initialBackoff, c.maxBackoff = time.Millisecond, 5*time.Millisecond
	req := shardsReq(uuid.NewString(), "shard-0")
	for _, code := range []int{401, 422, 400, 500, 404} {
		hits.Store(0)
		status.Store(int32(code))
		_, err := c.EnrollUntilCommitted(context.Background(), req, 2*time.Second, nil)
		var te *TerminalError
		if !asTerminal(err, &te) || te.Status != code || hits.Load() != 1 {
			t.Errorf("status %d: err=%v hits=%d", code, err, hits.Load())
		}
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("error leaks the token: %v", err)
		}
	}
	for _, code := range []int{503, 502, 504} {
		hits.Store(0)
		status.Store(int32(code))
		_, err := c.EnrollUntilCommitted(context.Background(), req, 150*time.Millisecond, nil)
		if _, ok := err.(*TimeoutError); !ok || hits.Load() < 2 {
			t.Errorf("status %d: err=%v hits=%d (want a timeout after retries)", code, err, hits.Load())
		}
	}
	srv.Close()
	_, err = c.EnrollUntilCommitted(context.Background(), req, 100*time.Millisecond, nil)
	if _, ok := err.(*TimeoutError); !ok || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("network error: %v", err)
	}
}

func asTerminal(err error, target **TerminalError) bool {
	te, ok := err.(*TerminalError)
	*target = te
	return ok
}

func TestTheClientRefusesA200ThatIsNotACompleteCommit(t *testing.T) {
	req := shardsReq(uuid.NewString(), "shard-0", "shard-1")
	respond := func(resp EnrollResponse) *Client {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(resp)
		}))
		t.Cleanup(srv.Close)
		c, _ := NewClient(srv.URL, "t")
		return c
	}
	partial := EnrollResponse{Status: StatusCommitted, EventID: uuid.NewString(),
		Marks: []MarkResult{{Alias: "shard-0", Committed: true}, {Alias: "shard-1", Committed: false}}}
	if _, err := respond(partial).EnrollUntilCommitted(context.Background(), req, time.Second, nil); err == nil {
		t.Fatal("a 200 with an uncommitted alias was accepted")
	}
	notCommitted := EnrollResponse{Status: StatusIncomplete, EventID: uuid.NewString()}
	if _, err := respond(notCommitted).EnrollUntilCommitted(context.Background(), req, time.Second, nil); err == nil {
		t.Fatal("a 200 that is not 'committed' was accepted")
	}
}

// The request budget grows with the number of targets. Marks are written one after
// another, so slow marks that all succeed must still fit one request: with a fixed
// budget the client cancels the request before the last mark, every attempt does the
// same, and enrollment never converges.
func TestTheRequestBudgetCoversEveryTargetsMark(t *testing.T) {
	f := newFixture(t)
	f.writer.delay = 700 * time.Millisecond // 2 lineages: 1.4 s of marks in one request
	var hits atomic.Int32
	inner := NewHandler(f.ctl, "tok")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		inner.ServeHTTP(w, r)
	}))
	defer srv.Close()
	c, err := NewClient(srv.URL, "tok")
	if err != nil {
		t.Fatal(err)
	}
	// The three-alias request has a base budget of 100 ms and one second per alias: 3.1 s
	// in all. The marks total 1.4 s, so a budget that added only one allowance (1.1 s), a
	// fixed budget (100 ms) or none (0) cancels the request before the last mark, while the
	// per-alias budget leaves 1.7 s for a loaded runner to stretch the marks.
	c.requestTimeout, c.perTarget = 100*time.Millisecond, time.Second
	resp, err := c.EnrollUntilCommitted(context.Background(), shardsReq(uuid.NewString(), "shard-0", "shard-1", "db-a"), 5*time.Second, nil)
	if err != nil || resp.Status != StatusCommitted {
		t.Fatalf("%+v %v", resp, err)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("the enrollment took %d requests, want 1: the budget did not cover the marks", n)
	}
}
