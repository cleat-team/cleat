// The `plugins` group of host-call bindings (cleat#3827 group I).
//
// Four calls that share one registry: the plugin's `plugin_call`, `plugin_call_streaming`, and the engine's
// `cleat_wait_for_event` and `cleat_wait_for_event_resumable` -- the last two because the claim loop calls the plugin path
// on every attempt, so they are scripted through the same registry. `waitForEvent` calls the resumable one (cleat#4539).
// Conventions: groups/README.md.

import type { Helpers } from "./helpers";
import { deliveredCount, dispatchThen, dispatchResumeThen } from "./updates";

declare function __cleat_plugin_call(plugin: string, func: string, input: string): string;
declare function __cleat_plugin_call_streaming(plugin: string, func: string, input: string): string;
// No longer called by `waitForEvent`. It stays declared because the binding is still installed and bound in
// host-calls.d/plugins.json, and because the test fixture's "old" mode calls it to compare the two. READ:
// tests/typescript/typescript_bindings_test.go, TestEveryHostCallIsBoundOrListed (a bound global this package does not declare would fail it);
// not run with this declaration removed, so UNMEASURED.
declare function __cleat_wait_for_event(
  plugin: string,
  func: string,
  input: string,
  namesJson: string,
  timeoutMs: number,
): string;
// ONE resumable call, never a loop (cleat#4539, ABI.md 2.61). `deadlineMs` and `attempt` are decimal strings, "0" and "0" on
// the first call and what the host returned on every later one. Envelope: {"ok":{"event":s}} |
// {"ok":{"interrupted":{"deadlineMs":s,"attempt":s}}} | {"err":s} | {"suspended":true}.
declare function __cleat_wait_for_event_resumable(
  plugin: string,
  func: string,
  input: string,
  namesJson: string,
  timeoutMs: number,
  deadlineMs: string,
  attempt: string,
): string;

export interface WaitForEventOptions {
  /** The claim-shaped function's input. Omitted means `null`, as `call` does. */
  input?: unknown;
  /** How long the host keeps registering and re-claiming. Defaults to 24 hours, as `waitForSignal` does. */
  timeoutMs?: number;
}

/** One chunk of a streamed plugin answer, as the host emits it. */
export interface StreamChunk {
  /** Position in the stream, from 0. */
  i: number;
  /** The chunk's content. */
  c: string;
  /** Whether this is the last chunk. */
  f: boolean;
}

export interface PluginsCtx {
  /**
   * Call a named plugin function and resolve with its JSON answer.
   *
   * On replay the recorded answer is returned and the plugin is not called again, except where the function was
   * registered with a policy that permits re-invocation.
   *
   * `input` is JSON-encoded; `rawText(text)` sends the text as given instead (see `rawText`).
   */
  pluginCall<T = unknown>(plugin: string, func: string, input?: unknown): Promise<T>;

  /**
   * The streaming form of {@link pluginCall}.
   *
   * Resolves with the CHUNK ARRAY as the host emits it — `[{ i: 0, c: "a", f: false }, …]` — not a joined string. `i` is
   * the chunk's index, `c` its content, `f` whether it is the last one. Reading it as a joined answer is the mistake this
   * signature exists to make impossible: an earlier draft of the docs said the host assembled the chunks, and it does not.
   *
   * On replay, as `pluginCall`: the recorded chunks are used. `input` is JSON-encoded; `rawText(text)` sends the text as given instead (see `rawText`).
   */
  pluginCallStreaming(plugin: string, func: string, input?: unknown): Promise<StreamChunk[]>;

  /**
   * Wait for an external event, claimed by `plugin.func` and woken by any of `signalNames`.
   *
   * The function must be CLAIM-SHAPED: its JSON answer carries a boolean `found`. `true` returns that answer; `false`
   * means the host registers the workflow as an awaiter and waits. An answer with no boolean `found` is reported as a
   * failure rather than waited on, so a function that never answers the question cannot burn the whole budget.
   *
   * A TIMEOUT REJECTS, with the host's message. That differs from `waitForSignal`, which resolves with
   * `{timedOut: true}`: the host reports this one as a call failure, so a `catch` is what distinguishes "no event"
   * from "an event".
   *
   * That is not a divergence between languages, and it was checked rather than assumed: AssemblyScript's
   * `waitForEventMs` reports the same timeout the same way (its `errCode` path sets `error`), and Go's
   * `PluginCallTyped` returns `(Resp, error)`. The two host calls simply answer a timeout differently, and every SDK
   * mirrors its own export. What follows is that `waitForEvent` and `waitForSignal` cannot be caught by one shape.
   *
   * On replay every claim attempt is recorded, so the same claims are answered and the wait does not re-poll live.
   *
   * UPDATES (cleat#4539). Each statement carries one label: READ (a place), MEASURED (a test) or UNMEASURED.
   * - An update that arrives inside a slice of the wait is handled at the wake that follows it, not when the wait returns: the host interrupts
   *   the wait, the SDK runs the handler, and the wait resumes with its ORIGINAL deadline. MEASURED: `go test ./tests/typescript/ -run
   *   'TestTypeScriptAnUpdateArrivingDuringWaitForEventIsHandledAtItsOwnWake|InterruptedTwice'`, and the gap test below for a resumed slice.
   * - One pending when the wait starts, or between the entry poll and the first claim, is handled at that wake on a worker of this release (the
   *   engine's check F, cleat#4746). MEASURED: TestTypeScriptAWaitForEventStartedInADrainGapKeepsThePollNext (a). One pending when a slice
   *   expires is handled at that wake too: READ for this SDK (ABI.md 2.61), not measured here. On a worker that has only part 1 it is handled
   *   when the wait returns (READ: ABI.md 2.61).
   * - A single wait whose update handler returns ends at its original deadline. MEASURED: TestTypeScriptAWaitForEventInterruptedTwiceStillEndsAtItsOriginalDeadline
   *   and the gap test (b). The resumed call is made after the update's handler has returned, so a handler that itself suspends on a durable
   *   call (`sleep`, a promise) delays it and the wait's duration can pass its deadline; the timeout is still reported. UNMEASURED: no test has
   *   a suspending handler.
   * - Two waits outstanding at once take turns: only one wait can be suspended in a segment, so the one resumed second is made after the first
   *   returns (READ: the runtime plugin's `guarded`; MEASURED: the gap test (d)). The wait whose interruption started the drain resumes first.
   *   If the second wait's own deadline is earlier than the first's, it ends when the first returns, after its deadline. UNMEASURED: no test
   *   runs a second wait with the earlier deadline.
   * - Inside an update handler the wait is not interrupted (READ: engine/wait_for_event_interrupt.go, waitInterruptMayApply: no update is open),
   *   so another update is handled when that wait returns. The same holds for a wait started by code outside the handler while a handler's
   *   update is still open, such as a branch that continues in the same microtask turn after the handler resolves a promise it awaits
   *   (READ: the same predicate. The gap test's `in-bracket` ticks MEASURE that this shape occurs, by logging where the gap wait's first claim
   *   falls; no assertion shows when the next update is handled there, so that part is UNMEASURED).
   * - A handler that awaits the promise of a `waitForEvent` started outside it, in the gap of a running drain, after that wait was interrupted,
   *   cannot finish: the drain waits on the handler, the handler on the wait, and the wait's resume on the drain. The SDK neither detects nor
   *   bounds it. UNMEASURED.
   * - A workflow built with this SDK needs a worker of this release (READ: the host registers only the imports a module asks for).
   *
   * A durable call the workflow makes in the same tick as this wait, at the wake that handles an update, is recorded after the update's
   * `update_received` and before its `update_completed` (MEASURED: TestTypeScriptAHostCallInTheSameTickAsAnInterruptedWaitForEventDoesNotDiverge).
   */
  waitForEvent<T = unknown>(
    plugin: string,
    func: string,
    signalNames: string | string[],
    opts?: WaitForEventOptions,
  ): Promise<T>;
}

// Consecutive resumes that delivered nothing before the wait fails (READ: the host interrupts only for a pending update).
const MAX_IDLE_RESUMES = 8;
// The host keeps re-claiming rather than polling at a fixed rate, so this is the caller's total budget, not one
// attempt's wait. Matches waitForSignal's default.
const DEFAULT_EVENT_TIMEOUT_MS = 24 * 60 * 60 * 1000;

// The interrupted outcome, read from the binding's envelope. undefined for every other envelope (event, err, suspended).
function interruption(raw: string): { deadlineMs: string; attempt: string } | undefined {
  const r = JSON.parse(raw) as { ok?: { interrupted?: { deadlineMs: string; attempt: string } }; err?: string; suspended?: true };
  return r.suspended || r.err !== undefined ? undefined : r.ok?.interrupted;
}

export function makePlugins(h: Helpers): PluginsCtx {
  return {
    pluginCall: (plugin, func, input) =>
      h.settle(__cleat_plugin_call(plugin, func, h.encodeArg(input ?? null))).then(h.parseJSON) as Promise<never>,

    pluginCallStreaming: (plugin, func, input) =>
      h
        .settle<StreamChunk[]>(__cleat_plugin_call_streaming(plugin, func, h.encodeArg(input ?? null)))
        .then(h.parseJSON) as Promise<StreamChunk[]>,

    // WRAPPED IN dispatchThen, as `sleep`, `waitForSignal`, the wait inside `child` and `awaitPromise` all are. A wait is
    // one of the fixed program positions an update can be delivered at (groups/updates.ts): without the wrapper a workflow
    // blocked here answers "no update handler registered" for an update that was waiting the whole time. It is also the
    // position with the most to lose from missing it -- nothing else is going to ask while the workflow sits in a wait.
    waitForEvent: (plugin, func, signalNames, opts) => {
      // A budget the host cannot honour is refused here rather than passed through: NaN becomes 0 in the ABI's f64 ->
      // i64 conversion and a negative value makes the first `remaining <= 0` test fire, so both silently mean "no wait at
      // all" -- a timeout reported for a workflow that asked to wait.
      const timeoutMs = opts?.timeoutMs ?? DEFAULT_EVENT_TIMEOUT_MS;
      if (!Number.isFinite(timeoutMs) || timeoutMs < 0) {
        return Promise.reject(
          new Error(`waitForEvent: timeoutMs must be a finite, non-negative number, got ${String(opts?.timeoutMs)}`),
        );
      }
      return dispatchThen(() => {
        // Encoded ONCE, after the entry dispatch exactly as before. READ: every call of one wait passes the same input and names, and the
        // entry dispatch is `dispatchThen` above, which this loop never re-enters (`step` calls `dispatchResumeThen`, not `dispatchThen`).
        // Not checked by a run that counts entry polls, so UNMEASURED.
        const input = h.encode(opts?.input ?? null);
        const names = JSON.stringify(Array.isArray(signalNames) ? signalNames : [signalNames]);
        // Consecutive resumes that delivered no update. READ: the host interrupts only for a pending update (ABI.md 2.61), so a long run of
        // these means the host and the SDK disagree; the bound makes the wait fail instead of recursing without end. UNMEASURED: no test
        // reaches the bound.
        let idle = 0;
        const step = (deadlineMs: string, attempt: string): Promise<unknown> => {
          const raw = __cleat_wait_for_event_resumable(plugin, func, input, names, timeoutMs, deadlineMs, attempt);
          const i = interruption(raw);
          // Decided SYNCHRONOUSLY, with no await between the call and the poll. READ: ABI.md 2.61 requires the poll to be the next
          // host call after the interruption, because the host leaves the interrupted slice's await row unconsumed for it; and
          // dispatchResumeThen's poll is synchronous, so it is that next call even when the workflow made a call of its own in the
          // same tick. MEASURED, with the decision moved into a `.then` (mutant M4): `go test ./tests/typescript/ -run
          // TestTypeScriptAHostCallInTheSameTickAsAnInterruptedWaitForEventDoesNotDiverge` goes red. Every other envelope goes through
          // settle, exactly as before.
          if (i !== undefined) {
            const before = deliveredCount();
            // dispatchResumeThen polls synchronously even while a drain is running and queues the delivery for it, so the poll is
            // the next host call whatever the workflow does in the same tick; the resumed call itself is made only once no drain is running, so
            // no update is open when it is made (READ: groups/updates.ts, dispatchResumeThen).
            return dispatchResumeThen(() => {
              idle = deliveredCount() === before ? idle + 1 : 0;
              if (idle >= MAX_IDLE_RESUMES) {
                return Promise.reject(new Error(`waitForEvent: the host interrupted the wait ${idle} times in a row with no update to deliver`));
              }
              return step(i.deadlineMs, i.attempt);
            });
          }
          return h.settle<{ event: string }>(raw).then((r) => h.parseJSON(r.event));
        };
        return step("0", "0");
      }) as Promise<never>;
    },
  };
}
