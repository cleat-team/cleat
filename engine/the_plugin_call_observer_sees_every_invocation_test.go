package engine

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/plugin"
)

// TestThePluginCallObserverSeesEveryInvocation is cleat#5167.
//
// WithPluginCallObserver's doc comment promised an observer "called after every
// plugin function invocation", and until this change the engine called it after
// none: the option wrote a field that no non-test code read. These tests drive
// both plugin call paths through the real step entry points (PluginCall,
// PluginCallStreaming) with the engine built THROUGH the option, so what is
// asserted is the option's own wiring and not a field assigned by hand.
//
// The predicate is "the function ran", not "the step happened". The replay rows
// are the control that separates the two: a replay serving a recorded answer
// consumes a step and invokes nothing, and must observe nothing. A replay that
// re-invokes the function does observe, because it really ran.
func TestThePluginCallObserverSeesEveryInvocation(t *testing.T) {
	const pluginName = "test-plugin"

	// observation is one observer call, as the observer received it.
	type observation struct {
		plugin, function string
		d                time.Duration
		err              error
	}

	// recorder is the observer. Mutex-guarded because one Engine serves many
	// sessions and the observer may be called from several goroutines.
	type recorder struct {
		mu   sync.Mutex
		seen []observation
	}
	observe := func(r *recorder) PluginCallObserver {
		return func(p, f string, d time.Duration, err error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.seen = append(r.seen, observation{p, f, d, err})
		}
	}
	got := func(r *recorder) []observation {
		r.mu.Lock()
		defer r.mu.Unlock()
		return append([]observation(nil), r.seen...)
	}

	// The fixtures. `slow` and `streams` sleep so a positive duration has
	// something to be positive about; the assertion is `> 0`, never a floor
	// tied to the sleep, because a floor on a wall clock is a flake waiting
	// for a loaded machine.
	slow := func(ctx context.Context, inputJSON string) (string, error) {
		time.Sleep(2 * time.Millisecond)
		return `{"ok":true}`, nil
	}
	fails := func(ctx context.Context, inputJSON string) (string, error) {
		time.Sleep(2 * time.Millisecond)
		return "", errors.New("boom")
	}
	streams := func(ctx context.Context, inputJSON string) (<-chan plugin.StreamEvent, error) {
		time.Sleep(2 * time.Millisecond)
		ch := make(chan plugin.StreamEvent, 1)
		ch <- plugin.StreamEvent{Index: 0, Finish: true}
		close(ch)
		return ch, nil
	}
	streamFails := func(ctx context.Context, inputJSON string) (<-chan plugin.StreamEvent, error) {
		return nil, errors.New("stream boom")
	}

	// newSession builds an execSession whose engine has the registries and the
	// observer, through the options themselves.
	newSession := func(obs PluginCallObserver) *execSession {
		pr := NewPluginRegistry()
		if err := pr.RegisterWithPolicy(pluginName, "slow", slow, ReplayPolicy{}, nil); err != nil {
			t.Fatalf("registering slow: %v", err)
		}
		if err := pr.RegisterWithPolicy(pluginName, "fails", fails, ReplayPolicy{}, nil); err != nil {
			t.Fatalf("registering fails: %v", err)
		}
		if err := pr.RegisterWithPolicy(pluginName, "reinvoked", slow, ReplayPolicy{Idempotent: true, SameValueOnReplay: true}, nil); err != nil {
			t.Fatalf("registering reinvoked: %v", err)
		}
		psr := NewPluginStreamRegistry()
		if err := psr.Register(pluginName, "streams", streams); err != nil {
			t.Fatalf("registering streams: %v", err)
		}
		if err := psr.Register(pluginName, "streamFails", streamFails); err != nil {
			t.Fatalf("registering streamFails: %v", err)
		}
		s := newTestExecSession()
		opts := []EngineOption{WithPluginRegistry(pr), WithPluginStreamRegistry(psr)}
		if obs != nil {
			opts = append(opts, WithPluginCallObserver(obs))
		}
		s.engine = NewEngine(nil, nil, opts...)
		return s
	}

	unary := func(s *execSession, function string) int64 {
		buf := make([]byte, 256)
		ctx := contextWithRawMemBuf(context.Background(), buf)
		return s.PluginCall(ctx, nil, pluginName, function, `{}`, 0, 255)
	}
	streaming := func(s *execSession, function string) int64 {
		buf := make([]byte, 256)
		ctx := contextWithRawMemBuf(context.Background(), buf)
		return s.PluginCallStreaming(ctx, nil, pluginName, function, `{}`, 0, 255)
	}

	// wantOne asserts exactly one observation, with the names and a positive
	// duration, and returns it so the caller can check the error.
	wantOne := func(t *testing.T, r *recorder, function string) observation {
		t.Helper()
		seen := got(r)
		if len(seen) != 1 {
			t.Fatalf("%d observations, want 1: %+v", len(seen), seen)
		}
		o := seen[0]
		if o.plugin != pluginName || o.function != function {
			t.Errorf("observed %s/%s, want %s/%s", o.plugin, o.function, pluginName, function)
		}
		if o.d <= 0 {
			t.Errorf("observed duration %v, want a positive one", o.d)
		}
		return o
	}

	t.Run("unary success", func(t *testing.T) {
		r := &recorder{}
		s := newSession(observe(r))
		if res := unary(s, "slow"); byte(res&0xFF) != 0 {
			t.Fatalf("the call itself failed (errCode %d)", byte(res&0xFF))
		}
		if o := wantOne(t, r, "slow"); o.err != nil {
			t.Errorf("observed error %v, want nil", o.err)
		}
	})

	t.Run("unary failure", func(t *testing.T) {
		r := &recorder{}
		s := newSession(observe(r))
		if res := unary(s, "fails"); byte(res&0xFF) == 0 {
			t.Fatal("the call succeeded, so its failure observation would be about nothing")
		}
		o := wantOne(t, r, "fails")
		if o.err == nil || !strings.Contains(o.err.Error(), "boom") {
			t.Errorf("observed error %v, want the function's own \"boom\"", o.err)
		}
	})

	t.Run("streaming success", func(t *testing.T) {
		r := &recorder{}
		s := newSession(observe(r))
		if res := streaming(s, "streams"); byte(res&0xFF) != 0 {
			t.Fatalf("the streaming call itself failed (errCode %d)", byte(res&0xFF))
		}
		if o := wantOne(t, r, "streams"); o.err != nil {
			t.Errorf("observed error %v, want nil", o.err)
		}
	})

	t.Run("streaming setup failure", func(t *testing.T) {
		r := &recorder{}
		s := newSession(observe(r))
		if res := streaming(s, "streamFails"); byte(res&0xFF) == 0 {
			t.Fatal("the streaming call succeeded, so its failure observation would be about nothing")
		}
		o := wantOne(t, r, "streamFails")
		if o.err == nil || !strings.Contains(o.err.Error(), "stream boom") {
			t.Errorf("observed error %v, want the function's own \"stream boom\"", o.err)
		}
	})

	t.Run("unary replay of a recorded answer observes nothing", func(t *testing.T) {
		r := &recorder{}
		s := newSession(observe(r))
		s.isReplay = true
		s.history = []EventRecord{{
			Step: 0, EventType: EventTypePluginCall,
			PluginName: pluginName, PluginFunc: "slow", PluginInput: `{}`, PluginOutput: `{"ok":true}`,
		}}
		if res := unary(s, "slow"); byte(res&0xFF) != 0 {
			t.Fatalf("the replayed call failed (errCode %d)", byte(res&0xFF))
		}
		if seen := got(r); len(seen) != 0 {
			t.Fatalf("%d observations on a replay that served a recorded answer, want 0: %+v", len(seen), seen)
		}
	})

	t.Run("streaming replay of recorded chunks observes nothing", func(t *testing.T) {
		r := &recorder{}
		s := newSession(observe(r))
		s.isReplay = true
		s.history = []EventRecord{
			{Step: 0, EventType: EventTypePluginCallStreamChunk, PluginName: pluginName, PluginFunc: "streams",
				PluginOutput: "chunk1", StreamChunkIndex: 0},
			{Step: 1, EventType: EventTypePluginCallStreamChunk, PluginName: pluginName, PluginFunc: "streams",
				PluginOutput: "chunk2", StreamChunkIndex: 1, StreamFinish: true},
		}
		if res := streaming(s, "streams"); byte(res&0xFF) != 0 {
			t.Fatalf("the replayed stream failed (errCode %d)", byte(res&0xFF))
		}
		if seen := got(r); len(seen) != 0 {
			t.Fatalf("%d observations on a replay that served recorded chunks, want 0: %+v", len(seen), seen)
		}
	})

	t.Run("a replay that re-invokes observes once", func(t *testing.T) {
		r := &recorder{}
		s := newSession(observe(r))
		s.isReplay = true
		s.history = []EventRecord{{
			Step: 0, EventType: EventTypePluginCall,
			PluginName: pluginName, PluginFunc: "reinvoked", PluginInput: `{}`, PluginOutput: `{"ok":true}`,
		}}
		if res := unary(s, "reinvoked"); byte(res&0xFF) != 0 {
			t.Fatalf("the re-invoking replay failed (errCode %d)", byte(res&0xFF))
		}
		if o := wantOne(t, r, "reinvoked"); o.err != nil {
			t.Errorf("observed error %v, want nil", o.err)
		}
	})

	// A re-invoking replay that the dispatcher REFUSES before Fresh never runs
	// the function, so it must observe nothing. The refusal used here is the
	// engine-wide defer phase, which stopBeforeNewWork applies to every
	// non-pure step on both arrival paths.
	t.Run("a re-invoking replay refused before the function observes nothing", func(t *testing.T) {
		r := &recorder{}
		s := newSession(observe(r))
		s.engine.deferPhase = true
		s.isReplay = true
		s.history = []EventRecord{{
			Step: 0, EventType: EventTypePluginCall,
			PluginName: pluginName, PluginFunc: "reinvoked", PluginInput: `{}`, PluginOutput: `{"ok":true}`,
		}}
		if res := unary(s, "reinvoked"); res != callSuspendSentinel {
			t.Fatalf("the call returned %d, want the suspension sentinel %d: the refusal did not happen, so this row measures nothing",
				res, callSuspendSentinel)
		}
		if seen := got(r); len(seen) != 0 {
			t.Fatalf("%d observations on a call refused before the function ran, want 0: %+v", len(seen), seen)
		}
	})

	t.Run("an unregistered function observes nothing", func(t *testing.T) {
		r := &recorder{}
		s := newSession(observe(r))
		if res := unary(s, "nobody"); byte(res&0xFF) == 0 {
			t.Fatal("the call to an unregistered function succeeded")
		}
		if res := streaming(s, "nobody"); byte(res&0xFF) == 0 {
			t.Fatal("the streaming call to an unregistered function succeeded")
		}
		if seen := got(r); len(seen) != 0 {
			t.Fatalf("%d observations on refusals, want 0: %+v", len(seen), seen)
		}
	})

	t.Run("a nil observer is the designed default", func(t *testing.T) {
		s := newSession(nil)
		if res := unary(s, "slow"); byte(res&0xFF) != 0 {
			t.Fatalf("the unary call failed with no observer set (errCode %d)", byte(res&0xFF))
		}
		if res := streaming(s, "streams"); byte(res&0xFF) != 0 {
			t.Fatalf("the streaming call failed with no observer set (errCode %d)", byte(res&0xFF))
		}
	})
}
