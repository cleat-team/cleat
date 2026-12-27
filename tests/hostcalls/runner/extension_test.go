//go:build cgo

package runner

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// The four runner extensions S3b's cases need. Each is a fake gap a named case exposes, and each test drives the gap through an input a case file
// could state, so the extension is measured from the same surface a case uses.

// --- 4a: a failing service caller ---

// TestTraceCodeIsAssertedWhenStated: the trace compare tolerates an ABI code only in one direction. An expected token that states no code accepts
// whatever the observed token carries, because the two ABIs do not agree on where a refusal is recorded (durable-call-retry/retry/max-attempts-refused:
// core `0 call_retry`, component `0 call_retry code=4`, both outcomes code 4). An expected token that states `code=N` requires it, so a case whose
// only code assertion is in the trace -- the three pre-existing files that carry `code=1`/`code=256`/`code=2` -- still asserts it, and a stated
// code that differs is reported. Every other field is compared whether or not the expected token states it.
func TestTraceCodeIsAssertedWhenStated(t *testing.T) {
	diff := firstTraceDifference
	if d := diff([]string{"0 poll_update code=256"}, []string{"0 poll_update code=1"}); d == "" {
		t.Error("a stated code that differs was not reported: the code assertion is inert")
	}
	if d := diff([]string{"0 side_effect_recorded code=2"}, []string{"0 side_effect_recorded code=2"}); d != "" {
		t.Errorf("a matching stated code was reported: %s", d)
	}
	if d := diff([]string{"0 call_retry"}, []string{"0 call_retry code=4"}); d != "" {
		t.Errorf("an unstated code was compared: %s", d)
	}
	if d := diff([]string{"0 send"}, []string{"0 send refused"}); d == "" {
		t.Error("a flag the expected token did not state was accepted")
	}
	if d := diff([]string{"0 send code=1"}, []string{"0 send"}); d == "" {
		t.Error("a stated code missing from the observation was accepted")
	}
}

// TestHostServiceAnswersDecodeBothForms: host.service is a json.RawMessage in the guard, so the two-stage decode is the runner's. A string is the
// response and {"error": "..."} is a failed call; anything else is refused by name rather than silently read as an empty response.
func TestHostServiceAnswersDecodeBothForms(t *testing.T) {
	block, err := parseHost(guard.Host{Service: json.RawMessage(`{"svc/ok":"{\"n\":1}","svc/bad":{"error":"boom"}}`)})
	if err != nil {
		t.Fatal(err)
	}
	if got := block.Service["svc/ok"].Response; got != `{"n":1}` {
		t.Errorf("svc/ok response = %q", got)
	}
	if got := block.Service["svc/bad"].Err; got == nil || got.Error() != "boom" {
		t.Errorf("svc/bad error = %v, want boom", got)
	}
	if _, err := parseHost(guard.Host{Service: json.RawMessage(`{"svc/x":42}`)}); err == nil {
		t.Error("a numeric service answer decoded instead of being refused")
	}
	if _, err := parseHost(guard.Host{Service: json.RawMessage(`{"svc/x":null}`)}); err == nil {
		t.Error("a null service answer decoded instead of being refused")
	}
}

// TestFailedServiceCallReachesTheGuestAsCode2 drives the failing caller through the Go script guest's `call` arm: a failed service call is a raised
// outcome carrying code 2, and the access it failed on is still recorded. This is the property `durable-call`'s F.code2 case earns.
func TestFailedServiceCallReachesTheGuestAsCode2(t *testing.T) {
	ctx := context.Background()
	wasm, err := BuildGoGuest(ctx)
	if err != nil {
		t.Fatalf("building the Go script guest: %v", err)
	}
	caller := &RecordingCaller{Fail: map[string]error{"svc/x": errors.New("boom")}}
	script := []guard.Step{{Op: "call", Args: map[string]json.RawMessage{
		"svc": json.RawMessage(`"svc"`), "operation": json.RawMessage(`"x"`), "request": json.RawMessage(`"{}"`),
	}}}
	obs, err := Run(ctx, wasm, Input{Nonce: "fail", Args: scriptInput("fail", false, script), Caller: caller})
	if err != nil {
		t.Fatal(err)
	}
	outcomes, err := ParseOutcomes(obs.Result)
	if err != nil {
		t.Fatal(err)
	}
	if len(outcomes) != 1 {
		t.Fatalf("%d outcomes, want 1: %s", len(outcomes), obs.Result)
	}
	if outcomes[0].Kind != guard.Raised || outcomes[0].Code == nil || *outcomes[0].Code != 2 {
		t.Fatalf("outcome %+v, want raised with code 2", outcomes[0])
	}
	if got := keysOf(obs.Accesses, "service"); !slices.Equal(got, []string{"svc/x"}) {
		t.Errorf("service accesses %v, want the failed call recorded", got)
	}
}

// --- 4b: no caller ---

// sendScript is one `send` step, the op whose service access otherwise lands on a goroutine that outlives the step.
func sendScript(op string) []guard.Step {
	return []guard.Step{{Op: op, Args: map[string]json.RawMessage{
		"svc": json.RawMessage(`"svc"`), "operation": json.RawMessage(`"x"`), "request": json.RawMessage(`"{}"`),
	}}}
}

// TestNoCallerRunsSendWithoutAGoroutine: with `no-caller` the engine has no caller, so a send records its event and starts no goroutine. Two runs
// of one script say the same thing, which a goroutine racing the access snapshot cannot.
func TestNoCallerRunsSendWithoutAGoroutine(t *testing.T) {
	ctx := context.Background()
	wasm, err := BuildGoGuest(ctx)
	if err != nil {
		t.Fatalf("building the Go script guest: %v", err)
	}
	in := Input{Nonce: "nocaller", Args: scriptInput("nocaller", false, sendScript("send")), NoCaller: true}
	first, err := Run(ctx, wasm, in)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Run(ctx, wasm, in)
	if err != nil {
		t.Fatal(err)
	}
	if first.Result != second.Result {
		t.Errorf("two runs of one script differ: %q and %q", first.Result, second.Result)
	}
	if got := keysOf(first.Accesses, "service"); len(got) != 0 {
		t.Errorf("service accesses %v, want none: no caller is configured", got)
	}
	found := false
	for _, rec := range first.History {
		if rec.EventType == engine.EventTypeDurableSend {
			found = true
		}
	}
	if !found {
		t.Errorf("no durable_send event in %v", first.History)
	}
}

// TestNoCallerIsSelectedByHostStores: the case-file route is `host.stores: ["no-caller"]`, and it reaches the fixture as a nil caller.
func TestNoCallerIsSelectedByHostStores(t *testing.T) {
	block, err := parseHost(guard.Host{Stores: []string{"no-caller"}})
	if err != nil {
		t.Fatal(err)
	}
	if !block.NoCaller {
		t.Fatal("host.stores: [no-caller] did not select the no-caller mode")
	}
	e := &Env{Tree: guard.Tree{Inventory: guard.Inventory{SDKs: map[string]guard.SDK{"go": {ABI: guard.Core}}}}, SDK: "go"}
	in, u, err := e.fixture(context.Background(), "no-caller", guard.Host{Stores: []string{"no-caller"}}, json.RawMessage(`{}`), "n", nil)
	if err != nil || u != nil {
		t.Fatalf("fixture: err=%v unmeasured=%v", err, u)
	}
	if in.Caller != nil || !in.NoCaller {
		t.Errorf("fixture caller = %v, NoCaller = %v; want nil and true", in.Caller, in.NoCaller)
	}
}

// TestNoCallerRefusesACallFamilyStep: no-caller removes the service caller, so a call-family step would reach `s.engine.caller.Call` as a nil
// interface and panic inside the host call. The fixture refuses it by name instead, and the check sees a nested step because the d0 scaffold puts
// its cleanup and after-steps around the case's own step.
func TestNoCallerRefusesACallFamilyStep(t *testing.T) {
	e := &Env{Tree: guard.Tree{Inventory: guard.Inventory{SDKs: map[string]guard.SDK{"go": {ABI: guard.Core}}}}, SDK: "go"}
	host := guard.Host{Stores: []string{"no-caller"}}
	script := func(steps []guard.Step) json.RawMessage { return scriptInput("n", false, steps) }
	if _, _, err := e.fixture(context.Background(), "no-caller", host, script(sendScript("call")), "n", nil); err == nil {
		t.Error("a call step under no-caller was accepted; it would panic at the nil service caller")
	}
	nested := []guard.Step{
		{Op: "defer", Body: []guard.Step{serviceStep("cleanup")}},
		sendScript("send")[0],
		serviceStep("after"),
	}
	if _, _, err := e.fixture(context.Background(), "no-caller", host, script(nested), "n", nil); err == nil {
		t.Error("a nested service step under no-caller was accepted; the d0 scaffold would panic at the nil service caller")
	}
	if _, _, err := e.fixture(context.Background(), "no-caller", host, script(sendScript("send")), "n", nil); err != nil {
		t.Errorf("a send step under no-caller was refused: %v", err)
	}
}

// --- 4c: the effects wildcard ---

// TestEffectsWildcardMeansExactlyOne: a single "*" stands for an access key the engine mints (a promise id), so it means ONE access, never "any
// number". A wildcard that matched any count would pass the two-access case and measure nothing.
func TestEffectsWildcardMeansExactlyOne(t *testing.T) {
	one := []Access{{"promise", "create", "11111111-2222-3333-4444-555555555555"}}
	two := append(slices.Clone(one), Access{"promise", "create", "66666666-7777-8888-9999-000000000000"})
	named := guard.Effects{"promise.create": {"*"}}
	if got := checkEffects(named, one); len(got) != 0 {
		t.Errorf("one access under the wildcard: %v, want no departure", got)
	}
	if got := checkEffects(named, two); len(got) == 0 {
		t.Error("two accesses under the wildcard passed; \"*\" means exactly one")
	}
	if got := checkEffects(named, nil); len(got) == 0 {
		t.Error("zero accesses under the wildcard passed; \"*\" means exactly one")
	}
	if got := checkEffects(guard.Effects{"promise.create": {"a", "b"}}, one); len(got) == 0 {
		t.Error("a literal two-element list passed with one access")
	}
}

// TestCheckEffectsUnordered (cleat#5187): a key named in effects_unordered compares as a MULTISET, and nothing else about the comparison relaxes.
// The rows are the ones a flaky concurrent read would produce, plus the two ways a too-loose comparison would hide a real departure.
func TestCheckEffectsUnordered(t *testing.T) {
	get := func(keys ...string) []Access {
		var out []Access
		for _, k := range keys {
			out = append(out, Access{"child", "get", k})
		}
		return out
	}
	want := guard.Effects{"child": {"get a", "get b"}}
	unordered := []string{"child"}
	departs := func(got []guard.Departure) bool { return len(got) != 0 }
	if departs(checkEffectsWith(want, unordered, get("a", "b"))) || departs(checkEffectsWith(want, unordered, get("b", "a"))) {
		t.Error("the same two reads in either order departed under effects_unordered")
	}
	if !departs(checkEffectsWith(want, nil, get("b", "a"))) || !departs(checkEffects(want, get("b", "a"))) {
		t.Error("[b,a] against [a,b] did not depart when ordered: the ordered comparison was weakened")
	}
	if !departs(checkEffectsWith(want, unordered, get("a", "a"))) {
		t.Error("[a,a] against [a,b] passed as unordered: duplicates must count, so this is a multiset and not a set")
	}
	// The row that separates a multiset from a SET: both sides collapse to {a,b}, so only a count-aware comparison sees the difference.
	if !departs(checkEffectsWith(guard.Effects{"child": {"get a", "get b", "get b"}}, unordered, get("a", "a", "b"))) {
		t.Error("[a,a,b] against [a,b,b] passed as unordered: the comparison deduplicates, so it is a set and not a multiset")
	}
	if !departs(checkEffectsWith(want, unordered, get("a"))) || !departs(checkEffectsWith(want, unordered, get("a", "b", "c"))) {
		t.Error("a missing or an extra read passed as unordered")
	}
	// Another key in the same block keeps its order, and a key not named keeps it even when a sibling is relaxed.
	mixed := guard.Effects{"child": {"get a", "get b"}, "service": {"svc/x", "svc/y"}}
	acc := append(get("b", "a"), Access{"service", "call", "svc/y"}, Access{"service", "call", "svc/x"})
	if got := checkEffectsWith(mixed, unordered, acc); len(got) != 1 || got[0].Assertion != "effects.service" {
		t.Errorf("a service list in the wrong order under an unordered child list: %v, want exactly one departure, on effects.service", got)
	}
}

// --- 4d: a signal-store failure mode ---

// TestSignalDeliveryFailureReachesTheGuestAsCode3: a delivery the store fails is reported to the guest (cleat#4102), and the failed delivery is
// still an access. The signal adapter reports the host's outcome as an error whose TEXT carries the code (`error 3` on Go, `code 3` on Python), not
// as a CallError, so the assertion is on the text rather than on a `code` field the SDK does not set here.
func TestSignalDeliveryFailureReachesTheGuestAsCode3(t *testing.T) {
	ctx := context.Background()
	wasm, err := BuildGoGuest(ctx)
	if err != nil {
		t.Fatalf("building the Go script guest: %v", err)
	}
	store := NewSignalStore()
	store.FailAll = true
	script := []guard.Step{{Op: "signal", Args: map[string]json.RawMessage{
		"target": json.RawMessage(`"target-run"`), "signal_name": json.RawMessage(`"go"`), "payload": json.RawMessage(`"{}"`),
	}}}
	obs, err := Run(ctx, wasm, Input{Nonce: "sigfail", Args: scriptInput("sigfail", false, script), Signals: store})
	if err != nil {
		t.Fatal(err)
	}
	outcomes, err := ParseOutcomes(obs.Result)
	if err != nil {
		t.Fatal(err)
	}
	if len(outcomes) != 1 || outcomes[0].Kind != guard.Raised || outcomes[0].Text == nil {
		t.Fatalf("outcomes %+v, want one raised with text", outcomes)
	}
	if got := keysOf(obs.Accesses, "signal_store"); !slices.Equal(got, []string{"go"}) {
		t.Errorf("signal_store accesses %v, want the failed delivery recorded", got)
	}
	if !strings.Contains(*outcomes[0].Text, "error 3") {
		t.Errorf("text %q, want the Go adapter's `error 3` rendering", *outcomes[0].Text)
	}
}
