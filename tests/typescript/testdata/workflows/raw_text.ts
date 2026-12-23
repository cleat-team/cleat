import { rawText, workflow } from "@cleat/ts";

// cleat#5241, cleat#5218: `rawText(text)` is the way a member that JSON-encodes its argument sends a text as given. Every entry
// reports the rejection it saw, so one run reads both the accepted and the refused cases; the test reads the history for what
// actually crossed to the host.

const messageOf = async (p: () => Promise<unknown>): Promise<string> => {
  try {
    await p();
    return "";
  } catch (e) {
    return (e as Error).message;
  }
};

// A text of `n` characters, sent through `send` as a rawText or as a plain value. The text is built here, not carried in the input, so
// the workflow input is not what the test's payload limit is measured against.
export const rawTextSend = workflow<{ n: number; raw: boolean }, { message: string }>(async (ctx, input) => {
  const text = "a".repeat(input.n);
  return { message: await messageOf(() => ctx.send("email", "notify", input.raw ? rawText(text) : text)) };
});

// Three sends, in order: the raw text `ok`, the plain string `ok`, and an object. Each is recorded with the bytes that crossed.
export const rawTextValues = workflow(async (ctx) => {
  await ctx.send("email", "notify", rawText("ok"));
  await ctx.send("email", "notify", "ok");
  await ctx.send("email", "notify", { a: 1 });
  return null;
});

// The same text settled two ways: the store holds `ok` for the first and `"ok"` for the second (cleat#5218).
export const rawTextResolve = workflow<Record<string, never>, { raw: string; value: string }>(async (ctx) => {
  const raw = await ctx.createPromise("raw");
  const value = await ctx.createPromise("value");
  await ctx.resolvePromise(raw, rawText("ok"));
  await ctx.resolvePromise(value, "ok");
  return { raw, value };
});

// An empty input, raw and as a value. There is no workflow store, so both are refused after the host records what it was given.
export const rawTextCronEmpty = workflow(async (ctx) => {
  await messageOf(() => ctx.scheduleCron("wf", "0 0 1 1 *", { input: rawText("") }));
  await messageOf(() => ctx.scheduleCron("wf", "0 0 1 1 *", { input: "" }));
  return null;
});

// A rawText where it is not accepted, and a text that is not a string. These throw synchronously (from `call`, `send` and `rawText`),
// so they are caught here with try/catch and not with `messageOf`, which would hide the difference.
export const rawTextRefused = workflow<Record<string, never>, Record<string, string>>(async (ctx) => {
  const thrown = (fn: () => unknown): string => {
    try {
      fn();
      return "";
    } catch (e) {
      return `${(e as Error).name}: ${(e as Error).message}`;
    }
  };
  return {
    call: thrown(() => ctx.call("payments", "charge", rawText("x"))),
    nested: thrown(() => ctx.send("email", "notify", { a: rawText("x") })),
    notAString: thrown(() => rawText(5 as unknown as string)),
  };
});

// `callRetry` goes through a plugin binding that re-serialises a VALUE's request (keys in sorted order) and used to refuse any request
// that was not JSON. A rawText is sent as given, so both must hold at once: a raw text that is not JSON reaches the host whole, and a
// value keeps the bytes it always had.
export const rawTextRetry = workflow(async (ctx) => {
  const policy = { maxAttempts: 1, initialIntervalMs: 1, maxIntervalMs: 1 };
  await ctx.callRetry("email", "digest", rawText("not json {"), policy);
  await ctx.callRetry("email", "digest", rawText('{"b":1,"a":2}'), policy);
  await ctx.callRetry("email", "digest", { b: 1, a: 2 }, policy);
  return null;
});
