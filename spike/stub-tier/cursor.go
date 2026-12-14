//go:build cgo && stubtier

package main

import (
	"fmt"
)

// The cursor is the replay rule for the journaled host calls, with no wasmtime in
// it so that it can be tested alone. A guest is re-run from its start on every
// attempt; each journaled call is answered from the recorded event at the same
// position, and a call past the end of the history is fresh: it is answered and
// recorded.

const (
	suspendAwait = uint64(1) << 31 // ABI.md stop sentinel for cleat_await_signals
	suspendSleep = uint64(1) << 56 // cleat_sleep status 1
	timedOutBit  = uint64(1) << 16
)

type awaitResult struct {
	Name, Payload string
	TimedOut      bool
	Delivered     bool
}

type cursor struct {
	events    []event
	pos       int
	fresh     []event
	inbox     []signalRec
	nowMs     func() int64
	suspended bool
	waiting   *waitState
	failure   string // set on a nondeterminism or internal error; fails the run
}

func newCursor(events []event, inbox []signalRec, now func() int64) *cursor {
	return &cursor{events: append([]event(nil), events...), inbox: inbox, nowMs: now}
}

func (c *cursor) expect(typ, call string) (event, bool) {
	if c.pos >= len(c.events) {
		return event{}, false
	}
	e := c.events[c.pos]
	if e.Type != typ {
		c.failure = fmt.Sprintf("nondeterminism: call %s at step %d found %s", call, c.pos, e.Type)
		return event{}, false
	}
	c.pos++
	return e, true
}

func (c *cursor) peekType() string {
	if c.pos < len(c.events) {
		return c.events[c.pos].Type
	}
	return ""
}

func (c *cursor) record(e event) {
	e.N = len(c.events)
	c.events = append(c.events, e)
	c.fresh = append(c.fresh, e)
	c.pos = len(c.events)
}

func (c *cursor) now() int64 {
	if e, ok := c.expect("now", "cleat_now"); ok {
		return e.Ms
	}
	if c.failure != "" || c.suspended { // a read, not refused after a suspension, and not recorded
		return c.nowMs()
	}
	ms := c.nowMs()
	c.record(event{Type: "now", Ms: ms})
	return ms
}

func (c *cursor) sleep(d int64) uint64 {
	if c.suspended || c.failure != "" {
		return uint64(d) | suspendSleep
	}
	if e, ok := c.expect("sleep", "cleat_sleep"); ok {
		if c.peekType() == "timer_fired" {
			c.pos++
			return uint64(e.DurationMs)
		}
		c.suspended, c.waiting = true, &waitState{TimerAtMs: e.WakeAtMs}
		return uint64(e.DurationMs) | suspendSleep
	}
	if c.failure != "" {
		return uint64(d) | suspendSleep
	}
	wake := c.nowMs() + d
	c.record(event{Type: "sleep", DurationMs: d, WakeAtMs: wake})
	c.suspended, c.waiting = true, &waitState{TimerAtMs: wake}
	return uint64(d) | suspendSleep
}

func (c *cursor) delivered() map[int]bool {
	m := map[int]bool{}
	for _, e := range c.events {
		if e.Type == "signal_delivered" {
			m[e.SignalSeq] = true
		}
	}
	return m
}

func (c *cursor) takeSignal(names []string) (signalRec, bool) {
	done := c.delivered()
	for _, sg := range c.inbox {
		if done[sg.Seq] {
			continue
		}
		for _, n := range names {
			if sg.Name == n {
				return sg, true
			}
		}
	}
	return signalRec{}, false
}

// awaitSignals returns the result and whether the call suspended.
func (c *cursor) awaitSignals(names []string, timeoutMs int64) (awaitResult, bool) {
	if c.suspended || c.failure != "" {
		return awaitResult{}, true
	}
	if e, ok := c.expect("await", "cleat_await_signals"); ok {
		switch c.peekType() {
		case "signal_delivered":
			d := c.events[c.pos]
			c.pos++
			return awaitResult{Name: d.Name, Payload: d.Payload, Delivered: true}, false
		case "await_timed_out":
			c.pos++
			return awaitResult{TimedOut: true}, false
		}
		if sg, ok := c.takeSignal(e.Names); ok {
			c.record(event{Type: "signal_delivered", Name: sg.Name, Payload: sg.Payload, SignalSeq: sg.Seq})
			return awaitResult{Name: sg.Name, Payload: sg.Payload, Delivered: true}, false
		}
		// Restore the wait from the recorded event, never from the clock.
		c.suspended, c.waiting = true, &waitState{Names: e.Names, DeadlineMs: e.DeadlineMs}
		return awaitResult{}, true
	}
	if c.failure != "" {
		return awaitResult{}, true
	}
	now := c.nowMs()
	c.record(event{Type: "await", Names: names, DeadlineMs: now + timeoutMs})
	if sg, ok := c.takeSignal(names); ok {
		c.record(event{Type: "signal_delivered", Name: sg.Name, Payload: sg.Payload, SignalSeq: sg.Seq})
		return awaitResult{Name: sg.Name, Payload: sg.Payload, Delivered: true}, false
	}
	if timeoutMs <= 0 { // do not wait: report timedOut at once, recorded
		c.record(event{Type: "await_timed_out"})
		return awaitResult{TimedOut: true}, false
	}
	c.suspended, c.waiting = true, &waitState{Names: names, DeadlineMs: now + timeoutMs}
	return awaitResult{}, true
}
