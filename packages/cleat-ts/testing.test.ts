// The harness's own test (cleat#3828). Both directions, in one file, for the reason #3927's defer test gives: an
// assertion that something works passes trivially if the thing never runs at all. So one test runs an example's compiled
// module and asserts what it returned, and another runs a DELIBERATELY BROKEN workflow and asserts that it fails.
//
// Every module here is built by packages/cleat-ts/build.sh first: the harness's whole claim is that it runs the deployed
// artefact, so a fixture compiled any other way would not be testing that claim.

import { test } from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { ReplayRecorder, runWorkflow, Unmeasured } from "./testing.ts";
import { MAX_WAIT_BIGINT, MAX_WAIT_MS, waitMs } from "./waits.ts";

const HERE = dirname(fileURLToPath(import.meta.url));
const ROOT = resolve(HERE, "../..");
const WORK = join(HERE, ".work");

function build(relSrc: string, entry: string): string {
  execFileSync(join(HERE, "build.sh"), [relSrc, entry], { cwd: ROOT, stdio: "pipe" });
  return join(WORK, `${entry}.wasm`);
}

// build.sh names its OUTPUT after the SOURCE file, not the entry -- `out=${OUT_NAME:-$name}` where $name is the source
// basename -- so `build()` above only agrees with it when the entry happens to equal the source name. A file that
// exports two entries needs one build with both, and the module is then the source-named one. Getting this wrong reads
// as "the module does not exist", which is what it looked like the first time.
function buildEntries(relSrc: string, entries: string[]): string {
  execFileSync(join(HERE, "build.sh"), [relSrc, entries.join(",")], { cwd: ROOT, stdio: "pipe" });
  const base = relSrc.slice(relSrc.lastIndexOf("/") + 1).replace(/\.ts$/, "");
  return join(WORK, `${base}.wasm`);
}

// Built once for the whole file; `go build` and build.sh are both cached after the first call.
process.env.CLEAT_TS_RUN ??= (() => {
  const bin = join(WORK, "cleat-ts-run");
  execFileSync("go", ["build", "-o", bin, "./cmd/cleat-ts-run"], { cwd: ROOT, stdio: "pipe" });
  return bin;
})();

test("an example workflow runs through the harness and returns its result", () => {
  const module = build("tests/typescript/testdata/workflows/hello.ts", "hello");
  const run = runWorkflow(module, "hello");
  assert.equal(run.ok, true, `the example workflow failed: ${run.error}`);
  assert.equal(run.suspended, false);
  assert.deepEqual(run.result, { hello: "ts" });
});

// cleat#3828: the scripted-answer path, both directions. The first test would pass with NO scripting at all if the
// workflow ignored its answer, which is why the fixture returns the value instead of discarding it; the second pins
// that a forgotten stub is a REFUSAL naming the key rather than a silent `{}`.
test("a durable call is answered from the test's script", () => {
  const module = build("tests/typescript/testdata/workflows/answer.ts", "answer");
  const run = runWorkflow(module, "answer", {}, { answers: { "payments/charge": JSON.stringify({ id: "ch_1" }) } });
  assert.equal(run.ok, true, `the workflow failed despite a scripted answer: ${run.error}`);
  assert.deepEqual(run.result, { charged: { id: "ch_1" } });
  assert.equal(run.stubbedCalls, undefined, "the envelope says the calls were stubbed, but a script was supplied");
});

test("a call the SUPPLIED script does not name is refused, naming the key", () => {
  // A script must be supplied for this state to exist at all: with no -answers the harness stubs every call with `{}`
  // and the workflow succeeds. My first version of this test passed NO options and asserted both `ok: false` and
  // `stubbedCalls: true`, which cannot both hold -- cleat-review caught it in CI, where the positive half passed.
  const module = build("tests/typescript/testdata/workflows/answer.ts", "answer");
  const run = runWorkflow(module, "answer", {}, { answers: { "inventory/reserve": JSON.stringify({ ok: true }) } });
  assert.equal(run.ok, false, "a call the script omitted was answered instead of refused");
  assert.match(run.error ?? "", /payments\/charge/);
  assert.equal(run.stubbedCalls, undefined, "a script was supplied, so the run is not a stubbed one");
});

test("with no script at all every call is stubbed, and the envelope says so", () => {
  // The documented default, pinned: the workflow passes because the stub answers `{}`, and `stubbedCalls` is what stops
  // that green being read as "the calls were tested".
  const module = build("tests/typescript/testdata/workflows/answer.ts", "answer");
  const run = runWorkflow(module, "answer", {});
  assert.equal(run.ok, true, `the stubbed run failed: ${run.error}`);
  assert.equal(run.stubbedCalls, true);
});

test("a workflow that suspends is reported as suspended, with the host's reason", () => {
  const module = build("tests/typescript/testdata/workflows/sleeper.ts", "sleeper");
  const run = runWorkflow(module, "sleeper", { ms: 60000 });
  assert.equal(run.ok, true);
  assert.equal(run.suspended, true);
  assert.match(run.suspendReason ?? "", /cleat_sleep\(60000ms\)/);
});

// cleat#3828, store support. The pair below is the point of the option: with the outlet scripted the workflow
// COMPLETES, and with the identical fixture and no script it PARKS. One of those alone would not show that the store
// decided anything -- a workflow that ignored its promise would pass the first, and one that failed on any promise
// would look like a passing second.
test("a promise the test scripts is settled, so the workflow finishes", () => {
  const module = build("tests/typescript/testdata/workflows/promises.ts", "promises");
  const run = runWorkflow(module, "promises", {}, {
    promises: { answered: { greeting: "pong" } },
    promiseRejects: { refused: "not today" },
  });
  assert.equal(run.ok, true, `the workflow failed despite a scripted promise: ${run.error}`);
  assert.equal(run.suspended, false, "the workflow parked although every promise it waits on was settled");

  const result = run.result as Record<string, unknown>;
  assert.deepEqual(result.value, { greeting: "pong" }, "the awaited value is not the scripted one");
  assert.match(String(result.rejection), /not today/, "the scripted rejection did not reach the workflow");
  // A promise the workflow settles ITSELF still works with a store present, which is the difference between
  // "the store settles things" and "the store intercepts things".
  assert.equal(result.mineValue, 7);

  // Asserted on the STORE's record, not the workflow's output: the workflow's own return value cannot show that a
  // promise was created.
  assert.deepEqual(run.promises, ["answered", "refused", "pending"]);
});

test("with no script the same workflow PARKS, which is what makes the case above evidence", () => {
  const module = build("tests/typescript/testdata/workflows/promises.ts", "promises");
  const run = runWorkflow(module, "promises", {});
  assert.equal(run.ok, true, `an unscripted promise made the run fail rather than park: ${run.error}`);
  assert.equal(run.suspended, true, "an unscripted promise was settled by something; the store invented an answer");
});

// cleat#3827, group J: the scripted Fetcher. WITHOUT a `fetch` script the engine has no Fetcher and REFUSES every fetch ("cleat_fetch
// is disabled"), which is also the default on a cleat-worker (fetch is opt-in), so a test that configures none is testing the
// refusal whether it meant to or not. `extras.fetchRequests` is what the Fetcher was asked, so a test can tell a fetch that was
// answered from one that never reached it.
const UTILITY_ENTRIES = ["utilities", "utilities_refused", "utilities_late", "utilities_big", "utilities_bad_json", "utilities_once"];

test("a scripted fetch is answered, and extras.fetchRequests says what the Fetcher was asked", () => {
  const module = buildEntries("tests/typescript/testdata/workflows/utilities.ts", UTILITY_ENTRIES);
  const run = runWorkflow(module, "utilities", {}, {
    scripts: { fetch: { "POST https://example.test/a": { status: 201, headers: { "x-seen": "1" }, body: "pong" } } },
  });
  assert.equal(run.ok, true, `the workflow failed: ${run.error}`);
  const r = run.result as { answer: { status: number; headers: Record<string, string>; body: string } };
  assert.deepEqual(r.answer, { status: 201, headers: { "x-seen": "1" }, body: "pong" });
  assert.deepEqual(run.extras?.fetchRequests, ["POST https://example.test/a"], "the Fetcher was not asked the request the workflow made");
});

test("with no fetch script a fetch is refused by name, which is not a 403", () => {
  const module = buildEntries("tests/typescript/testdata/workflows/utilities.ts", UTILITY_ENTRIES);
  const run = runWorkflow(module, "utilities_refused");
  assert.equal(run.ok, true, `the workflow failed: ${run.error}`);
  assert.match((run.result as { message: string }).message, /no Fetcher|disabled/i, "an unscripted fetch was not refused by the engine");
  assert.equal(run.extras?.fetchRequests, undefined, "a store nobody scripted reported something");
});

// The signal half. Scripted, the wait is answered on the first poll; unscripted, the same wait parks. DeliveredAtMs is
// left zero by the store deliberately: the engine treats a zero as "a double did not populate it" and answers that the
// delivery is visible, which is the right reading for a signal queued before the run.
test("a signal the test queues before the run is seen by waitForSignal", () => {
  const module = build("tests/typescript/testdata/workflows/signal_store.ts", "signal_store");
  const run = runWorkflow(module, "signal_store", {}, { signals: { approve: [{ ok: true }] } });
  assert.equal(run.ok, true, `the workflow failed despite a queued signal: ${run.error}`);
  assert.equal(run.suspended, false, "the workflow parked although the signal was already queued");
  const result = run.result as Record<string, unknown>;
  assert.deepEqual(result.payload, { ok: true });
  assert.equal(result.timedOut, false);
  assert.deepEqual(run.signalsConsumed, ["approve"], "the store did not record the signal as consumed");
});

test("with no queued signal the same workflow PARKS", () => {
  const module = build("tests/typescript/testdata/workflows/signal_store.ts", "signal_store");
  const run = runWorkflow(module, "signal_store", {});
  assert.equal(run.ok, true, `an unqueued signal made the run fail rather than park: ${run.error}`);
  assert.equal(run.suspended, true, "a signal appeared from nowhere; the store invented a delivery");
});

// cleat#3827, group B. What the workflow SENT is in `extras.signalsSent`, read from the store after the run. A send to another
// run is recorded and is NOT readable back by this run (the harness has no other run), while a send to the run's own id is;
// the second half is what a store that queued every send would get wrong without anything failing.
const SIGNAL_ENTRIES = ["signals_poll", "signals_poll_then_wait", "signals_send", "signals_late"];

test("signalWorkflow is recorded in extras.signalsSent, and only a send to the run's own id comes back to it", () => {
  const module = buildEntries("tests/typescript/testdata/workflows/signals.ts", SIGNAL_ENTRIES);
  const run = runWorkflow(module, "signals_send", { target: "run-elsewhere" });
  assert.equal(run.ok, true, `the workflow failed: ${run.error}`);
  const sent = run.extras?.signalsSent as { target: string; name: string; payload: string }[] | undefined;
  assert.ok(sent, `the envelope carries no extras.signalsSent: ${JSON.stringify(run.extras)}`);
  assert.deepEqual(
    sent.map((s) => [s.target, s.name, s.payload]),
    [
      ["run-elsewhere", "hello", '{"n":1}'],
      ["run-elsewhere", "bare", "null"],
      ["00000000-0000-0000-0000-0000000c1ea7", "to-me", '"text"'],
    ],
  );
  // `other` is absent: the send to ANOTHER run was polled back by this one only if the store queued every send.
  assert.deepEqual(run.result, { me: "text" }, "the run's own send did not come back through pollSignal, or a send to another run did");
});

test("a poll sees a signal the test queued and nothing for a name nobody sent", () => {
  const module = buildEntries("tests/typescript/testdata/workflows/signals.ts", SIGNAL_ENTRIES);
  const run = runWorkflow(module, "signals_poll", {}, { signals: { go: [{ n: 7 }] } });
  assert.equal(run.ok, true, `the workflow failed: ${run.error}`);
  assert.deepEqual(run.result, { first: { n: 7 }, again: { n: 7 } }, "first and again are the same signal; none is absent");
  assert.deepEqual(run.signalsConsumed ?? [], [], "a poll consumed the signal");
  assert.equal(run.extras?.signalsSent, undefined, "a run that sent nothing reported sends");
});

// Child workflows. Both outcomes are scripted, because a harness that could only say "the child succeeded" would
// leave the parent's error path untested by construction -- and the parent's handling of a rejection is the thing a
// test author actually wants to pin.
test("a child the test scripts returns its result to the parent", () => {
  const module = buildEntries("tests/typescript/testdata/workflows/child_store.ts", ["child_store", "child_store_fails"]);
  const run = runWorkflow(module, "child_store", {}, { children: { charge: { result: { id: "ch_1" } } } });
  assert.equal(run.ok, true, `the workflow failed despite a scripted child: ${run.error}`);
  assert.equal(run.suspended, false, "the workflow parked although its child was scripted as finished");
  assert.deepEqual((run.result as Record<string, unknown>).charged, { id: "ch_1" });
  // From the store, not the workflow's own output: the result alone cannot show that a child was started.
  assert.deepEqual(run.childrenStarted, ["charge"]);
});

test("a child the test scripts as FAILED reaches the parent's error path", () => {
  const module = buildEntries("tests/typescript/testdata/workflows/child_store.ts", ["child_store", "child_store_fails"]);
  const run = runWorkflow(module, "child_store_fails", {}, { children: { charge: { error: "card declined" } } });
  assert.equal(run.ok, true, `the workflow failed instead of catching the child's error: ${run.error}`);
  assert.equal(run.suspended, false);
  assert.match(String((run.result as Record<string, unknown>).failure), /card declined/);
});

test("with no script the same child call PARKS", () => {
  const module = buildEntries("tests/typescript/testdata/workflows/child_store.ts", ["child_store", "child_store_fails"]);
  const run = runWorkflow(module, "child_store", {});
  assert.equal(run.ok, true, `an unscripted child made the run fail rather than park: ${run.error}`);
  assert.equal(run.suspended, true, "an unscripted child was reported finished; the store invented an outcome");
});

// cleat#3827, group F: there is NO schedules store, on purpose. The engine's schedules need a WorkflowStore (a large interface that
// is the whole of a deployment's persistence) and the harness does not stand one up, so a VALID call is refused by name; what the
// harness CAN show is the argument checks the engine makes before it consults a store. The real behaviour is the three-dialect
// worker test, TestTypeScriptCronSchedulesOnARealWorker. This test pins the divergence so that gaining a store is noticed.
const SCHEDULE_ENTRIES = ["schedules_bad_args", "schedules_no_store", "schedules_round_trip", "schedules_late"];

test("without a workflow store a valid cron call is refused by name, and a bad argument is refused for its own reason", () => {
  const module = buildEntries("tests/typescript/testdata/workflows/schedules.ts", SCHEDULE_ENTRIES);
  const bad = runWorkflow(module, "schedules_bad_args");
  assert.equal(bad.ok, true, `the workflow failed: ${bad.error}`);
  const b = bad.result as Record<string, string>;
  assert.match(b.badExpr, /has 3 field\(s\), want 5/);
  assert.match(b.badZone, /Mars\/Olympus_Mons/);
  // cleat#4035: the SDK, not a plugin workaround, now supplies this -- it names the call and the code.
  assert.match(b.noName, /host error code 1/);
  assert.doesNotMatch(b.noName, /\u0000/, "the empty-name rejection carries NUL bytes");
  assert.match(b.badInput, /unsupported value: NaN/);
  // cleat#5218: a rawText reaches the host as it is, so malformed JSON is the HOST's refusal, which a value (always valid JSON) can never reach.
  assert.match(b.rawBadInput, /input is not valid JSON/);

  const none = runWorkflow(module, "schedules_no_store");
  assert.equal(none.ok, true, `the workflow failed: ${none.error}`);
  const n = none.result as Record<string, string>;
  assert.match(n.create, /no workflow store configured/);
  assert.match(n.list, /no workflow store configured/);
  assert.match(n.remove, /host error code 1/, "delete_cron's refusal is a bare code, which every SDK reports the same way");
});

// cleat#3827, group E: the lock store. WITHOUT a `locks` script the engine has no ConcurrencyKeyStore and answers EVERY acquire
// "not acquired" while recording the events as if a store had been asked, so a workflow that takes a lock runs its did-not-get-it
// branch and passes having exercised nothing. The second test pins that trap; the first is the store doing its job.
const LOCK_ENTRIES = ["locks_round_trip", "locks_holder", "locks_contender", "locks_expiry", "locks_bad_ttl", "locks_late"];

test("with a locks script, acquire and release behave as a store would, and extras.locks says what it saw", () => {
  const module = buildEntries("tests/typescript/testdata/workflows/locks.ts", LOCK_ENTRIES);
  const run = runWorkflow(module, "locks_round_trip", { key: "mine", other: "theirs" }, {
    scripts: { locks: { held: [{ key: "theirs", holder: "some-other-run" }] } },
  });
  assert.equal(run.ok, true, `the workflow failed: ${run.error}`);
  assert.deepEqual(run.result, { first: true, again: false, afterRelease: true, heldElsewhere: false, stillHeldElsewhere: true });
  const l = run.extras?.locks as { acquires: { key: string; ttlMs: number; acquired: boolean }[]; releases: { key: string; released: boolean }[]; held: { key: string; holder: string }[] } | undefined;
  assert.ok(l, `the envelope carries no extras.locks: ${JSON.stringify(run.extras)}`);
  assert.deepEqual(l.acquires.map((a) => [a.key, a.ttlMs, a.acquired]), [
    ["mine", 60000, true], ["mine", 60000, false], ["mine", 60000, true], ["theirs", 60000, false], ["theirs", 60000, false],
  ]);
  // The release of a key this run never held freed nothing, and the key this run took last is still held by it.
  assert.deepEqual(l.releases.map((r) => [r.key, r.released]), [["mine", true], ["theirs", false]]);
  assert.deepEqual(l.held.map((h) => h.key), ["mine", "theirs"]);
  assert.equal(l.held.find((h) => h.key === "theirs")?.holder, "some-other-run", "a release by another run freed the key");
});

test("with NO locks script every acquire is answered not-acquired, which is the engine's behaviour and not the workflow's", () => {
  const module = buildEntries("tests/typescript/testdata/workflows/locks.ts", LOCK_ENTRIES);
  const run = runWorkflow(module, "locks_round_trip", { key: "mine" });
  assert.equal(run.ok, true, `the workflow failed: ${run.error}`);
  assert.deepEqual(run.result, { first: false, again: false, afterRelease: false }, "an unscripted run acquired a lock from nowhere");
  assert.equal(run.extras?.locks, undefined, "a store nobody scripted reported something");
});

// cleat#3827 F1: the generic script path. No store group has registered yet, so the only assertion that
// means anything today is the REFUSAL -- and it is the one that matters, because a typo in a store name
// that was silently ignored would configure nothing and leave the run looking fine.
test("a -script name that no store registered is refused, not ignored", () => {
  const module = build("tests/typescript/testdata/workflows/hello.ts", "hello");
  assert.throws(
    () => runWorkflow(module, "hello", {}, { scripts: { nosuchstore: { any: "value" } } }),
    /not a registered store/,
    "an unregistered -script name was accepted; the run would proceed with that store absent",
  );
});

// cleat#3827, group G: there is no store, because the engine needs none. A run that continues as new ENDS ITS SEGMENT with the reason
// continue_as_new and the new input, and the harness (which starts no next run) reports that as a suspension. The real behaviour,
// the next run starting, is the three-dialect worker test, TestTypeScriptContinueAsNewOnARealWorker.
test("continueAsNew ends the run as a continue_as_new suspension, and records nothing after it", () => {
  const module = buildEntries("tests/typescript/testdata/workflows/continuation.ts", [
    "continuation", "continuation_versioned", "continuation_bad_version", "continuation_late", "continuation_then_another_call", "continuation_versioned_then_another_call",
  ]);
  const run = runWorkflow(module, "continuation", { n: 1, limit: 5 });
  assert.equal(run.ok, true, `the workflow failed: ${run.error}`);
  assert.equal(run.suspended, true, "a run that continued as new was reported as finished");
  assert.match(run.suspendReason ?? "", /continue_as_new/);
  assert.deepEqual(run.events.map((e) => e.type), ["continue_as_new"], "a call after the continuation was recorded");
});

test("a deliberately broken workflow FAILS through the harness", () => {
  const module = build("tests/typescript/testdata/workflows/broken.ts", "broken");
  const run = runWorkflow(module, "broken");
  assert.equal(run.ok, false, "a workflow that throws was reported as successful; the harness cannot detect a failure");
  assert.match(run.error ?? "", /broken on purpose/);
});

// cleat#3827, group A: the update store, driven through the command. This is the test that runs `cleat-ts-run` and reads
// `extras`, which the registry's own unit tests cannot: `extrasFrom` is called after Execute, and moving that call above it
// leaves every unit test green while this one reports the state the run BEGAN with (pending 3, completed none).
const UPDATE_ENTRIES = ["updates", "updates_suspending", "updates_no_handler", "updates_explicit", "updates_late"];

test("an update the test queues is delivered to the workflow's handler, and the store reports what it saw", () => {
  const module = buildEntries("tests/typescript/testdata/workflows/updates.ts", UPDATE_ENTRIES);
  const run = runWorkflow(module, "updates", {}, {
    scripts: { updates: [{ name: "add", payload: { n: 5 } }, { name: "add", payload: { n: "x" } }, { name: "nope" }] },
  });
  assert.equal(run.ok, true, `the workflow failed: ${run.error}`);
  assert.equal(run.suspended, true, "the workflow parks at its sleep, after the dispatch point");
  const u = run.extras?.updates as { completed: { name: string; result?: string; error?: string }[]; pending: number } | undefined;
  assert.ok(u, `the envelope carries no extras.updates: ${JSON.stringify(run.extras)}`);
  assert.equal(u.pending, 0, "a request was still pending: it was reported from the state the run began with, or never delivered");
  assert.deepEqual(
    u.completed.map((c) => [c.name, c.result ?? "", c.error ?? ""]),
    [
      ["add", '{"total":5}', ""],
      ["add", "", "n must be a number"],
      ["nope", "", 'cleat: no update handler registered for "nope"'],
    ],
  );
});

test("with no update scripted the same workflow receives none, and no update store is reported", () => {
  const module = buildEntries("tests/typescript/testdata/workflows/updates.ts", UPDATE_ENTRIES);
  const run = runWorkflow(module, "updates");
  assert.equal(run.ok, true);
  assert.equal(run.suspended, true);
  assert.equal(run.extras?.updates, undefined, "a store nobody scripted reported something");
});

// cleat#4144. What `waitForSignal` and `awaitPromise` hand the host. No WASM module is needed: the conversion is a pure function in
// its own file, and this test reads what it returns. Both directions, so a function that changed nothing would fail the first.
test("a positive wait is never 0, and Infinity is the largest exact count", () => {
  assert.equal(waitMs(0.4), 1, "a positive sub-millisecond wait truncated to 0, which the host reads as 'do not wait'");
  assert.equal(waitMs(1), 1);
  assert.equal(waitMs(1.2), 2);
  assert.equal(waitMs(1500), 1500);
  assert.equal(waitMs(Infinity), MAX_WAIT_MS, "Infinity is the explicit wait without a limit");
  assert.equal(waitMs(Number.MAX_VALUE), MAX_WAIT_MS);
  assert.ok(Number.isSafeInteger(waitMs(Infinity)), "the largest count must be exactly representable");
});

// cleat#5214. A `number` cannot state the host's largest count (9223372036854775807 ms), so a `bigint` does, and crosses as 2^63: the plugin's
// `as i64` cast saturates it to i64::MAX exactly. The `number` rows above are unchanged, which is the other half of the rule.
test("a bigint states the host's whole range, and one at or above i64::MAX crosses as 2^63", () => {
  assert.equal(MAX_WAIT_BIGINT, 9223372036854775807n);
  assert.equal(waitMs(9223372036854775807n), 2 ** 63, "the host's largest must cross as 2^63, not the number clamp 2^53-1");
  assert.equal(waitMs(2n ** 64n), 2 ** 63, "above the host's largest is still the largest");
  assert.equal(waitMs(9223372036854775806n), 2 ** 63, "the nearest double to 2^63-2 is 2^63, which the saturating cast takes to i64::MAX");
  assert.notEqual(waitMs(9223372036854775807n), MAX_WAIT_MS);
  assert.equal(waitMs(-(2n ** 63n)), -(2 ** 63), "i64::MIN is exact as a double");
  assert.equal(waitMs(-(2n ** 64n)), -(2 ** 63));
  assert.equal(waitMs(1500n), 1500);
  assert.equal(waitMs(0n), 0);
  assert.equal(waitMs(-5n), -5);
  assert.equal(waitMs(9007199254740993n), 9007199254740992, "above 2^53 a bigint rounds to the nearest double; it is not clamped to 2^53-1");
  assert.ok(waitMs(2n ** 62n) === 2 ** 62, "a count that is a double exactly crosses exactly");
});

test("zero, a negative number and NaN are passed through unchanged", () => {
  assert.equal(waitMs(0), 0);
  assert.equal(waitMs(-1), -1);
  assert.equal(waitMs(-Infinity), -Infinity);
  assert.ok(Number.isNaN(waitMs(NaN)));
});

// cleat#5322: the replay recorder. The runner records the calls it sees under Go's key and replays them; these tests run the
// DEPLOYED module through it, so a divergence is a real change in what the workflow sent. Each test that expects a count has a
// control with the opposite expectation beside it (the unchanged run reads 0), because a recorder that always read 0 would pass
// every "no divergence" test and fail only the ones that matter.
const REPLAY_ENTRIES = ["replay", "replay_fetch", "replay_empty"];
const replayModule = (): string => buildEntries("tests/typescript/testdata/workflows/replay.ts", REPLAY_ENTRIES);
const REPLAY_ANSWERS = { "payments/charge": JSON.stringify({ id: "ch_1" }), "audit/record": JSON.stringify({ id: "a_1" }) };
const CHARGE_KEY = 'DurableCall|payments|charge|{"amount":10}';
const AUDIT_KEY = 'DurableCall|audit|record|{"kind":"charge"}';

// A recorder that has recorded one run of `replay` with `input` and has started replay.
function recordedReplay(module: string, input: unknown = {}): { r: ReplayRecorder; first: ReturnType<ReplayRecorder["run"]> } {
  const r = new ReplayRecorder();
  r.enableReplay();
  const first = r.run(module, "replay", input, { answers: REPLAY_ANSWERS });
  assert.equal(first.ok, true, `the recording run failed: ${first.error}`);
  r.startReplay();
  return { r, first };
}

test("replay: an unchanged run replays with no divergence, the same result, and without consulting the script", () => {
  const module = replayModule();
  const { r, first } = recordedReplay(module);
  assert.deepEqual(first.hostCalls?.map((c) => c.key), [CHARGE_KEY, AUDIT_KEY]);
  assert.deepEqual(first.hostCalls?.map((c) => c.function), ["DurableCall", "DurableCall"]);
  // A script that names neither call: a replayed call that fell through to live would be refused, so a hit is what passes here.
  const second = r.run(module, "replay", {}, { answers: { "unused/x": "{}" } });
  assert.equal(second.ok, true, `the replay failed, so a call did not hit: ${second.error}`);
  assert.deepEqual(second.result, first.result);
  r.assertReplayDivergence(0);
});

test("replay: a changed argument is one divergence and runs live", () => {
  const module = replayModule();
  const { r, first } = recordedReplay(module);
  const second = r.run(module, "replay", { amount: 11 }, { answers: { ...REPLAY_ANSWERS, "payments/charge": JSON.stringify({ id: "ch_LIVE" }) } });
  assert.deepEqual((second.result as { charge: unknown }).charge, { id: "ch_LIVE" }, "the miss did not run the live call");
  assert.deepEqual((second.result as { audit: unknown }).audit, (first.result as { audit: unknown }).audit);
  r.assertReplayDivergence(1);
  assert.throws(() => r.assertReplayDivergence(0), /expected replay divergence count 0, got 1/);
});

test("replay: a changed call order is not a divergence", () => {
  const module = replayModule();
  const { r } = recordedReplay(module);
  const second = r.run(module, "replay", { swap: true }, { answers: { "unused/x": "{}" } });
  assert.equal(second.ok, true, `the swapped replay failed: ${second.error}`);
  r.assertReplayDivergence(0);
});

test("replay: a call made only on replay is one divergence", () => {
  const module = replayModule();
  const { r } = recordedReplay(module);
  const second = r.run(module, "replay", { extra: true }, { answers: { "risk/score": JSON.stringify({ score: 3 }) } });
  assert.equal(second.ok, true, `the replay with an extra call failed: ${second.error}`);
  assert.deepEqual((second.result as { risk: unknown }).risk, { score: 3 });
  r.assertReplayDivergence(1);
});

test("replay: a recorded answer wins over a new answer for the same key", () => {
  const module = replayModule();
  const { r, first } = recordedReplay(module);
  const second = r.run(module, "replay", {}, { answers: { ...REPLAY_ANSWERS, "payments/charge": JSON.stringify({ id: "ch_NEW" }) } });
  assert.deepEqual(second.result, first.result);
  assert.deepEqual((second.result as { charge: unknown }).charge, { id: "ch_1" });
  r.assertReplayDivergence(0);
});

test("replay: a recorded refusal is refused again with the same text, even when the replay script now answers", () => {
  const module = replayModule();
  const r = new ReplayRecorder();
  r.enableReplay();
  const first = r.run(module, "replay", {}, { answers: { "audit/record": REPLAY_ANSWERS["audit/record"] } });
  assert.equal(first.ok, false, "the unscripted call was answered");
  assert.match(first.error ?? "", /payments\/charge/);
  r.startReplay();
  const second = r.run(module, "replay", {}, { answers: REPLAY_ANSWERS });
  assert.equal(second.ok, false, "the replay answered a call whose recorded outcome was a refusal");
  assert.match(second.error ?? "", /scripted no answer for .*payments\/charge.*add it to the answers file/);
  assert.equal(second.error, first.error, "the replayed refusal is not the recorded text");
  r.assertReplayDivergence(0);
});

// A fetch is answered ONLY by the scripted Fetcher, so this is the one test that shows a hit never reaches the script: the replay
// script names only B, and A is answered anyway, with no request row. Replaying B twice is what shows the count ADDS across runs.
test("replay: a recorded fetch is answered without the script, a changed URL diverges, and the count accumulates", () => {
  const module = replayModule();
  const A = "https://a.test/";
  const B = "https://b.test/";
  const r = new ReplayRecorder();
  r.enableReplay();
  const first = r.run(module, "replay_fetch", { url: A }, { scripts: { fetch: { [`GET ${A}`]: { status: 200, body: "from-a" } } } });
  assert.deepEqual(first.result, { status: 200, body: "from-a" });
  assert.deepEqual(first.hostCalls?.map((c) => c.function), ["Fetch"]);
  r.startReplay();
  const hit = r.run(module, "replay_fetch", { url: A }, { scripts: { fetch: { [`GET ${B}`]: { status: 200, body: "from-b" } } } });
  assert.deepEqual(hit.result, { status: 200, body: "from-a" }, "the replayed fetch was not the recorded answer");
  assert.deepEqual(hit.extras?.fetchRequests ?? [], [], "a hit consulted the script");
  r.assertReplayDivergence(0);
  const miss = r.run(module, "replay_fetch", { url: B }, { scripts: { fetch: { [`GET ${B}`]: { status: 200, body: "from-b" } } } });
  assert.deepEqual(miss.result, { status: 200, body: "from-b" });
  r.assertReplayDivergence(1);
  r.run(module, "replay_fetch", { url: B }, { scripts: { fetch: { [`GET ${B}`]: { status: 200, body: "from-b" } } } });
  r.assertReplayDivergence(2);
});

test("replay: the assert refuses until replay has started, and reset clears the recording", () => {
  const module = replayModule();
  const r = new ReplayRecorder();
  assert.throws(() => r.assertReplayDivergence(0), /enableReplay\(\) has not been called/);
  r.enableReplay();
  r.run(module, "replay", {}, { answers: REPLAY_ANSWERS });
  assert.throws(() => r.assertReplayDivergence(0), /startReplay\(\) has not been called since enableReplay\(\)/);
  r.startReplay();
  r.reset();
  assert.throws(() => r.assertReplayDivergence(0), /enableReplay\(\) has not been called/);
  // After the reset the history is empty, so a replay of the same workflow diverges on both of its calls.
  r.enableReplay();
  r.startReplay();
  r.run(module, "replay", {}, { answers: REPLAY_ANSWERS });
  r.assertReplayDivergence(2);
});

test("replay: a plain run carries neither field, and a recorder that was never enabled is a plain run", () => {
  const module = replayModule();
  const plain = runWorkflow(module, "replay", {}, { answers: REPLAY_ANSWERS });
  assert.equal(plain.hostCalls, undefined);
  assert.equal(plain.replayDivergence, undefined);
  const viaRecorder = new ReplayRecorder().run(module, "replay", {}, { answers: REPLAY_ANSWERS });
  assert.equal(viaRecorder.hostCalls, undefined);
  assert.deepEqual(viaRecorder.result, plain.result);
});

test("replay: replaying a recorded fetch with no fetch script is UNMEASURED, not a hit and not a divergence of 0", () => {
  const module = replayModule();
  const r = new ReplayRecorder();
  r.enableReplay();
  r.run(module, "replay_fetch", { url: "https://a.test/" }, { scripts: { fetch: { "GET https://a.test/": { status: 200, body: "x" } } } });
  r.startReplay();
  // The SAME url, so a recorded answer exists for it: with no script the engine refuses the fetch before any Fetcher, so the
  // record is never consulted. The run must say so rather than read 0.
  assert.throws(
    () => r.run(module, "replay_fetch", { url: "https://a.test/" }),
    (e: unknown) => e instanceof Unmeasured && /no -script fetch=/.test((e as Error).message),
  );
});

test("replay: recording a fetch with no fetch script is UNMEASURED, because nothing could be recorded", () => {
  const module = replayModule();
  const r = new ReplayRecorder();
  r.enableReplay();
  assert.throws(
    () => r.run(module, "replay_fetch", { url: "https://a.test/" }),
    (e: unknown) => e instanceof Unmeasured && /GET https:\/\/a\.test\//.test((e as Error).message) && /no -script fetch=/.test((e as Error).message),
  );
});

test("replay: a recorder refuses the options it sets itself, and so does the runner", () => {
  const module = replayModule();
  const r = new ReplayRecorder();
  assert.throws(() => r.run(module, "replay", {}, { record: true }), /sets `record` and `replay` itself/);
  assert.throws(() => r.run(module, "replay", {}, { replay: [] }), /sets `record` and `replay` itself/);
  assert.throws(() => runWorkflow(module, "replay", {}, { record: true, replay: [] }), /exclusive/);
});

test("replay: a workflow that makes no host call records [] and replays it with no divergence", () => {
  const module = replayModule();
  const r = new ReplayRecorder();
  r.enableReplay();
  const first = r.run(module, "replay_empty");
  assert.deepEqual(first.hostCalls, [], "an empty recording must be [], not absent and not null");
  r.startReplay();
  const second = r.run(module, "replay_empty");
  assert.deepEqual(second.result, { done: true });
  r.assertReplayDivergence(0);
});
