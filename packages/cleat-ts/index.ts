// cleat-ts (a tier-1 guest language: see tiers.yaml, cleat#4185; started as cleat#3825): the TypeScript layer over the globals the cleat-js plugin installs.
// Plan section 4.1/4.4. Its support claim is tiers.yaml's tier-1 entry (cleat#4185); nothing outside that is claimed.
//
// SUSPENSION: a host call that suspends the workflow returns {"suspended":true}; the promise this layer hands back for it
// NEVER SETTLES (it is a real Promise with no resolver anyone holds). Nothing is thrown, so a user's try/catch cannot
// swallow a suspension and a `finally` after an `await` of it never runs: the awaiting async function is simply never
// resumed. The plugin returns the suspend sentinel when the entry's microtasks have drained and its flag is set.
//
// THE HOST-DRAIN EXCEPTION (ABI.md 2.10c R2, cleat#4183). In a drain the HOST runs (a defer segment, or after a kill), a
// suspension that reaches `settle()` is a REJECTION (a SuspendSignal) instead. Nothing resumes a host drain, so a body
// parked at its wait would only consume the older bodies' cleanup unrun; ending it lets `drainDefers` move on to them. It
// applies only to suspensions routed through `settle()` (a sleep, a call, a promise wait): `groups/updates.ts` still hands out
// its own never-settling promise, and that still stalls a host drain. (`groups/continuation.ts` did too, until cleat#5212:
// `continueAsNew` now resolves, and in a defer body it rejects before any host call.) The guest's own drain (R1) is unchanged:
// it stops at the suspending body.
//
// So in a workflow body and the guest's own drain a `finally` after an `await` of a suspension still never runs. In a
// HOST drain a `finally` (or `catch`) around a suspending await in a defer body now runs, with the suspended flag still up
// for the rest of that body (O2, unchanged). Service calls from it are refused: a direct call (`ctx.call`, `callRaw`, and any
// other call that goes straight to `settle()`) rejects again, and `log` and `setQueryState` do nothing. Read-only calls
// (`now`, `uuid`, `workflowId`, `runId`, `version` and the scope and JSON helpers) still answer. A WAIT (`sleep`,
// `waitForSignal`, a child's or a promise's await, `awaitAll`/`awaitAny`, `waitForEvent`, `dispatchUpdates`) polls for updates
// first, the poll is refused, and `dispatchThen` returns its own never-settling promise, so the body parks and the host drain
// stalls there. Do not wait in a `finally` or `catch` of a defer body.
//
// Build-time switch for the red control: `SUSPEND_MODE === "throw"` makes a suspended call THROW instead, the
// "throw Suspend" design the plan rejects. It exists only so a test can show a `finally` running under it. Inside a host
// drain the default build now behaves the same way; outside one it is unchanged (its guest drain enters the older bodies,
// whose calls guarded() refuses).

import { type UpdatesCtx, dispatchThen, makeUpdates } from "./groups/updates";
import { type SignalsCtx, makeSignals } from "./groups/signals";
import { type ChildrenCtx, makeChildren } from "./groups/children";
import { type DetachedCtx, makeDetached } from "./groups/detached";
import { type LocksCtx, makeLocks } from "./groups/locks";
import { type SchedulesCtx, makeSchedules } from "./groups/schedules";
import { type ContinuationCtx, makeContinuation } from "./groups/continuation";
import { type CallsCtx, makeCalls } from "./groups/calls";
import { type PluginsCtx, makePlugins } from "./groups/plugins";
import { type UtilitiesCtx, makeUtilities } from "./groups/utilities";
import { waitMs } from "./waits";
import type { Helpers } from "./groups/helpers";

declare const SUSPEND_MODE: string | undefined;
// Build-time switch for the Q4 red control: RESULT_CANONICAL=false sends the result as raw JSON.stringify, so a test can show a
// multi-key result is NOT byte-identical to its Go twin without the host's canonical form (ABI 6.3, "SHOULD").
declare const RESULT_CANONICAL: boolean | undefined;
// Build-time switch for the NaN red control: NAN_POLICY="lenient" restores plain JSON.stringify, which turns NaN and +-Infinity into
// null. The default REFUSES them with the text Go's encoding/json uses, so a TS workflow and its Go twin fail the same way.
declare const NAN_POLICY: string | undefined;

declare function __cleat_args(): string;
declare function __cleat_result(json: string): void;
declare function __cleat_fail(message: string): void;
declare function __cleat_suspended(): boolean;
declare function __cleat_call(service: string, operation: string, request: string): string;
declare function __cleat_sleep(ms: number): string;
declare function __cleat_await_signals(namesJson: string, timeoutMs: number): string;
declare function __cleat_child_workflow(name: string, input: string): string;
declare function __cleat_await_child(runId: string): string;
declare function __cleat_now(): number;
declare function __cleat_random(): string;
declare function __cleat_uuid(seed: string): string;
declare function __cleat_log(message: string): void;
declare function __cleat_json_stringify(text: string): string;
declare function __cleat_workflow_id(): string;
declare function __cleat_set_query_state(key: string, value: string): void;
declare function __cleat_side_effect(computed: string): string;
declare function __cleat_side_effect_recorded(): string;
declare function __cleat_version(): number;
declare function __cleat_min_version(): number;
declare function __cleat_run_id(): string;
declare function __cleat_poll_cancellation(): string;
declare function __cleat_get_scope(): string;
declare function __cleat_set_scope(objectType: string, instanceKey: string): string;
declare function __cleat_create_promise(name: string): string;
declare function __cleat_await_promise(id: string, timeoutMs: number): string;
declare function __cleat_resolve_promise(id: string, value: string): string;
declare function __cleat_reject_promise(id: string, error: string): string;
declare function __cleat_defer(description: string): string;
declare function __cleat_defer_phase(on: boolean): void;
declare function __cleat_drain_done(n: number): void;
declare function __cleat_host_draining(): boolean;
declare function __cleat_defer_body_begin(): void;

// The drain that runs before a result is reported. Skipped while the segment is suspended: a suspended workflow has not
// exited, and its cleanup must not run (the plugin answers the host with the suspend sentinel instead).
async function finish(): Promise<void> {
  // Reachable in a SHIPPED build: a body that fires a suspending call without awaiting it returns normally while the
  // segment is already suspended (`ctx.sleep(...)` with no `await` -- `settle` hands the never-settling promise only to a
  // caller that awaits it), which is the case crates/cleat-macro/src/entry.rs documents for Rust.
  //
  // UNOBSERVABLE today, measured rather than assumed: removing this line leaves the test suite GREEN. Two reasons, and a
  // future reader needs both -- every effectful binding short-circuits on is_suspended(), and cleat_take_result refuses
  // a result written while suspended, so a drain that wrongly ran could leave no trace anywhere. Whoever makes this
  // observable (an effectful binding that does NOT short-circuit) should also make it testable.
  if (__cleat_suspended()) return;
  await drainDefers();
}

// The host's call-error codes that mean "try again may help": 1 (timed out) and 2 (unavailable). Go's `CallError.Retryable()`
// (`cleat/runtime.go`) and Python's `_CALL_ERROR_CODE_MAP` (`python-sdk/cleat_sdk/host_calls.py`) derive the flag from the same
// two codes, and the host's word carries no flag of its own, so this is the one place TypeScript does.
const RETRYABLE_CODES: ReadonlySet<number> = new Set([1, 2]);

/**
 * A failed SDK call. `message` is the host's own text.
 *
 * `code` and `retryable` are set when the host answered the failure with a call-error code, which today is `ctx.call`,
 * `ctx.callRaw`, `ctx.callHeartbeat` and `ctx.callRetry` (cleat#5196). `code` is the host's number as it came (0 is a real
 * code: "no classification", for a call cancelled before it was dispatched; 4 a refused argument; 6 a retry policy the host
 * would not run). `retryable` is true for the codes 1 and 2 only. Both are ABSENT, not `undefined`, on a failure that has no
 * code -- every other binding's, and one the plugin makes itself (a request that is not JSON) -- so a text-only error looks
 * exactly as it did before.
 */
export class CleatError extends Error {
  // `declare`: a type-only field. A plain field would be emitted as `this.code = undefined` under `useDefineForClassFields`
  // and every text-only error would gain two own properties.
  declare readonly code?: number;
  declare readonly retryable?: boolean;

  constructor(message: string, code?: number) {
    super(message);
    if (code !== undefined) {
      this.code = code;
      this.retryable = RETRYABLE_CODES.has(code);
    }
  }
}
class SuspendSignal extends Error {}

declare const rawTextBrand: unique symbol;

/**
 * Text that crosses to the host as it is, not JSON-encoded. Made by {@link rawText}. A plain `{ text: "x" }` is not one: the
 * brand is not exported, and the SDK checks the instance.
 */
export interface RawText {
  readonly text: string;
  readonly [rawTextBrand]: true;
}

class RawTextValue {
  constructor(readonly text: string) {}
  // A RawText is the WHOLE argument of the members that accept one. Anywhere else it would be serialised as `{"text":...}` and
  // the text would go out inside an object, so the encoder refuses it by name instead. This also fires in USER code that
  // JSON.stringifies a structure holding one (logging, say).
  toJSON(): never {
    throw new TypeError(
      "a rawText(...) value is accepted only as the whole payload argument of send, scheduleInvoke, callRetry, callHeartbeat, signalWorkflow, " +
        "startChildWithOptions, runDetached, startDetached, pluginCall, pluginCallStreaming, resolvePromise and scheduleCron's options.input",
    );
  }
}

/**
 * Pass `text` to the host exactly as given, where a member would otherwise JSON-encode a value: the way Go and Python take a string.
 * Accepted as the whole argument of `send`, `scheduleInvoke`, `callRetry` and `callHeartbeat` (the request), `signalWorkflow` (the
 * payload), `startChildWithOptions`, `runDetached`, `startDetached`, `pluginCall` and `pluginCallStreaming` (the input),
 * `resolvePromise` (the value) and `scheduleCron` (`options.input`); anywhere else it throws a `TypeError`, as does a `text` that is not
 * a string. The host sees the text byte for byte, so `rawText("{bad")` reaches it as malformed JSON, which `scheduleCron` is refused
 * for, and `rawText("ok")` is stored by `resolvePromise` as `ok` where the value `"ok"` is stored as `"ok"`. A plain value keeps its
 * JSON encoding on every member.
 */
export function rawText(text: string): RawText {
  if (typeof text !== "string") throw new TypeError(`rawText: text must be a string, got ${typeof text}`);
  return new RawTextValue(text) as unknown as RawText;
}

type Envelope = { ok?: unknown; err?: string; code?: number; suspended?: true };

function settle<T>(raw: string): Promise<T> {
  const r = JSON.parse(raw) as Envelope;
  if (r.suspended) {
    if (typeof SUSPEND_MODE !== "undefined" && SUSPEND_MODE === "throw") return Promise.reject(new SuspendSignal("suspended"));
    // ABI.md 2.10c R2: in a HOST drain nothing will resume this body, so end it and let drainDefers move on to the older
    // bodies. Read from the plugin's flag, which spans the whole cleat_run_drain call including the microtasks the drain runs
    // in; a module variable cleared when the call returns synchronously would already be false by the time this runs.
    if (__cleat_host_draining()) return Promise.reject(new SuspendSignal("suspended"));
    return new Promise<T>(() => {}); // never settles: a workflow body, or the guest's own drain (R1)
  }
  if (r.err !== undefined) return Promise.reject(new CleatError(r.err, typeof r.code === "number" ? r.code : undefined));
  return Promise.resolve(r.ok as T);
}

function parseJSON(s: unknown): unknown {
  if (typeof s !== "string" || s === "") return s;
  try {
    return JSON.parse(s);
  } catch {
    return s;
  }
}

export interface SignalResult {
  name: string;
  /** The payload, parsed as JSON when it is JSON (cleat#4530: Go and Python return the host's text). */
  payload: unknown;
  /** The payload as the host stored it, byte for byte, which is what Go and Python return (cleat#5211). */
  payloadText: string;
  timedOut: boolean;
}

/** A virtual-object scope: what a nested call's durable state is keyed by. Empty strings mean no scope is set. */
export interface Scope {
  objectType: string;
  instanceKey: string;
}

/** What `setScope` resolves with: the previous scope, and the host's own text for it (cleat#5211). */
export interface PreviousScope extends Scope {
  /** The host's text for the previous scope, byte for byte: `""` when none was set, else `vo:<objectType>:<instanceKey>:`. */
  text: string;
}

/** The host's answer to "has this run been asked to cancel", and its reason when it has. */
export interface Cancellation {
  cancelled: boolean;
  reason: string;
}

/** The outcome of waiting for a promise. `timedOut` true means the wait expired, not that anything failed. */
export interface AwaitedPromise<T> {
  /** The value, parsed as JSON when it is JSON. */
  value: T;
  /** The value as the host stored it, byte for byte, which is what Go and Python return (cleat#5211). */
  valueText: string;
  timedOut: boolean;
}

// The calls cleat#3827 adds live in groups/<group>.ts, one file per group, and arrive here as these interfaces.
export interface Ctx extends UpdatesCtx, SignalsCtx, ChildrenCtx, DetachedCtx, LocksCtx, SchedulesCtx, ContinuationCtx, CallsCtx, PluginsCtx, UtilitiesCtx {
  workflowId(): string;
  call<T = unknown>(service: string, operation: string, request?: unknown): Promise<T>;
  sleep(ms: number): Promise<void>;
  /**
   * Wait for a signal. `timeoutMs` defaults to 24 hours; pass `Infinity` to wait without a limit. `0` or less does NOT wait: it times
   * out at once. A positive fraction rounds up to a whole millisecond (cleat#4144). A `number` above 2^53-1 is sent as 2^53-1; pass a
   * `bigint` to state a larger count, up to the host's largest, `9223372036854775807n` (cleat#5214).
   */
  waitForSignal(name: string | string[], timeoutMs?: number | bigint): Promise<SignalResult>;
  /** Start a child workflow and wait for its result. */
  child<T = unknown>(name: string, input?: unknown): Promise<T>;
  now(): number;
  /**
   * A durable random 64-bit integer, as the host answers it: a SIGNED i64, so a `bigint` (cleat#5219). It was a decimal `string`
   * until then; Go returns a number and Python an int. It is a `bigint` where `now()`, `version()` and `minVersion()` are
   * `number`s because this value spans the whole i64 range (most draws are far above 2^53, where a `number` rounds), while
   * epoch milliseconds and version numbers stay below it. `JSON.stringify` refuses a bigint: put it in a result as
   * `String(x)`. `Math.random()` is unchanged.
   */
  random(): bigint;
  uuid(seed?: string): string;
  /** Like `call`, but the request is already JSON TEXT (e.g. from `canonical`): sent as is, not stringified again. */
  callRaw(service: string, operation: string, requestJson: string): Promise<unknown>;
  /** DurableLog. */
  log(message: string): void;
  /** The host's canonical form of a JSON text (ABI 6.3): sorted keys, Go encoding/json byte form. Throws if the host refuses it. */
  canonical(jsonText: string): string;
  sideEffect<T>(compute: () => T): Promise<T>;
  /**
   * Dispatch ONLY the side-effect write (cleat#5243), as Go's `SideEffectWrite` and Python's `host_side_effect` do: no lookup
   * first. `text` is recorded as given (it is not JSON-encoded), and the promise resolves with the text the host recorded. On
   * a replay that is the RECORDED text, not `text`. Pairing a lookup with a write is the caller's job here; prefer `sideEffect`,
   * which does it (cleat#4113).
   */
  sideEffectWrite(text: string): Promise<string>;
  setQueryState(key: string, value: string): void;
  /** The run's workflow definition version (Go's Version()). */
  version(): number;
  /** The oldest version a worker may run this under (Go's MinVersion()). */
  minVersion(): number;
  /**
   * The current run's id. The engine currently sets both this and `workflowId()` from the same value
   * (`engine/executor.go`), so they agree today; they are separate ABI fields because a run id identifies ONE execution
   * and a workflow id survives continue-as-new.
   */
  runId(): string;
  /** The scope this run acts under, empty strings when none is set. */
  getScope(): Scope;
  /**
   * Set the virtual-object scope for subsequent durable state, and resolve to the PREVIOUS one (both fields empty when
   * none was set). An empty type and key clears the scope.
   *
   * RESOLUTION IS NOT "I HOLD THE SCOPE". When another run holds the key, the host records the refusal and STOPS THE RUN
   * AT THE END OF THE SEGMENT, but the call itself answers success (cleat#3916) — so code between this call and the end
   * of the segment runs without the key. Await it, and do not treat it as a lock acquisition.
   *
   * A type or key the host refuses (over its string limit, or with a character outside ASCII letters, digits, `.`, `_`
   * and `-`, so a `:` too) rejects with a `CleatError`, and the previous scope still holds (cleat#5250). An empty name is
   * NOT refused: only both empty clears the scope, and one empty beside a non-empty one is accepted as a scope of its own
   * (`engine/wasmtime_memory.go`, `wasmtimeReadOptionalServiceName`).
   */
  setScope(objectType: string, instanceKey: string): Promise<PreviousScope>;
  /**
   * A poll: whether this run has been asked to cancel, and the reason when it has. Nothing is waited for.
   *
   * The host answers `false` on every REPLAYED segment (`engine/signaller.go`), so this is a constant per mode rather
   * than a function of recorded state (cleat#3917): code that branches on it can take a different path on replay. Read
   * it, do not branch on it in a way that changes what you do.
   */
  cancellation(): Cancellation;
  /**
   * Create a durable promise and resolve to its id. Knowing the id is the authority to settle it, from any run: that is
   * how a request/reply pair is built (create + signal the id + await here + resolve there).
   */
  createPromise(name: string): Promise<string>;
  /** Wait for a promise. A rejection is a `CleatError`; an expired timeout resolves with `timedOut: true`. */
  /**
   * `timeoutMs` defaults to 24 hours; pass `Infinity` to wait without a limit; `0` or less does not wait. A positive fraction rounds up (cleat#4144).
   * A `number` above 2^53-1 is sent as 2^53-1; pass a `bigint` to state a larger count, up to `9223372036854775807n` (cleat#5214).
   */
  awaitPromise<T = unknown>(id: string, timeoutMs?: number | bigint): Promise<AwaitedPromise<T>>;
  /**
   * Settle a promise with a value, JSON-encoded: `"ok"` is stored as `"ok"`, with its quotes. `rawText("ok")` stores the text `ok` as given, as
   * Go and Python do. Rejects if the id is unknown to the host.
   */
  resolvePromise(id: string, value: unknown): Promise<void>;
  /** Settle a promise with an error. Rejects if the id is unknown to the host. */
  rejectPromise(id: string, error: string): Promise<void>;
  /**
   * Register work to run when the workflow finishes — after it returns or throws, in REVERSE registration order, each body
   * awaited and a failing body not stopping the rest.
   *
   * A body that returns after `continueAsNew` runs its defers too: the engine reports that run as suspended (`continue_as_new`),
   * and the plugin's drain still runs them (cleat#5212).
   *
   * It does NOT run when the workflow suspends on a wait: a suspended run has not finished, and running cleanup at the first sleep
   * would release locks a run that is about to continue still holds. It also does not run when the HOST kills the
   * workflow — this guest exports no drain for the host to call, so the deferred work is lost (cleat#3922, and stated in
   * DIVERGENCES.md).
   *
   * Resolves with the id the host minted for this registration (`defer-<step>`), as Go's and Python's do (cleat#5213). Rejects in a defer body
   * (this one, or one that runs after `continueAsNew`): the SDK refuses it before any host call, so the registration is not recorded
   * only to be dropped — in the guest's own drain after a continuation the host does not refuse it (cleat#5212).
   */
  defer(fn: () => unknown | Promise<unknown>, description?: string): Promise<string>;
}

// What a group module is handed instead of importing this file. `settle`, `encode` and `parseJSON` are function declarations, so
// they are available here although they are written above and below.
const helpers: Helpers = { settle, encode, encodeArg, isRawText, parseJSON, inDeferPhase: () => inDeferPhase, deferPhaseRefusal };

const ctx: Ctx = {
  workflowId: () => __cleat_workflow_id(),
  call: (service, operation, request) => settle(__cleat_call(service, operation, encode(request ?? null))).then(parseJSON) as Promise<never>,
  // `dispatchThen` delivers any pending update before the call (groups/updates.ts); with none pending it is the call, unchanged.
  sleep: (ms) => dispatchThen(() => settle<null>(__cleat_sleep(ms))).then(() => undefined),
  waitForSignal: (name, timeoutMs = 24 * 60 * 60 * 1000) =>
    dispatchThen(() => settle<{ name: string; payload: string; timedOut: boolean }>(__cleat_await_signals(JSON.stringify(Array.isArray(name) ? name : [name]), waitMs(timeoutMs)))).then((s) => ({
      name: s.name,
      payload: parseJSON(s.payload),
      payloadText: s.payload,
      timedOut: s.timedOut,
    })),
  child: <T>(name: string, input?: unknown) =>
    settle<string>(__cleat_child_workflow(name, encode(input ?? null))).then((runId) => dispatchThen(() => settle<string>(__cleat_await_child(runId))).then((r) => parseJSON(r) as T)),
  now: () => __cleat_now(),
  random: () => BigInt(__cleat_random()),
  uuid: (seed = "") => __cleat_uuid(seed),
  callRaw: (service, operation, requestJson) => settle(__cleat_call(service, operation, requestJson)).then(parseJSON) as Promise<never>,
  log: (message) => __cleat_log(message),
  canonical: (jsonText) => {
    const out = __cleat_json_stringify(jsonText);
    if (out === "") throw new Error("the host refused to canonicalise: " + jsonText.slice(0, 80));
    return out;
  },
  // cleat#4113: freeze a value. Ask the host first, SYNCHRONOUSLY (the order of host calls is part of the history), so `compute` does not run on a replay.
  sideEffect: <T>(compute: () => T) => {
    const raw = __cleat_side_effect_recorded();
    const looked = JSON.parse(raw) as Envelope;
    if (looked.suspended || looked.err !== undefined) return settle<T>(raw);
    if (looked.ok !== null && looked.ok !== undefined) return Promise.resolve(parseJSON((looked.ok as { recorded: string }).recorded) as T);
    return settle<string>(__cleat_side_effect(encode(compute()))).then((v) => parseJSON(v) as T);
  },
  sideEffectWrite: (text) => settle<string>(__cleat_side_effect(text)),
  setQueryState: (key, value) => __cleat_set_query_state(key, value),
  version: () => __cleat_version(),
  minVersion: () => __cleat_min_version(),
  runId: () => __cleat_run_id(),
  getScope: () => JSON.parse(__cleat_get_scope()) as Scope,
  setScope: (objectType, instanceKey) => settle<PreviousScope>(__cleat_set_scope(objectType, instanceKey)),
  cancellation: () => JSON.parse(__cleat_poll_cancellation()) as Cancellation,
  createPromise: (name) => settle<string>(__cleat_create_promise(name)),
  awaitPromise: <T>(id: string, timeoutMs = 24 * 60 * 60 * 1000) =>
    dispatchThen(() => settle<{ value: string; timedOut: boolean }>(__cleat_await_promise(id, waitMs(timeoutMs)))).then((r) => ({
      value: parseJSON(r.value) as T,
      valueText: r.value,
      timedOut: r.timedOut,
    })),
  resolvePromise: (id, value) => settle<null>(__cleat_resolve_promise(id, encodeArg(value))).then(() => undefined),
  rejectPromise: (id, error) => settle<null>(__cleat_reject_promise(id, error)).then(() => undefined),
  // Refused in a defer body before the host call, as Go's and Rust's SDKs do (cleat#5212): the host does not refuse it in the guest's own
  // drain after a continue-as-new, where a registration would be recorded and never run.
  defer: (fn, description = "deferred work") =>
    inDeferPhase
      ? deferPhaseRefusal("defer")
      : settle<string>(__cleat_defer(description)).then((id) => {
          defers.push({ id: id, fn: fn });
          return id;
        }),

  // ---- the groups (cleat#3827) ----
  ...makeUpdates(helpers),
  ...makeSignals(helpers),
  ...makeChildren(helpers),
  ...makeDetached(helpers),
  ...makeLocks(helpers),
  ...makeSchedules(helpers),
  ...makeContinuation(helpers),
  ...makeCalls(helpers),
  ...makePlugins(helpers),
  ...makeUtilities(helpers),
};

// ---- deferred work ------------------------------------------------------------------------------------------------------
// The bodies live here, in JavaScript, because that is where the closures are; the host's side is only the ID and the
// phase bracket. Drained in REVERSE order (Go's and Rust's defer order), each body awaited, and one failing body does not
// stop the rest — the same rules as cleat-sdk's run_deferred, which also DRAINS FIRST and runs after, so a body that
// suspends cannot leave the registry half run.
//
// ABI.md 2.10c: the GUEST's drain (R1, `finish`) stops at the first body that suspends, because that body's promise never
// settles. The HOST's drain (R2, `registerDrain`) continues: the suspending body rejects, the catch below isolates it, and
// `__cleat_defer_body_begin` clears the suspended flag before the NEXT body, so its calls reach the host. That clear is per
// BODY, never per call, and the plugin makes it a no-op outside a host drain, so R1 is untouched.
const defers: Array<{ id: string; fn: () => unknown | Promise<unknown> }> = [];

// True while `drainDefers` runs the bodies: the guest's own drain and the host's, which both go through it. Mirrors the plugin's
// `__cleat_defer_phase` flag, which tells the host and which this layer cannot read back.
let inDeferPhase = false;

// Rust's `defer_phase_refusal` text, with the TypeScript member's name.
function deferPhaseRefusal(what: string): Promise<never> {
  return settle<never>(
    JSON.stringify({
      err:
        `cleat: ${what} is not allowed from inside a defer body: the defer table is drained before the first body runs and the workflow's ` +
        "result is already decided, so this would be recorded durably and never taken (IMPROVEMENT-PLAN 3.35 phase 4)",
    }),
  );
}

async function drainDefers(): Promise<number> {
  const taken = defers.splice(0, defers.length);
  let ran = 0;
  __cleat_defer_phase(true);
  inDeferPhase = true;
  try {
    for (let i = taken.length - 1; i >= 0; i--) {
      ran++;
      try {
        // R2: one suspended-flag clear per BODY (never per call), so a body that handles its own suspension is still refused
        // within that body (O2). A no-op outside a host drain, so the guest's own drain (R1) is unchanged.
        __cleat_defer_body_begin();
        await taken[i].fn();
      } catch {
        // Ordinary failures are isolated here and in both Rust drains.
        // On the host settle() path, this catch lets the drain continue after a suspension,
        // as Rust's __cleat_run_deferred does.
      }
    }
  } finally {
    inDeferPhase = false;
    __cleat_defer_phase(false);
  }
  return ran;
}

// The host-driven drain (cleat#3826). A defer segment suspends at the first new call, and a suspended segment does not drain
// its own table (`finish` returns early), so the HOST calls the module's `__cleat_run_deferred` export, which is the plugin's
// `cleat_run_drain`. That evaluates a small module of its own which calls THIS, by way of `globalThis`: the registry lives in
// this module's scope, and Javy evaluates the bundle afresh on every call, so only the context's globals survive from the
// entry point's call to the host's. Registered by `entry` below -- the evaluation that ran the workflow is the one whose
// `defers` the bodies were pushed to. It reports how many bodies ran, and never a result: the outcome was already decided.
// This drain continues past a body whose suspension reached `settle()` (R2); see `drainDefers`.
function registerDrain(): void {
  (globalThis as { __cleat_drain?: () => void }).__cleat_drain = () => {
    drainDefers().then(__cleat_drain_done, () => __cleat_drain_done(0));
  };
}

/**
 * Wraps an async workflow function as the zero-argument function Javy exports. It reads the ABI input, runs `fn`, and
 * reports the outcome through the plugin: a value becomes the JSON result, a rejection or a throw becomes an error
 * result, and a promise that never settles (a suspension) reports nothing, which the plugin turns into the sentinel.
 */
// Every value that leaves the guest (a call's request, a child's input, a side effect, the result) is encoded here. A silent null is a
// data change; a failure is visible, and it is what the Go SDK does (json: unsupported value: NaN / +Inf / -Inf). Measured in xlang/.
function encode(v: unknown): string {
  if (typeof NAN_POLICY !== "undefined" && NAN_POLICY === "lenient") return JSON.stringify(v);
  return JSON.stringify(v, (_k, x) => {
    if (typeof x === "number" && !Number.isFinite(x)) throw new Error(`json: unsupported value: ${Number.isNaN(x) ? "NaN" : x > 0 ? "+Inf" : "-Inf"}`);
    return x;
  });
}

// A payload ARGUMENT as text: a top-level rawText(...) goes as its text, byte for byte, and anything else is `encode`d. Only the members
// that accept a rawText call this; everything else calls `encode`, which refuses a RawText through its `toJSON`.
function encodeArg(v: unknown): string {
  return v instanceof RawTextValue ? v.text : encode(v);
}

function isRawText(v: unknown): boolean {
  return v instanceof RawTextValue;
}

// The workflow's result as text. Canonical by default: parsed and re-encoded by the host (Go encoding/json), so a TS result is
// byte-identical to what a Go or Rust workflow returning the same value would produce. If the host refuses (it cannot, for text
// JSON.stringify produced) the raw text is sent rather than losing the result.
function resultText(v: unknown): string {
  const raw = encode(v);
  if (typeof RESULT_CANONICAL !== "undefined" && RESULT_CANONICAL === false) return raw;
  const canon = __cleat_json_stringify(raw);
  return canon === "" ? raw : canon;
}

// ---- source maps -------------------------------------------------------------------------------------------------------
// The build appends `globalThis.__cleat_sm = <JSON>` to the bundle (build.sh): {"s": [source paths], "m": esbuild's mappings string}.
// QuickJS reports a frame as `function.mjs:LINE:COL`, a position in the BUNDLE; this rewrites each such frame to the original
// `src.ts:LINE:COL`. Decoded lazily, once, at the first error, so a workflow that never fails pays only for the string in its heap.
// Absent (SOURCEMAP=0 builds) or unparsable: the stack is returned untouched, never replaced by a guess.
const B64 = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
let SM: { s: string[]; lines: number[][][] } | null | undefined;
function loadMap(): { s: string[]; lines: number[][][] } | null {
  if (SM !== undefined) return SM;
  SM = null;
  try {
    const raw = (globalThis as { __cleat_sm?: string }).__cleat_sm;
    if (!raw) return SM;
    const j = JSON.parse(raw) as { s: string[]; m: string };
    const lines: number[][][] = [];
    let sIdx = 0, sLine = 0, sCol = 0;
    for (const line of j.m.split(";")) {
      const segs: number[][] = [];
      let gCol = 0;
      if (line) {
        for (const seg of line.split(",")) {
          const f: number[] = [];
          let shift = 0, val = 0;
          for (let i = 0; i < seg.length; i++) {
            const d = B64.indexOf(seg[i]);
            val += (d & 31) << shift;
            if (d & 32) shift += 5;
            else { f.push(val & 1 ? -(val >>> 1) : val >>> 1); val = 0; shift = 0; }
          }
          gCol += f[0];
          if (f.length >= 4) { sIdx += f[1]; sLine += f[2]; sCol += f[3]; segs.push([gCol, sIdx, sLine, sCol]); }
        }
      }
      lines.push(segs);
    }
    SM = { s: j.s, lines };
  } catch { SM = null; }
  return SM;
}
function mapStack(stack: string): string {
  const m = loadMap();
  if (!m) return stack;
  return stack.replace(/function\.mjs:(\d+):(\d+)/g, (whole, l: string, c: string) => {
    const segs = m.lines[Number(l) - 1];
    if (!segs) return whole;
    const col0 = Number(c) - 1; // QuickJS columns are 1-based, the map's are 0-based
    let best: number[] | undefined;
    for (const sg of segs) { if (sg[0] <= col0) best = sg; else break; }
    return best ? `${m.s[best[1]]}:${best[2] + 1}:${best[3] + 1}` : whole;
  });
}

export function workflow<I = unknown, O = unknown>(fn: (ctx: Ctx, input: I) => O | Promise<O>): () => void {
  return function entry(): void {
    // A module instance can serve more than one call, and a body that re-runs on replay re-registers everything it had:
    // without this the registry would accumulate a duplicate per segment.
    defers.length = 0;
    registerDrain();
    let input: I;
    try {
      input = JSON.parse(__cleat_args() || "null") as I;
    } catch (e) {
      __cleat_fail(`the workflow input is not valid JSON: ${(e as Error).message}`);
      return;
    }
    Promise.resolve()
      .then(() => fn(ctx, input))
      .then(
        async (v) => {
          await finish();
          __cleat_result(resultText(v === undefined ? {} : v));
        },
        async (e) => {
          if (e instanceof SuspendSignal) return; // the throw-mode control only: a suspension that surfaced as an exception
          await finish();
          __cleat_fail(e instanceof Error ? `${e.name}: ${e.message}${e.stack ? "\n" + mapStack(e.stack) : ""}` : String(e));
        },
      )
      // An exception in the success handler above is NOT caught by the failure handler beside it, and would be dropped: the plugin
      // would then report only "the workflow returned no result" and the cause (a result that will not serialise, say) is lost.
      .catch((e) => __cleat_fail(`could not return the result: ${e instanceof Error ? e.message : String(e)}`));
  };
}
