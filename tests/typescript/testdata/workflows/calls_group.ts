import { CleatError, workflow } from "@cleat/ts";

// The calls-group bindings (cleat#3827, group H): retry, heartbeat, send, scheduleInvoke.
//
// Every service name here is answered by the test's own scripted caller, which for `payments/charge` FAILS on the first attempt
// and succeeds on the second: a caller that only ever succeeded would let a binding that never retried pass.

export const callsRetry = workflow(async (ctx) => {
  const out = await ctx.callRetry<{ id: string }>(
    "payments",
    "charge",
    { amount: 7 },
    { maxAttempts: 3, initialIntervalMs: 1, backoffCoefficient: 2, maxIntervalMs: 4 },
  );
  return { out };
});

// What a rejected call looked like to the workflow: the message, and the code and retryable flag the host's refusal carried
// (cleat#5196). `code` and `retryable` are undefined, and so absent from the result, for an error that has none.
function failed(e: unknown): { message: string; code?: number; retryable?: boolean; isCleatError: boolean } {
  const err = e as CleatError;
  return { message: err.message, code: err.code, retryable: err.retryable, isCleatError: e instanceof CleatError };
}

export const callsRetryExhausted = workflow(async (ctx) => {
  try {
    await ctx.callRetry("payments", "always-fails", {}, { maxAttempts: 2, initialIntervalMs: 1, maxIntervalMs: 2 });
    return { message: "" };
  } catch (e) {
    return failed(e);
  }
});

// A plain call the service fails: the host classifies it, and the rejection carries the code (cleat#5196).
export const callsCallFails = workflow(async (ctx) => {
  try {
    await ctx.call("payments", "always-fails", {});
    return { message: "" };
  } catch (e) {
    return failed(e);
  }
});

// An interval the host refuses (cleat#5216): the SDK checks nothing, so the rejection is the host's, with its code.
export const callsHeartbeatZero = workflow(async (ctx) => {
  try {
    await ctx.callHeartbeat("payments", "slow", { job: 1 }, 0);
    return { message: "" };
  } catch (e) {
    return failed(e);
  }
});

// `maxAttempts` below 1 (cleat#5216): the host refuses it, and nothing is dispatched.
export const callsRetryZeroAttempts = workflow(async (ctx) => {
  try {
    await ctx.callRetry("payments", "charge", {}, { maxAttempts: 0, initialIntervalMs: 1, maxIntervalMs: 2 });
    return { message: "" };
  } catch (e) {
    return failed(e);
  }
});

// The policy of `callsRetry`, run under a host-retry budget it cannot fit (cleat#5215): the host refuses it with code 6 and the
// call REJECTS -- no loop of its own runs the policy instead.
export const callsRetryRefused = workflow(async (ctx) => {
  try {
    await ctx.callRetry("payments", "charge", { amount: 7 }, { maxAttempts: 3, initialIntervalMs: 1, backoffCoefficient: 2, maxIntervalMs: 4 });
    return { message: "" };
  } catch (e) {
    return failed(e);
  }
});

export const callsHeartbeat = workflow(async (ctx) => {
  const out = await ctx.callHeartbeat<{ alive: boolean }>("payments", "slow", { job: 1 }, 50);
  return { out };
});

export const callsSend = workflow(async (ctx) => {
  await ctx.send("email", "notify", { to: "someone@example.test" });
  return { reached: true };
});

export const callsSchedule = workflow(async (ctx) => {
  await ctx.scheduleInvoke("email", "digest", 250, { every: "day" });
  return { reached: true };
});
