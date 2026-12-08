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

// pastOperatorRows says what a step's own pending record leads to when operator audit rows follow it (cleat#4728).
type pastOperatorRows int

const (
	pastNothing   pastOperatorRows = iota // no operator row follows the pending record: the ordinary wake
	pastToEnd                             // operator rows and this call's superseded pending records, to the end of the history: resume at len(history)
	pastToAnswer                          // this call's ANSWERED record follows them: consume up to it, then decode it
	pastToPending                         // this call's later PENDING record is the live one, and nothing follows it that would be refused
	pastRefused                           // anything else; the int is the record that stopped the scan, and NOTHING is consumed
)

// ownRecordPastOperatorRows decides what the step does with its own pending record at the cursor when operator audit rows follow it (cleat#4728).
//
// An operator's rows (a force-fail and a re-replay, say) are appended after a parent that waits on a child. The pending record cannot be answered where
// it is: its answer would change its checksum and break the row after it, and re-chaining an operator's row would rewrite the record that exists to be
// tamper evidence. So the pending record is SUPERSEDED: it is read past, together with the operator's rows, and the answer is recorded after them.
//
// The scan walks from the cursor over operator rows and this call's own PENDING records. It is pure: it consumes nothing, so a refusal leaves the
// session where it was. What it returns, and the int each carries:
//
//	pastNothing    stepCount (no operator row follows)
//	pastToEnd      len(history): everything from the cursor to here is superseded or an operator's
//	pastToAnswer  the index of this call's answered record
//	pastToPending the index of this call's later pending record, which is the live one
//	pastRefused    the index of the record that is neither an operator's nor this call's own, or that a later call's effect follows
//
// The refusal is deliberately wide: a record that is not an operator's row and not this call's own between or after the pending records is a history this
// engine cannot place (an unmarked update delivery, another child's await, a body call that would run twice), and resuming past it could drop it.
func (s *execSession) ownRecordPastOperatorRows(sp *stepSpec, args stepArgs) (pastOperatorRows, int) {
	cur := s.stepCount
	if s.operatorAuditRowAfter(cur) < 0 {
		return pastNothing, cur
	}
	for {
		next := s.nextVisible(cur + 1)
		if next == cur+1 { // no operator row directly after cur
			if s.operatorAuditRowAfter(cur) >= 0 {
				return pastRefused, next // [.., X, op]: X stops the scan
			}
			if j := s.staleCallAfterPending(cur + 1); j >= 0 {
				return pastRefused, j // [p, ops, p', X]: refused BEFORE anything is consumed
			}
			return pastToPending, cur
		}
		if next == len(s.history) {
			return pastToEnd, next
		}
		r := &s.history[next]
		if r.EventType != sp.Want || (sp.Identity != nil && sp.Identity(args, r) != "") {
			return pastRefused, next
		}
		if !sp.OverPending(args, r) {
			return pastToAnswer, next
		}
		cur = next
	}
}

// consumeSupersededThrough consumes the records in [stepCount, at): this call's superseded pending records and the operator's rows between them. It returns
// false if the step callback asked to quit. A superseded pending record is not a guest step, so it is noted as the operator rows are (guestStepAt): the calls
// after it keep the step, and so the idempotency key, they had before the operator acted.
func (s *execSession) consumeSupersededThrough(ctx context.Context, at int) bool {
	for s.isReplay && s.stepCount < at {
		if isOperatorAuditRow(&s.history[s.stepCount]) { // defensive: unreachable while advanceReplayStep ends with skipOperatorAuditRows (mutant M6 measured no red)
			if !s.skipOperatorAuditRows(ctx) { // notes and consumes it, never through advanceReplayStep, which would not note it
				return false
			}
			continue
		}
		s.noteOperatorRow(s.stepCount)
		r := s.history[s.stepCount]
		if !s.advanceReplayStep(ctx, &r) {
			return false
		}
	}
	return true
}

// noteOperatorRow records that the row at index i is not a guest step: an operator's audit row that was passed, or a child-await pending record that was
// superseded past one (consumeSupersededThrough, cleat#4728). Copy-on-write: callService runs in goroutines that can start during replay, so the slice
// is published through an atomic pointer and never mutated in place.
func (s *execSession) noteOperatorRow(i int) {
	var next []int
	if cur := s.operatorRows.Load(); cur != nil {
		next = append(make([]int, 0, len(*cur)+1), *cur...)
	}
	next = append(next, i)
	s.operatorRows.Store(&next)
}

// guestStepAt maps a record position to the guest's step: i with the noted rows before it not counted (an operator's audit rows, and a child-await pending
// record superseded past them: cleat#4535, cleat#4728). It equals i for a run no operator has acted on. Every IDENTITY derived from a step (the idempotency key, the plugin's CallContext.Step, schedule and fallback ids, Random) uses it, so a call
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
