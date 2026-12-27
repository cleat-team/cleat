package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// fakeWorker records every request and answers from a per-"METHOD path" table.
type fakeWorker struct {
	*httptest.Server
	mu     sync.Mutex
	Hits   []string // "METHOD escapedPath"
	Paths  []string // r.URL.Path (decoded)
	Auth   []string
	Bodies [][]byte
	Reply  map[string]fakeReply
}

type fakeReply struct {
	Status int
	Body   string
}

func newFakeWorker(t *testing.T, replies map[string]fakeReply) *fakeWorker {
	t.Helper()
	f := &fakeWorker{Reply: replies}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b bytes.Buffer
		b.ReadFrom(r.Body)
		f.mu.Lock()
		key := r.Method + " " + r.URL.EscapedPath()
		f.Hits = append(f.Hits, key)
		f.Paths = append(f.Paths, r.URL.Path)
		f.Auth = append(f.Auth, r.Header.Get("Authorization"))
		f.Bodies = append(f.Bodies, b.Bytes())
		rep, ok := f.Reply[key]
		f.mu.Unlock()
		if !ok {
			rep = fakeReply{404, `{"error":"no such route in the fake"}`}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rep.Status)
		w.Write([]byte(rep.Body))
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeWorker) hits() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.Hits) }

func testClient(t *testing.T, base string) *workerClient {
	t.Helper()
	c, err := newWorkerClient(base, env(map[string]string{"CLEAT_API_KEY": " k-1 "}), nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNewWorkerClientValidatesTheURLAndTheKey(t *testing.T) {
	ok := env(map[string]string{"CLEAT_API_KEY": "k"})
	for _, bad := range []string{"", "ftp://x", "http://", "http://u:pw-SECRET@h", "http://h/?a=b", "http://h/#f", "not a url \x7f"} {
		_, err := newWorkerClient(bad, ok, nil)
		if err == nil {
			t.Errorf("%q must be refused", bad)
		} else if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("the message echoes the userinfo: %v", err)
		}
	}
	if _, err := newWorkerClient("http://h", env(nil), nil); err == nil || !strings.Contains(err.Error(), "CLEAT_API_KEY_FILE or CLEAT_API_KEY") {
		t.Errorf("a missing key must be refused before any request: %v", err)
	}
	// The key file wins over the variable.
	c, err := newWorkerClient("http://h", env(map[string]string{"CLEAT_API_KEY_FILE": "/f", "CLEAT_API_KEY": "from-env"}),
		func(string) ([]byte, error) { return []byte("from-file\n"), nil })
	if err != nil || c.key != "from-file" {
		t.Errorf("key = %q, err %v", c.key, err)
	}
}

func TestTheWorkerClientEscapesEachNameOnceAndKeepsThePrefix(t *testing.T) {
	f := newFakeWorker(t, map[string]fakeReply{
		"GET /proxy/cleat/api/versions/by-name/50%25off":  {200, `[{"version":1}]`},
		"GET /proxy/cleat/api/versions/by-name/a%3Fb%23c": {200, `[]`},
		"DELETE /proxy/cleat/api/schedules/50%25off":      {200, `{"status":"deleted"}`},
	})
	c := testClient(t, f.URL+"/proxy/cleat/")
	var out bytes.Buffer
	ctx := context.Background()
	if err := versionsOverWorker(ctx, c, "50%off", &out); err != nil {
		t.Fatal(err)
	}
	if err := versionsOverWorker(ctx, c, "a?b#c", &out); err != nil {
		t.Fatal(err)
	}
	if err := (&workerScheduleBackend{c}).Delete(ctx, "50%off"); err != nil {
		t.Fatal(err)
	}
	if f.Paths[0] != "/proxy/cleat/api/versions/by-name/50%off" {
		t.Errorf("the worker decodes %q, want the name once-escaped on the wire", f.Paths[0])
	}
	for _, a := range f.Auth {
		if a != "Bearer k-1" {
			t.Errorf("Authorization = %q", a)
		}
	}
}

func TestAWorkerRedirectIsAnErrorNotFollowed(t *testing.T) {
	f := newFakeWorker(t, map[string]fakeReply{"GET /api/versions/by-name/w": {302, ``}})
	err := versionsOverWorker(context.Background(), testClient(t, f.URL), "w", &bytes.Buffer{})
	var he *workerHTTPError
	if err == nil || fmt.Sprint(err) == "" || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("got %v %v", err, he)
	}
	if f.hits() != 1 {
		t.Errorf("hits = %d", f.hits())
	}
}

func TestAWorkerReplyOverTheLimitIsAnErrorNotATruncatedParse(t *testing.T) {
	big := `["` + strings.Repeat("a", 9<<20) + `"]`
	f := newFakeWorker(t, map[string]fakeReply{"GET /api/versions/by-name/big": {200, big}})
	err := versionsOverWorker(context.Background(), testClient(t, f.URL), "big", &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "larger than 8 MiB") {
		t.Errorf("err = %v, want an explicit size refusal", err)
	}
}

func TestVersionsOverAWorkerPrintsDescendingAndNamesTheKeyOn401(t *testing.T) {
	f := newFakeWorker(t, map[string]fakeReply{
		"GET /api/versions/by-name/orders": {200, `[{"version":1},{"version":3,"disabled_at":"2026-01-01T00:00:00Z"},{"version":2}]`},
		"GET /api/versions/by-name/none":   {200, `[]`},
		"GET /api/versions/by-name/locked": {401, `{"error":"invalid or revoked API key"}`},
		"GET /api/versions/by-name/stale":  {200, `[{"version":9}]`},
		"GET /api/versions/by-name/a%2Fb":  {200, `[{"version":8}]`},
		"GET /api/versions/by-name/old":    {400, `{"error":"bad request"}`},
	})
	c := testClient(t, f.URL)
	var out bytes.Buffer
	if err := versionsOverWorker(context.Background(), c, "orders", &out); err != nil || out.String() != "3\n2\n1\n" {
		t.Fatalf("out %q err %v", out.String(), err)
	}
	out.Reset()
	if err := versionsOverWorker(context.Background(), c, "none", &out); err != nil || out.String() != "No versions found for workflow \"none\"\n" {
		t.Fatalf("out %q err %v", out.String(), err)
	}
	err := versionsOverWorker(context.Background(), c, "locked", &out)
	if err == nil || !strings.Contains(err.Error(), "CLEAT_API_KEY") || strings.Contains(err.Error(), "k-1") {
		t.Fatalf("401: %v", err)
	}
	// A workflow named stale and a name containing "/" are listed like any other
	// (cleat#5031, cleat#5032); they used to be refused before any request.
	for name, want := range map[string]string{"stale": "9\n", "a/b": "8\n"} {
		out.Reset()
		if err := versionsOverWorker(context.Background(), c, name, &out); err != nil || out.String() != want {
			t.Errorf("%q: out %q err %v, want %q", name, out.String(), err, want)
		}
	}
	// A worker that predates by-name answers 400; the hint says so.
	if err := versionsOverWorker(context.Background(), c, "old", &out); err == nil || !strings.Contains(err.Error(), "predate /api/versions/by-name") {
		t.Errorf("400 from by-name must carry the upgrade hint: %v", err)
	}
	before := f.hits()
	for _, n := range []string{".", "..", ""} {
		if err := versionsOverWorker(context.Background(), c, n, &out); err == nil || !strings.Contains(err.Error(), "use --db") {
			t.Errorf("%q must be refused: %v", n, err)
		}
	}
	if f.hits() != before {
		t.Errorf("a refused name sent %d request(s)", f.hits()-before)
	}
}

// defsStub is the real /api/versions handler's store: it records the names it is asked for.
type defsStub struct {
	engine.WorkflowStore
	asked []string
	defs  map[string][]engine.WorkflowDef
}

func (s *defsStub) ListWorkflowDefs(_ context.Context, name string) ([]engine.WorkflowDef, error) {
	s.asked = append(s.asked, name)
	return s.defs[name], nil
}

func (s *defsStub) GetActiveInstanceCountsByVersion(context.Context) (map[string]int, error) {
	return map[string]int{}, nil
}

func TestVersionsAgainstTheWorkersRealHandler(t *testing.T) {
	now := time.Now()
	stub := &defsStub{defs: map[string][]engine.WorkflowDef{
		"orders": {{Name: "orders", Version: 3, DisabledAt: &now}, {Name: "orders", Version: 2}, {Name: "orders", Version: 1}},
		"50%off": {{Name: "50%off", Version: 4}},
		"stale":  {{Name: "stale", Version: 6}, {Name: "stale", Version: 5}},
		"team/x": {{Name: "team/x", Version: 2}},
	}}
	mux := http.NewServeMux()
	engine.RegisterVersionHandler(mux, engine.StaticVersionStore(stub))
	srv := httptest.NewServer(http.StripPrefix("/proxy", mux))
	defer srv.Close()
	c := testClient(t, srv.URL+"/proxy")

	var out bytes.Buffer
	if err := versionsOverWorker(context.Background(), c, "orders", &out); err != nil || out.String() != "3\n2\n1\n" {
		t.Fatalf("a deprecated version is listed, as on the database path: %q %v", out.String(), err)
	}
	out.Reset()
	if err := versionsOverWorker(context.Background(), c, "50%off", &out); err != nil || out.String() != "4\n" {
		t.Fatalf("%q %v", out.String(), err)
	}
	if got := stub.asked[len(stub.asked)-1]; got != "50%off" {
		t.Errorf("the handler saw %q: the name was escaped zero or two times", got)
	}
	// C1 (cleat#5031, cleat#5032): a workflow named stale and a name containing
	// "/" are listed through the real handler, which saw each name whole. On
	// develop the first printed the stale report's JSON as versions, or was refused.
	for name, want := range map[string]string{"stale": "6\n5\n", "team/x": "2\n"} {
		out.Reset()
		if err := versionsOverWorker(context.Background(), c, name, &out); err != nil || out.String() != want {
			t.Errorf("%q: out %q err %v, want %q", name, out.String(), err, want)
		}
		if got := stub.asked[len(stub.asked)-1]; got != name {
			t.Errorf("the handler was asked for %q, want %q", got, name)
		}
	}
	// The alert report keeps its path and never lists a workflow named stale.
	asked := len(stub.asked)
	resp, err := http.Get(srv.URL + "/proxy/api/versions/stale")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /api/versions/stale answered %d, want the stale report's 200", resp.StatusCode)
	}
	for _, n := range stub.asked[asked:] {
		if n == "stale" {
			t.Fatal("GET /api/versions/stale listed the workflow named stale: it is the alert report")
		}
	}
}

func TestScheduleOverAWorker(t *testing.T) {
	f := newFakeWorker(t, map[string]fakeReply{
		"POST /api/schedules":                  {201, `{"status":"created"}`},
		"GET /api/schedules":                   {200, `[{"name":"nightly","def_name":"w","cron_expression":"0 2 * * *","timezone":"UTC","next_run_at":"2026-12-15T02:00:00Z"},{"name":"team/old","def_name":"w","cron_expression":"* * * * *","timezone":"UTC","disabled_at":"2026-01-01T00:00:00Z","next_run_at":"2026-12-15T02:00:00Z"}]`},
		"DELETE /api/schedules/nightly":        {200, `{"status":"deleted"}`},
		"POST /api/schedules/nightly/enable":   {200, `{}`},
		"POST /api/schedules/nightly/disable":  {200, `{}`},
		"DELETE /api/schedules/missing":        {404, `{"error":"schedule not found"}`},
		"DELETE /api/schedules/team%2Fx":       {200, `{"status":"deleted"}`},
		"POST /api/schedules/team%2Fx/enable":  {200, `{}`},
		"POST /api/schedules/team%2Fx/disable": {200, `{}`},
	})
	b := &workerScheduleBackend{testClient(t, f.URL)}
	ctx := context.Background()
	err := b.Create(ctx, engine.Schedule{Name: "nightly", DefName: "w", CronExpression: "0 2 * * *", Input: json.RawMessage(`{"a":1}`),
		Timezone: "UTC", MisfirePolicy: "catch_up", CatchUpLimit: 5, OverlapPolicy: "allow"})
	if err != nil {
		t.Fatal(err)
	}
	var sent map[string]any
	json.Unmarshal(f.Bodies[0], &sent)
	for k, want := range map[string]any{"name": "nightly", "cron": "0 2 * * *", "def_name": "w", "timezone": "UTC", "misfire_policy": "catch_up", "overlap_policy": "allow", "catch_up_limit": float64(5)} {
		if sent[k] != want {
			t.Errorf("body[%s] = %v, want %v", k, sent[k], want)
		}
	}
	list, err := b.List(ctx)
	if err != nil || len(list) != 2 || list[1].Disabled() == false || list[0].Disabled() {
		t.Fatalf("list %+v err %v", list, err)
	}
	if err := b.SetEnabled(ctx, "nightly", true); err != nil {
		t.Fatal(err)
	}
	if err := b.SetEnabled(ctx, "nightly", false); err != nil {
		t.Fatal(err)
	}
	if err := b.Delete(ctx, "nightly"); err != nil {
		t.Fatal(err)
	}
	want := []string{"POST /api/schedules", "GET /api/schedules", "POST /api/schedules/nightly/enable", "POST /api/schedules/nightly/disable", "DELETE /api/schedules/nightly"}
	if strings.Join(f.Hits, "|") != strings.Join(want, "|") {
		t.Errorf("requests %v, want %v", f.Hits, want)
	}
	if err := b.Delete(ctx, "missing"); err == nil || !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "schedule not found") {
		t.Errorf("404: %v", err)
	}
	// C2 (cleat#5032): a name containing "/" is sent as one escaped segment. Create
	// carries the name in the body and is no longer refused.
	f.Hits = nil
	for _, err := range []error{b.Create(ctx, engine.Schedule{Name: "team/x", DefName: "w", CronExpression: "* * * * *"}), b.Delete(ctx, "team/x"), b.SetEnabled(ctx, "team/x", true), b.SetEnabled(ctx, "team/x", false)} {
		if err != nil {
			t.Errorf("a slash name must be addressable: %v", err)
		}
	}
	slash := []string{"POST /api/schedules", "DELETE /api/schedules/team%2Fx", "POST /api/schedules/team%2Fx/enable", "POST /api/schedules/team%2Fx/disable"}
	if strings.Join(f.Hits, "|") != strings.Join(slash, "|") {
		t.Errorf("requests %v, want %v", f.Hits, slash)
	}
	// "." and ".." stay refused, with no request.
	before := f.hits()
	for _, n := range []string{".", ".."} {
		for _, err := range []error{b.Create(ctx, engine.Schedule{Name: n}), b.Delete(ctx, n), b.SetEnabled(ctx, n, true), b.SetEnabled(ctx, n, false)} {
			if err == nil || !strings.Contains(err.Error(), "use --db") {
				t.Errorf("%q must be refused: %v", n, err)
			}
		}
	}
	if f.hits() != before {
		t.Errorf("a refused name sent a request")
	}
}

// C8: the list note names a schedule the worker's routes cannot address, with the
// reason workerAddressable gives, and none for a name containing "/" or "stale".
func TestScheduleWorkerNotesNameOnlyWhatTheWorkerCannotAddress(t *testing.T) {
	var out bytes.Buffer
	scheduleWorkerNotes(&out, []string{"nightly", "team/x", "stale", "."})
	got := out.String()
	if !strings.Contains(got, `schedule "." cannot be enabled`) || !strings.Contains(got, "'.' or '..'") {
		t.Errorf("no note for the dot name: %q", got)
	}
	for _, name := range []string{"nightly", "team/x", "stale"} {
		if strings.Contains(got, fmt.Sprintf("schedule %q", name)) {
			t.Errorf("a note for %q, which the worker can address: %q", name, got)
		}
	}
	if strings.Contains(got, "'/'") || strings.Contains(got, "#50") {
		t.Errorf("the note still carries the slash text or an issue citation: %q", got)
	}
}

func TestScheduleTableIsTheDatabasePathsFormat(t *testing.T) {
	var out bytes.Buffer
	next := time.Date(2026, 12, 15, 2, 0, 0, 0, time.UTC)
	off := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	printScheduleTable(&out, []engine.Schedule{
		{Name: "nightly", DefName: "w", CronExpression: "0 2 * * *", Timezone: "UTC", NextRunAt: next},
		{Name: "old", DefName: "w", CronExpression: "* * * * *", Timezone: "UTC", NextRunAt: next, DisabledAt: &off},
	})
	want := fmt.Sprintf("%-20s %-20s %-20s %-7s %-20s %s\n", "NAME", "DEFINITION", "CRON", "ENABLED", "TIMEZONE", "NEXT RUN") +
		fmt.Sprintf("%-20s %-20s %-20s %-7s %-20s %s\n", "nightly", "w", "0 2 * * *", "yes", "UTC", "2026-12-15T02:00:00Z") +
		fmt.Sprintf("%-20s %-20s %-20s %-7s %-20s %s\n", "old", "w", "* * * * *", "no", "UTC", "2026-12-15T02:00:00Z")
	if out.String() != want {
		t.Errorf("got\n%s\nwant\n%s", out.String(), want)
	}
}
