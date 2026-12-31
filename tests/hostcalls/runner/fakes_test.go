//go:build cgo

package runner

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

func TestKeyedPromiseFake(t *testing.T) {
	ctx := context.Background()
	s := NewPromiseStore("w")
	s.Put("w", "p1", "pending", "", "")
	s.Put("w", "p2", "pending", "", "")
	if err := s.ResolvePromise(ctx, "p1", "1"); err != nil {
		t.Fatal(err)
	}
	read := func(workflow, id string) string {
		status, result, _, err := s.GetPromise(ctx, workflow, id)
		if err != nil {
			t.Fatal(err)
		}
		return status + ":" + result
	}
	for _, tc := range []struct{ workflow, id, want string }{
		{"w", "p1", "resolved:1"},
		// A fake with one status for every id would resolve all of these: p2 is the id that names it.
		{"w", "p2", "pending:"},
		{"w", "unseeded", "pending:"},
		{"other", "p1", "pending:"},
	} {
		if got := read(tc.workflow, tc.id); got != tc.want {
			t.Errorf("GetPromise(%s, %s) = %s, want %s", tc.workflow, tc.id, got, tc.want)
		}
	}
	if err := s.ResolvePromise(ctx, "unseeded", "x"); !errors.Is(err, engine.ErrPromiseNotFound) {
		t.Errorf("resolving an unseeded promise: %v, want ErrPromiseNotFound", err)
	}
	if err := s.ResolvePromise(ctx, "p1", "2"); !errors.Is(err, engine.ErrPromiseAlreadySettled) {
		t.Errorf("resolving twice: %v, want ErrPromiseAlreadySettled", err)
	}
	if want := []string{"resolve p1", "resolve unseeded", "resolve p1"}; !slices.Equal(s.Writes, want) {
		t.Errorf("write log %v, want %v", s.Writes, want)
	}
}

func TestKeyedChildFake(t *testing.T) {
	ctx := context.Background()
	s := NewChildStore()
	s.SeedRunning("c1")
	s.Complete("c2", false, "r", "", S0-1000)
	out, err := s.GetChildResult(ctx, "c2")
	if err != nil || !out.Completed || out.Failed || out.Result != "r" {
		t.Errorf("c2 = %+v, %v", out, err)
	}
	if at, ok, _ := s.GetChildCompletedAtMs(ctx, "c2"); !ok || at != S0-1000 {
		t.Errorf("GetChildCompletedAtMs(c2) = %d, %t, want S0-1000, true", at, ok)
	}
	// An unseeded id is answered as Postgres answers a missing row: an empty outcome and no error, not "not found".
	for _, id := range []string{"c1", "unseeded"} {
		out, err := s.GetChildResult(ctx, id)
		if err != nil || out.Completed || out.Failed {
			t.Errorf("GetChildResult(%s) = %+v, %v, want an empty outcome with no error", id, out, err)
		}
		if _, ok, err := s.GetChildCompletedAtMs(ctx, id); ok || err != nil {
			t.Errorf("GetChildCompletedAtMs(%s) ok=%t err=%v, want ok=false", id, ok, err)
		}
	}
}

func TestBoundaryAccessLog(t *testing.T) {
	log := &AccessLog{}
	caller := &RecordingCaller{Log: log}
	if _, err := caller.Call(context.Background(), "svc", "after", "{}"); err != nil {
		t.Fatal(err)
	}
	children := NewChildStore()
	children.Log = log
	children.GetChildResult(context.Background(), "c1")
	if got := log.Entries("service"); !slices.Equal(got, []Access{{"service", "call", "svc/after"}}) {
		t.Errorf("service entries %v", got)
	}
	if got := log.Entries("child"); len(got) != 1 || got[0].Op != "get" {
		t.Errorf("child entries %v", got)
	}
	if len(log.Entries("promise")) != 0 {
		t.Error("a boundary nobody touched has accesses")
	}
}

// TestFetcherDefaultAnswerIsTheWorkersDocument (cleat#5240, #5223, #5233): an unknown request is answered with FetchAnswer, and FetchAnswer has the
// members the worker's Fetcher emits and the typed decoders read: a whole-number `status`, a non-empty object of string `headers`, a non-empty
// string `body`, and nothing else. The fake answered "{}" before, which Rust, Java, C# and TypeScript could not decode.
func TestFetcherDefaultAnswerIsTheWorkersDocument(t *testing.T) {
	got, err := NewFetcher().Fetch(context.Background(), "GET", "http://fetch.example/x", "{}", "")
	if err != nil {
		t.Fatal(err)
	}
	if got != FetchAnswer {
		t.Errorf("an unknown request was answered %q, want FetchAnswer %q", got, FetchAnswer)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(FetchAnswer), &doc); err != nil {
		t.Fatalf("FetchAnswer is not a JSON object: %v", err)
	}
	if len(doc) != 3 {
		t.Errorf("FetchAnswer has %d members, want exactly status, headers and body: %s", len(doc), FetchAnswer)
	}
	var status int
	if err := json.Unmarshal(doc["status"], &status); err != nil || status < 100 {
		t.Errorf("status %s is not a whole HTTP status: %v", doc["status"], err)
	}
	var headers map[string]string
	if err := json.Unmarshal(doc["headers"], &headers); err != nil || len(headers) == 0 {
		t.Errorf("headers %s is not a non-empty object of strings: %v", doc["headers"], err)
	}
	var body string
	if err := json.Unmarshal(doc["body"], &body); err != nil || body == "" {
		t.Errorf("body %s is not a non-empty string: %v", doc["body"], err)
	}
}

// TestFetchCaseValueIsTheFakesAnswer pins cases/fetch.json to FetchAnswer: every `fetch` case that wants an `ok` outcome with a value wants the
// document the fake answers, so the case file and the fake cannot drift apart. At least two such cases must exist (fetch/success and
// fetch/payload-at), so a read that finds none cannot pass.
func TestFetchCaseValueIsTheFakesAnswer(t *testing.T) {
	file, ok := loadTree(t).Cases["tests/hostcalls/cases/fetch.json"]
	if !ok {
		t.Fatal("cases/fetch.json is not in the tree")
	}
	checked := 0
	for _, c := range file.Cases {
		for _, o := range c.Want.Outcomes {
			if o.Kind != "ok" || o.Value == nil {
				continue
			}
			checked++
			if !jsonEqual(string(o.Value), FetchAnswer) {
				t.Errorf("%s wants the outcome value %s, not the fake's answer %s", c.ID, o.Value, FetchAnswer)
			}
		}
	}
	if checked < 2 {
		t.Errorf("only %d fetch cases state an ok value, want at least 2 (fetch/success, fetch/payload-at)", checked)
	}
}

// TestPluginsAnswerSizesBothRegistries: a host.plugin function is registered in BOTH registries. The unary one answers the string whole, the streaming
// one sends it as one finished chunk, the error form fails both, and each records the access under its own op (`call`, `stream`). The canned
// conformance/echo stays untouched beside it, so a case that does not name host.plugin measures what it did before.
func TestPluginsAnswerSizesBothRegistries(t *testing.T) {
	ctx := context.Background()
	p := NewPlugins()
	p.Log = &AccessLog{}
	p.answer("sized", serviceAnswer{Response: "twelve bytes"})
	p.answer("broken", serviceAnswer{Err: errors.New("sized plugin fails")})

	fn, _, _, ok := p.Registry.Lookup(PluginName, "sized")
	if !ok {
		t.Fatal("conformance/sized is not in the unary registry")
	}
	if got, err := fn(ctx, "{}"); err != nil || got != "twelve bytes" {
		t.Errorf("unary answer = %q, %v", got, err)
	}
	stream, _, ok := p.Streams.Lookup(PluginName, "sized")
	if !ok {
		t.Fatal("conformance/sized is not in the streaming registry")
	}
	ch, err := stream(ctx, "{}")
	if err != nil {
		t.Fatal(err)
	}
	var events []string
	finished := 0
	for ev := range ch {
		events = append(events, ev.Content)
		if ev.Finish {
			finished++
		}
	}
	if !slices.Equal(events, []string{"twelve bytes"}) || finished != 1 {
		t.Errorf("stream chunks = %q, %d finished; want one finished chunk carrying the answer", events, finished)
	}
	bad, _, _, _ := p.Registry.Lookup(PluginName, "broken")
	if _, err := bad(ctx, "{}"); err == nil || err.Error() != "sized plugin fails" {
		t.Errorf("unary error form = %v", err)
	}
	badStream, _, _ := p.Streams.Lookup(PluginName, "broken")
	if _, err := badStream(ctx, "{}"); err == nil || err.Error() != "sized plugin fails" {
		t.Errorf("stream error form = %v", err)
	}
	want := []Access{{"plugin", "call", "conformance/sized"}, {"plugin", "stream", "conformance/sized"}, {"plugin", "call", "conformance/broken"}, {"plugin", "stream", "conformance/broken"}}
	if got := p.Log.Entries("plugin"); !slices.Equal(got, want) {
		t.Errorf("accesses = %v, want %v", got, want)
	}
	if echo, _, _, ok := p.Registry.Lookup(PluginName, PluginEcho); !ok {
		t.Error("answer displaced the canned conformance/echo")
	} else if got, _ := echo(ctx, "{}"); got != PluginEchoOutput {
		t.Errorf("conformance/echo answers %q after answer()", got)
	}
}

// TestFetcherAnswerFromTheCase: a host.fetch document is what Fetch answers for its key and no other (an unlisted request still gets FetchAnswer), and
// the error form reaches Fail. It goes through parseHost and newStores, the path a case takes, so a store that dropped the answers would answer
// FetchAnswer here and fail this test.
func TestFetcherAnswerFromTheCase(t *testing.T) {
	ctx := context.Background()
	block, err := parseHost(guard.Host{Fetch: json.RawMessage(`{
		"GET http://fetch.example/sized": {"status": 201, "headers": {"X-A": "b"}, "body": "sized"},
		"GET http://fetch.example/down": {"error": "fetcher is down"}}`)})
	if err != nil {
		t.Fatal(err)
	}
	st := (&Env{}).newStores(block, nil)
	if st.Fetcher == nil {
		t.Fatal("host.fetch did not select the fetcher store")
	}
	got, err := st.Fetcher.Fetch(ctx, "GET", "http://fetch.example/sized", "{}", "")
	if err != nil || !jsonEqual(got, `{"status":201,"headers":{"X-A":"b"},"body":"sized"}`) {
		t.Errorf("sized request answered %s, %v", got, err)
	}
	if _, err := st.Fetcher.Fetch(ctx, "GET", "http://fetch.example/down", "{}", ""); err == nil || err.Error() != "fetcher is down" {
		t.Errorf("error form answered %v", err)
	}
	if got, err := st.Fetcher.Fetch(ctx, "GET", "http://fetch.example/other", "{}", ""); err != nil || got != FetchAnswer {
		t.Errorf("an unlisted request answered %s, %v; want FetchAnswer", got, err)
	}
}
