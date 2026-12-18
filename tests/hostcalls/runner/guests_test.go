//go:build cgo

package runner

import (
	"fmt"
	"strings"
	"testing"
)

// pollChildWat polls the child `c2` once and returns; the engine's trace records the answer the host handed the guest.
const pollChildWat = `(module
  (import "env" "cleat_poll_child" (func $poll (param i32 i32 i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 64) "c2")
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $poll (i32.const 64) (i32.const 2) (i32.const 512) (i32.const 256)))
    (i64.const 0)))`

// serviceWat brackets one `service` step around a durable call, so the history holds one event a replay can match or diverge from.
func serviceWat(nonce string) string {
	open, closing, ret := "cleat-hostcalls/"+nonce+"/open/0", "cleat-hostcalls/"+nonce+"/close/0", "cleat-hostcalls/"+nonce+"/return"
	return fmt.Sprintf(`(module
  (import "env" "cleat_call" (func $call (param i32 i32 i32 i32 i32 i32 i32 i32) (result i64)))
  (import "env" "cleat_log" (func $log (param i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 16) "catalogLookupItem")
  (data (i32.const 64) %q)
  (data (i32.const 128) %q)
  (data (i32.const 192) %q)
  (func (export "run") (param i32 i32 i32 i32) (result i64) (local i64)
    (drop (call $log (i32.const 64) (i32.const %d)))
    (local.set 4 (call $call (i32.const 16) (i32.const 7) (i32.const 23) (i32.const 10) (i32.const 0) (i32.const 0) (local.get 2) (local.get 3)))
    (drop (call $log (i32.const 128) (i32.const %d)))
    (drop (call $log (i32.const 192) (i32.const %d)))
    ;; the call's own result length is the guest's result, so a divergence the engine reports through the call's buffer is visible as the result
    (i64.and (local.get 4) (i64.const -4294967296))))`, open, closing, ret, len(open), len(closing), len(ret))
}

func mustWat(t *testing.T, text string) []byte {
	t.Helper()
	wasm, err := Wat(text)
	if err != nil {
		t.Fatalf("Wat2Wasm: %v", err)
	}
	return wasm
}

// watBuilder lays out the data segments of a hand-built guest and writes the calls that log its brackets.
type watBuilder struct {
	data  strings.Builder
	next  int
	nonce string
}

func (b *watBuilder) str(s string) (off, n int) {
	if b.next == 0 {
		b.next = 64
	}
	off, n = b.next, len(s)
	fmt.Fprintf(&b.data, "  (data (i32.const %d) %q)\n", off, s)
	b.next += n + 8
	return off, n
}

func (b *watBuilder) log(kind string) string {
	off, n := b.str("cleat-hostcalls/" + b.nonce + "/" + kind)
	return fmt.Sprintf("(drop (call $log (i32.const %d) (i32.const %d)))", off, n)
}

// d0Wat is the `d0` scaffold for the call `call`, hand-built: step 0 registers a defer whose body is `0.0 service cleanup`, step 1 is X (a durable
// call), step 2 is `service after`. X is refused by the engine in the defer segment, the guest stops there, and the host runs the drain.
func d0Wat(nonce string) string {
	b := &watBuilder{nonce: nonce}
	svc, svcN := b.str("svc")
	xop, xopN := b.str("xop")
	after, afterN := b.str("after")
	cleanup, cleanupN := b.str("cleanup")
	older, olderN := b.str("older")
	service := func(op, n int) string {
		return fmt.Sprintf("(drop (call $call (i32.const %d) (i32.const %d) (i32.const %d) (i32.const %d) (i32.const 0) (i32.const 0) (i32.const 1024) (i32.const 64)))", svc, svcN, op, n)
	}
	body := fmt.Sprintf(`
    %s
    (drop (call $defer (i32.const %d) (i32.const %d) (i32.const 1024) (i32.const 64)))
    %s
    %s
    (if (i64.eq (call $call (i32.const %d) (i32.const %d) (i32.const %d) (i32.const %d) (i32.const 0) (i32.const 0) (i32.const 1024) (i32.const 64)) (i64.const 2147483648))
      (then (return (i64.const 4611686018427387904))))
    %s
    %s
    %s
    %s
    %s
    (i64.const 0)`,
		b.log("open/0"), older, olderN, b.log("close/0"), b.log("open/1"), svc, svcN, xop, xopN,
		b.log("close/1"), b.log("open/2"), service(after, afterN), b.log("close/2"), b.log("return"))
	drain := fmt.Sprintf(`
    (drop (call $phase (i32.const 1)))
    %s
    %s
    %s
    (drop (call $phase (i32.const 0)))
    (i64.const 0)`, b.log("open/0.0"), service(cleanup, cleanupN), b.log("close/0.0"))
	return fmt.Sprintf(`(module
  (import "env" "cleat_call" (func $call (param i32 i32 i32 i32 i32 i32 i32 i32) (result i64)))
  (import "env" "cleat_defer" (func $defer (param i32 i32 i32 i32) (result i64)))
  (import "env" "cleat_log" (func $log (param i32 i32) (result i64)))
  (import "env" "cleat_defer_phase" (func $phase (param i32) (result i64)))
  (memory (export "memory") 1)
%s  (func (export "__cleat_run_deferred") (result i64)%s)
  (func (export "run") (param i32 i32 i32 i32) (result i64)%s))`, b.data.String(), drain, body)
}
