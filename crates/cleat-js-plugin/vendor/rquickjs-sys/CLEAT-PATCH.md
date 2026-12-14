# cleat patch to rquickjs-sys 0.12.2 (cleat#4182)

This directory is `rquickjs-sys` 0.12.2 from the crates.io registry plus the change below. The commit that added the
directory is the unmodified registry copy, so the patch is `git diff` between that commit and the next one.

## What changed

- `quickjs/cleat_native_poll.h` (new). Redefines `for` and `while` so that every iteration of every C loop adds one tick
  to `cleat_native_ticks`, and wraps `memcpy`, `memmove`, `memset`, `memcmp` and `memchr` so that a call adds one tick per
  64 bytes. Included by `quickjs.c`, `libregexp.c`, `libunicode.c` and `dtoa.c` after the system headers.
- `quickjs/quickjs.c`: `js_poll_interrupts` also fires when `cleat_native_ticks >= CLEAT_NATIVE_TICK_LIMIT`;
  `__js_poll_interrupts` resets the count. `JS_CallInternal` (the bytecode loop, which already ticks the bytecode counter)
  is excluded from the loop macros. A new `js_poll_native` polls from inside long operations, each at a point with an
  error exit: the JSON token loop, `JSON.stringify` per value, the `String.prototype.repeat` fill and append loops and
  the default sort comparison. A sort comparison and a stringify value are also charged 64 ticks each (`CLEAT_CHARGE`),
  because they spend far more fuel than one loop iteration.
- `quickjs/cutils.h`: `rqsort` and `heapsortx` return when the comparison has raised an exception (`cleat_sort_abort`), in
  the outer loop, in the partition loops and in the heapsort and insertion loops. A comparison that has raised answers 0
  from then on, so without this the rest of the sort scans its whole span on the fuel reserved for the unwind. Both
  `Array.prototype.sort` and `TypedArray.prototype.sort` with a comparator point it at their exception flag through
  `cleat_rqsort`.
- `CLEAT_NATIVE_TICK_LIMIT` is 4096 ticks, chosen from the measured gaps (see the pull request for cleat#4182).
- `build.rs`: the header is copied, `cargo:rerun-if-changed=quickjs` is emitted (the C is compiled from copies in `OUT_DIR`, so cargo cannot see an edit otherwise), and `CLEAT_NATIVE_POLL` is defined on `wasm32` unless `CLEAT_SHIMS_OFF` contains `nativepoll`
  (the control build, which is plain QuickJS). A native build is unpatched: the counter and the sort-abort pointer are
  unsynchronised globals, and the host handler that answers the poll exists only in the wasm32 guest.

Nothing is visible to JavaScript: no property, function or stack frame is added. The poll is QuickJS's own interrupt
handler, and the host answers 0 unless the budget is nearly spent.

## Re-vendoring on a version bump

1. Copy the new registry version over this directory, with the same file list as the first commit.
2. Re-apply the diff: `git diff <vendor-commit>..<patch-commit> -- crates/cleat-js-plugin/vendor/rquickjs-sys`.
3. A bump that leaves `[patch.crates-io]` unused makes cargo warn "patch ... was not used", and the acceptance rows in
   `tests/typescript/typescript_defer_kill_shapes_test.go` go red.

`LICENSE` is the upstream MIT notice of the `rquickjs` repository, which publishes this crate (the registry copy carries only
`quickjs/LICENSE`, QuickJS's own).

## What no test shows failing without it

Mutated one at a time on 2026-12-14 (the pull request has the table); two parts of the patch have no failing test:

- the abort checks INSIDE `rqsort`'s partition loops (and the heapsort and insertion loops): the leftover scan after a stop costs about
  40 fuel per element and the unwind of the same sort about 30, so no size has the scan over the reserve and the unwind under it.
  Removing them moved the post-stop fuel of a 60k-element sort from 6.04M to 6.10M. They are kept because the work they skip is
  proportional to the span, and the heapsort path (a depth over 50) is reached by no row.
- the `TypedArray.prototype.sort` wrapper, for the same reason (its preamble is 20 fuel per element, so the sizes where the
  leftover scan would matter are past the preamble's own unpolled cost).

## The release poll (`free_zero_refcount`)

Freeing a large live object graph is one native operation (about 860 fuel per object; 172M for 200k objects). `free_zero_refcount`
spends the same native ticks as every other loop and, at the tick limit, asks the interrupt handler directly. Nothing can be
thrown or allocated mid-release, so on a 1 it sets `cleat_stop_freeing` (sticky: the instance is discarded after the defers
drain, so the rest of the release is leaked rather than done) and `cleat_interrupt_pending` (the next poll raises the
interrupt without asking the host a second time). Every path that sees the host answer 1 (`__js_poll_interrupts`,
`lre_check_timeout`) sets `cleat_stop_freeing` too: without that, the unwind's own frees asked the host again, the fuel arm
answered 1 again, and the defer drain was interrupted (measured while developing this; 12 rows lost their defers).
The cycle collector (`JS_RunGC`) is not polled: UNMEASURED as a kill outcome.
