package engine

import (
	"errors"
	"fmt"
	"math"
	"testing"
	"time"
)

// cleat#4167. EventWriteBackoff is the wait after the n-th consecutive failed event write: the 5 s cleat#4166 used, doubled each time, to a ceiling.
func TestAnEventWriteBackoffDoublesToACeiling(t *testing.T) {
	want := map[int64]time.Duration{
		-3: 5 * time.Second, 0: 5 * time.Second, 1: 5 * time.Second, 2: 10 * time.Second, 3: 20 * time.Second, 4: 40 * time.Second,
		5: 80 * time.Second, 6: 160 * time.Second, 7: 300 * time.Second, 8: 300 * time.Second, 19: 300 * time.Second,
		63: 300 * time.Second, 64: 300 * time.Second, math.MaxInt64: 300 * time.Second,
	}
	for n, w := range want {
		if got := EventWriteBackoff(n); got != w {
			t.Errorf("EventWriteBackoff(%d) = %v, want %v", n, got, w)
		}
	}
	if EventWriteBackoff(1) != eventWriteRetryAfter {
		t.Errorf("the first retry must stay cleat#4166's %v, got %v", eventWriteRetryAfter, EventWriteBackoff(1))
	}
}

// cleat#4167. The text the engine hands the worker is what tells "this segment failed to write an event" from "it did not", so it is empty for exactly
// two things: no failure, and a quota refusal (which cleat#4160 answers with a continue-as-new and is a different class).
func TestAnEventWriteFailureTextIsEmptyOnlyForNoFailureAndForQuota(t *testing.T) {
	if got := eventWriteFailureText(nil); got != "" {
		t.Errorf("no failure: %q, want empty", got)
	}
	if got := eventWriteFailureText(fmt.Errorf("append: %w", ErrEventQuotaExceeded)); got != "" {
		t.Errorf("a quota refusal: %q, want empty", got)
	}
	if got := eventWriteFailureText(errors.New("boom")); got != "boom" {
		t.Errorf("a failure: %q, want its text", got)
	}
	if got := eventWriteFailureText(errors.New("")); got == "" {
		t.Errorf("an error with an empty message was read as no failure")
	}
}
