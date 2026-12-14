//go:build cgo && stubtier

package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The loop is one goroutine that runs attempts and the timer scan, so a scan
// never races an attempt. There are no pools, leases or residency.
type loop struct {
	s     *store
	h     *host
	poll  time.Duration
	trace string // STUB_TIER_TRACE: a file the suite's runner reads
	trMu  sync.Mutex
	retry []string // runs whose claim or commit failed to journal; loop goroutine only
}

func (l *loop) run(ctx context.Context) {
	l.s.recoverQueue()
	t := time.NewTicker(l.poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.s.wake:
		case <-t.C:
			l.requeueRetries()
			l.scanTimers()
		}
		for id, ok := l.s.pop(); ok; id, ok = l.s.pop() {
			l.execute(id)
		}
	}
}

// requeueRetries puts back, once per tick, the runs whose journal write failed
// recoverably (a poisoned journal exits the process instead, and startup
// recovery resumes everything). Retrying on the tick rather than at once keeps a
// persistent failure from spinning.
func (l *loop) requeueRetries() {
	if len(l.retry) == 0 {
		return
	}
	l.s.mu.Lock()
	for _, id := range l.retry {
		l.s.enqueueLocked(id)
	}
	l.s.mu.Unlock()
	l.retry = nil
}

// scanTimers fires due timers and signal deadlines, once per wait: the
// projection clears the wait when the event is applied.
func (l *loop) scanTimers() {
	now := time.Now().UnixMilli()
	var wake []string
	err := l.s.txn(func() ([]record, error) {
		var recs []record
		for _, id := range l.s.order {
			r := l.s.runs[id]
			if r.Status != stReady || r.Waiting == nil {
				continue
			}
			switch {
			case r.Waiting.TimerAtMs > 0 && r.Waiting.TimerAtMs <= now:
				recs = append(recs, mkrec("run_event", eventData{id, event{N: len(r.Events), Type: "timer_fired"}}))
				wake = append(wake, id)
			case len(r.Waiting.Names) > 0:
				if matchesAny(r.Waiting.Names, undelivered(r)) {
					wake = append(wake, id) // a signal beat the deadline: nothing to append
				} else if r.Waiting.DeadlineMs <= now {
					recs = append(recs, mkrec("run_event", eventData{id, event{N: len(r.Events), Type: "await_timed_out"}}))
					wake = append(wake, id)
				}
			}
		}
		return recs, nil
	})
	if err != nil {
		slog.Error("timer scan", "err", err)
		return
	}
	l.s.mu.Lock()
	for _, id := range wake {
		l.s.enqueueLocked(id)
	}
	l.s.mu.Unlock()
}

func (l *loop) execute(id string) {
	snap, sha, ok, retry := l.claim(id)
	if retry {
		l.retry = append(l.retry, id)
	}
	if !ok {
		return
	}
	wasm, err := os.ReadFile(filepath.Join(l.s.dir, "wasm", sha+".wasm"))
	var out attemptOutcome
	if err != nil {
		out = attemptOutcome{kind: outFailed, err: "wasm blob: " + err.Error()}
	} else {
		out = l.h.runAttempt(sha, wasm, snap)
	}
	if l.commit(id, out) {
		l.traceAttempt(id, snap, out)
	} else {
		// The attempt is lost, as an interrupted commit loses it; the run is
		// still running in the projection, so claim runs it again.
		l.retry = append(l.retry, id)
	}
}

// claim marks a run running and snapshots what the attempt needs. It reports
// false when the run is terminal or owed nothing.
func (l *loop) claim(id string) (snap runSnapshot, sha string, claimed, retry bool) {
	err := l.s.txn(func() ([]record, error) {
		r := l.s.runs[id]
		if r == nil || r.Status == stDone || r.Status == stFailed {
			return nil, nil
		}
		if r.Status == stReady && !r.WakeDue && !(r.Waiting != nil && matchesAny(r.Waiting.Names, undelivered(r))) {
			return nil, nil
		}
		claimed = true
		sha = l.s.defs[r.Tenant+"\x00"+r.Name].SHA
		snap = runSnapshot{ID: id, Entry: r.Entry, Input: r.Input,
			Events: append([]event(nil), r.Events...), Inbox: append([]signalRec(nil), r.Inbox...)}
		return []record{mkrec("run_state", stateData{RunID: id, Status: stRun})}, nil
	})
	if err != nil {
		slog.Error("claim", "run", id, "err", err)
		return snap, sha, false, true
	}
	return snap, sha, claimed, false
}

// commit is one transaction, so one journal line. An interrupted commit loses
// the whole attempt, which is then re-run from the previous committed history.
func (l *loop) commit(id string, out attemptOutcome) bool {
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	err := l.s.txnLocked(func() ([]record, error) {
		var recs []record
		r := l.s.runs[id]
		for i, e := range out.newEvents {
			e.N = len(r.Events) + i
			recs = append(recs, mkrec("run_event", eventData{id, e}))
		}
		st := stateData{RunID: id}
		switch out.kind {
		case outDone:
			st.Status, st.Result, st.Query, st.SetQuery = stDone, out.result, out.queryState, true
		case outFailed:
			st.Status, st.Error, st.ErrorCode = stFailed, out.err, "guest_error"
		default:
			st.Status, st.Waiting, st.Query, st.SetQuery = stReady, out.waiting, out.queryState, true
		}
		return append(recs, mkrec("run_state", st)), nil
	})
	if err != nil {
		slog.Error("commit", "run", id, "err", err)
		return false
	}
	// Re-read the LIVE inbox, not the attempt's snapshot: a signal appended
	// during the attempt is in it. The signal handler's own check runs under the
	// same mutex, so whichever of the two happens second sees the other's write.
	if r := l.s.runs[id]; r.Status == stReady && r.Waiting != nil && matchesAny(r.Waiting.Names, undelivered(r)) {
		l.s.enqueueLocked(id)
	}
	return true
}

func (l *loop) traceAttempt(id string, snap runSnapshot, out attemptOutcome) {
	if l.trace == "" {
		return
	}
	l.s.mu.Lock()
	r := l.s.runs[id]
	rec := map[string]any{"run": id, "def": r.Name, "attempt": r.Attempts,
		"outcome": [...]string{"done", "failed", "suspended"}[out.kind], "replayed_events": len(snap.Events)}
	l.s.mu.Unlock()
	b, _ := json.Marshal(rec)
	l.trMu.Lock()
	defer l.trMu.Unlock()
	f, err := os.OpenFile(l.trace, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}
