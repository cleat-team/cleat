//go:build cgo

package runner

import (
	"context"
	"testing"
	"time"
)

// sleepWat sleeps for a minute and returns. The engine anchors a sleep at the workflow's start time (S0 here), so the deadline is S0 plus a minute, and
// whether the sleep completes or suspends is decided by the engine clock alone: that is the observation of which clock the engine read.
const sleepWat = `(module
  (import "env" "cleat_sleep" (func $sleep (param i64) (result i64)))
  (memory (export "memory") 1)
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $sleep (i64.const 60000)))
    (i64.const 0)))`

// TestEngineClockIsPinned shows the engine reads the pinned clock S0+WakeMs and not the wall clock. The deadline is S0+60s; a clock short of it suspends
// the run with that deadline, a clock at it completes the sleep. Under a wall-clock engine clock (the present, well before S0) every row suspends, so the
// row at the deadline goes red.
func TestEngineClockIsPinned(t *testing.T) {
	ctx := context.Background()
	wasm := mustWat(t, sleepWat)
	for _, c := range []struct {
		name    string
		wakeMs  int64
		suspend bool
	}{{"at S0", 0, true}, {"one ms short of the deadline", 59999, true}, {"at the deadline", 60000, false}} {
		t.Run(c.name, func(t *testing.T) {
			got, err := Run(ctx, wasm, Input{Nonce: "n3", WakeMs: c.wakeMs})
			if err != nil {
				t.Fatal(err)
			}
			if c.suspend != (got.Suspension != nil) {
				t.Fatalf("suspended=%v, want %v (err=%q, result=%q): the engine clock is not S0+WakeMs", got.Suspension != nil, c.suspend, got.Err, got.Result)
			}
			if c.suspend {
				if want := time.UnixMilli(S0 + 60000); !got.Suspension.SuspendUntil.Equal(want) {
					t.Errorf("sleep deadline %v, want %v", got.Suspension.SuspendUntil, want)
				}
			}
		})
	}
}
