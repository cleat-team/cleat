package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"testing"
	"time"
)

// javaBuildRetryWindow bounds how long ONE test process keeps retrying a
// gradle build that a dependency host is refusing. Run 46734929222 (cleat#4699)
// measured 429s from Maven Central from 20:21:30Z to at least 20:29:00Z, so 7.5
// minutes is a lower bound. 12 minutes covers that shape with margin. The
// slowest green engine -race package measured took 1341s against its 45m
// timeout (run 47722024352), so a full window still leaves about 10 minutes of
// headroom there, less the run time of the gradle attempts themselves, which
// fall outside the window's sleeps (up to about ten, and the last may start at
// the window's edge). The window is also clipped to half the time left before the
// test binary's deadline, so a shorter -timeout (e2e-cross-language.yml uses
// 15m) shrinks it rather than turning an outage into a "test timed out" panic
// that loses every other result.
const javaBuildRetryWindow = 12 * time.Minute

// javaBuildBackoff is the wait before each retry. The last entry repeats until
// the window closes, and every wait is clipped to the window's end.
var javaBuildBackoff = []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute}

// transientGradleFailure matches only the failures that a retry can change: the
// runner's IP being throttled or a gateway erroring. Two lines that DO appear on
// a throttled request are deliberately absent, because a permanent failure
// prints them too: "Could not resolve" (a typo or a missing artifact) and
// "Could not GET '<url>'" (a 403 or a 404 as well as the 429). Retrying those
// makes a real failure slower and changes nothing else.
var transientGradleFailure = regexp.MustCompile(
	`(?i)status code (429|502|503|504)\b|Too Many Requests|Read timed out|Connect timed out|Connection reset`)

// javaWasmBuilder runs the Java gradle build for a test process. It caches a
// SUCCESS only. A failure is never cached, so every later caller tries again, as
// each test did before cleat#4699. The retry window is process-wide: the first
// transient failure opens it, and it is never reopened, so a persistent outage
// costs one window and not one per test. Once it has closed, a caller makes one
// attempt and does not wait.
type javaWasmBuilder struct {
	mu        sync.Mutex
	built     bool
	windowEnd time.Time // zero until the first transient failure in this process

	now   func() time.Time // seams, so the tests can use a fake clock
	sleep func(time.Duration)
}

// javaWasm's success cache is keyed on nothing but the process. That is sound
// because there is exactly one Java build target (examples/saga-java-port),
// reached by one buildJavaWasm. A second target needs a key, or it would be
// served the first target's module.
var javaWasm = &javaWasmBuilder{now: time.Now, sleep: time.Sleep}

// ensureBuilt returns cached=true without calling run when an earlier call in
// this process succeeded. deadline/hasDeadline come from t.Deadline().
func (b *javaWasmBuilder) ensureBuilt(run func() ([]byte, error), deadline time.Time, hasDeadline bool,
	logf func(string, ...any)) (out []byte, cached bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.built {
		return nil, true, nil
	}
	for attempt := 1; ; attempt++ {
		out, err = run()
		if err == nil {
			b.built = true
			return out, false, nil
		}
		m := transientGradleFailure.Find(out) // judged on EVERY attempt's own output
		if m == nil {
			return out, false, err
		}
		now := b.now()
		if b.windowEnd.IsZero() {
			w := javaBuildRetryWindow
			if hasDeadline {
				if half := deadline.Sub(now) / 2; half < w {
					w = half
				}
			}
			b.windowEnd = now.Add(w)
		}
		if !now.Before(b.windowEnd) {
			logf("gradle generateWasm attempt %d: %q, and the retry window closed at %s; not waiting",
				attempt, m, b.windowEnd.UTC().Format(time.RFC3339))
			return out, false, err
		}
		d := javaBuildBackoff[min(attempt-1, len(javaBuildBackoff)-1)]
		if rem := b.windowEnd.Sub(now); d > rem {
			d = rem
		}
		logf("gradle generateWasm attempt %d hit a transient dependency-host failure (%q); waiting %s, retry window closes %s",
			attempt, m, d, b.windowEnd.UTC().Format(time.RFC3339))
		b.sleep(d)
	}
}

// buildJavaWasm compiles the Java saga workflow to WASM via TeaVM/Gradle and
// returns the path to the compiled module.
//
// A missing toolchain skips (or fails, under CLEAT_REQUIRE_TOOLCHAINS), and a
// compilation failure fails the test. The build runs at most once successfully
// per process, and is retried only on a transient dependency-host failure,
// inside a process-wide window (added after Maven Central throttled a runner,
// cleat#4699). The WASM output from saga-java-port is at:
//
//	build/wasm/wasm/workflow.wasm
func buildJavaWasm(t *testing.T) string {
	t.Helper()

	repoRoot := findRepoRoot(t)
	javaDir := filepath.Join(repoRoot, "examples", "saga-java-port")
	wasmPath := filepath.Join(javaDir, "build", "wasm", "wasm", "workflow.wasm")

	// Try to build with Gradle. We need either "gradle" on PATH or a
	// "gradlew" wrapper in the project directory.
	hasGradle := false
	if _, err := exec.LookPath("gradle"); err == nil {
		hasGradle = true
	}
	if _, err := os.Stat(filepath.Join(javaDir, "gradlew")); err == nil {
		hasGradle = true
	}
	// Same policy as buildRustWasm: a job that declares it provides the
	// toolchain must fail when the toolchain is missing, because that means its
	// own setup step failed silently. e2e-cross-language.yml runs
	// -run "...|TestJava" with Java 17 and Gradle installed, so for that job the
	// absence of either is a broken runner, not an absent prerequisite.
	if !hasGradle {
		if toolchainRequired("java") {
			t.Fatalf("gradle/gradlew not found, but %s declares java, so this job installs Java + Gradle -- its setup step must have failed silently", requireToolchainEnv)
		}
		t.Skip("gradle/gradlew not found -- skipping Java WASM integration test (only e2e-cross-language.yml provisions Java for this test)")
	}
	if _, err := exec.LookPath("java"); err != nil {
		if toolchainRequired("java") {
			t.Fatalf("java not installed, but %s declares java, so this job installs it -- its setup step must have failed silently: %v", requireToolchainEnv, err)
		}
		t.Skip("java not installed -- skipping Java WASM integration test (only e2e-cross-language.yml provisions Java for this test)")
	}

	// Use the Gradle wrapper if the project provides one.
	gradleBin := "gradle"
	if _, err := os.Stat(filepath.Join(javaDir, "gradlew")); err == nil {
		gradleBin = filepath.Join(javaDir, "gradlew")
	}

	// generateWasm, not wasm. The TeaVM Gradle plugin has never registered a
	// task called `wasm` -- `gradle tasks --all` lists generateWasm under "TeaVM
	// tasks" -- so this invocation failed with "Task 'wasm' not found" on every
	// machine that had the toolchain installed. Because the failure was then
	// degraded to a skip, the test reported the same thing whether Java worked
	// or not, and the SDK was assessed as unverified on that evidence.
	deadline, hasDeadline := t.Deadline()
	out, cached, err := javaWasm.ensureBuilt(func() ([]byte, error) {
		cmd := exec.Command(gradleBin, "generateWasm", "--no-daemon")
		cmd.Dir = javaDir
		return cmd.CombinedOutput()
	}, deadline, hasDeadline, func(format string, args ...any) {
		t.Logf(format, args...)
		fmt.Fprintf(os.Stderr, "%s: "+format+"\n", append([]any{t.Name()}, args...)...)
	})
	if err != nil {
		t.Fatalf("gradle generateWasm failed:\n%s\n%v", string(out), err)
	}

	if _, err := os.Stat(wasmPath); os.IsNotExist(err) {
		t.Fatalf("gradle generateWasm completed but WASM not found at %s", wasmPath)
	}

	if cached {
		t.Logf("Java WASM: using the module this process already built: %s", wasmPath)
	} else {
		t.Logf("Java WASM built: %s", wasmPath)
	}
	return wasmPath
}

// TestJavaWorkflowExecute compiles the Java MoneyTransfer saga workflow to
// WASM, loads it into the Go host runtime, executes the transfer_money entry
// point, and verifies that the event history contains the expected saga steps
// (accounts.Withdraw -> accounts.Deposit).
func TestJavaWorkflowExecute(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Java WASM integration test in short mode")
	}

	wasmPath := buildJavaWasm(t)
	wasmBytes, err := os.ReadFile(wasmPath)
	if err != nil {
		t.Fatalf("read Java WASM: %v", err)
	}

	ctx := context.Background()
	rt, err := NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	defer rt.Close(ctx)

	caller := &mockCaller{}
	engine := NewEngine(rt, caller)

	// The MoneyTransfer.transferMoney entry point expects JSON with
	// source/destination accounts and an amount.
	input := []byte(`{"from":"accountA","to":"accountB","amount":100,"currency":"USD"}`)
	result, history, suspended, deferrals, queryState, err := engine.Execute(ctx, wasmBytes, "transfer_money", input)
	if err != nil {
		t.Fatalf("Execute Java workflow: %v", err)
	}
	if suspended != nil {
		t.Errorf("unexpected workflow suspension: %v", suspended.Reason)
	}
	if result == "" {
		t.Error("expected non-empty result from Java workflow")
	}
	if len(history) == 0 {
		t.Error("expected non-empty history from Java workflow")
	}

	// The saga should have made two external calls:
	//  accounts.Withdraw -> accounts.Deposit
	// Select the calls, rather than deselecting durable_log. The saga registers
	// a compensation before it withdraws, so history[0] is a `defer` with no
	// Service or Op -- under an exclusion filter it landed in callHistory and
	// shifted every index by one, which read as "step 0: expected
	// accounts.Withdraw, got .". Naming the event type this test is about means
	// a new event kind cannot silently rejoin the list.
	var callHistory []EventRecord
	for _, rec := range history {
		if rec.EventType == EventTypeCall {
			callHistory = append(callHistory, rec)
		}
	}

	if len(callHistory) < 2 {
		t.Errorf("expected at least 2 external calls, got %d", len(callHistory))
	} else {
		if callHistory[0].Service != "accounts" || callHistory[0].Op != "Withdraw" {
			t.Errorf("step 0: expected accounts.Withdraw, got %s.%s",
				callHistory[0].Service, callHistory[0].Op)
		}
		if callHistory[1].Service != "accounts" || callHistory[1].Op != "Deposit" {
			t.Errorf("step 1: expected accounts.Deposit, got %s.%s",
				callHistory[1].Service, callHistory[1].Op)
		}
	}

	// The result assertion. This was a t.Logf("Warning: ...") guarded by a
	// substring check, which is to say the only test executing a Java workflow
	// through the engine asserted NOTHING about its result: it printed a
	// warning and passed.
	assertJavaResultShape(t, result)

	t.Logf("Java workflow result: %s", result)
	t.Logf("History: %d events, deferrals: %v, queryState: %v",
		len(history), deferrals, queryState)
	for i, rec := range history {
		t.Logf("  step %d: %s.%s => %s (err=%s)", i, rec.Service, rec.Op, rec.Response, rec.Err)
	}
}

// assertJavaResultShape checks what a Java workflow's result actually is.
//
// Measured 2026-08-09: the result used to come back double-encoded TWICE --
// the whole result was a JSON string containing JSON, and withdraw_ref /
// deposit_ref were themselves JSON strings containing JSON, because the
// workflow embedded a host call's already-JSON response into a string field.
// A consumer needed three Unmarshals to read withdraw_ref.ref, and the engine
// could not detect any of it: coerceResultJSON only calls json.Valid, and a
// JSON string literal is valid JSON.
//
// Fixed on the Java side: MoneyTransfer.transferMoney now returns
// Map<String, Object> instead of a pre-stringified String (JsonHelper.stringify
// already serializes a Map correctly, once), and withdraw_ref/deposit_ref are
// parsed into Maps via JsonHelper.parseObject before nesting, instead of being
// embedded as escaped text. This function now asserts the fixed, direct-object
// shape, so a regression back to double-encoding fails this test instead of
// being logged as a warning.
func assertJavaResultShape(t *testing.T, result string) {
	t.Helper()

	var fields map[string]any
	if err := json.Unmarshal([]byte(result), &fields); err != nil {
		t.Fatalf("result is not a JSON object: %v\nresult: %s", err, result)
	}
	if got := fields["status"]; got != "completed" {
		t.Errorf("status = %v, want \"completed\" -- the saga did not report success", got)
	}
	// amount must survive as a NUMBER. Asserting only that the field exists is
	// what let a regression through while this change was being written:
	// converting the result to a Map put the raw extracted text in, so 100
	// serialised as "100" -- a JSON string where the input had a number, and a
	// silent type change for every consumer. json.Unmarshal into any gives
	// float64 for a JSON number and string for a JSON string, so this
	// distinguishes them.
	switch got := fields["amount"].(type) {
	case float64:
		if got != 100 {
			t.Errorf("amount = %v, want 100", got)
		}
	default:
		t.Errorf("amount is %T (%v), want a JSON number -- the input carried 100 unquoted, "+
			"so a string here means the value was re-encoded on the way out", got, got)
	}

	for _, k := range []string{"from_account", "to_account", "amount", "withdraw_ref", "deposit_ref"} {
		if _, ok := fields[k]; !ok {
			t.Errorf("result is missing %q; fields present: %v", k, sortedFieldNames(fields))
		}
	}

	// withdraw_ref/deposit_ref must be nested objects, not JSON-in-a-string.
	if ref, ok := fields["withdraw_ref"].(map[string]any); ok {
		if ref["ref"] == nil {
			t.Errorf("withdraw_ref is an object but has no ref field: %v", ref)
		}
	} else {
		t.Errorf("withdraw_ref is %T, not an object: %v", fields["withdraw_ref"], fields["withdraw_ref"])
	}
	if ref, ok := fields["deposit_ref"].(map[string]any); ok {
		if ref["ref"] == nil {
			t.Errorf("deposit_ref is an object but has no ref field: %v", ref)
		}
	} else {
		t.Errorf("deposit_ref is %T, not an object: %v", fields["deposit_ref"], fields["deposit_ref"])
	}
}

func sortedFieldNames(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
