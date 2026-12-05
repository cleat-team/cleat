package eventstore

// appendOnce carries the dedup token INSIDE its own transaction (design 5.6).
// These tests drive the function directly; the end-to-end collision test lives
// with the host append, because the replay path it exercises is the host
// function's.

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/engine/testutil"
)

// TestAnAppendWithNoTokenWritesOneEventAndNoTokenRow pins the HTTP path's
// shape: an empty token means no dedup, so the append is unguarded and leaves
// no token row (design row 7a).
func TestAnAppendWithNoTokenWritesOneEventAndNoTokenRow(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup) // registered before the row cleanups, so it runs last
			p := newTestPlugin(t, be)
			tid := uuid.New()
			streamID := "notoken-" + uuid.NewString()
			t.Cleanup(func() { cleanupESTenant(t, p, tid) })

			var seq int64
			if err := p.appendOnce(tenantCtx(tid), tid, streamID, []byte(`{"n":1}`), "", &seq); err != nil {
				t.Fatalf("appendOnce: %v", err)
			}
			if seq != 1 {
				t.Errorf("sequence = %d, want 1", seq)
			}
			if n := countESEvents(t, p, tid, streamID); n != 1 {
				t.Errorf("%d event rows, want 1", n)
			}
			if n := countESDedupRows(t, p, tid); n != 0 {
				t.Errorf("%d dedup token rows, want 0 (an empty token means no dedup)", n)
			}
		})
	}
}

// TestAnAppendStoresTheSequenceOnItsToken pins the token's round trip: the row
// is inserted with a NULL result, and updated with {"sequence":N} in the same
// transaction, so the committed row carries the answer a re-execution replays.
func TestAnAppendStoresTheSequenceOnItsToken(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup) // registered before the row cleanups, so it runs last
			p := newTestPlugin(t, be)
			tid := uuid.New()
			streamID := "token-" + uuid.NewString()
			token := "literal-" + uuid.NewString()
			t.Cleanup(func() { cleanupESTenant(t, p, tid) })

			var seq int64
			if err := p.appendOnce(tenantCtx(tid), tid, streamID, []byte(`{"n":1}`), token, &seq); err != nil {
				t.Fatalf("appendOnce: %v", err)
			}
			if seq != 1 {
				t.Fatalf("sequence = %d, want 1", seq)
			}

			var out AppendOutput
			if err := json.Unmarshal(dedupResult(t, p, tid, token), &out); err != nil {
				t.Fatalf("decoding the stored token result: %v", err)
			}
			if out.Sequence != 1 {
				t.Errorf("stored sequence = %d, want 1", out.Sequence)
			}
			if got := headSequence(t, p, tid, streamID); got != 1 {
				t.Errorf("event_stream_head = %d, want 1", got)
			}
		})
	}
}

// TestIsRetryableAppendErrorExcludesTheAppendTokenSentinel drives the
// predicate directly. Without the errors.Is line, the sentinel wraps the
// driver's duplicate text and isPKConflict answers true -- and the HTTP
// path's 32-attempt loop would retry a re-execution instead of surfacing it.
func TestIsRetryableAppendErrorExcludesTheAppendTokenSentinel(t *testing.T) {
	sentinel := fmt.Errorf("%w: duplicate key value violates unique constraint", errDuplicateAppendToken)
	if isRetryableAppendError(sentinel) {
		t.Fatalf("isRetryableAppendError(duplicate token sentinel) = true, want false")
	}

	// The positive control: the same driver text WITHOUT the sentinel is the
	// ordinary PK conflict the outer loop exists to retry.
	plain := fmt.Errorf("duplicate key value violates unique constraint")
	if !isRetryableAppendError(plain) {
		t.Fatalf("isRetryableAppendError(plain duplicate) = false, want true")
	}
}
