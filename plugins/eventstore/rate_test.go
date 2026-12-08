package eventstore

// The per-tenant write rate (design row 13): 50 writes/s, burst 50, per worker
// process. The clock is injected so no test sleeps.

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/engine/testutil"
)

// fakeClock is a settable clock for the rate limiter.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// TestAnAppendPastTheRateIsRefused drives the bucket directly through append:
// 50 writes pass, the 51st is refused, and one second's refill admits the next.
//
// The mutant is to remove the rate check: the 51st writes and this is red.
func TestAnAppendPastTheRateIsRefused(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup)
			p := newTestPlugin(t, be)
			clock := &fakeClock{t: time.Now()}
			p.now = clock.now

			tid := uuid.New()
			streamID := "rate-" + uuid.NewString()
			t.Cleanup(func() { cleanupESTenant(t, p, tid) })
			ctx := dedupCtx(tid, "wf-rate", "", 1) // empty RunID: no dedup

			for i := 0; i < int(appendRatePerSecond); i++ {
				if _, err := p.append(ctx, AppendInput{StreamID: streamID, Event: []byte(`{"n":1}`)}); err != nil {
					t.Fatalf("append %d within the rate: %v", i+1, err)
				}
			}
			_, err := p.append(ctx, AppendInput{StreamID: streamID, Event: []byte(`{"n":1}`)})
			if err == nil || !strings.Contains(err.Error(), "rate_limited:") {
				t.Fatalf("error = %v, want a rate_limited: refusal for write %d", err, int(appendRatePerSecond)+1)
			}

			clock.advance(time.Second)
			if _, err := p.append(ctx, AppendInput{StreamID: streamID, Event: []byte(`{"n":1}`)}); err != nil {
				t.Fatalf("after one second's refill the next append was refused: %v", err)
			}
		})
	}
}

// TestARefusedRateLimitedAppendReplaysAStoredToken is D3's rate analogue: a
// re-execution whose write already committed answers its stored sequence even
// though the tenant's bucket is now empty.
//
// The mutant is to skip the replayIfStored read on the rate refusal path: the
// call errors and this is red.
func TestARefusedRateLimitedAppendReplaysAStoredToken(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup)
			p := newTestPlugin(t, be)
			clock := &fakeClock{t: time.Now()}
			p.now = clock.now

			tid := uuid.New()
			streamID := "rate-replay-" + uuid.NewString()
			t.Cleanup(func() { cleanupESTenant(t, p, tid) })
			ctx := dedupCtx(tid, "wf-rate-replay", "run-rate-replay", 1)

			first, err := p.append(ctx, AppendInput{StreamID: streamID, Event: []byte(`{"n":1}`)})
			if err != nil {
				t.Fatalf("first append: %v", err)
			}

			// Empty the tenant's bucket directly, in-package.
			p.rateMu.Lock()
			p.rateBuckets[tid].tokens = 0
			p.rateMu.Unlock()

			second, err := p.append(ctx, AppendInput{StreamID: streamID, Event: []byte(`{"n":1}`)})
			if err != nil {
				t.Fatalf("a rate-refused re-execution errored instead of answering its stored result: %v", err)
			}
			if second != first {
				t.Errorf("re-execution answered %+v, want the stored %+v", second, first)
			}
			if n := countESEvents(t, p, tid, streamID); n != 1 {
				t.Errorf("%d event rows, want 1", n)
			}
		})
	}
}
