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
