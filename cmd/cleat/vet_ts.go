package main

import (
	"fmt"
	"io"
)

// tsVetStatement is what `cleat vet --lang ts` prints, and this is the record
// of why it ships NO rule.
//
// cleat#4430 asked for a TypeScript vet for Date.now and performance.now, and
// said the rule was not knowable before the measurement. The measurement was
// made first, and it justified no rule for either call.
//
// MEASURED 2026-12-09, on Javy 9.1.0 (QuickJS) with cleat-js-plugin
// (packages/cleat-ts/toolchain.lock), on wasmtime 48.0.10, driven in-process
// through engine.Execute and engine.Replay, on macOS arm64:
//
//   - Date.now(), new Date() and ctx.now() returned one value in every read:
//     0 before any durable event, the event's TimestampMs after one, and that
//     plus 300 after ctx.sleep(300). Date.now.toString() was
//     "() => __cleat_now()", so the function called is the shim. Two replays
//     1.5 s apart returned identical values. It is not a wall clock: two reads
//     with nothing between them were equal.
//   - typeof performance was "undefined", and performance.now() threw
//     "ReferenceError: performance is not defined", on a first run and on its
//     replay alike.
//   - cleat-ts-check, run on a file that calls performance.now(), printed
//     "TS003 performance: an ambient clock outside the recorded host calls;
//     use ctx.now()" and exited 1.
//
// READ, at the same head: crates/cleat-js-plugin/src/shims.js sets
// "CleatDate.now = now" with "const now = () => __cleat_now();"; ctx.now in
// packages/cleat-ts/index.ts is "now: () => __cleat_now()", the same host call;
// the lockdown shim in shims.js deletes "performance" if the engine defines it;
// cmd/cleat-ts-check/scan.go maps "performance" to TS003; and
// packages/cleat-ts/build.sh runs cleat-ts-check before bundling, so
// `cleat build --target ts` is the TypeScript gate.
// TestTheTSVetStatementMatchesTheSourcesItDescribes holds those anchors, so a
// removed shim reddens a test instead of leaving this text stale. It pins the
// mechanism, not the runtime: a runtime change with the source unchanged is
// UNMEASURED.
//
// WHY THERE IS NO CHECKER. Each sibling vet earns its rules from a measurement,
// and none of its machinery applies here. vet_java.go's javaCodeOnly "returns
// src with every comment and every string, text block or character literal
// replaced by spaces, byte offsets and line endings untouched", so it can
// report a position and a dotted chain; vet_rust.go's rustCodeOnly keeps the
// same contract under the heading "WHY NOT vet_java.go's PREFIX TEST"; and
// vet_csharp.go says every rule cites a measurement. A rule here would say that
// Date.now() is a nondeterministic host clock, which is false (it is the
// recorded clock, and "use ctx.now()" would change nothing), or that
// performance.now() is a live clock, which is false (it throws). A second copy
// of TS003 inside this vet would drift from the gate that already exists.
// A future checker should adopt the javaCodeOnly/rustCodeOnly blanking contract
// and resolve dotted chains and bare calls, and should not use the line-prefix
// test that vet_rust.go explains it rejected.
//
// WHY EXIT 2. A vet with no rules agrees with every file, so exit 0 would be a
// green that measured nothing. Exit 1 would name a finding about the file when
// there is none. 2 is "could not establish what was being measured": a
// statement about the check, not about the tree. The old answer for this
// language was exit 1 with `unknown vet language "ts"`, so a `cleat vet --lang
// ts && deploy` chain keeps its verdict.
//
// WHAT IT CANNOT SEE: everything, because it does not read its path argument. That includes
// the hole the build gate shares: a `performance` polyfill defined by a bundled
// dependency. cmd/cleat-ts-check/main.go says a dependency's bundled code "is
// not seen", and the lockdown shim runs at plugin initialisation, before a
// bundle's own top-level code, so such a polyfill is the one way performance.now()
// could become a live clock. That is UNMEASURED. The statement describes the
// shipped plugin; a CLEAT_SHIMS_OFF=date control build removes the date shim on
// purpose (crates/cleat-js-plugin/src/lib.rs).
//
// WHAT WOULD CHANGE THE DECISION: a measurement showing a live clock, such as
// a Date.now() that moved between two reads with no event, or a defined
// performance. The next step would then be a real checker in the shape above.
//
// THE STATEMENT MAKES NO DETERMINISM CLAIM, in either direction. In the
// in-process harness a read made before the first durable event returned 0 on
// the first run and the first event's timestamp on replay, and ctx.now() does
// the same because it is the same host call. "Replay-stable" would be false and
// "nondeterministic" would be false, so the text says only what was measured:
// the same recorded clock as ctx.now().
const tsVetStatement = `UNMEASURED: cleat vet --lang ts has no rules; it did not read %s.
  This is a statement about the vet, not a finding about the workflow.
  What was measured for cleat#4430, on a first run and on its replay:
  - Date.now() and new Date() read the recorded clock the host keeps, the same value
    as ctx.now(), so switching to ctx.now() changes nothing.
  - performance is not defined in a TypeScript guest, so performance.now() throws
    ReferenceError, unless a dependency you bundle defines it; that is not checked here.
  The TypeScript gate is cleat build --target ts. Its static check, cleat-ts-check,
  refuses performance (TS003) and its other TS rules with file:line:col.
`

// runVetTS answers `cleat vet --lang ts`. It reads nothing, prints
// tsVetStatement to diag, and returns vetExitUnmeasured.
func runVetTS(path string, diag io.Writer) int {
	if path == "" {
		path = "."
	}
	fmt.Fprintf(diag, tsVetStatement, path)
	return vetExitUnmeasured
}
