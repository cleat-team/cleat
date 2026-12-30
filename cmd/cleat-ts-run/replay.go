// Replay recording for cleat-ts-run (cleat#5322): the runner half of packages/cleat-ts/testing.ts's ReplayRecorder.
//
// WHY THIS IS GO. Go's harness (cleat/cleattest) records a host call's key and result inside the call. A TypeScript test
// cannot: testing.ts execFileSyncs this binary, and no TypeScript code ever sees a request or a response -- the
// scriptedCaller below discards the request, and the envelope carries neither. So the runner records and replays, and
// testing.ts only carries the history between two runs as JSON.
//
// WHAT IS KEYED. Two seams only, because they are the two places a request reaches this process:
//
//   - engine.ServiceCaller.Call: every durable call, retry, heartbeat and intent, AND send and schedule_invoke (which
//     reach callService from fire-and-forget goroutines the engine does not join). Key: Go's
//     "DurableCall|<service>|<operation>|<request>" (cleat/cleattest/cleattest.go:908).
//   - the scripted Fetcher. Key: "Fetch|<method>|<url>|<headersJSON>|<body>". Go's harness has no fetch family.
//
// The rules are Go's: a hit returns the recorded result or error and runs nothing; a miss counts a divergence and runs
// the live call; a record is never consumed; order is never checked; recording happens after the live call, so an
// error is recorded as well.
//
// NOT RECORDED, and why: sleep, now, random, version, uuid, defer, continue-as-new and side effects are answered by the
// engine itself with no runner object on the path; signals, children, promises and locks reach this process only as
// engine STORE methods (stores.go, stores_locks.go), not one per host call, so keying them would invent families Go
// does not have; and a scripted plugin call is out of scope for this change (its closure in stores_plugins.go could be
// wrapped the way the fetcher is, and is not).
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/cleat-team/cleat/engine"
)

// hostCallRecord is one recorded call. It is Go's cleattest.RecordedCall, with the error as text because the history
// crosses a process boundary as JSON.
type hostCallRecord struct {
	Function string  `json:"function"`
	Key      string  `json:"key"`
	Response string  `json:"response"`
	Error    *string `json:"error,omitempty"`
}

// replayTape records and replays. A nil *replayTape is a run with neither flag: do just calls live.
type replayTape struct {
	mu                           sync.Mutex
	recording, replaying, frozen bool
	history                      []hostCallRecord // replay: what to answer from
	recorded                     []hostCallRecord // record: what was seen
	divergence                   int
}

func newRecordingTape() *replayTape { return &replayTape{recording: true} }

func newReplayTape(history []hostCallRecord) *replayTape {
	return &replayTape{replaying: true, history: history}
}

// do is the one seam. See the package comment for the rules.
func (t *replayTape) do(function, key string, live func() (string, error)) (string, error) {
	if t == nil {
		return live()
	}
	t.mu.Lock()
	if t.frozen || (!t.recording && !t.replaying) {
		t.mu.Unlock()
		return live()
	}
	if t.replaying {
		for _, r := range t.history {
			if r.Function == function && r.Key == key {
				t.mu.Unlock()
				if r.Error != nil {
					return "", errors.New(*r.Error)
				}
				return r.Response, nil
			}
		}
		t.divergence++
		t.mu.Unlock()
		return live()
	}
	t.mu.Unlock()

	resp, err := live()

	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.frozen { // a goroutine that finishes after Execute returned must not change the snapshot
		rec := hostCallRecord{Function: function, Key: key, Response: resp}
		if err != nil {
			msg := err.Error()
			rec.Error = &msg
			rec.Response = ""
		}
		t.recorded = append(t.recorded, rec)
	}
	return resp, err
}

// freeze ends the run's recording and returns its snapshot. The slice is NEVER nil: a workflow that made no call
// records `[]`, because `null` is what a nil slice marshals to and the recorder reads that as "no recording".
func (t *replayTape) freeze() ([]hostCallRecord, int) {
	if t == nil {
		return nil, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.frozen = true
	out := make([]hostCallRecord, len(t.recorded))
	copy(out, t.recorded)
	return out, t.divergence
}

// activeTape is read by scriptedFetcher.Fetch. storeFactory(path) (registry.go) has no channel for a per-run object,
// so the fetch store reaches the run's tape through this package variable; main sets it before the engine is built.
// Tests that set it reset it in t.Cleanup, and none runs in parallel.
var activeTape *replayTape

// replayCaller records or replays every durable call. It adds only Call, as stubbedCaller and scriptedCaller do, so it
// hides no optional interface of the caller it wraps.
type replayCaller struct {
	inner engine.ServiceCaller
	tape  *replayTape
}

func (c replayCaller) Call(ctx context.Context, service, operation, request string) (string, error) {
	return c.tape.do("DurableCall", "DurableCall|"+service+"|"+operation+"|"+request, func() (string, error) {
		return c.inner.Call(ctx, service, operation, request)
	})
}

// fetchKey is the replay key of one fetch.
func fetchKey(method, url, headersJSON, body string) string {
	return "Fetch|" + method + "|" + url + "|" + headersJSON + "|" + body
}

// loadReplay reads the -replay file: a JSON ARRAY of records. `null` is refused, not read as an empty history, because
// json.Unmarshal turns it into a nil slice without complaint and a replay against nothing would then report every call
// as a divergence for a reason nobody chose.
func loadReplay(path string) ([]hostCallRecord, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading the replay file: %w", err)
	}
	if !bytes.HasPrefix(bytes.TrimSpace(b), []byte("[")) {
		return nil, fmt.Errorf("the replay file is not a JSON array of records")
	}
	var out []hostCallRecord
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("the replay file is not a JSON array of records: %w", err)
	}
	for i, r := range out {
		if r.Function == "" || r.Key == "" {
			return nil, fmt.Errorf("replay record %d has an empty function or key", i)
		}
	}
	return out, nil
}

// checkReplayFlags refuses -record together with -replay: one run is either the recording or the replay.
func checkReplayFlags(record bool, replayPath string) error {
	if record && replayPath != "" {
		return errors.New("-record and -replay are exclusive: one run is the recording or the replay, not both")
	}
	return nil
}

// checkFetchAttempted refuses a recording or replay in which the workflow tried to fetch with no fetch script. With no
// script the engine installs no Fetcher and refuses cleat_fetch before any Fetcher is consulted (engine/lifecycle.go), so
// the attempt is an EventTypeFetch event that never reached the tape: nothing was recorded, and a replay could never hit
// a recorded fetch. Left alone, a changed fetch URL would read as divergence 0.
//
// It is checked AFTER the run, on what the workflow did, and not before it on what the history holds: a replay whose
// workflow no longer fetches has made no call to diverge, as in Go, and refusing it would be stricter than Go.
func checkFetchAttempted(history []engine.EventRecord, haveFetchScript bool) error {
	if haveFetchScript {
		return nil
	}
	for _, ev := range history {
		if ev.EventType == engine.EventTypeFetch {
			return fmt.Errorf("the workflow fetched %s %s but this run has no -script fetch=<file>, so no Fetcher was "+
				"installed: the fetch was refused before it could be recorded or checked", ev.FetchMethod, ev.FetchURL)
		}
	}
	return nil
}

// hasScript reports whether `-script <name>=...` was given.
func hasScript(pairs []string, name string) bool {
	for _, p := range pairs {
		if len(p) > len(name) && p[:len(name)+1] == name+"=" {
			return true
		}
	}
	return false
}
