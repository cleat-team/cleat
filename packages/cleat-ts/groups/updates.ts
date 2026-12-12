// The `updates` group of host-call bindings (cleat#3827): workflow updates, a request/reply call into a RUNNING workflow that
// can both change its state and return a value to the caller.
//
// THE DISPATCH IS HERE, NOT IN THE PLUGIN. A handler is an ordinary async function and may await a durable call, so Rust cannot
// run it: it would have to wait for a promise only this event loop settles. The plugin binds `cleat_register_update_handler`,
// `cleat_poll_update` and `cleat_complete_update`, and this file does what `cleat-sdk`'s `dispatch_updates` does for Rust.
//
// WHERE IT RUNS. A host-delivered update cannot interrupt a workflow; something in the guest has to ask. It has to ask at a fixed
// PROGRAM POSITION, not at a moment in time, because replay re-executes the guest and matches each host call against the recorded
// history in order (engine/updater.go). So, exactly as the Rust and Go SDKs do, `dispatchThen` asks immediately BEFORE each call
// that can suspend the workflow -- `sleep`, `waitForSignal`, the wait inside `child`, `awaitPromise` -- and `dispatchUpdates()` is
// there for a workflow that wants more. `waitForEvent` dispatches on entry and again between its slices, when the host interrupts
// the wait for a pending update (cleat#4539; groups/plugins.ts). An update is therefore handled at the next such point and not the
// instant it arrives; for a run waiting in `waitForEvent` that point is the wake that follows the update (READ: groups/plugins.ts). When
// that wake falls in the gap of a drain already running, the resume still polls synchronously and hands the delivery to that drain
// (`dispatchResumeThen`), so the poll stays the next host call; the resumed wait itself is made only after the drain has ended.
//
// THE POLL IS SYNCHRONOUS, and that is what keeps a workflow that never receives an update unchanged: `__cleat_poll_update()`
// answers `null` when nothing is pending, and then the call proceeds in the same tick with no extra `await`. Only a delivery
// makes anything asynchronous.
//
// EVERY DELIVERED UPDATE IS ANSWERED, as in Rust: a name with no handler, a validator that refuses and a handler that throws all
// complete the request with an error. Leaving one uncompleted would leave the caller holding a promise nothing settles.
//
// THE HANDLER RE-RUNS ON EVERY REPLAY, and that is the point: the durable facts are its input and its output, not its execution,
// and re-running it is what rebuilds the state it changed. Durable calls the handler makes replay in order like any others.

import type { Helpers } from "./helpers";

declare function __cleat_register_update_handler(name: string): string;
declare function __cleat_poll_update(): string;
declare function __cleat_complete_update(requestId: string, resultJson: string, errMsg: string): string;

export interface UpdatesCtx {
  /**
   * Register the handler for updates named `name`. It receives the update's payload (parsed as JSON when it is JSON, otherwise
   * the string as sent) and returns the value the caller gets back; a throw rejects the caller with the error's message.
   *
   * `validate`, when given, runs FIRST and decides whether the update is accepted: it must have no effect on the workflow, and a
   * throw refuses the update with that message without running the handler. That read-only first step is what makes an update
   * different from a signal.
   *
   * Registration is a recorded step, so register at the same point on every run (normally at the top of the workflow) and not
   * conditionally on something that can differ across a replay. A handler that returns nothing answers the caller with `null`.
   */
  registerUpdateHandler<I = unknown, O = unknown>(name: string, handler: (input: I) => O | Promise<O>, validate?: (input: I) => void | Promise<void>): Promise<void>;
  /**
   * Deliver and run every update pending for this run now. The SDK already does this before each call that can suspend, so an
   * ordinary workflow needs no update-specific code; call it where you want an update handled at a point of your own choosing.
   */
  dispatchUpdates(): Promise<void>;
  /**
   * Who sent the update whose validator or handler is running, or `null` when it has no caller (or no update is running).
   *
   * Mirrors Go's `UpdateCaller`. `subject` is a name the edge attributed to the sender, NOT a verified end user; it is `""` when the
   * caller document has no string `sub`. `document` is the caller's JSON text exactly as delivered, never re-encoded: parse it
   * yourself. The value is read from the delivery on a live update and from the recorded history event on replay, so it is the same
   * on both. It is set for the validator and the handler and cleared when they finish.
   *
   * Read it only inside the validator or handler (DERIVED from `drain`/`runOne`, no test pins it): handlers run one at a time, so
   * workflow code running concurrently with an awaiting handler (another `Promise.all` branch) sees that handler's caller.
   */
  updateCaller(): UpdateCaller | null;
}

/** The caller of an update: `subject` is not a verified end user, and `document` is the caller's JSON text as delivered. */
export interface UpdateCaller {
  subject: string;
  document: string;
}

/** What `__cleat_poll_update` hands back for one delivery. `request_id` is opaque: it goes back to `complete` unchanged. */
interface Delivery {
  name: string;
  payload: string;
  request_id: string;
  /** The update's caller, or null (cleat#4514). Built by `poll`, never copied from the envelope. */
  caller: UpdateCaller | null;
}

// The caller of the update whose validator or handler is running. Set only when the delivery has one and cleared in `runOne`'s `finally`.
let current: UpdateCaller | null = null;

function asCaller(c: unknown): UpdateCaller | null {
  if (typeof c !== "object" || c === null) return null;
  const { subject, document } = c as { subject?: unknown; document?: unknown };
  return typeof subject === "string" && typeof document === "string" ? { subject, document } : null;
}

type Handler = { run: (input: never) => unknown; validate?: (input: never) => void | Promise<void> };

const handlers = new Map<string, Handler>();
let helpers: Helpers;
// Re-entrancy guard. Every dispatch point is a suspension point and a handler is ordinary workflow code that may sleep or await,
// so without this a handler doing either would re-enter dispatch and recurse. Nesting would also be wrong if it terminated: the
// inner dispatch would interleave a second update's events inside the first one's, and the received/completed pair would no
// longer bracket the handler that produced it.
let dispatching = false;

type Polled = { none: true } | { suspended: true } | { delivery: Delivery };

function poll(): Polled {
  const r = JSON.parse(__cleat_poll_update()) as {
    ok?: { name: string; payload: string; request_id: string } | null;
    caller?: unknown;
    err?: string;
    suspended?: true;
  };
  if (r.suspended) return { suspended: true };
  // An error from the host (a defer phase refuses new work; an unreadable envelope) is "nothing to deliver": the call this was
  // placed before goes ahead, as it does in Rust, where `poll_update` reporting an error ends the dispatch loop.
  if (r.err !== undefined || r.ok === null || r.ok === undefined) return { none: true };
  delivered++;
  // Field by field: `r.ok` holds the envelope's own `caller` object, which is not an `UpdateCaller` and must not leak through.
  return { delivery: { name: r.ok.name, payload: r.ok.payload, request_id: r.ok.request_id, caller: asCaller(r.caller) } };
}

function message(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

async function runOne(d: Delivery): Promise<void> {
  // Set only when the delivery has a caller, as Go does: an unconditional set would write null for a caller-less delivery and
  // hide a clear that did not run. A handler that suspends never reaches the `finally`, which is right: the segment ends there and
  // the replay sets the caller again from the history event.
  try {
    if (d.caller) current = d.caller;
    const entry = handlers.get(d.name);
    let result = "null";
    let failure = "";
    if (entry === undefined) {
      failure = `cleat: no update handler registered for "${d.name}"`;
    } else {
      try {
        const input = helpers.parseJSON(d.payload) as never;
        if (entry.validate) await entry.validate(input);
        const out = await entry.run(input);
        result = helpers.encode(out === undefined ? null : out);
      } catch (e) {
        failure = message(e) || "the update handler failed";
      }
    }
    // Every path completes the request. A completion the host refuses is not retried here: it is the host's answer.
    await helpers.settle<null>(__cleat_complete_update(d.request_id, failure === "" ? result : "", failure)).catch(() => undefined);
  } finally {
    current = null;
  }
}

// Number of updates delivered so far (counted when a poll answers with one), read by waitForEvent's resume path (cleat#4539).
let delivered = 0;
export function deliveredCount(): number {
  return delivered;
}
// Deliveries polled by a waitForEvent resume while a drain was running, in poll order. The drain takes them before it polls
// itself. READ: `drainInner` shifts one before it calls `poll()`, and runs it with `await runOne`, so each is run to completion before the next
// starts and is not nested inside another handler. MEASURED only in part: in the gap test's F rows the gap's echo `plugin_call` is recorded
// inside r-gap-2's received/completed pair, so "bracketed by its own pair" holds for the update rows and not for every call between them.
const handoff: Delivery[] = [];

// Settles one microtask hop AFTER the running drain's own promise, because it is derived from it with .then. ORDER (MEASURED: T-gap (d),
// TestTypeScriptAWaitForEventStartedInADrainGapKeepsThePollNext): a caller chained directly on drain(...) -- the wait whose interruption started this
// drain -- resumes BEFORE a wait that joined it through whenIdle. Resolving this in drainInner's `finally` instead would settle it before `p` and flip that
// order: the joining wait would resume first, and the starting wait would be held behind it past its own deadline. READ: `drainInner` parks on a
// promise that never settles when its poll answers "suspended", so this promise never settles either, as every call made after a suspension.
// UNMEASURED: no test ends a drain in a suspension and then makes a resumed call.
let drainDone: Promise<void> = Promise.resolve();

function drain(first: Delivery): Promise<void> {
  const p = drainInner(first); // sets `dispatching` synchronously, before its first await
  drainDone = p.then(
    () => undefined,
    () => undefined,
  );
  return p;
}

// Calls `call` only when no drain is running, and re-checks after each drain ends: a callback released by the same drain end can start a new drain
// before this one's turn (READ: dispatchResumeThen below). MEASURED: without the re-check (mutant N2) the gap test goes red at (b), (d) and (e).
function whenIdle<T>(call: () => Promise<T>): Promise<T> {
  return dispatching ? drainDone.then(() => whenIdle(call)) : call();
}

async function drainInner(first: Delivery): Promise<void> {
  dispatching = true;
  try {
    let next: Polled = { delivery: first };
    while ("delivery" in next) {
      await runOne(next.delivery);
      const handed = handoff.shift();
      next = handed !== undefined ? { delivery: handed } : poll();
    }
    if ("suspended" in next) await new Promise<void>(() => {}); // never settles, as every call made after a suspension
  } finally {
    dispatching = false;
  }
}

/**
 * Run `call` after delivering any pending update. Used by index.ts before each call that can suspend. With nothing pending it
 * is `call()` in the same tick, so a workflow that never receives an update is not changed by it.
 */
export function dispatchThen<T>(call: () => Promise<T>): Promise<T> {
  if (dispatching) return call();
  const p = poll();
  if ("none" in p) return call();
  if ("suspended" in p) return new Promise<T>(() => {});
  return drain(p.delivery).then(call);
}

/**
 * `dispatchThen` for the resume of an interrupted `waitForEvent`. The host's poll is ALWAYS made now, synchronously, so it is the next host call after the
 * interruption (ABI.md 2.61) however many calls the workflow makes in the same tick. What differs is when the resumed call is made.
 *
 * THE RESUMED CALL IS MADE ONLY WHEN NO DRAIN IS RUNNING (cleat#4539). The engine does not interrupt a wait while an update is open in this execution
 * (READ: engine/wait_for_event_interrupt.go, waitInterruptMayApply: no open update), and the update the poll just delivered stays open until its handler has
 * run. A resumed call made right after the poll was therefore made with that update open, could not be interrupted for the rest of the wait, and handled the
 * next update only when the wait returned (MEASURED: T-gap (a), (b), (e), (h) red on the synchronous resume, mutant N1). So the call waits for the drain
 * (`whenIdle`), and the delivery a running drain has not yet taken is handed to it.
 *
 * COST, labelled: a wait resumed after a drain is made after the update's handler has returned. A handler that itself suspends on a durable call delays
 * the resumed wait past its deadline (UNMEASURED: no test has a suspending handler). Concurrent waits take turns (READ: the binding's `guarded` and the
 * engine's refusal of work after a suspension; MEASURED: T-gap (d)): the one whose interruption started the drain resumes first.
 *
 * DEADLOCK, documented and not detected: a handler that awaits the promise of a `waitForEvent` started outside it, in a drain gap, after that wait was
 * interrupted. The drain waits on the handler, the handler on the wait, and the wait's resume on the drain. A wait made INSIDE a handler cannot reach it,
 * because the host never interrupts a wait while an update is open (READ: waitInterruptMayApply).
 */
export function dispatchResumeThen<T>(call: () => Promise<T>): Promise<T> {
  const p = poll(); // ALWAYS synchronous: the next host call after code 9
  if ("suspended" in p) return new Promise<T>(() => {});
  if (!dispatching) {
    if ("none" in p) return call(); // an idle resume: the same tick
    return drain(p.delivery).then(() => whenIdle(call));
  }
  // READ (drainInner): a handoff is always consumed, because a drain yields only at `await runOne`, after which it shifts `handoff` before it polls,
  // or at the never-settling suspension await, after which a poll answers `suspended`.
  if ("delivery" in p) handoff.push(p.delivery);
  return whenIdle(call);
}

export function makeUpdates(h: Helpers): UpdatesCtx {
  helpers = h;
  return {
    registerUpdateHandler: <I, O>(name: string, handler: (input: I) => O | Promise<O>, validate?: (input: I) => void | Promise<void>) => {
      handlers.set(name, { run: handler as Handler["run"], validate: validate as Handler["validate"] });
      return h.settle<null>(__cleat_register_update_handler(name)).then(() => undefined);
    },
    dispatchUpdates: () => {
      if (dispatching) return Promise.resolve();
      const p = poll();
      if ("none" in p) return Promise.resolve();
      if ("suspended" in p) return new Promise<void>(() => {});
      return drain(p.delivery);
    },
    updateCaller: () => current,
  };
}
