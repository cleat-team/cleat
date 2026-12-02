package engine

// cleat#4535: an operator's admin_action row (re_replay, force_fail, resolve-step) is invisible to the guest.
//
// The property: replay a history once as the engine wrote it and once with audit rows inserted at EVERY position (including the end and the front), and
// with a force_fail + re_replay pair, and with two rows at different positions. The guest-visible transcript must be identical: every answer, every
// recorded row (its Step compared as the guest's step, because the record of a call made after an operator row legitimately sits further along), every
// idempotency key, and Now()/Random between rows.
//
// Each case is a script of host calls made directly on an execSession, as the golden runners do. The history is written by the engine (the script runs
// fresh first); the only literals are the audit rows, built through the store's own constructor.

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

const opT = awaitT // the engine's clock; audit rows are stamped far later

func opAuditRow(op string, step int) EventRecord {
	rec := adminForce{action: op, operator: "op"}.auditEvent(step)
	rec.Op = op
	rec.TimestampMs = opT + 10*3600*1000 // the operator's wall clock, hours after the failure
	return rec
}

// opInsertions says where audit rows go: before original row `at`, in order.
type opInsertion struct {
	at int
	op string
}

// opWithAudits returns the history with the rows inserted, Steps renumbered densely, and the raw indices of the inserted rows.
func opWithAudits(h []EventRecord, ins []opInsertion) ([]EventRecord, map[int]bool) {
	var out []EventRecord
	inserted := map[int]bool{}
	for q := 0; q <= len(h); q++ {
		for _, in := range ins {
			if in.at == q {
				inserted[len(out)] = true
				out = append(out, opAuditRow(in.op, len(out)))
			}
		}
		if q < len(h) {
			r := h[q]
			r.Step = len(out)
			out = append(out, r)
		}
	}
	return out, inserted
}

type opWorld struct {
	cancelFlipAfter int // PollCancellation answers true from the nth store read on (1-based); 0 = never
	cancelReads     int
	signals         map[string][]SignalDelivery
}

func (w *opWorld) DeliverSignal(context.Context, string, string, string) error { return nil }
func (w *opWorld) PollSignal(_ context.Context, _ string, name string) (SignalDelivery, bool, error) {
	if d := w.signals[name]; len(d) > 0 {
		return d[0], true, nil
	}
	return SignalDelivery{}, false, nil
}
func (w *opWorld) ConsumeSignal(context.Context, string, int64) error { return nil }
func (w *opWorld) PollCancellation(context.Context, string) (bool, string, error) {
	w.cancelReads++
	return w.cancelFlipAfter > 0 && w.cancelReads >= w.cancelFlipAfter, "operator asked", nil
}

func opSession(hist []EventRecord, w *opWorld, caller ServiceCaller) *execSession {
	eng := NewEngine(nil, caller, WithClock(func() int64 { return opT }), WithWorkflowID("wf-4535"), WithSignalStore(w))
	return &execSession{
		engine: eng, workflowID: "wf-4535", nowMs: opT, deferrals: map[string]string{}, queryState: map[string]string{},
		isReplay: len(hist) > 0, history: append([]EventRecord(nil), hist...),
	}
}

// opScript runs host calls on s and returns what the guest saw, one entry per observation.
type opScript func(ctx context.Context, s *execSession) []string

func opCall(ctx context.Context, s *execSession, tag string) string {
	buf := make([]byte, 256)
	res := s.DurableCall(contextWithRawMemBuf(ctx, buf), nil, "svc", tag, `{}`, 0, 256)
	n := 0
	for n < len(buf) && buf[n] != 0 {
		n++
	}
	return fmt.Sprintf("call %s -> %#x %q", tag, res, buf[:n])
}

func opPoll(ctx context.Context, s *execSession) string {
	buf := make([]byte, 64)
	res := s.PollCancellation(contextWithRawMemBuf(ctx, buf), nil, 0, 64)
	return fmt.Sprintf("poll -> %#x", res)
}

func opScripts() map[string]opScript {
	return map[string]opScript{
		"call_random_call_now": func(ctx context.Context, s *execSession) []string {
			out := []string{}
			out = append(out, opCall(ctx, s, "A"), fmt.Sprintf("rand %d now %d", s.Random(ctx), s.Now(ctx)))
			out = append(out, opCall(ctx, s, "B"), fmt.Sprintf("rand %d now %d", s.Random(ctx), s.Now(ctx)))
			out = append(out, opCall(ctx, s, "C"), fmt.Sprintf("rand %d now %d", s.Random(ctx), s.Now(ctx)))
			return out
		},
		// cleat#4535 T1 (the readers beyond a plain call): a retried call, a side effect and a no-wait poll, each followed by a call, so a look-ahead or an
		// identity read at that record's own site sees an audit row at every position.
		"retried_call_then_call": func(ctx context.Context, s *execSession) []string {
			buf := make([]byte, 256)
			res := s.DurableCallWithRetry(contextWithRawMemBuf(ctx, buf), nil, "svc", "op", `{}`, 3, 1, 100, 1, `[]`, 0, 256)
			return []string{fmt.Sprintf("retry -> %#x", res), opCall(ctx, s, "B"), fmt.Sprintf("rand %d now %d", s.Random(ctx), s.Now(ctx))}
		},
		"side_effect_then_call": func(ctx context.Context, s *execSession) []string {
			buf := make([]byte, 256)
			res := s.SideEffect(contextWithRawMemBuf(ctx, buf), nil, "computed", 0, 256)
			return []string{fmt.Sprintf("side_effect -> %#x", res), opCall(ctx, s, "B"), fmt.Sprintf("rand %d now %d", s.Random(ctx), s.Now(ctx))}
		},
		"poll_then_call_then_poll": func(ctx context.Context, s *execSession) []string {
			return []string{opPoll(ctx, s), opCall(ctx, s, "B"), opPoll(ctx, s), fmt.Sprintf("now %d", s.Now(ctx))}
		},
		"await_signals_then_call": func(ctx context.Context, s *execSession) []string {
			buf := make([]byte, 600)
			res := s.DurableAwaitSignals(contextWithRawMemBuf(ctx, buf), nil, `["go"]`, 3_600_000, 0, 200, 256, 200)
			nameLen, payLen, timedOut, errCode := decodeAwaitSignalsResultGuest(res)
			out := []string{fmt.Sprintf("await -> sentinel=%v name=%q pay=%q timedOut=%v err=%d", res == callSuspendSentinel, buf[:nameLen], buf[256:256+payLen], timedOut, errCode)}
			if res != callSuspendSentinel {
				out = append(out, opCall(ctx, s, "B"))
			}
			return out
		},
	}
}

// opTranscript replays script against hist and returns the guest-visible transcript. inserted are the raw indices of audit rows in hist; they are folded
// out of every position the transcript prints, and a position that lands ON one is a failure (a record cannot sit on the operator's row).
func opTranscript(t *testing.T, name string, hist []EventRecord, inserted map[int]bool, w *opWorld, script opScript) string {
	t.Helper()
	caller := newRecordingCaller()
	s := opSession(hist, w, caller)
	ctx := context.Background()
	if !s.skipOperatorAuditRows(ctx) {
		t.Fatalf("%s: the session-start skip asked to quit", name)
	}
	before := len(s.history)
	seen := script(ctx, s)
	guest := func(raw int) int {
		if inserted[raw] {
			t.Errorf("%s: a recorded Step is %d, which is an operator row's index", name, raw)
		}
		n := 0
		for i := range inserted {
			if i < raw {
				n++
			}
		}
		return raw - n
	}
	var rows []string
	for _, r := range s.history[before:] {
		rows = append(rows, fmt.Sprintf("%s/g%d/%s.%s", r.EventType, guest(r.Step), r.Service, r.Op))
	}
	keys := append([]string(nil), caller.keys...)
	return strings.Join(seen, "\n") + "\nrecorded: " + strings.Join(rows, " ") + "\nkeys: " + strings.Join(keys, " ") + fmt.Sprintf("\nviolations: %v", s.stepViolations)
}

// The engine writes the history: the script's first two calls (or its suspended await) run fresh against an empty history.
func opHistory(t *testing.T, name string, w *opWorld, script opScript, calls int) []EventRecord {
	t.Helper()
	s := opSession(nil, w, newRecordingCaller())
	ctx := context.Background()
	switch name {
	case "await_signals_then_call", "retried_call_then_call", "side_effect_then_call", "poll_then_call_then_poll":
		script(ctx, s)
	default:
		for _, tag := range []string{"A", "B"}[:calls] {
			opCall(ctx, s, tag)
		}
	}
	return s.history
}

func TestAnOperatorAuditRowAtAnyPositionLeavesTheGuestsTranscriptUnchanged(t *testing.T) {
	for name, script := range opScripts() {
		t.Run(name, func(t *testing.T) {
			world := func() *opWorld {
				if name == "await_signals_then_call" {
					return &opWorld{signals: map[string][]SignalDelivery{"go": {{ID: 1, Payload: `"x"`}}}}
				}
				return &opWorld{}
			}
			// the history is written against a world where the signal has not arrived: the run suspended in the await
			base := opHistory(t, name, &opWorld{}, script, 2)
			want := opTranscript(t, name+"/H", base, nil, world(), script)
			if name == "await_signals_then_call" && !strings.Contains(want, "name=\"go\"") {
				t.Fatalf("control: the unmodified history did not deliver the signal:\n%s", want)
			}
			var cases []struct {
				label string
				ins   []opInsertion
			}
			for p := 0; p <= len(base); p++ {
				cases = append(cases,
					struct {
						label string
						ins   []opInsertion
					}{fmt.Sprintf("re_replay before row %d", p), []opInsertion{{p, adminActionReReplay}}},
					struct {
						label string
						ins   []opInsertion
					}{fmt.Sprintf("force_fail+re_replay before row %d", p), []opInsertion{{p, adminActionForceFail}, {p, adminActionReReplay}}})
				for q := p + 1; q <= len(base); q++ {
					cases = append(cases, struct {
						label string
						ins   []opInsertion
					}{fmt.Sprintf("re_replay before %d and before %d", p, q), []opInsertion{{p, adminActionReReplay}, {q, adminActionReReplay}}})
				}
			}
			for _, c := range cases {
				h, inserted := opWithAudits(base, c.ins)
				if got := opTranscript(t, name+"/"+c.label, h, inserted, world(), script); got != want {
					t.Errorf("%s, %s: the guest saw something different once an operator row was in the history.\nwithout:\n%s\nwith:\n%s", name, c.label, want, got)
				}
			}
		})
	}
}
