package engine

import "context"

// An operator's audit row is invisible to the guest (cleat#4535).
//
// ReReplay resets a failed run to ready and appends ONE admin_action row after the last recorded row (store_admin_rereplay.go, adminAppendAudit);
// ForceFail, ResolveStep and ForceComplete append one of the same type. Replay is positional, so a guest that reached that row read it as the
// record of its own next call: a single-record step reported "expected call, got admin_action", and a multi-record await ended its run there and
// answered a timeout that never happened. The polls answered "nothing here" at the row without consuming it, so a re-replayed run with a cancel
// requested was told "not cancelled".
//
// The rule has one choke point and one look-ahead helper:
//
//   - skipOperatorAuditRows consumes every audit row at the cursor with the whole of advanceReplayStep's bookkeeping, EXCEPT the clock. It runs after
//     every consumed record and once at the start of a session, so the cursor never rests on an audit row while the session replays. It is eager
//     and not lazy because the poll ordinals are counted per step position (signaller.go, PollCancellation): a poll that skipped inside itself would
//     sit at a different position than the execution that wrote the history, and a later replay would answer it differently.
//   - nextVisible and its siblings are for the readers that look AHEAD of, or behind, the cursor.
//
// The set is every admin_action row, matched by event type and never by Op: compaction keeps only Request and Response for that arm, so an expanded
// audit row has Op == "" (compaction.go, the admin_action arms).

// isOperatorAuditRow reports whether rec is a row an operator's action appended to the history, which the guest never made.
func isOperatorAuditRow(rec *EventRecord) bool {
	return rec != nil && rec.EventType == EventTypeAdminAction
}

// skipOperatorAuditRows consumes the audit rows at the cursor. It returns false if the step callback asked to quit.
func (s *execSession) skipOperatorAuditRows(ctx context.Context) bool {
	for s.isReplay && s.stepCount < len(s.history) && isOperatorAuditRow(&s.history[s.stepCount]) {
		i := s.stepCount
		r := s.history[i]
		s.noteOperatorRow(i)
		if !s.consumeReplayRecord(ctx, &r) {
			return false
		}
	}
	return true
}

// nextVisible returns the first index j >= i whose row is not an operator audit row, or len(s.history).
func (s *execSession) nextVisible(i int) int {
	if i < 0 {
		i = 0
	}
	for i < len(s.history) && isOperatorAuditRow(&s.history[i]) {
		i++
	}
	return i
}

// prevVisible returns the last index j < n whose row is not an operator audit row, or -1. n is clamped to the history's length.
func (s *execSession) prevVisible(n int) int {
	if n > len(s.history) {
		n = len(s.history)
	}
	for j := n - 1; j >= 0; j-- {
		if !isOperatorAuditRow(&s.history[j]) {
			return j
		}
	}
	return -1
}

// visibleFrom counts the rows at or after i that are not operator audit rows. It feeds a warning count only.
func (s *execSession) visibleFrom(i int) int {
	if i < 0 {
		i = 0
	}
	n := 0
	for ; i < len(s.history); i++ {
		if !isOperatorAuditRow(&s.history[i]) {
			n++
		}
	}
	return n
}

// operatorAuditRowAfter returns the index of the first operator audit row in (i, len), or -1.
func (s *execSession) operatorAuditRowAfter(i int) int {
	for j := i + 1; j < len(s.history); j++ {
		if isOperatorAuditRow(&s.history[j]) {
			return j
		}
	}
	return -1
}

// noteOperatorRow records that the row at index i was passed. Copy-on-write: callService runs in goroutines that can start during replay, so the slice
// is published through an atomic pointer and never mutated in place.
func (s *execSession) noteOperatorRow(i int) {
	var next []int
	if cur := s.operatorRows.Load(); cur != nil {
		next = append(make([]int, 0, len(*cur)+1), *cur...)
	}
	next = append(next, i)
	s.operatorRows.Store(&next)
}

// guestStepAt maps a record position to the guest's step: i with the operator rows noted before it not counted. It equals i for a run no operator has
// acted on. Every IDENTITY derived from a step (the idempotency key, the plugin's CallContext.Step, schedule and fallback ids, Random) uses it, so a call
// that was in flight when the operator ended the run carries the same key when it runs again. Record POSITIONS (Step fields, logs, divergence text) stay raw.
func (s *execSession) guestStepAt(i int) int {
	cur := s.operatorRows.Load()
	if cur == nil {
		return i
	}
	n := 0
	for _, j := range *cur {
		if j < i {
			n++
		}
	}
	return i - n
}
