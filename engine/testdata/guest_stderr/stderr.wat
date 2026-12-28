;; A component guest that writes 20 x 1000 bytes of the fixed pattern 0123456789 to wasi:cli/stderr, then returns {"ok":true}. cleat#5301.
;; The data segment at 600 carries the bytes "wasi_snapshot_preview1": wasm.HasWasiImports is a substring test, so every real componentized
;; guest is "needsWasi" and a fixture that is not would not exercise the path a real one takes through backend_wasmtime.go's Execute.
(module
  (import "wasi:cli/stderr@0.2.0" "get-stderr" (func $get_stderr (result i32)))
  (import "wasi:io/streams@0.2.0" "[method]output-stream.blocking-write-and-flush"
    (func $write (param i32 i32 i32 i32)))
  (memory (export "memory") 2)
  (data (i32.const 512) "{\"ok\":true}")
  (data (i32.const 600) "wasi_snapshot_preview1")
  (data (i32.const 1024) "0123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789")
  (global $heap (mut i32) (i32.const 8192))
  (func (export "cabi_realloc") (param $old i32) (param $oldsz i32) (param $align i32) (param $new i32) (result i32)
    (local $p i32)
    (local.set $p (i32.and (i32.add (global.get $heap) (i32.sub (local.get $align) (i32.const 1)))
                           (i32.xor (i32.sub (local.get $align) (i32.const 1)) (i32.const -1))))
    (global.set $heap (i32.add (local.get $p) (local.get $new)))
    (local.get $p))
  (func (export "run") (param $ptr i32) (param $len i32) (result i32)
    (local $s i32) (local $i i32)
    (local.set $s (call $get_stderr))
    (loop $again
      ;; contents = 1000 bytes at 1024; the result<_, stream-error> is written at 64 and not read
      (call $write (local.get $s) (i32.const 1024) (i32.const 1000) (i32.const 64))
      (local.set $i (i32.add (local.get $i) (i32.const 1)))
      (br_if $again (i32.lt_u (local.get $i) (i32.const 20))))
    (i32.store8 (i32.const 32) (i32.const 0))
    (i32.store (i32.const 36) (i32.const 512))
    (i32.store (i32.const 40) (i32.const 11))
    (i32.const 32))
  (func (export "run-deferred") (result i32) (i32.const 0)))
