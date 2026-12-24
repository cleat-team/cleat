import { workflow } from "@cleat/ts";

// cleat#3827, group G.

// Counts up by continuing as new until it reaches `limit`, then returns where it got to. The call resolves (cleat#5212), and the statement
// AFTER it records a promise: the host refuses that call, because the run has been replaced, so the history carries nothing for it.
export const continuation = workflow<{ n: number; limit: number }, { n: number }>(async (ctx, input) => {
  if (input.n < input.limit) {
    await ctx.continueAsNew({ n: input.n + 1, limit: input.limit });
    await ctx.createPromise("reached-past-continue-as-new"); // runs, and the host refuses it: nothing is recorded
  }
  return { n: input.n };
});

// The versioned form. Whether a worker honours the version is the real-worker test's question; in-process the engine records it.
export const continuationVersioned = workflow<{ version: number }, null>(async (ctx, input) => {
  await ctx.continueAsNew({ carried: true }, { version: input.version });
  return null;
});

// A version that cannot be one: each is caught, so one run reports all of them.
export const continuationBadVersion = workflow<Record<string, never>, Record<string, string>>(async (ctx) => {
  const messageOf = async (v: number): Promise<string> => {
    try {
      await ctx.continueAsNew({}, { version: v });
      return "";
    } catch (e) {
      return (e as Error).message;
    }
  };
  return { zero: await messageOf(0), negative: await messageOf(-3), fractional: await messageOf(1.5), nan: await messageOf(NaN) };
});

// A continueAsNew AFTER the call that suspended the segment, not awaited. Unguarded it would record a continue_as_new event and
// REPLACE the sleep's suspension reason, so the run would restart instead of waiting.
export const continuationLate = workflow(async (ctx) => {
  const p = ctx.sleep(60_000);
  ctx.continueAsNew({ n: 1 });
  await p;
  return null;
});

// cleat-review's probe on cleat#4043: a continueAsNew the host ACCEPTED, not awaited, followed by another guarded call. The host does not
// mark the segment suspended on a continuation, and the binding no longer does (cleat#5212), so listCrons is REFUSED BY THE HOST (cleat#4285)
// where it used to be short-circuited in the plugin; either way it must not record an event for a run that has been replaced. (listCrons is read-only; a scheduleCron or a send in its place would be a real side effect.)
export const continuationThenAnotherCall = workflow(async (ctx) => {
  ctx.continueAsNew({ n: 1 });
  await ctx.listCrons();
  return null;
});

// The same probe through the versioned form, which has its own binding.
export const continuationVersionedThenAnotherCall = workflow(async (ctx) => {
  ctx.continueAsNew({ n: 1 }, { version: 2 });
  await ctx.listCrons();
  return null;
});

// cleat#5212: the call resolves, so a body that returns after it runs its defers. The deferred body records a promise, which the history
// shows exactly once: it is the one event that tells a drain that ran from one that did not. (The `defer` registration is recorded by the body
// before the call, so it is there either way.)
export const continuationDeferThenReturn = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.createPromise("deferred-ran");
  }, "after-continue");
  await ctx.continueAsNew({ n: 1 });
  return "returned";
});

// cleat#5212: a value returned after the call is not the run's result. The run still ends as a continuation, never as completed.
export const continuationThenReturnValue = workflow(async (ctx) => {
  await ctx.continueAsNew({ n: 1 });
  return { returned: true };
});

// cleat#5212: in the drain that follows a continuation the host does not refuse new work, so the SDK does. A defer body that continues as new
// again, or registers another defer, is refused before any host call. Each refusal's text is kept through the query state, because a defer
// body's own return value is not kept.
export const continuationInDeferBody = workflow(async (ctx) => {
  await ctx.defer(async () => {
    try {
      await ctx.continueAsNew("second");
    } catch (e) {
      ctx.setQueryState("continue-refused", (e as Error).message);
    }
    try {
      await ctx.defer(() => undefined, "nested");
    } catch (e) {
      ctx.setQueryState("defer-refused", (e as Error).message);
    }
  }, "defers-in-a-defer");
  await ctx.continueAsNew("first");
});

// cleat#5212: two continuations in one body. The host takes the first and refuses the second, so the first input stands.
export const continuationTwice = workflow(async (ctx) => {
  ctx.continueAsNew("a");
  ctx.continueAsNew("b");
  ctx.log("after both");
});

// cleat#5253: a defer registered AFTER an accepted continuation. The host refuses it (cleat#4285), so the registration must not take and the body
// must not run in the continuation's drain. The body records a promise, the one event that tells a drain that ran it from one that did not.
export const continuationThenDefer = workflow(async (ctx) => {
  await ctx.continueAsNew({ n: 1 });
  await ctx.defer(async () => {
    await ctx.createPromise("refused-defer-ran");
  }, "after-continue");
  return "returned";
});
