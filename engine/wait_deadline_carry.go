package engine

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strconv"
	"time"

	"github.com/tetratelabs/wazero/api"
)

// cleat#5050: a WaitForEvent's deadline across the event-cap continue-as-new.
//
// The event cap continues a run as a successor that restarts the guest from its original input, so a WaitForEvent whose timeout exceeds its time to
// the cap restarted its window at every continuation and never timed out. The predecessor now records the deadlines of the waits in flight on its own
// continue_as_new record (WaitDeadlinesOwed), the store writes them as a seed row at step 0 of the successor's own history (continue_as_new_seed.go),
// and the wait of the successor that is reached along the SAME RECORDED PATH takes the original deadline.
//
// This file writes no record and calls no step (TestTheWaitDeadlineCarryWritesNoRecord): the decision is stamped on the wait's claim by
// pluginCallForWait, which goes through the dispatcher like every other call.

const maxCarriedWaits = 32

// maxCarriedPathLen is the strict parse's upper bound on path_len: more than 80 times the default --max-quota-events.
const maxCarriedPathLen = 1 << 22

// carriedWait is one entry of a seed: the identity of a wait (plugin, function, signal names, sha256 of its claim input), its path (the count and digest of
// the visible records before its first claim) and its absolute deadline in the durable clock.
type carriedWait struct {
	Plugin      string `json:"plugin"`
	Function    string `json:"function"`
	Signals     string `json:"signals"`
	InputSHA256 string `json:"input_sha256"`
	PathSHA256  string `json:"path_sha256"`
	PathLen     int    `json:"path_len"`
	DeadlineMs  int64  `json:"deadline_ms"`

	missLogged bool // never serialised: the different-path Info line was logged for this entry in this execution
}

type waitDeadlineCarry struct {
	V     int           `json:"v"`
	Waits []carriedWait `json:"waits"`
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// parseWaitDeadlineCarry is the strict parse of a seed's request: unknown fields refused, v == 1, 1 to maxCarriedWaits entries, 64-hex hashes,
// deadline_ms > 0 and 0 <= path_len <= maxCarriedPathLen. A value that does not parse carries nothing.
func parseWaitDeadlineCarry(s string) ([]carriedWait, bool) {
	var c waitDeadlineCarry
	if !strictJSONDecode([]byte(s), &c) || c.V != 1 || len(c.Waits) < 1 || len(c.Waits) > maxCarriedWaits {
		return nil, false
	}
	for _, w := range c.Waits {
		if !isHex64(w.InputSHA256) || !isHex64(w.PathSHA256) || w.DeadlineMs <= 0 || w.PathLen < 0 || w.PathLen > maxCarriedPathLen {
			return nil, false
		}
	}
	return c.Waits, true
}

func inputDigest(inputJSON string) string {
	h := sha256.Sum256([]byte(inputJSON))
	return hex.EncodeToString(h[:])
}

func (w *carriedWait) sameIdentity(plugin, function, signals, inputSHA string) bool {
	return w.Plugin == plugin && w.Function == function && w.Signals == signals && w.InputSHA256 == inputSHA
}

// pathFieldsByType names, per event type, the EventRecord fields that identify a record on a path. They are the fields compaction keeps for that type
// (compaction.go's extractCompactionStateFrom arms), minus every field that differs between two executions of the same path: the step, timestamps and
// durations, ids (RunID, PromiseID, DeferID), attempt counts, defer-phase markers, and WaitDeadlinesOwed / WaitDeadlineMs, which a successor's records
// carry and a predecessor's do not. A type not listed contributes its type only. Keeping to what compaction keeps is what makes the digest of an
// expanded compacted history equal the digest of the live one.
//
// One id is projected anyway, and not through this table: the RunID of a recorded signal_workflow send is its TARGET (signaller.go), and two sends that
// differ only in whom they signalled are two different paths. A guest could otherwise choose between two pre-existing runs, send the same signal and
// payload to either with the same outcome, and enter a different WaitForEvent site on each with identical claim arguments, so the second wait would take
// the deadline the first run owed (cleat#5066). pathTargets decides what the projection carries for it.
//
// A send to the run's OWN id projects as "self": the successor is a new run, so the same send replayed there names a different id.
// A send to an EARLIER run of the own chain projects as external: cleat#4340 delivers it to the successor, but the session knows only its own id.
var pathFieldsByType = map[EventType][]string{
	EventTypeCall:                  {"Service", "Op", "Request", "Response", "Err", "ErrNonRetryable", "ErrCode", "RetriesExhausted", "ResolvedBy"},
	EventTypeCallAttemptFailed:     {"Service", "Op", "Err"},
	EventTypeCallRetryRefused:      {"Service", "Op"},
	EventTypeAwaitSignals:          {"SignalNames"},
	EventTypeSignalReceived:        {"SignalName", "SignalPayload", "Service", "Op", "Response", "Caller"},
	EventTypeDefer:                 {"DeferDescription"},
	EventTypeChildWorkflow:         {"ChildName", "ChildInput", "ParentClosePolicy"},
	EventTypeAwaitChild:            {"Response", "Err"},
	EventTypeContinueAsNew:         {"NewInput", "NewVersion"},
	EventTypeHeartbeat:             {"Service", "Op"},
	EventTypeAwaitAllChildren:      {"Response", "Request"},
	EventTypePluginCall:            {"PluginName", "PluginFunc", "PluginInput", "PluginOutput", "PluginError"},
	EventTypeCreatePromise:         {"PromiseName", "Err"},
	EventTypePromiseResolved:       {"PromiseResult", "Err", "FirstRead", "Service", "Op"},
	EventTypePromiseRejected:       {"PromiseError", "Err", "FirstRead", "Service", "Op"},
	EventTypeUpdateHandler:         {"UpdateHandlerName"},
	EventTypeUpdateReceived:        {"UpdateHandlerName", "UpdatePayload", "UpdateInterruptsWait", "Caller"},
	EventTypeUpdateCompleted:       {"UpdateHandlerName", "UpdateResponse", "UpdateError"},
	EventTypeCancellationObserved:  {"Response", "CancelPollOrdinal"},
	EventTypeAwaitAnyChild:         {"Request", "Response"},
	EventTypePollChild:             {"Request", "Response"},
	EventTypeStateMutation:         {"StateKey", "StateValue", "StateDelta", "StateOp", "StateKeys"},
	EventTypeRunDetached:           {"DetachedName", "DetachedInput", "Err"},
	EventTypeDurableLog:            {"Message", "LogLevel"},
	EventTypeFetch:                 {"FetchMethod", "FetchURL", "FetchHeaders", "FetchBody", "FetchResponse", "Err"},
	EventTypeSideEffect:            {"SideEffectResult"},
	EventTypeAcquireLock:           {"LockKey", "LockTTLMs", "LockAcquired"},
	EventTypeReleaseLock:           {"LockKey"},
	EventTypeScopeAcquired:         {"ScopeKey"},
	EventTypePluginCallStreamChunk: {"PluginName", "PluginFunc", "PluginInput", "PluginOutput", "PluginError", "StreamChunkIndex", "StreamFinish", "StreamErrCode", "StreamData"},
	EventTypeDurableSend:           {"Service", "Op", "Request"},
	EventTypeDurableScheduleInvoke: {"Service", "Op", "Request", "DurationMs"},
	EventTypeScheduleCron:          {"CronWorkflowName", "CronExpr", "CronTimezone", "CronInput", "CronScheduleID", "CronResult", "Err"},
	EventTypeDeleteCron:            {"CronWorkflowName", "CronExpr", "CronTimezone", "CronInput", "CronScheduleID", "CronResult", "Err"},
	EventTypeListCrons:             {"CronWorkflowName", "CronExpr", "CronTimezone", "CronInput", "CronScheduleID", "CronResult", "Err"},
}

// pathRecordOf is the time-free projection of one record: its type plus the fields pathFieldsByType names for it, as a canonical JSON object. target is
// the send target pathTargets resolved for the record ("" for every record that is not a signal_workflow send), and adds the one key "Target"; a record
// that passes "" projects exactly as it did before targets were projected, so a path with no send keeps its digest.
func pathRecordOf(rec *EventRecord, target string) []byte {
	m := map[string]any{"type": string(rec.EventType)}
	v := reflect.ValueOf(rec).Elem()
	for _, name := range pathFieldsByType[rec.EventType] {
		f := v.FieldByName(name)
		if f.IsValid() && !f.IsZero() {
			m[name] = f.Interface()
		}
	}
	if target != "" {
		m["Target"] = target
	}
	b, _ := json.Marshal(m) // map keys are sorted: canonical
	return b
}

// mintedRunID is the run id a record brings into existence on this path: a child workflow's RunID, or a detached run's DetachedRunID. Every other record
// type that carries a RunID (await_child, signal sends) refers to a run, it does not mint one.
func mintedRunID(rec *EventRecord) string {
	switch rec.EventType {
	case EventTypeChildWorkflow:
		return rec.RunID
	case EventTypeRunDetached:
		return rec.DetachedRunID
	}
	return ""
}

// pathTargets resolves, for each signal_workflow send in records, the target its projection carries, keyed by the record's index. A target this path
// minted itself (a child it started, a detached run) is a run-local handle: two executions of one path mint different ids for the same logical target,
// so it projects as its origin, "local:<n>", where n is the number of VISIBLE records before the one that minted it (an operator audit row, the seed
// included, is not counted, because a successor's history starts with one and a predecessor's does not). Any other target was not minted here and
// already existed, so it is external and projects as itself, "ext:<run id>". A send to self (the id of the run whose path this is) projects as "self",
// because the id of the predecessor's run and of its successor's differ. A send recorded before the id was minted is external by construction: the
// single pass has not met the mint yet. self "" (a session with no run id) matches nothing.
func pathTargets(records []EventRecord, self string) map[int]string {
	var out map[int]string
	var minted map[string]int
	visible := 0
	for i := range records {
		rec := &records[i]
		if isOperatorAuditRow(rec) {
			continue
		}
		if id := mintedRunID(rec); id != "" {
			if minted == nil {
				minted = map[string]int{}
			}
			if _, seen := minted[id]; !seen {
				minted[id] = visible
			}
		}
		if rec.EventType == EventTypeSignalReceived && rec.Service == SignalEventService && rec.Op == SignalOpSend && rec.RunID != "" {
			if out == nil {
				out = map[int]string{}
			}
			if n, ok := minted[rec.RunID]; ok {
				out[i] = "local:" + strconv.Itoa(n)
			} else if self != "" && rec.RunID == self {
				out[i] = "self"
			} else {
				out[i] = "ext:" + rec.RunID
			}
		}
		visible++
	}
	return out
}

// waitPathDigestFor is sha256 over the length-framed projection of every VISIBLE record (an operator audit row, the seed included, is not visible). self is the
// id of the run whose path this is (s.workflowID), which a send to itself projects as; "" for a path with no run.
func waitPathDigestFor(records []EventRecord, self string) string {
	h := sha256.New()
	var lenBuf [8]byte
	targets := pathTargets(records, self)
	for i := range records {
		if isOperatorAuditRow(&records[i]) {
			continue
		}
		b := pathRecordOf(&records[i], targets[i])
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(b)))
		h.Write(lenBuf[:])
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// visibleAtFrontier counts the visible (non audit) records in s.history[:s.stepCount]. It takes no argument: it answers only for the current frontier, so
// the count of an older step cannot be asked for (stepCount only increases within an execution). The cursor moves forward only.
func (s *execSession) visibleAtFrontier() int {
	end := s.stepCount
	if end > len(s.history) {
		end = len(s.history)
	}
	if end < s.visCursor { // a history swapped under the session: start again
		s.visCursor, s.visCount = 0, 0
	}
	for ; s.visCursor < end; s.visCursor++ {
		if !isOperatorAuditRow(&s.history[s.visCursor]) {
			s.visCount++
		}
	}
	return s.visCount
}

// pathDigestAt is the one-shot digest a wait computes at a claim, counting the records it projected in the test seam.
func (s *execSession) pathDigestAt(n int) string {
	if n > len(s.history) {
		n = len(s.history)
	}
	s.pathProjections += n
	return waitPathDigestFor(s.history[:n], s.workflowID)
}

// inFlightWait is one WaitForEvent call that has not returned, or has yielded to an update handler and not resumed.
type inFlightWait struct {
	carriedWait       // DeadlineMs is the EFFECTIVE deadline; PathLen is captured at first registration and never recomputed
	stampMs     int64 // the carried deadline this call took (written on every claim), 0 = took nothing
	startStep   int   // s.stepCount at first registration; PathLen is the visible count of history[:startStep], taken at the same moment
	bounded     bool  // stampMs > 0: every slice of this call, before and after a yield, is bounded by DeadlineMs
	yielded     bool
}

// beginWaitForEvent decides this call's deadline from the run's seed, the recorded claim stamp and the recorded path, and registers the call. It writes
// no record. resumedDeadlineMs is a resumed call's original absolute deadline, 0 for a first call.
func (s *execSession) beginWaitForEvent(plugin, function, inputJSON, signals string, timeoutMs, resumedDeadlineMs int64) *inFlightWait {
	if resumedDeadlineMs != 0 {
		return s.resumeWaitForEvent(plugin, function, inputJSON, signals, resumedDeadlineMs)
	}
	own := saturatingDeadlineMs(s.nowMs, timeoutMs) // saturates rather than wraps negative for a timeout near 2^63 (cleat#5182)
	if timeoutMs <= 0 {
		return &inFlightWait{carriedWait: carriedWait{DeadlineMs: own}, startStep: -1}
	}
	inputSHA := inputDigest(inputJSON)
	var taken int64
	if j := s.nextVisible(s.stepCount); j < len(s.history) {
		// The wait's first claim is ALREADY RECORDED, and that record is the decision: its stamp is what the wait took, and 0 took nothing, whichever
		// build wrote it. The seed is not consulted.
		if rec := &s.history[j]; rec.EventType == EventTypePluginCall && rec.PluginName == plugin && rec.PluginFunc == function {
			if taken = rec.WaitDeadlineMs; taken > 0 {
				s.takeRolloverEntry(plugin, function, signals, inputSHA, taken)
			}
		}
	} else if len(s.rolloverWaits) > 0 {
		// The fresh frontier: identity and count first, then the digest.
		visible := s.visibleAtFrontier()
		var cands []int
		for i := range s.rolloverWaits {
			w := &s.rolloverWaits[i]
			if w.sameIdentity(plugin, function, signals, inputSHA) {
				if w.PathLen == visible {
					cands = append(cands, i)
				} else if !w.missLogged {
					w.missLogged = true
					s.engine.log().Info("a carried WaitForEvent deadline was not taken: the wait is reached after a different number of recorded steps than the run that owed it",
						"workflow_id", s.workflowID, "plugin", plugin, "function", function, "signals", signals, "owed_path_len", w.PathLen, "path_len", visible)
				}
			}
		}
		if len(cands) > 0 {
			p := s.pathDigestAt(s.stepCount)
			matched := false
			for _, i := range cands {
				if s.rolloverWaits[i].PathSHA256 == p {
					taken = s.rolloverWaits[i].DeadlineMs
					s.rolloverWaits = append(s.rolloverWaits[:i:i], s.rolloverWaits[i+1:]...)
					matched = true
					break
				}
			}
			if !matched {
				if w := &s.rolloverWaits[cands[0]]; !w.missLogged {
					w.missLogged = true
					s.engine.log().Info("a carried WaitForEvent deadline was not taken: the wait is reached along a different recorded path than the run that owed it",
						"workflow_id", s.workflowID, "plugin", plugin, "function", function, "signals", signals,
						"input_sha", inputSHA[:8], "owed_path", w.PathSHA256[:8], "path", p[:8])
				}
			}
		}
	}
	w := &inFlightWait{carriedWait: carriedWait{Plugin: plugin, Function: function, Signals: signals, InputSHA256: inputSHA}}
	if taken > 0 {
		w.stampMs, w.bounded = taken, true
		w.DeadlineMs = taken
		if own < taken {
			w.DeadlineMs = own
		}
	} else {
		w.DeadlineMs = own
	}
	w.startStep = s.stepCount
	w.PathLen = s.visibleAtFrontier()
	s.waitsInFlight = append(s.waitsInFlight, w)
	return w
}

// takeRolloverEntry removes from rolloverWaits one entry with this identity and deadline, preferring (when several qualify) the one whose path matches.
func (s *execSession) takeRolloverEntry(plugin, function, signals, inputSHA string, deadline int64) {
	var idx []int
	for i := range s.rolloverWaits {
		if w := &s.rolloverWaits[i]; w.sameIdentity(plugin, function, signals, inputSHA) && w.DeadlineMs == deadline {
			idx = append(idx, i)
		}
	}
	pick := -1
	switch {
	case len(idx) == 1:
		pick = idx[0]
	case len(idx) > 1:
		visible := s.visibleAtFrontier()
		var p string
		for _, i := range idx {
			if s.rolloverWaits[i].PathLen != visible {
				continue
			}
			if p == "" {
				p = s.pathDigestAt(s.stepCount)
			}
			if s.rolloverWaits[i].PathSHA256 == p {
				pick = i
				break
			}
		}
		if pick < 0 {
			pick = idx[0]
		}
	}
	if pick >= 0 {
		s.rolloverWaits = append(s.rolloverWaits[:pick:pick], s.rolloverWaits[pick+1:]...)
	}
}

// resumeWaitForEvent is beginWaitForEvent for a call resumed after an update: the same wait, with the provenance (bounded, stampMs, startStep, PathLen) of the
// entry that yielded.
func (s *execSession) resumeWaitForEvent(plugin, function, inputJSON, signals string, deadlineMs int64) *inFlightWait {
	inputSHA := inputDigest(inputJSON)
	for i := len(s.waitsInFlight) - 1; i >= 0; i-- {
		w := s.waitsInFlight[i]
		if w.yielded && w.sameIdentity(plugin, function, signals, inputSHA) && w.DeadlineMs == deadlineMs {
			w.yielded = false
			return w
		}
	}
	// No yielded entry (an older build's yield, or a replay that lost it): look at the claim this call makes next, as a first call does.
	var taken int64
	if j := s.nextVisible(s.stepCount); j < len(s.history) {
		if rec := &s.history[j]; rec.EventType == EventTypePluginCall && rec.PluginName == plugin && rec.PluginFunc == function {
			taken = rec.WaitDeadlineMs
		}
	}
	w := &inFlightWait{carriedWait: carriedWait{Plugin: plugin, Function: function, Signals: signals, InputSHA256: inputSHA, DeadlineMs: deadlineMs}}
	if taken > 0 {
		w.stampMs, w.bounded = taken, true
	} else {
		s.engine.log().Warn("a resumed WaitForEvent has no yielded entry; it carries no rollover deadline", "workflow_id", s.workflowID, "plugin", plugin, "function", function)
	}
	w.startStep = s.stepCount
	w.PathLen = s.visibleAtFrontier()
	s.waitsInFlight = append(s.waitsInFlight, w)
	return w
}

// endWaitForEvent drops the call from the in-flight list unless it yielded to an update handler.
func (s *execSession) endWaitForEvent(w *inFlightWait, r int64) {
	if w == nil || w.startStep < 0 {
		return
	}
	if byte((r>>8)&0xFF) == callErrorUpdatePending {
		w.yielded = true
		return
	}
	for i := range s.waitsInFlight {
		if s.waitsInFlight[i] == w {
			s.waitsInFlight = append(s.waitsInFlight[:i:i], s.waitsInFlight[i+1:]...)
			return
		}
	}
}

// waitDeadlinesToOwe is the JSON list of deadlines the successor is owed: the seed entries this run did not take, plus every wait in flight, each with the
// path it was reached along. "" when nothing is owed.
func (s *execSession) waitDeadlinesToOwe() string {
	var out []carriedWait
	out = append(out, s.rolloverWaits...)
	for _, w := range s.waitsInFlight {
		if w.startStep < 0 || w.DeadlineMs <= 0 {
			continue
		}
		e := w.carriedWait
		e.PathSHA256 = waitPathDigestFor(s.history[:w.startStep], s.workflowID)
		out = append(out, e)
	}
	type key struct {
		id      string
		path    string
		pathLen int
	}
	seen := map[key]int{}
	var dedup []carriedWait
	for _, e := range out {
		if e.PathLen > maxCarriedPathLen || e.PathLen < 0 {
			s.engine.log().Warn("a WaitForEvent's path is too long to carry; its successor keeps its own window", "workflow_id", s.workflowID, "path_len", e.PathLen)
			continue
		}
		k := key{e.Plugin + "\x00" + e.Function + "\x00" + e.Signals + "\x00" + e.InputSHA256, e.PathSHA256, e.PathLen}
		if i, ok := seen[k]; ok {
			dedup[i] = e // keep the in-flight entry
			continue
		}
		seen[k] = len(dedup)
		dedup = append(dedup, e)
	}
	if len(dedup) > maxCarriedWaits {
		s.engine.log().Warn("more WaitForEvent deadlines than a seed carries; the oldest are dropped", "workflow_id", s.workflowID, "waits", len(dedup))
		dedup = dedup[len(dedup)-maxCarriedWaits:]
	}
	if len(dedup) == 0 {
		return ""
	}
	b, err := json.Marshal(waitDeadlineCarry{V: 1, Waits: dedup})
	if err != nil {
		return ""
	}
	return string(b)
}

// bindCarriedWaits reads this run's seed from its own (possibly compaction-expanded) history. Pure: no store.
func (s *execSession) bindCarriedWaits(replayHistory []EventRecord) {
	s.rolloverWaits = carriedWaitsFrom(replayHistory)
	s.seedRows = 0
	if s.rolloverWaits != nil {
		s.seedRows = 1
	}
	s.engine.quotaExemptRows.Store(int64(s.seedRows)) // assigned, not added; atomic because flush.go reads it
}

// waitForEventCarried is the entry both imports run: it decides this call's deadline, runs the composite loop and keeps the in-flight list. It writes no
// record and calls no step.
func (s *execSession) waitForEventCarried(ctx context.Context, m api.Module, pluginName, functionName, inputJSON, signalNames string,
	timeoutMs, resumedDeadlineMs int64, startAttempt int, resumable bool, outPtr, outMaxLen uint32) int64 {
	w := s.beginWaitForEvent(pluginName, functionName, inputJSON, signalNames, timeoutMs, resumedDeadlineMs)
	var bound int64
	if w.bounded {
		bound = w.DeadlineMs
	}
	r := s.waitForEventLoop(ctx, m, pluginName, functionName, inputJSON, signalNames, timeoutMs, w.DeadlineMs, startAttempt, resumable, bound, w.stampMs, outPtr, outMaxLen)
	s.endWaitForEvent(w, r)
	return r
}

// carriedWaitBounded is carriedWait for a slice of a rollover-bound WaitForEvent ONLY; an update-only carry goes through carriedWait unchanged. It measures
// from the stamp the await row will actually persist, max(realNowMs, s.nowMs), the floor recordEvent applies, so the timeout, the live wake and the expiry
// test all read one number on live and on replay. expired: the carried deadline is at or before that stamp.
func (c *stepCtx) carriedWaitBounded(guestTimeoutMs int64) (timeoutMs, stampMs int64, until time.Time, expired bool) {
	carry := c.args.carry
	now := c.s.engine.realNowMs()
	if now < c.s.nowMs {
		now = c.s.nowMs
	}
	expired = carry.deadlineMs <= now
	remaining := carry.deadlineMs - now
	if g := clampGuestMs(guestTimeoutMs); g > 0 && g < remaining {
		remaining = g
	}
	if remaining < 1 {
		remaining = 1
	}
	return remaining, now, time.UnixMilli(now + remaining), expired
}

// boundWaitCarry is the carry every slice of a rollover-bound WaitForEvent awaits with. It keeps an update carry for the same names when that deadline is
// no later than the bound, and always marks the result rolloverBound, so every slice, including those after the update carry is consumed, is bounded by D.
func boundWaitCarry(carry *waitCarry, names string, boundMs int64) *waitCarry {
	if carry != nil && carry.kind == EventTypeAwaitSignals && sameSignalNames(parseSignalNames(carry.key), parseSignalNames(names)) && carry.deadlineMs <= boundMs {
		c := *carry
		c.rolloverBound = true
		return &c
	}
	return &waitCarry{kind: EventTypeAwaitSignals, key: names, deadlineMs: boundMs, rolloverBound: true}
}

// rolloverBoundApplies is the ONE test of whether an await takes the rollover-bound behaviour (durable-clock floor, expiry without park): the carry was
// built by boundWaitCarry for this wait, and it is for these signal names. An update-only carry never has rolloverBound.
func rolloverBoundApplies(carry *waitCarry, names string) bool {
	return carry != nil && carry.rolloverBound && carry.kind == EventTypeAwaitSignals &&
		sameSignalNames(parseSignalNames(carry.key), parseSignalNames(names))
}
