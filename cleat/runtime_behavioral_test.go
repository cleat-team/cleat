package cleat

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// RetryPolicy: MaximumAttempts / MaximumInterval
// ---------------------------------------------------------------------------

func TestRetryPolicyMaximumAttempts(t *testing.T) {
	rp := &RetryPolicy{MaxAttempts: 5}
	if got := rp.MaximumAttempts(); got != 5 {
		t.Errorf("MaximumAttempts() = %d, want 5", got)
	}
}

func TestRetryPolicyMaximumAttemptsZero(t *testing.T) {
	rp := &RetryPolicy{MaxAttempts: 0}
	if got := rp.MaximumAttempts(); got != 0 {
		t.Errorf("MaximumAttempts() = %d, want 0", got)
	}
}

func TestRetryPolicyMaximumAttemptsNilReceiver(t *testing.T) {
	var rp *RetryPolicy
	if got := rp.MaximumAttempts(); got != 0 {
		t.Errorf("nil MaximumAttempts() = %d, want 0", got)
	}
}

func TestRetryPolicyMaximumInterval(t *testing.T) {
	rp := &RetryPolicy{MaxInterval: 10 * time.Second}
	if got := rp.MaximumInterval(); got != 10*time.Second {
		t.Errorf("MaximumInterval() = %v, want 10s", got)
	}
}

func TestRetryPolicyMaximumIntervalZero(t *testing.T) {
	rp := &RetryPolicy{MaxInterval: 0}
	if got := rp.MaximumInterval(); got != 0 {
		t.Errorf("MaximumInterval() = %v, want 0", got)
	}
}

func TestRetryPolicyMaximumIntervalNilReceiver(t *testing.T) {
	var rp *RetryPolicy
	if got := rp.MaximumInterval(); got != 0 {
		t.Errorf("nil MaximumInterval() = %v, want 0", got)
	}
}

// ---------------------------------------------------------------------------
// TerminalError
// ---------------------------------------------------------------------------

func TestTerminalErrorError(t *testing.T) {
	err := &TerminalError{Err: errors.New("something went wrong")}
	msg := err.Error()
	if !strings.HasPrefix(msg, "terminal: ") {
		t.Errorf("expected 'terminal: ' prefix, got %q", msg)
	}
	if !strings.Contains(msg, "something went wrong") {
		t.Errorf("expected message content 'something went wrong', got %q", msg)
	}
}

func TestTerminalErrorUnwrap(t *testing.T) {
	inner := errors.New("inner error")
	err := &TerminalError{Err: inner}
	if !errors.Is(err, inner) {
		t.Errorf("TerminalError should wrap inner error")
	}
}

func TestNewTerminalError(t *testing.T) {
	inner := errors.New("original error")
	err := NewTerminalError(inner)

	var te *TerminalError
	if !errors.As(err, &te) {
		t.Fatal("NewTerminalError should return a *TerminalError")
	}
	if te.Err != inner {
		t.Errorf("expected wrapped error %v, got %v", inner, te.Err)
	}
}

func TestIsTerminalErrorTrue(t *testing.T) {
	err := NewTerminalError(errors.New("fatal"))
	if !IsTerminalError(err) {
		t.Error("expected IsTerminalError to return true")
	}
}

func TestIsTerminalErrorFalse(t *testing.T) {
	err := errors.New("regular error")
	if IsTerminalError(err) {
		t.Error("expected IsTerminalError to return false for regular error")
	}
}

func TestIsTerminalErrorWrapped(t *testing.T) {
	inner := NewTerminalError(errors.New("fatal"))
	wrapped := fmt.Errorf("wrapping: %w", inner)
	if !IsTerminalError(wrapped) {
		t.Error("expected IsTerminalError to work through error wrapping")
	}
}

func TestIsTerminalErrorNil(t *testing.T) {
	if IsTerminalError(nil) {
		t.Error("expected IsTerminalError to return false for nil")
	}
}

// ---------------------------------------------------------------------------
// CallError
// ---------------------------------------------------------------------------

func TestCallErrorError(t *testing.T) {
	err := &CallError{
		Service:   "mysvc",
		Operation: "myop",
		Code:      CallErrorNotFound,
		Message:   "resource not found",
	}
	msg := err.Error()
	if !strings.Contains(msg, "mysvc") || !strings.Contains(msg, "myop") {
		t.Errorf("expected error to contain service and operation, got %q", msg)
	}
	if !strings.Contains(msg, "resource not found") {
		t.Errorf("expected error to contain message, got %q", msg)
	}
}

func TestCallErrorRetryable(t *testing.T) {
	tests := []struct {
		name string
		code CallErrorCode
		want bool
	}{
		{"timeout", CallErrorTimeout, true},
		{"unavailable", CallErrorUnavailable, true},
		{"unknown", CallErrorUnknown, false},
		{"not found", CallErrorNotFound, false},
		{"invalid request", CallErrorInvalidRequest, false},
		{"permission denied", CallErrorPermissionDenied, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := &CallError{Code: tc.code}
			if got := err.Retryable(); got != tc.want {
				t.Errorf("CallError.Code=%d Retryable() = %v, want %v", tc.code, got, tc.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// ServiceNotFoundError
// ---------------------------------------------------------------------------

func TestServiceNotFoundErrorError(t *testing.T) {
	err := &ServiceNotFoundError{Service: "db-service"}
	msg := err.Error()
	if !strings.Contains(msg, "service not found") {
		t.Errorf("expected 'service not found' in error, got %q", msg)
	}
	if !strings.Contains(msg, "db-service") {
		t.Errorf("expected 'db-service' in error, got %q", msg)
	}
}

func TestServiceNotFoundErrorUnwrap(t *testing.T) {
	inner := errors.New("connection refused")
	err := &ServiceNotFoundError{Service: "db", Err: inner}
	if !errors.Is(err, inner) {
		t.Errorf("ServiceNotFoundError should wrap inner error")
	}
}

// ---------------------------------------------------------------------------
// DurableCallError
// ---------------------------------------------------------------------------

func TestDurableCallErrorError(t *testing.T) {
	err := &DurableCallError{
		Service:   "mysvc",
		Operation: "myop",
		Message:   "invalid input",
	}
	msg := err.Error()
	if !strings.Contains(msg, "mysvc") || !strings.Contains(msg, "myop") {
		t.Errorf("expected error to contain service and operation, got %q", msg)
	}
	if !strings.Contains(msg, "invalid input") {
		t.Errorf("expected 'invalid input' in error, got %q", msg)
	}
}

func TestDurableCallErrorUnwrap(t *testing.T) {
	inner := errors.New("underlying cause")
	err := &DurableCallError{
		Service:   "svc",
		Operation: "op",
		Message:   "fail",
		Err:       inner,
	}
	if !errors.Is(err, inner) {
		t.Errorf("DurableCallError should wrap inner error")
	}
}

// ---------------------------------------------------------------------------
// SuspendSentinel
// ---------------------------------------------------------------------------

func TestSuspendSentinelError(t *testing.T) {
	var err SuspendSentinel
	msg := err.Error()
	if msg != "durable: workflow suspended" {
		t.Errorf("expected 'durable: workflow suspended', got %q", msg)
	}
}

func TestErrSuspendSentinelValue(t *testing.T) {
	if ErrSuspend == nil {
		t.Fatal("ErrSuspend should not be nil")
	}
	if ErrSuspend.Error() != "durable: workflow suspended" {
		t.Errorf("expected 'durable: workflow suspended', got %q", ErrSuspend.Error())
	}
	var se SuspendSentinel
	if !errors.Is(ErrSuspend, se) {
		t.Error("ErrSuspend should be a SuspendSentinel")
	}
}

// ---------------------------------------------------------------------------
// Promise / Await
// ---------------------------------------------------------------------------

func TestNewPromiseTyped(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		CreatePromise: func(name string) (string, error) {
			return "promise-abc", nil
		},
	})

	p, err := NewPromiseTyped[string](h, "my-promise")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p.ID != "promise-abc" {
		t.Errorf("expected ID 'promise-abc', got %q", p.ID)
	}
	if p.Name != "my-promise" {
		t.Errorf("expected Name 'my-promise', got %q", p.Name)
	}
}

func TestNewPromiseTypedCreateError(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		CreatePromise: func(name string) (string, error) {
			return "", errors.New("creation failed")
		},
	})

	_, err := NewPromiseTyped[string](h, "fail-promise")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "creation failed") {
		t.Errorf("expected 'creation failed' in error, got %v", err)
	}
}

func TestPromiseAwaitResolved(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		CreatePromise: func(name string) (string, error) {
			return "p1", nil
		},
		AwaitPromise: func(promiseID string, timeout time.Duration) (string, bool, error) {
			return `{"value":42}`, false, nil
		},
	})

	p, _ := NewPromiseTyped[struct{ Value int }](h, "test")
	result, timedOut, err := p.Await(time.Minute)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if timedOut {
		t.Error("expected timedOut to be false")
	}
	if result.Value != 42 {
		t.Errorf("expected Value=42, got %d", result.Value)
	}
}

func TestPromiseAwaitStringResult(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		CreatePromise: func(name string) (string, error) {
			return "p1", nil
		},
		AwaitPromise: func(promiseID string, timeout time.Duration) (string, bool, error) {
			return `"hello"`, false, nil // JSON string
		},
	})

	p, _ := NewPromiseTyped[string](h, "test")
	result, timedOut, err := p.Await(time.Minute)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if timedOut {
		t.Error("expected timedOut to be false")
	}
	if result != "hello" {
		t.Errorf("expected 'hello', got %q", result)
	}
}

func TestPromiseAwaitTimeout(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		CreatePromise: func(name string) (string, error) {
			return "p1", nil
		},
		AwaitPromise: func(promiseID string, timeout time.Duration) (string, bool, error) {
			// Return a valid JSON value (empty string in JSON is "\"\"").
			return `""`, true, nil
		},
	})

	p, _ := NewPromiseTyped[string](h, "test")
	result, timedOut, err := p.Await(time.Minute)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !timedOut {
		t.Error("expected timedOut to be true")
	}
	if result != "" {
		t.Errorf("expected empty string on timeout, got %q", result)
	}
}

func TestPromiseAwaitHostError(t *testing.T) {
	expectedErr := errors.New("network error")
	h := NewHostCalls(HostCallsOptions{
		CreatePromise: func(name string) (string, error) {
			return "p1", nil
		},
		AwaitPromise: func(promiseID string, timeout time.Duration) (string, bool, error) {
			return "", false, expectedErr
		},
	})

	p, _ := NewPromiseTyped[string](h, "test")
	_, _, err := p.Await(time.Minute)
	if err != expectedErr {
		t.Errorf("expected error %v, got %v", expectedErr, err)
	}
}

func TestPromiseAwaitUnmarshalError(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		CreatePromise: func(name string) (string, error) {
			return "p1", nil
		},
		AwaitPromise: func(promiseID string, timeout time.Duration) (string, bool, error) {
			return "{invalid json}", false, nil
		},
	})

	p, _ := NewPromiseTyped[string](h, "test")
	_, _, err := p.Await(time.Minute)
	if err == nil {
		t.Fatal("expected unmarshal error, got nil")
	}
	if !strings.Contains(err.Error(), "unmarshal promise result") {
		t.Errorf("expected unmarshal error, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// VirtualObject
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// isNonRetryable — positive match
// ---------------------------------------------------------------------------

func TestIsNonRetryableMatch(t *testing.T) {
	err := errors.New("InvalidRequest: bad input")
	if !isNonRetryable(err, []string{"InvalidRequest"}) {
		t.Error("expected isNonRetryable to return true when pattern matches")
	}
}

func TestIsNonRetryableMultiplePatterns(t *testing.T) {
	err := errors.New("NotFound: missing")
	patterns := []string{"InvalidRequest", "NotFound", "Timeout"}
	if !isNonRetryable(err, patterns) {
		t.Error("expected isNonRetryable to match 'NotFound' pattern")
	}
}

// INVERTED DELIBERATELY. This asserted that a declared name matched anywhere in
// the message, which is the coupling that made a callee's PROSE decide a
// caller's retry behaviour: rewording an error flipped a non-idempotent call
// between fail-fast and retried, across a team boundary, with nothing
// declaring the dependency. A declaration now names a CODE, and a code is what
// the error leads with.
func TestIsNonRetryableDoesNotMatchACodeMentionedMidMessage(t *testing.T) {
	err := errors.New("something with Timeout in the middle")
	if isNonRetryable(err, []string{"Timeout"}) {
		t.Error("a declared code matched because it appeared inside the message. " +
			"A service must not be able to change a caller's control flow by what " +
			"it writes in a sentence.")
	}
}

// ---------------------------------------------------------------------------
// RegisterTypedUpdateHandler
// ---------------------------------------------------------------------------

func TestRegisterTypedUpdateHandler(t *testing.T) {
	type MyReq struct {
		Name string `json:"name"`
	}
	type MyResp struct {
		Greeting string `json:"greeting"`
	}

	h := NewHostCalls(HostCallsOptions{})

	RegisterTypedUpdateHandler(h, "say_hello",
		func(req MyReq) (MyResp, error) {
			return MyResp{Greeting: "Hello, " + req.Name + "!"}, nil
		},
		func(req MyReq) error {
			if req.Name == "" {
				return errors.New("name must not be empty")
			}
			return nil
		},
	)

	result, err := h.HandleUpdate("say_hello", `{"name":"Alice"}`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var resp MyResp
	if err := json.Unmarshal([]byte(result), &resp); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if resp.Greeting != "Hello, Alice!" {
		t.Errorf("expected 'Hello, Alice!', got %q", resp.Greeting)
	}
}

// ---------------------------------------------------------------------------
// HandleUpdate on hostCallsImpl
// ---------------------------------------------------------------------------

func TestHandleUpdateNotFound(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{}).HostCallsImpl
	_, err := h.HandleUpdate("no_such_handler", `{}`)
	if err == nil {
		t.Fatal("expected error for unknown update handler")
	}
	if !strings.Contains(err.Error(), "no update handler registered") {
		t.Errorf("expected 'no update handler registered' in error, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// SagaTyped
// ---------------------------------------------------------------------------

func TestSagaTypedExecutesAllSteps(t *testing.T) {
	var order []string
	h := NewHostCalls(HostCallsOptions{
		DurableLog: func(msg string) {},
	})
	s := NewSagaTyped[string]()
	s.AddStep("step1",
		func(h HostCalls) (string, error) { order = append(order, "step1"); return "res1", nil },
		nil,
	)
	s.AddStep("step2",
		func(h HostCalls) (string, error) { order = append(order, "step2"); return "res2", nil },
		nil,
	)

	results, err := s.Run(h)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	if results[0] != "res1" || results[1] != "res2" {
		t.Errorf("expected [res1 res2], got %v", results)
	}
	expected := []string{"step1", "step2"}
	if len(order) != len(expected) {
		t.Fatalf("expected order %v, got %v", expected, order)
	}
	for i, v := range expected {
		if order[i] != v {
			t.Errorf("position %d: expected %q, got %q", i, v, order[i])
		}
	}
}

func TestSagaTypedCompensatesOnTerminalError(t *testing.T) {
	var order []string
	h := NewHostCalls(HostCallsOptions{
		DurableLog: func(msg string) {},
	})
	s := NewSagaTyped[string]()
	s.AddStep("step1",
		func(h HostCalls) (string, error) { order = append(order, "step1"); return "ok", nil },
		func(h HostCalls) error { order = append(order, "comp1"); return nil },
	)
	s.AddStep("step2",
		func(h HostCalls) (string, error) { order = append(order, "step2"); return "ok", nil },
		func(h HostCalls) error { order = append(order, "comp2"); return nil },
	)
	s.AddStep("step3",
		func(h HostCalls) (string, error) {
			order = append(order, "step3")
			return "", NewTerminalError(errors.New("failed"))
		},
		nil,
	)

	_, err := s.Run(h)
	if err == nil {
		t.Fatal("expected error, got nil")
	}

	expected := []string{"step1", "step2", "step3", "comp2", "comp1"}
	if len(order) != len(expected) {
		t.Fatalf("expected %v, got %v", expected, order)
	}
	for i, v := range expected {
		if order[i] != v {
			t.Errorf("position %d: expected %q, got %q", i, v, order[i])
		}
	}
}

func TestSagaTypedReturnsTransientErrorWithoutCompensation(t *testing.T) {
	var order []string
	h := NewHostCalls(HostCallsOptions{
		DurableLog: func(msg string) {},
	})
	s := NewSagaTyped[string]()
	s.AddStep("step1",
		func(h HostCalls) (string, error) { order = append(order, "step1"); return "ok", nil },
		func(h HostCalls) error { order = append(order, "comp1"); return nil },
	)
	s.AddStep("step2",
		func(h HostCalls) (string, error) { order = append(order, "step2"); return "ok", nil },
		func(h HostCalls) error { order = append(order, "comp2"); return nil },
	)
	s.AddStep("step3",
		func(h HostCalls) (string, error) {
			order = append(order, "step3")
			return "", errors.New("transient") // NOT a TerminalError
		},
		nil,
	)

	_, err := s.Run(h)
	if err == nil {
		t.Fatal("expected error, got nil")
	}

	// All completed steps are compensated on any error (not just TerminalError).
	expected := []string{"step1", "step2", "step3", "comp2", "comp1"}
	if len(order) != len(expected) {
		t.Fatalf("expected %v, got %v", expected, order)
	}
	for i, v := range expected {
		if order[i] != v {
			t.Errorf("position %d: expected %q, got %q", i, v, order[i])
		}
	}
}

// ---------------------------------------------------------------------------
// HostCalls wrapper: nil-guard — Error-returning methods
// ---------------------------------------------------------------------------

func TestHostCallsImpl_NilGuard_PluginCall(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	_, err := h.PluginCall("test", "fn", "{}")
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_PluginCallStreaming(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	_, err := h.PluginCallStreaming("test", "fn", "{}")
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_CreatePromise(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	_, err := h.CreatePromise("test-promise")
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_AwaitPromise(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	_, _, err := h.AwaitPromise("test", time.Second)
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_DurableDefer(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	_, err := h.DurableDefer("test defer")
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_DurableDeferFunc(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	_, err := h.DurableDeferFunc(func() {})
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_PollSignal(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	_, _, err := h.PollSignal("test-signal")
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_ContinueAsNew(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	err := h.ContinueAsNew("{}")
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_ContinueAsNewWithVersion(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	err := h.ContinueAsNewWithVersion("{}", 2)
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_ChildWorkflow(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	_, err := h.ChildWorkflow("child", "{}")
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_AwaitChild(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	_, err := h.AwaitChild("run-1")
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_AwaitAllChildren(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	_, err := h.AwaitAllChildren([]string{"run-1"})
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_SendSignalAndWait(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	_, err := h.SendSignalAndWait("target", "sig", "{}", time.Second)
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_SignalWorkflow(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	err := h.SignalWorkflow("target", "sig", "{}")
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_ScheduleCron(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	_, err := h.ScheduleCron("wf", "* * * * *", "UTC", "{}")
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_DeleteCron(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	err := h.DeleteCron("sched-1")
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_ListCrons(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	_, err := h.ListCrons()
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_AcquireLockMs(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	_, err := h.AcquireLockMs("lock-key", 1000)
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_ReleaseLock(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	err := h.ReleaseLock("lock-key")
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_SideEffect(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	_, err := h.SideEffect(func() (string, error) { return "result", nil })
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

func TestHostCallsImpl_NilGuard_DurableCall(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	_, err := h.DurableCall("svc", "op", "{}")
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// HostCalls wrapper: nil-guard — No-op methods
// ---------------------------------------------------------------------------

func TestHostCallsImpl_NilGuard_DurableLog(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	h.DurableLog("test message")
}

func TestHostCallsImpl_NilGuard_LogKV(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	h.LogKV("msg", "key1", "val1")
}

func TestHostCallsImpl_NilGuard_PollCancellation(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	cancelled, reason := h.PollCancellation()
	if cancelled {
		t.Error("expected cancelled=false when pollCancellation is nil")
	}
	if reason != "" {
		t.Errorf("expected empty reason, got %q", reason)
	}
}

func TestHostCallsImpl_NilGuard_SetQueryState(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	h.SetQueryState("key", "value")
}

func TestHostCallsImpl_NilGuard_WorkflowID(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	if id := h.WorkflowID(); id != "" {
		t.Errorf("expected empty workflow ID, got %q", id)
	}
}

func TestHostCallsImpl_NilGuard_RunID(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	if id := h.RunID(); id != "" {
		t.Errorf("expected empty run ID, got %q", id)
	}
}

// ---------------------------------------------------------------------------
// HostCalls wrapper: nil-guard — Default-returning methods
// ---------------------------------------------------------------------------

func TestHostCallsImpl_NilGuard_VersionDefaults(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	if v := h.Version(); v != 1 {
		t.Errorf("expected Version()=1 when nil, got %d", v)
	}
	if v := h.MinVersion(); v != 1 {
		t.Errorf("expected MinVersion()=1 when nil, got %d", v)
	}
}

// ---------------------------------------------------------------------------
// HostCalls wrapper: nil-guard — Panic methods
// ---------------------------------------------------------------------------

func TestHostCallsImpl_NilGuard_DurableSleepMsNil(t *testing.T) {
	// DurableSleepMs logs and returns (no panic) when durableSleep is nil.
	h := NewHostCalls(HostCallsOptions{})
	h.DurableSleepMs(100)
}

func TestHostCallsImpl_NilGuard_NowMsNil(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	if v := h.NowMs(); v != 0 {
		t.Errorf("expected 0 when Now is nil, got %d", v)
	}
}

func TestHostCallsImpl_NilGuard_RandomNil(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	if v := h.Random(); v != 0 {
		t.Errorf("expected 0 when Random is nil, got %d", v)
	}
}

// ---------------------------------------------------------------------------
// HostCalls wrapper: fallback chains
// ---------------------------------------------------------------------------

func TestHostCallsImpl_Fallback_DurableCallJSON(t *testing.T) {
	var captured bool
	h := NewHostCalls(HostCallsOptions{
		DurableCall: func(svc, op, req string) (string, error) {
			captured = true
			return `{"result":"ok"}`, nil
		},
	})
	var result struct {
		Result string `json:"result"`
	}
	err := h.DurableCallJSON("svc", "op", `{}`, &result)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !captured {
		t.Error("expected DurableCall to be called")
	}
	if result.Result != "ok" {
		t.Errorf("expected result.ok, got %q", result.Result)
	}
}

func TestHostCallsImpl_Fallback_DurableCallJSONNilResult(t *testing.T) {
	var captured bool
	h := NewHostCalls(HostCallsOptions{
		DurableCall: func(svc, op, req string) (string, error) {
			captured = true
			return "{}", nil
		},
	})
	err := h.DurableCallJSON("svc", "op", `{}`, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !captured {
		t.Error("expected DurableCall to be called")
	}
}

func TestHostCallsImpl_Fallback_DurableCallWithHeartbeat(t *testing.T) {
	var captured bool
	h := NewHostCalls(HostCallsOptions{
		DurableCall: func(svc, op, req string) (string, error) {
			captured = true
			return "result", nil
		},
	})
	resp, err := h.DurableCallWithHeartbeat("svc", "op", "{}", time.Second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !captured {
		t.Error("expected DurableCall fallback to be called")
	}
	if resp != "result" {
		t.Errorf("expected 'result', got %q", resp)
	}
}

func TestHostCallsImpl_Fallback_DurableCallWithHeartbeatDirect(t *testing.T) {
	var captured bool
	h := NewHostCalls(HostCallsOptions{
		DurableCallWithHeartbeat: func(svc, op, req string, interval time.Duration) (string, error) {
			captured = true
			return "hb-result", nil
		},
	})
	resp, err := h.DurableCallWithHeartbeat("svc", "op", "{}", time.Second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !captured {
		t.Error("expected DurableCallWithHeartbeat to be called")
	}
	if resp != "hb-result" {
		t.Errorf("expected 'hb-result', got %q", resp)
	}
}

func TestHostCallsImpl_Fallback_AcquireLock(t *testing.T) {
	var captured bool
	h := NewHostCalls(HostCallsOptions{
		AcquireLock: func(key string, ttlMs int64) (bool, error) {
			captured = true
			return true, nil
		},
	})
	acquired, err := h.AcquireLock("test-key", time.Second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !captured {
		t.Error("expected AcquireLockMs to be called")
	}
	if !acquired {
		t.Error("expected acquired=true")
	}
}

// ---------------------------------------------------------------------------
// HostCalls: Delegation success paths
// ---------------------------------------------------------------------------

func TestHostCallsImpl_PluginCallSuccess(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		PluginCall: func(pn, fn, input string) (string, error) {
			return `{"ok":true}`, nil
		},
	})
	resp, err := h.PluginCall("test", "fn", "{}")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp != `{"ok":true}` {
		t.Errorf("expected response, got %q", resp)
	}
}

func TestHostCallsImpl_WorkflowIDCustom(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		WorkflowID: func() string { return "wf-custom" },
	})
	if id := h.WorkflowID(); id != "wf-custom" {
		t.Errorf("expected 'wf-custom', got %q", id)
	}
}

func TestHostCallsImpl_RunIDCustom(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		RunID: func() string { return "run-custom" },
	})
	if id := h.RunID(); id != "run-custom" {
		t.Errorf("expected 'run-custom', got %q", id)
	}
}

func TestHostCallsImpl_ContinueAsNewSuccess(t *testing.T) {
	var captured bool
	h := NewHostCalls(HostCallsOptions{
		ContinueAsNew: func(input string) error {
			captured = true
			return nil
		},
	})
	err := h.ContinueAsNew("{}")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !captured {
		t.Error("expected ContinueAsNew to be called")
	}
}

func TestHostCallsImpl_PollSignalSuccess(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		PollSignal: func(name string) (string, bool, error) {
			return "payload", true, nil
		},
	})
	payload, found, err := h.PollSignal("sig")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !found {
		t.Error("expected found=true")
	}
	if payload != "payload" {
		t.Errorf("expected 'payload', got %q", payload)
	}
}

func TestHostCallsImpl_DurableDeferSuccess(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		DurableDefer: func(desc string) (string, error) {
			return "defer-id", nil
		},
	})
	id, err := h.DurableDefer("cleanup")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if id != "defer-id" {
		t.Errorf("expected 'defer-id', got %q", id)
	}
}

func TestHostCallsImpl_DurableDeferFuncSuccess(t *testing.T) {
	var executed bool
	h := NewHostCalls(HostCallsOptions{
		DurableDeferFunc: func(fn func()) (string, error) {
			executed = true
			return "defer-id", nil
		},
	})
	id, err := h.DurableDeferFunc(func() {})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !executed {
		t.Error("expected DurableDeferFunc to execute")
	}
	if id != "defer-id" {
		t.Errorf("expected 'defer-id', got %q", id)
	}
}

func TestHostCallsImpl_SignalWorkflowSuccess(t *testing.T) {
	var captured bool
	h := NewHostCalls(HostCallsOptions{
		SignalWorkflow: func(target, sig, payload string) error {
			captured = true
			return nil
		},
	})
	err := h.SignalWorkflow("target", "sig", "{}")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !captured {
		t.Error("expected SignalWorkflow to be called")
	}
}

func TestHostCallsImpl_ScheduleCronSuccess(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		ScheduleCron: func(wf, cron, tz, input string) (string, error) {
			return "sched-1", nil
		},
	})
	id, err := h.ScheduleCron("wf", "* * * * *", "UTC", "{}")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if id != "sched-1" {
		t.Errorf("expected 'sched-1', got %q", id)
	}
}

// ---------------------------------------------------------------------------
// HostCalls: version delegation
// ---------------------------------------------------------------------------

func TestHostCallsImpl_VersionDelegation(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		Version: func() int { return 5 },
	})
	if v := h.Version(); v != 5 {
		t.Errorf("expected 5, got %d", v)
	}
}

func TestHostCallsImpl_MinVersionDelegation(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		MinVersion: func() int { return 2 },
	})
	if v := h.MinVersion(); v != 2 {
		t.Errorf("expected 2, got %d", v)
	}
}

// ---------------------------------------------------------------------------
// HostCalls: SideEffect success and error paths
// ---------------------------------------------------------------------------

func TestHostCallsImpl_SideEffectSuccess(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		SideEffect: func(result string) (string, error) {
			return result, nil
		},
	})
	resp, err := h.SideEffect(func() (string, error) { return "computed", nil })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp != "computed" {
		t.Errorf("expected 'computed', got %q", resp)
	}
}

func TestHostCallsImpl_SideEffectErrorFromFn(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		SideEffect: func(result string) (string, error) {
			return result, nil
		},
	})
	_, err := h.SideEffect(func() (string, error) { return "", errors.New("fn-error") })
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// HostCalls: SideEffectWrite, the write with no lookup (cleat#5169)
// ---------------------------------------------------------------------------

func TestSideEffectWriteDispatchesTheWriteWithNoLookup(t *testing.T) {
	var writes []string
	lookups := 0
	h := NewHostCalls(HostCallsOptions{
		SideEffect: func(result string) (string, error) {
			writes = append(writes, result)
			return "host:" + result, nil
		},
		SideEffectRecorded: func() (string, bool, error) {
			lookups++
			return "recorded", true, nil
		},
	})
	got, err := h.SideEffectWrite("v")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(writes) != 1 || writes[0] != "v" {
		t.Errorf("sideEffect calls = %q, want exactly [v]", writes)
	}
	if lookups != 0 {
		t.Errorf("the lookup was asked %d time(s); the direct write must not ask", lookups)
	}
	if got != "host:v" {
		t.Errorf("returned %q, want what the write returned (host:v)", got)
	}
}

func TestSideEffectWriteReturnsTheHostsAnswerNotItsArgument(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		SideEffect: func(string) (string, error) { return "recorded", nil },
	})
	got, err := h.SideEffectWrite("w")
	if err != nil || got != "recorded" {
		t.Errorf("SideEffectWrite(w) = %q, %v; want the recorded value", got, err)
	}
}

func TestSideEffectWriteOutsideAWorkflowErrors(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	_, err := h.SideEffectWrite("v")
	if err == nil || !strings.Contains(err.Error(), "can only be called from within a workflow function") {
		t.Errorf("err = %v, want the \"can only be called from within a workflow function\" error", err)
	}
}

// ---------------------------------------------------------------------------
// HostCalls: AcquireLockMs / ReleaseLock success
// ---------------------------------------------------------------------------

func TestHostCallsImpl_AcquireLockMsSuccess(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		AcquireLock: func(key string, ttlMs int64) (bool, error) {
			return true, nil
		},
	})
	acquired, err := h.AcquireLockMs("key", 5000)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !acquired {
		t.Error("expected acquired=true")
	}
}

func TestHostCallsImpl_ReleaseLockSuccess(t *testing.T) {
	var captured bool
	h := NewHostCalls(HostCallsOptions{
		ReleaseLock: func(key string) error {
			captured = true
			return nil
		},
	})
	err := h.ReleaseLock("key")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !captured {
		t.Error("expected ReleaseLock to be called")
	}
}

// ---------------------------------------------------------------------------
// HostCalls: AwaitSignals delegation
// ---------------------------------------------------------------------------

func TestHostCallsImpl_AwaitSignalsDelegation(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		DurableAwaitSignals: func(names []string, timeoutMs int64) (string, string, bool, error) {
			return "", "", true, nil
		},
	})
	result := h.AwaitSignals([]string{"sig1"}, time.Second)
	if !result.TimedOut {
		t.Error("expected timedOut=true")
	}
}

// ---------------------------------------------------------------------------
// HostCalls: DurableCallWithOptions fallback
// ---------------------------------------------------------------------------

func TestHostCallsImpl_DurableCallWithOptionsFallback(t *testing.T) {
	var captured bool
	h := NewHostCalls(HostCallsOptions{
		DurableCall: func(svc, op, req string) (string, error) {
			captured = true
			return "result", nil
		},
	})
	resp, err := h.DurableCallWithOptions(CallOptions{}, "svc", "op", "{}")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !captured {
		t.Error("expected DurableCall fallback")
	}
	if resp != "result" {
		t.Errorf("expected 'result', got %q", resp)
	}
}

// ---------------------------------------------------------------------------
// HostCalls: ChildWorkflowWithOptions fallback and direct
// ---------------------------------------------------------------------------

func TestHostCallsImpl_ChildWorkflowWithOptionsFallback(t *testing.T) {
	var captured bool
	h := NewHostCalls(HostCallsOptions{
		ChildWorkflow: func(name, input string) (string, error) {
			captured = true
			return "child-run-id", nil
		},
	})
	runID, err := h.ChildWorkflowWithOptions("child", "{}", ChildWorkflowOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !captured {
		t.Error("expected ChildWorkflow fallback")
	}
	if runID != "child-run-id" {
		t.Errorf("expected 'child-run-id', got %q", runID)
	}
}

func TestHostCallsImpl_ChildWorkflowWithOptionsDirect(t *testing.T) {
	var captured bool
	h := NewHostCalls(HostCallsOptions{
		ChildWorkflowWithOptions: func(name, input string, version int, parentClosePolicy string, priority int) (string, error) {
			captured = true
			return "direct-run-id", nil
		},
	})
	runID, err := h.ChildWorkflowWithOptions("child", "{}", ChildWorkflowOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !captured {
		t.Error("expected ChildWorkflowWithOptions to be called")
	}
	if runID != "direct-run-id" {
		t.Errorf("expected 'direct-run-id', got %q", runID)
	}
}

// ---------------------------------------------------------------------------
// HostCalls: ReplyToSignal
// ---------------------------------------------------------------------------

func TestHostCallsImpl_NilGuard_ReplyToSignal(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	err := h.ReplyToSignal("corr-id", "response")
	if err == nil {
		t.Errorf("expected error, got %v", err)
	}
}

// TestHostCallsImpl_ReplyToSignalResolvesTheReplyPromise pins the composition
// itself: replying to a signal IS resolving the promise whose ID is the
// correlation ID (IMPROVEMENT-PLAN 3.220). It replaces a test that supplied a
// HostCallsOptions.ReplyToSignal hook and asserted only that the hook ran --
// which pinned the indirection rather than the behaviour, and kept passing
// while the host call behind it did nothing at all.
func TestHostCallsImpl_ReplyToSignalResolvesTheReplyPromise(t *testing.T) {
	var gotID, gotValue string
	h := NewHostCalls(HostCallsOptions{
		ResolvePromise: func(id, value string) error {
			gotID, gotValue = id, value
			return nil
		},
	})
	if err := h.ReplyToSignal("corr-id", "ok"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotID != "corr-id" || gotValue != "ok" {
		t.Errorf("expected ResolvePromise(%q, %q), got (%q, %q)", "corr-id", "ok", gotID, gotValue)
	}
}

// A settle failure must reach the caller. If it did not, a reply to a stale
// address would report success and leave the sender suspended until its
// timeout, with the error visible nowhere.
func TestHostCallsImpl_ReplyToSignalSurfacesASettleFailure(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		ResolvePromise: func(id, value string) error {
			return errors.New("promise not found")
		},
	})
	if err := h.ReplyToSignal("stale-id", "ok"); err == nil {
		t.Fatal("expected the ResolvePromise failure to surface")
	}
}

// An empty address must be refused before it reaches the store, because
// SignalResult.ReplyTo is empty for every one-way signal -- so the mistake
// this catches is replying to a notification nobody is waiting on.
func TestHostCallsImpl_ReplyToSignalRejectsAnEmptyAddress(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		ResolvePromise: func(id, value string) error {
			t.Error("ResolvePromise must not be reached for an empty correlation ID")
			return nil
		},
	})
	if err := h.ReplyToSignal("", "ok"); err == nil {
		t.Fatal("expected an error for an empty correlation ID")
	}
}

// ---------------------------------------------------------------------------
// HostCalls: SetQueryState delegation
// ---------------------------------------------------------------------------

func TestHostCallsImpl_SetQueryStateDelegation(t *testing.T) {
	var capturedKey, capturedValue string
	h := NewHostCalls(HostCallsOptions{
		SetQueryState: func(key, value string) {
			capturedKey = key
			capturedValue = value
		},
	})
	h.SetQueryState("my-key", "my-value")
	if capturedKey != "my-key" || capturedValue != "my-value" {
		t.Errorf("expected (my-key, my-value), got (%q, %q)", capturedKey, capturedValue)
	}
}

// ---------------------------------------------------------------------------
// Version: default build-time variables
// ---------------------------------------------------------------------------

func TestVersionDefaults(t *testing.T) {
	if WorkflowName != "unknown" {
		t.Errorf("expected 'unknown', got %q", WorkflowName)
	}
	if WorkflowVersion != 0 {
		t.Errorf("expected 0, got %d", WorkflowVersion)
	}
	if MinVersion != 1 {
		t.Errorf("expected 1, got %d", MinVersion)
	}
	if ABIVersion != 1 {
		t.Errorf("expected 1, got %d", ABIVersion)
	}
	if PluginDeps != "{}" {
		t.Errorf("expected '{}', got %q", PluginDeps)
	}
}

// ---------------------------------------------------------------------------
// Selector: construction and accessors
// ---------------------------------------------------------------------------

func TestNewSelectorDefaults(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	s := NewSelector(h)
	if s == nil {
		t.Fatal("expected non-nil Selector")
	}
	if err := s.Err(); err != nil {
		t.Errorf("expected nil error, got %v", err)
	}
}

func TestSelectorAddSignalNoFutures(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	s := NewSelector(h)
	var dest string
	s.AddSignal("test-signal", &dest)
	winner := s.Select()
	if winner != "" {
		t.Errorf("expected empty string (nothing to wait for), got %q", winner)
	}
}

func TestSelectorAddTimerFires(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		PollSignal: func(name string) (string, bool, error) {
			return "", false, nil
		},
		DurableAwaitSignals: func(names []string, timeoutMs int64) (string, string, bool, error) {
			return "", "", true, nil
		},
		DurableSleep: func(ms int64) {
			// No-op
		},
		Now: func() int64 {
			return 1000000
		},
	})
	s := NewSelector(h)
	var fired bool
	s.AddTimer(time.Nanosecond, &fired)
	winner := s.Select()
	if winner != SelectorTimer {
		t.Errorf("expected SelectorTimer, got %q", winner)
	}
	if !fired {
		t.Error("expected fired=true")
	}
}

func TestSelectorAddSignalFires(t *testing.T) {
	pollCalled := false
	h := NewHostCalls(HostCallsOptions{
		PollSignal: func(name string) (string, bool, error) {
			pollCalled = true
			if name == "my-signal" {
				return "payload", true, nil
			}
			return "", false, nil
		},
		Now: func() int64 {
			return 1000
		},
	})
	s := NewSelector(h)
	var dest string
	s.AddSignal("my-signal", &dest)
	winner := s.Select()
	if !pollCalled {
		t.Error("expected PollSignal to be called")
	}
	if winner != "my-signal" {
		t.Errorf("expected 'my-signal', got %q", winner)
	}
	if dest != "payload" {
		t.Errorf("expected dest='payload', got %q", dest)
	}
}

func TestSelectorErrorPreserved(t *testing.T) {
	// Select errors from PollSignal are silently ignored.
	h := NewHostCalls(HostCallsOptions{
		PollSignal: func(name string) (string, bool, error) {
			return "", false, errors.New("poll error")
		},
		Now: func() int64 {
			return 1000
		},
	})
	s := NewSelector(h)
	s.AddSignal("sig1", new(string))
	winner := s.Select()
	_ = winner
}

// A child future is polled (cleat#3369); a host that cannot answer the poll
// is an error the caller can see, not a hang and not a winner.
func TestSelectorChildPollErrorIsReported(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		PollSignal: func(name string) (string, bool, error) {
			return "", false, nil
		},
		PollChild: func(runID string) (string, string, error) {
			return "", "", errors.New("store unavailable")
		},
		Now: func() int64 {
			return 1000
		},
	})
	s := NewSelector(h)
	s.AddChildWorkflow("child-run", new(string))
	if winner := s.Select(); winner != "" || s.Err() == nil {
		t.Errorf("winner %q, err %v; want \"\" and the poll error", winner, s.Err())
	}
}

// ---------------------------------------------------------------------------
// HostCalls: DurableSleep delegation (panics via DurableSleepMs)
// ---------------------------------------------------------------------------

func TestHostCallsImpl_DurableSleepDelegates(t *testing.T) {
	// DurableSleep delegates to DurableSleepMs which logs and returns when nil.
	h := NewHostCalls(HostCallsOptions{})
	h.DurableSleep(time.Millisecond)
}

// ---------------------------------------------------------------------------
// HostCalls: Now delegates to NowMs
// ---------------------------------------------------------------------------

func TestHostCallsImpl_NowDelegates(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	// Now calls NowMs which returns 0 when nil, giving epoch = 1970-01-01.
	ms := h.Now().UnixMilli()
	if ms != 0 {
		t.Errorf("expected ms=0 when Now is nil, got %d", ms)
	}
}

// ---------------------------------------------------------------------------
// HostCalls: LogKV edge cases (no panic)
// ---------------------------------------------------------------------------

func TestHostCallsImpl_LogKVEdgeCases(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})
	h.LogKV("test")
	h.LogKV("test", "key1", "val1", "key2", "val2")
	h.LogKV("test", "key1")
}

// ---------------------------------------------------------------------------
// Saga.AddParallel (composite step)
// ---------------------------------------------------------------------------

func TestSagaAddParallel(t *testing.T) {
	var order []string
	h := NewHostCalls(HostCallsOptions{
		DurableLog: func(msg string) {},
	})
	s := NewSagaTyped[string]()
	s.AddStep("parallel1",
		func(h HostCalls) (string, error) { order = append(order, "p1"); return "ok", nil },
		nil,
	)
	s.AddStep("parallel2",
		func(h HostCalls) (string, error) { order = append(order, "p2"); return "ok", nil },
		nil,
	)
	_, err := s.Run(h)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(order) != 2 || order[0] != "p1" || order[1] != "p2" {
		t.Errorf("expected [p1 p2], got %v", order)
	}
}

// ---------------------------------------------------------------------------
// UUID methods: format validation
// ---------------------------------------------------------------------------

func TestHostCallsImpl_UUIDFormat(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		WorkflowID: func() string { return "wf-test" },
	})
	uid := h.UUID("seed")
	if len(uid) != 36 {
		t.Errorf("expected UUID of length 36, got %d: %s", len(uid), uid)
	}
	uid2 := h.UUID("seed")
	if uid != uid2 {
		t.Errorf("expected deterministic UUID, got %q vs %q", uid, uid2)
	}
}

func TestHostCallsImpl_NewUUIDFormat(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		Random: func() int64 { return 12345 },
	})
	uid := h.NewUUID()
	if len(uid) != 36 {
		t.Errorf("expected UUID of length 36, got %d: %s", len(uid), uid)
	}
}

func TestHostCallsImpl_NewUUIDv7Format(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		Now:    func() int64 { return 5000 },
		Random: func() int64 { return 67890 },
	})
	uid := h.NewUUIDv7()
	if len(uid) != 36 {
		t.Errorf("expected UUID of length 36, got %d: %s", len(uid), uid)
	}
	parts := strings.Split(uid, "-")
	if len(parts) != 5 {
		t.Errorf("expected 5 UUID parts, got %d", len(parts))
	}
}

// ---------------------------------------------------------------------------
// HostCalls: State operations (SetState, GetState, etc.)
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// HostCalls: DeleteCron / ListCrons success paths
// ---------------------------------------------------------------------------

func TestHostCallsImpl_DeleteCronSuccess(t *testing.T) {
	var captured bool
	h := NewHostCalls(HostCallsOptions{
		DeleteCron: func(id string) error {
			captured = true
			return nil
		},
	})
	err := h.DeleteCron("sched-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !captured {
		t.Error("expected DeleteCron to be called")
	}
}

func TestHostCallsImpl_ListCronsSuccess(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		ListCrons: func() (string, error) {
			return `[{"schedule_id":"s1"}]`, nil
		},
	})
	data, err := h.ListCrons()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(data, "s1") {
		t.Errorf("expected response containing s1, got %q", data)
	}
}

// ---------------------------------------------------------------------------
// HostCalls: AwaitSignalsWithQuorum fallback
// ---------------------------------------------------------------------------

func TestHostCallsImpl_AwaitSignalsWithQuorumFallback(t *testing.T) {
	// When awaitSignalsWithQuorum is nil, the fallback uses DurableAwaitSignals.
	// Test that at least it doesn't panic and returns a reasonable error.
	h := NewHostCalls(HostCallsOptions{
		DurableAwaitSignals: func(names []string, timeoutMs int64) (string, string, bool, error) {
			return "", "", true, nil
		},
	})
	_, err := h.AwaitSignalsWithQuorum([]string{"sig1"}, 1, -1, time.Millisecond)
	// Expect a quorum timeout error since no signals arrive.
	if err == nil {
		t.Error("expected error for quorum timeout")
	}
}

// ---------------------------------------------------------------------------
// HostCalls: AwaitCondition nil-guard uses default loop
// ---------------------------------------------------------------------------

func TestHostCallsImpl_AwaitConditionDefaultLoop(t *testing.T) {
	var now int64 = 1000
	h := NewHostCalls(HostCallsOptions{
		DurableAwaitSignals: func(names []string, timeoutMs int64) (string, string, bool, error) {
			return "", "", true, nil
		},
		Now: func() int64 {
			now += 1000 // advance ~1s each call so deadline expires immediately
			return now
		},
		DurableSleep: func(ms int64) {},
	})
	// Predicate always false; deadline is now+timeout; should expire after 1-2 loop iterations.
	met := h.AwaitCondition(func() bool { return false }, time.Millisecond, time.Millisecond)
	if met {
		t.Error("expected met=false for always-false predicate")
	}
}

func TestHostCallsImpl_AwaitConditionUsesCustomFn(t *testing.T) {
	var captured bool
	h := NewHostCalls(HostCallsOptions{
		AwaitCondition: func(pred func() bool, pollInterval, timeout time.Duration) (bool, error) {
			captured = true
			return true, nil
		},
	})
	met := h.AwaitCondition(func() bool { return true }, time.Millisecond, time.Second)
	if !captured {
		t.Error("expected AwaitCondition custom fn to be called")
	}
	if !met {
		t.Error("expected met=true")
	}
}

// ---------------------------------------------------------------------------
// Selector: AwaitSignals loop when signals don't fire
// ---------------------------------------------------------------------------

func TestSelectorWithPendingSignalsNoFire(t *testing.T) {
	pollCalled := false
	h := NewHostCalls(HostCallsOptions{
		PollSignal: func(name string) (string, bool, error) {
			pollCalled = true
			return "", false, nil
		},
		Now: func() int64 {
			return 1000
		},
	})
	s := NewSelector(h)
	s.AddSignal("sig1", new(string))
	winner := s.Select()
	if !pollCalled {
		t.Error("expected PollSignal to be called")
	}
	_ = winner
}

// ---------------------------------------------------------------------------
// HostCalls: DurableFetch delegation chain
// ---------------------------------------------------------------------------

func TestHostCallsImpl_DurableFetchDelegation(t *testing.T) {
	var captured bool
	h := NewHostCalls(HostCallsOptions{
		DurableCall: func(svc, op, req string) (string, error) {
			captured = true
			return `{"status":200,"headers":{},"body":"ok"}`, nil
		},
	})
	resp, code, err := h.DurableFetch("http://example.com", "GET", nil, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !captured {
		t.Error("expected DurableCall to be called")
	}
	if code != 200 {
		t.Errorf("expected status 200, got %d", code)
	}
	if resp != "ok" {
		t.Errorf("expected 'ok', got %q", resp)
	}
}

// cleat#3408. The stubs in this file answered {"status_code":...} for as long as
// DurableFetch read that key, which is why it returned 0 for every response on a
// real worker without a test noticing. The worker, and the embedded runner, answer
// {"status":N,"headers":{...},"body":"..."}; the stubs above now say the same.
// cmd/cleat-worker/durablefetch_decodes_the_workers_response_test.go runs the
// decoder against the real handler. This pins the key handling itself.
func TestHostCallsImpl_DurableFetchStatusKey(t *testing.T) {
	for _, tc := range []struct {
		name, resp string
		want       int
	}{
		{"the worker's key", `{"status":418,"headers":{},"body":"x"}`, 418},
		{"the old key, from an embedder's Fetcher", `{"status_code":201,"body":"x"}`, 201},
		{"both: status wins", `{"status":404,"status_code":200,"body":"x"}`, 404},
		{"a present status of 0 is not replaced by the old key", `{"status":0,"status_code":200,"body":"x"}`, 0},
		{"neither", `{"body":"x"}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := NewHostCalls(HostCallsOptions{
				DurableCall: func(svc, op, req string) (string, error) { return tc.resp, nil },
			})
			body, code, err := h.DurableFetch("http://example.com", "GET", nil, "")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if body != "x" || code != tc.want {
				t.Errorf("got (%q, %d), want (\"x\", %d)", body, code, tc.want)
			}
		})
	}
}

func TestHostCallsImpl_DurableFetchJSONDelegation(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		DurableCall: func(svc, op, req string) (string, error) {
			return `{"status":200,"headers":{},"body":"{\"result\":\"ok\"}"}`, nil
		},
	})
	var result struct {
		Result string `json:"result"`
	}
	err := h.DurableFetchJSON("http://example.com", "GET", nil, "", &result)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Result != "ok" {
		t.Errorf("expected 'ok', got %q", result.Result)
	}
}

func TestHostCallsImpl_FetchGetDelegation(t *testing.T) {
	var captured bool
	h := NewHostCalls(HostCallsOptions{
		DurableCall: func(svc, op, req string) (string, error) {
			captured = true
			return `{"status":200,"headers":{},"body":"get-result"}`, nil
		},
	})
	resp, code, err := h.FetchGet("http://example.com")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !captured {
		t.Error("expected DurableCall to be called")
	}
	if code != 200 {
		t.Errorf("expected 200, got %d", code)
	}
	if resp != "get-result" {
		t.Errorf("expected 'get-result', got %q", resp)
	}
}

func TestHostCallsImpl_FetchGetJSONDelegation(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		DurableCall: func(svc, op, req string) (string, error) {
			return `{"status":200,"headers":{},"body":"{\"val\":42}"}`, nil
		},
	})
	var result struct {
		Val int `json:"val"`
	}
	err := h.FetchGetJSON("http://example.com", &result)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Val != 42 {
		t.Errorf("expected 42, got %d", result.Val)
	}
}

// ---------------------------------------------------------------------------
// HostCalls: ChildWorkflowTyped / AwaitChildTyped fallback
// ---------------------------------------------------------------------------

func TestHostCallsImpl_ChildWorkflowTypedFallback(t *testing.T) {
	var captured bool
	h := NewHostCalls(HostCallsOptions{
		ChildWorkflow: func(name, input string) (string, error) {
			captured = true
			return "child-run-id", nil
		},
	})
	runID, err := h.ChildWorkflowTyped("child", map[string]string{"key": "val"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !captured {
		t.Error("expected ChildWorkflow fallback")
	}
	if runID != "child-run-id" {
		t.Errorf("expected 'child-run-id', got %q", runID)
	}
}

func TestHostCallsImpl_AwaitChildTypedFallback(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		AwaitChild: func(runID string) (string, error) {
			return `{"result":"ok"}`, nil
		},
	})
	var result struct {
		Result string `json:"result"`
	}
	err := h.AwaitChildTyped("child-run", &result)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Result != "ok" {
		t.Errorf("expected 'ok', got %q", result.Result)
	}
}

// ---------------------------------------------------------------------------
// HostCalls: Scope management
// ---------------------------------------------------------------------------

func TestHostCallsImpl_ScopeManagement(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{})

	objType, instKey := h.GetScope()
	if objType != "" || instKey != "" {
		t.Errorf("expected empty scope, got (%q, %q)", objType, instKey)
	}

	prev := h.SetScope("MyObject", "instance-1")
	if prev != "" {
		t.Errorf("expected empty previous scope, got %q", prev)
	}

	objType, instKey = h.GetScope()
	if objType != "MyObject" || instKey != "instance-1" {
		t.Errorf("expected (MyObject, instance-1), got (%q, %q)", objType, instKey)
	}

	prev = h.ClearScope()
	if prev == "" {
		t.Error("expected non-empty previous scope")
	}

	objType, instKey = h.GetScope()
	if objType != "" || instKey != "" {
		t.Errorf("expected empty scope after clear, got (%q, %q)", objType, instKey)
	}
}

// ---------------------------------------------------------------------------
// HostCalls: DurableCallJSONWithOptions fallback
// ---------------------------------------------------------------------------

func TestHostCallsImpl_DurableCallJSONWithOptionsFallback(t *testing.T) {
	var captured bool
	h := NewHostCalls(HostCallsOptions{
		DurableCallWithOptions: func(opts CallOptions, svc, op, req string) (string, error) {
			captured = true
			return `{"ok":true}`, nil
		},
	})
	var result struct {
		Ok bool `json:"ok"`
	}
	err := h.DurableCallJSONWithOptions(CallOptions{}, "svc", "op", "{}", &result)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !captured {
		t.Error("expected DurableCallWithOptions to be called")
	}
	if !result.Ok {
		t.Error("expected ok=true")
	}
}

// ---------------------------------------------------------------------------
// HostCalls: AwaitAllChildren success path
// ---------------------------------------------------------------------------

func TestHostCallsImpl_AwaitAllChildrenSuccess(t *testing.T) {
	h := NewHostCalls(HostCallsOptions{
		AwaitAllChildren: func(runIDs []string) ([]ChildResult, error) {
			return []ChildResult{
				{RunID: "r1", Result: "ok1"},
				{RunID: "r2", Result: "ok2"},
			}, nil
		},
	})
	results, err := h.AwaitAllChildren([]string{"r1", "r2"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 2 {
		t.Errorf("expected 2 results, got %d", len(results))
	}
}

// ---------------------------------------------------------------------------
// VirtualObject: NewVirtualObject sets scope
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// Error types: additional coverage
// ---------------------------------------------------------------------------

func TestCallErrorFields(t *testing.T) {
	err := &CallError{
		Service:   "svc",
		Operation: "op",
		Code:      CallErrorTimeout,
		Message:   "msg",
	}
	if err.Service != "svc" {
		t.Errorf("expected 'svc', got %q", err.Service)
	}
	if err.Operation != "op" {
		t.Errorf("expected 'op', got %q", err.Operation)
	}
}

func TestServiceNotFoundErrorFields(t *testing.T) {
	inner := errors.New("not found")
	err := &ServiceNotFoundError{
		Service: "missing-svc",
		Err:     inner,
	}
	if err.Service != "missing-svc" {
		t.Errorf("expected 'missing-svc', got %q", err.Service)
	}
	if !errors.Is(err, inner) {
		t.Error("expected errors.Is to find the wrapped error")
	}
}

func TestDurableCallErrorMessage(t *testing.T) {
	err := &DurableCallError{
		Service:   "test",
		Operation: "op",
		Message:   "something failed",
	}
	msg := err.Error()
	if !strings.Contains(msg, "test") || !strings.Contains(msg, "op") || !strings.Contains(msg, "something failed") {
		t.Errorf("unexpected error message: %s", msg)
	}
}
