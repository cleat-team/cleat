//go:build cgo

package engine

import (
	"encoding/json"
	"strconv"
	"strings"
)

func (b *wasmtimeBackend) traceSession() *execSession {
	s, _ := b.handler.(*execSession)
	if s != nil && s.hostCallTrace != nil {
		return s
	}
	return nil
}

func (b *wasmtimeBackend) traceDispatch() *hostCallDispatch {
	if s := b.traceSession(); s != nil {
		return s.hostCallTrace.current
	}
	return nil
}

func (d *hostCallDispatch) setCode(code uint32) {
	d.ABICode = &code
}

// recordWordCode records the low 32 bits of a packed simple result as the dispatch's abi_code. On the core ABI the
// step dispatcher decodes exactly this field out of the returned word (layoutSimple, engine/step_dispatcher.go), and
// a component's string and variant callbacks unpack the same word to build their result and used to drop it, so a
// component leg saw no code on a call that SUCCEEDED while the core leg did (cleat#5145).
//
// The stop sentinel is NOT a code: the core wrapper records `stop` and returns before its setCode for exactly that
// word (engine/wasmtime_hostbudget.go), and a callback here would otherwise report code=2147483648 beside `refused`.
// Nil is tracing off.
//
// WHICH CALLBACKS COULD CARRY A CODE, and why only these three are wired. The question is which can
// answer SUCCESS with a nonzero low word in a layoutSimple result, and it is answered off the step
// specs rather than off the call sites:
//
//   - poll_cancellation, poll_update and side_effect_recorded are the three layoutSimple specs whose
//     Fresh and Decode return a word that is nonzero on success — `1`, `updateFoundFlag` (0x0100) and
//     sideEffectNotRecorded (2) — and each has a conformance case reading `code=`. Each is wired here.
//   - Every other CASED string- or variant-returning identity answers 0 on success: signal_workflow's
//     code classifies a FAILURE (signalOutcomeCode returns 0 for `""`),
//     create_promise/fetch/schedule_cron/list_crons/side_effect/defer return
//     `packSimpleResult(writtenEC, written)` with writtenEC zero, continue_as_new and durable_send
//     return a literal 0, and register_update_handler's Decode returns 0.
//   - poll_signal builds `written<<32|0x0100` inline and has no step spec, so there is no core layout
//     to be equal to; its case file expects no `code=` token, and recording one here would invent a
//     parity the core leg does not have.
//
// TWO SIMPLE-LAYOUT IDENTITIES ARE STILL UNWIRED, so the three are not the whole set and this comment
// does not claim they are. A timed-out await_promise packs `1<<16` and an acquired acquire_lock packs
// `1<<8`; each is nonzero on success, and layoutSimple reports them as code=65536 and code=256 on the
// core leg while the component leg reports nothing. Neither has a tuple on this tree (both are
// `listed pending` in tests/hostcalls/inventory.json), so no verdict depends on it today, and wiring
// them is a change to two more dispatch paths rather than a sentence here. They are named in ABI.md
// 2.26c as recorded-not-measured, and a callback added later that answers a nonzero success code and
// is not wired drops the word silently — which is what flag_sources.abi_code exists to make visible
// (engine/hostcalltrace_sources.go sets it from the `code` flag these callers raise).
func (d *hostCallDispatch) recordWordCode(word uint64) {
	if d == nil || word == uint64(callSuspendSentinel) {
		return
	}
	d.setCode(uint32(word))
}

func (d *hostCallDispatch) setPairOut(answer string) {
	a, b, ok := strings.Cut(answer, ",")
	if !ok {
		return
	}
	deadline, errA := strconv.ParseInt(a, 10, 64)
	attempt, errB := strconv.ParseInt(b, 10, 64)
	if errA == nil && errB == nil {
		d.PairOut = &HostCallTracePair{Deadline: deadline, Attempt: attempt}
	}
}

func (d *hostCallDispatch) setStop(source string) {
	d.Stop, d.StopSource = true, source
}

func (d *hostCallDispatch) recordWord(word uint64) {
	if d != nil && d.returnsWord && word&uint64(callSuspendSentinel) != 0 {
		d.setStop("word")
	}
}

func (d *hostCallDispatch) recordHandle(value string, list bool) {
	if !list {
		d.HandleIn = []string{value}
		return
	}
	var values []*string
	if json.Unmarshal([]byte(value), &values) != nil || values == nil {
		return
	}
	handles := make([]string, len(values))
	for i, v := range values {
		if v == nil {
			return
		}
		handles[i] = *v
	}
	d.HandleIn = handles
}

func hostCallHandle(name string) (list, ok bool) {
	switch name {
	case "await_any_child", "await_all_children", "await-any-child", "await-all-children":
		return true, true
	case "await_child", "await_promise",
		"await-child", "await-promise",
		"poll_child", "resolve_promise", "reject_promise",
		"poll-child", "resolve-promise", "reject-promise":
		return false, true
	}
	return false, false
}

// recordWordCodeOnOK is recordWordCode for a callback that finishes through setResultCallOutcome: the word's low 32 bits are
// recorded only when the outcome is ok (neither suspended nor failed). For a component, abi_code is the code of the returned
// call-failure on a refusal and, for the callbacks that answer a status word on success, that word's code; a failed
// simple-layout word's low byte is an errCode, not a call-error code, so recording it there would overwrite the 0
// (unclassified) setResultCallOutcome wrote. A stop records `stop` and no code (cleat#5145 review).
func (d *hostCallDispatch) recordWordCodeOnOK(out callOutcome, word uint64) {
	if out.suspended || out.failed {
		return
	}
	d.recordWordCode(word)
}
