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
- `quickjs/cutils.h`: `rqsort` returns when the comparison has raised an exception (`cleat_sort_abort`). Without it,
  an interrupt in the middle of a sort left the rest of the sort to run out of the fuel reserved for the unwind.
- `CLEAT_NATIVE_TICK_LIMIT` is 4096 ticks, chosen from the measured gaps (see the pull request for cleat#4182).
- `build.rs`: the header is copied, `cargo:rerun-if-changed=quickjs` is emitted (the C is compiled from copies in `OUT_DIR`, so cargo cannot see an edit otherwise), and `CLEAT_NATIVE_POLL` is defined unless `CLEAT_SHIMS_OFF` contains `nativepoll`
  (the control build, which is plain QuickJS).

Nothing is visible to JavaScript: no property, function or stack frame is added. The poll is QuickJS's own interrupt
handler, and the host answers 0 unless the budget is nearly spent.

## Re-vendoring on a version bump

1. Copy the new registry version over this directory, with the same file list as the first commit.
2. Re-apply the diff: `git diff <vendor-commit>..<patch-commit> -- crates/cleat-js-plugin/vendor/rquickjs-sys`.
3. A bump that leaves `[patch.crates-io]` unused makes cargo warn "patch ... was not used", and the acceptance rows in
   `tests/typescript/typescript_defer_kill_shapes_test.go` go red.
