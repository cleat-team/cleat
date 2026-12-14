//go:build cgo && stubtier

package main

import "testing"

func fixedNow() int64 { return 1_000_000 }

// T6: a replay that has to suspend restores the wait from the RECORDED event.
func TestReplaySuspendRestoresWait(t *testing.T) {
	c := newCursor([]event{{N: 0, Type: "sleep", DurationMs: 2000, WakeAtMs: 777}}, nil, fixedNow)
	if w := c.sleep(2000); w&suspendSleep == 0 || c.waiting == nil || c.waiting.TimerAtMs != 777 {
		t.Fatalf("word=%x waiting=%+v, want a suspend with timer_at 777 (recorded, not now+d)", w, c.waiting)
	}
	c = newCursor([]event{{N: 0, Type: "await", Names: []string{"go"}, DeadlineMs: 555}}, nil, fixedNow)
	if _, suspended := c.awaitSignals([]string{"go"}, 1000); !suspended || c.waiting == nil || c.waiting.DeadlineMs != 555 {
		t.Fatalf("waiting=%+v, want deadline 555 from the recorded event", c.waiting)
	}
}

func TestReplayAnswersFromHistory(t *testing.T) {
	hist := []event{{N: 0, Type: "now", Ms: 42}, {N: 1, Type: "sleep", DurationMs: 5, WakeAtMs: 9}, {N: 2, Type: "timer_fired"}}
	c := newCursor(hist, nil, fixedNow)
	if got := c.now(); got != 42 {
		t.Fatalf("now = %d, want the recorded 42", got)
	}
	if w := c.sleep(5); w != 5 {
		t.Fatalf("sleep word %x, want completed (status 0)", w)
	}
	if len(c.fresh) != 0 {
		t.Fatalf("replay recorded %d new events", len(c.fresh))
	}
}

func TestNondeterminismFailsTheRun(t *testing.T) {
	c := newCursor([]event{{N: 0, Type: "now", Ms: 1}}, nil, fixedNow)
	c.sleep(10)
	if c.failure == "" {
		t.Fatal("a sleep where the history has a now did not fail the run")
	}
}

func TestSuspendedCursorRefusesFreshWork(t *testing.T) {
	c := newCursor(nil, nil, fixedNow)
	c.sleep(10)
	before := len(c.fresh)
	if _, suspended := c.awaitSignals([]string{"x"}, 10); !suspended {
		t.Fatal("await after a suspension was not refused")
	}
	if len(c.fresh) != before {
		t.Fatal("a refused call recorded an event")
	}
}
