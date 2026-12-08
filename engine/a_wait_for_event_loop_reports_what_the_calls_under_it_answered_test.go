package engine

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

// cleat#4368, the one thing the table in a_wait_for_event_composes_the_calls_that_are_on_the_dispatcher_test.go cannot say: it reads results and records, and neither carries a log line.

// A replayed wake used to log "host call output truncated needed=13 capacity=0": the loop gave the await no buffers, and the await wrote the delivered signal's name into a buffer of no
// bytes. Once per replayed wake, on every replay of a wait that woke, and nothing the guest or the operator could act on.
func TestAReplayedWakeInWaitForEventLogsNoTruncation(t *testing.T) {
	var logs bytes.Buffer
	hist := recordedClaimSequence() // plugin_call(found=false), await_signals, signal_received, plugin_call(found=true)
	s := waitForEventSession(t, &eventClaimCounter{}, hist, true)
	s.engine.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	buf := make([]byte, 4096)
	packed := s.WaitForEvent(contextWithRawMemBuf(context.Background(), buf), nil, "webhook-ingest", "await_webhook", "{}", `["__evt:payment"]`, 60_000, 0, 4096)

	// PRECONDITION: the run reached the wake and the claim after it, or "no warning" measures a call that never got there.
	if n := uint32(uint64(packed) >> 40); n == 0 || byte(packed) != 0 || byte((packed>>8)&0xFF) != 0 || !strings.Contains(string(buf[:n]), `"found":true`) {
		t.Fatalf("PRECONDITION FAILED: the replay did not return the recorded claim (packed %#x, buffer %q)", packed, buf[:64])
	}
	if got := logs.String(); strings.Contains(got, "truncated") {
		t.Errorf("a replayed wake logged a truncation:\n%s", got)
	}
}
