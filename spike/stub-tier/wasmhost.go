//go:build cgo && stubtier

package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/bytecodealliance/wasmtime-go/v48"
)

const (
	fixedWorkOffset   = 1024 // ABI dispatch path for Go guests; see the findings doc, G2
	fixedWorkMaxEntry = 256
	fixedWorkMaxInput = 65536
	suspendedResult   = `"__cleat_suspended__"`
)

const (
	outDone = iota
	outFailed
	outSuspended
)

type runSnapshot struct {
	ID, Entry, Input string
	Events           []event
	Inbox            []signalRec
}

type attemptOutcome struct {
	kind        int
	result, err string
	newEvents   []event
	queryState  map[string]string
	waiting     *waitState
}

type host struct {
	eng  *wasmtime.Engine
	mods sync.Map // sha -> *wasmtime.Module
}

func newHost() (*host, error) {
	cfg := wasmtime.NewConfig()
	cfg.SetEpochInterruption(true)
	eng := wasmtime.NewEngineWithConfig(cfg)
	go func() { // one tick a second; the attempt's deadline is 30 ticks
		for range time.Tick(time.Second) {
			eng.IncrementEpoch()
		}
	}()
	return &host{eng: eng}, nil
}

func (h *host) module(sha string, wasm []byte) (*wasmtime.Module, error) {
	if m, ok := h.mods.Load(sha); ok {
		return m.(*wasmtime.Module), nil
	}
	m, err := wasmtime.NewModule(h.eng, wasm)
	if err != nil {
		return nil, err
	}
	h.mods.Store(sha, m)
	return m, nil
}

// attempt is one execution of the guest: a fresh instance, a cursor over the
// recorded history, and nothing carried over except the journal.
type attempt struct {
	snap           runSnapshot
	cur            *cursor
	queryState     map[string]string
	completeResult string
	completeErr    string
}

func (h *host) runAttempt(sha string, wasm []byte, snap runSnapshot) (out attemptOutcome) {
	fail := func(msg string) attemptOutcome { return attemptOutcome{kind: outFailed, err: msg} }
	mod, err := h.module(sha, wasm)
	if err != nil {
		return fail("compile: " + err.Error())
	}
	store := wasmtime.NewStore(h.eng)
	store.SetEpochDeadline(30)
	wc := wasmtime.NewWasiConfig()
	wc.InheritStderr()
	store.SetWasi(wc)
	linker := wasmtime.NewLinker(h.eng)
	if err := linker.DefineWasi(); err != nil {
		return fail("wasi: " + err.Error())
	}
	a := &attempt{snap: snap, queryState: map[string]string{},
		cur: newCursor(snap.Events, snap.Inbox, func() int64 { return time.Now().UnixMilli() })}
	if err := a.link(linker); err != nil {
		return fail("link: " + err.Error())
	}
	// Any import the stub does not implement traps when called, so the run fails
	// with a message that names it instead of the module failing to link.
	if err := linker.DefineUnknownImportsAsTraps(mod); err != nil {
		return fail("link: " + err.Error())
	}
	inst, err := linker.Instantiate(store, mod)
	if err != nil {
		return fail("instantiate: " + err.Error())
	}
	mem := inst.GetExport(store, "memory")
	if mem == nil || mem.Memory() == nil {
		return fail("guest exports no memory")
	}
	if len(snap.Entry) > fixedWorkMaxEntry || len(snap.Input) > fixedWorkMaxInput {
		return fail("entry point or input exceeds the dispatch limits")
	}
	data := mem.Memory().UnsafeData(store)
	if len(data) < fixedWorkOffset+8+len(snap.Entry)+len(snap.Input) {
		return fail("guest memory too small for the work block")
	}
	binary.LittleEndian.PutUint32(data[fixedWorkOffset:], uint32(len(snap.Entry)))
	binary.LittleEndian.PutUint32(data[fixedWorkOffset+4:], uint32(len(snap.Input)))
	copy(data[fixedWorkOffset+8:], snap.Entry)
	copy(data[fixedWorkOffset+8+len(snap.Entry):], snap.Input)

	start := inst.GetFunc(store, "_start")
	if start == nil {
		return fail("guest exports no _start")
	}
	var startErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				startErr = fmt.Errorf("panic: %v", r)
			}
		}()
		_, startErr = start.Call(store)
	}()
	// A Go guest ends _start with a proc_exit trap even on success, so startErr
	// alone says nothing; what cleat_complete reported decides.
	switch {
	case a.cur.failure != "":
		return fail(a.cur.failure)
	case a.completeErr != "":
		return fail(a.completeErr)
	case a.completeResult == suspendedResult:
		if a.cur.waiting == nil {
			return fail("stub_internal: suspended with no wait condition")
		}
		return attemptOutcome{kind: outSuspended, newEvents: a.cur.fresh, queryState: a.queryState, waiting: a.cur.waiting}
	case a.completeResult != "":
		return attemptOutcome{kind: outDone, result: a.completeResult, newEvents: a.cur.fresh, queryState: a.queryState}
	case startErr != nil:
		return fail("guest stopped without cleat_complete: " + startErr.Error())
	}
	return fail("guest returned without cleat_complete")
}

func memOf(c *wasmtime.Caller) []byte {
	e := c.GetExport("memory")
	if e == nil || e.Memory() == nil {
		return nil
	}
	return e.Memory().UnsafeData(c)
}

// span bounds-checks a guest (ptr,len) pair; it never panics.
func span(buf []byte, ptr, n int32) ([]byte, bool) {
	if ptr < 0 || n < 0 || uint64(ptr)+uint64(n) > uint64(len(buf)) {
		return nil, false
	}
	return buf[ptr : ptr+n], true
}

const errBadParam = int64(1)

// hostFunc is the one place a host function is registered, so that a scan of the signatures handed to it sees every one (as engine's wasmtimeBackend.hostFunc does).
func (a *attempt) hostFunc(l *wasmtime.Linker, module, name string, f any) error {
	return l.FuncWrap(module, name, f)
}

func (a *attempt) link(l *wasmtime.Linker) error {
	if err := a.hostFunc(l, "env", "cleat_poll_work", func(c *wasmtime.Caller, entryPtr, entryMax, argsPtr, argsMax int32) int64 {
		buf := memOf(c)
		env, _ := json.Marshal(a.snap.Input)
		args := []byte(`{"inputJSON":` + string(env) + `}`)
		entry := []byte(a.snap.Entry)
		el, al := min(len(entry), int(max(entryMax, 0))), min(len(args), int(max(argsMax, 0)))
		eb, ok1 := span(buf, entryPtr, int32(el))
		ab, ok2 := span(buf, argsPtr, int32(al))
		if !ok1 || !ok2 {
			return errBadParam
		}
		copy(eb, entry)
		copy(ab, args)
		return int64(al) | int64(el)<<32
	}); err != nil {
		return err
	}
	if err := a.hostFunc(l, "env", "cleat_complete", func(c *wasmtime.Caller, status, ptr, n int32) int64 {
		b, ok := span(memOf(c), ptr, n)
		if !ok || n == 0 {
			return errBadParam
		}
		if status == 0 {
			a.completeResult = string(b)
		} else {
			a.completeErr = string(b)
		}
		return 0
	}); err != nil {
		return err
	}
	if err := a.hostFunc(l, "env", "cleat_defer_phase", func(c *wasmtime.Caller, on int32) int64 { return 0 }); err != nil {
		return err
	}
	if err := a.hostFunc(l, "env", "cleat_log", func(c *wasmtime.Caller, ptr, n int32) int64 {
		if b, ok := span(memOf(c), ptr, n); ok {
			slog.Info("guest log", "run", a.snap.ID, "text", string(b))
		}
		return 0
	}); err != nil {
		return err
	}
	if err := a.hostFunc(l, "env", "cleat_now", func(c *wasmtime.Caller) int64 { return a.cur.now() }); err != nil {
		return err
	}
	if err := a.hostFunc(l, "env", "cleat_sleep", func(c *wasmtime.Caller, d int64) int64 { return int64(a.cur.sleep(d)) }); err != nil {
		return err
	}
	if err := a.hostFunc(l, "env", "cleat_await_signals", func(c *wasmtime.Caller, namesPtr, namesLen int32, timeout int64,
		sigPtr, sigMax, payPtr, payMax int32) int64 {
		buf := memOf(c)
		nb, ok := span(buf, namesPtr, namesLen)
		var names []string
		if !ok || json.Unmarshal(nb, &names) != nil {
			return errBadParam
		}
		res, suspended := a.cur.awaitSignals(names, timeout)
		if suspended {
			return int64(suspendAwait)
		}
		if res.TimedOut {
			return int64(timedOutBit)
		}
		if int(sigMax) < len(res.Name) || int(payMax) < len(res.Payload) {
			return errBadParam
		}
		sb, ok1 := span(buf, sigPtr, int32(len(res.Name)))
		pb, ok2 := span(buf, payPtr, int32(len(res.Payload)))
		if !ok1 || !ok2 {
			return errBadParam
		}
		copy(sb, res.Name)
		copy(pb, res.Payload)
		return int64(uint64(len(res.Payload))<<32 | uint64(len(res.Name))<<48)
	}); err != nil {
		return err
	}
	if err := a.hostFunc(l, "env", "set_query_state", func(c *wasmtime.Caller, kp, kn, vp, vn int32) int64 {
		buf := memOf(c)
		k, ok1 := span(buf, kp, kn)
		v, ok2 := span(buf, vp, vn)
		if ok1 && ok2 {
			// Published with the attempt's commit, never earlier (findings G4).
			a.queryState[string(k)] = string(v)
		}
		return 0
	}); err != nil {
		return err
	}
	// The stub has no way to submit an update, so a poll finds nothing. Linked
	// because every Go guest imports them (findings G11).
	if err := a.hostFunc(l, "env", "cleat_poll_update", func(c *wasmtime.Caller, p, n int32) int64 { return 0 }); err != nil {
		return err
	}
	return a.hostFunc(l, "env", "cleat_complete_update", func(c *wasmtime.Caller, a1, a2, a3, a4, a5, a6 int32) int64 { return 0 })
}
