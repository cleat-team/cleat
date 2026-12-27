import { rawText, workflow } from "@cleat/ts";

// cleat#5211, #5213: the host's text beside the decoded value, and the id `defer` resolves with. Each export returns what the guest saw,
// so the test reads the text the SDK handed back and compares it with what the store held, not with a literal written here.

// `defer` resolves with the id the host minted for the registration.
export const hostTextDefer = workflow(async (ctx) => {
  const id = await ctx.defer(() => undefined, "host-text");
  return { id };
});

// A signal's payload as the host stored it, spaces kept (`payloadText`), beside the decoded one.
export const hostTextSignal = workflow(async (ctx) => {
  const got = await ctx.waitForSignal("go", 1000);
  return { payload: got.payload, payloadText: got.payloadText };
});

// A promise's value as stored: a JSON string keeps its quotes, a rawText value is not JSON at all, and an object's spacing is the store's.
export const hostTextPromise = workflow(async (ctx) => {
  const quoted = await ctx.createPromise("quoted");
  await ctx.resolvePromise(quoted, "v1");
  const raw = await ctx.createPromise("raw");
  await ctx.resolvePromise(raw, rawText("ok"));
  const answered = await ctx.createPromise("answered");
  const a = await ctx.awaitPromise(quoted, 1000);
  const b = await ctx.awaitPromise(raw, 1000);
  const c = await ctx.awaitPromise(answered, 1000);
  return { quoted: [a.value, a.valueText], raw: [b.value, b.valueText], answered: [c.value, c.valueText] };
});

// A child's result text through awaitAll, awaitAny and pollChild: the store holds `{"v":1}`.
export const hostTextChildren = workflow(async (ctx) => {
  const alpha = await ctx.startChildWithOptions("alpha", {});
  const beta = await ctx.startChildWithOptions("beta", {});
  const polled = await ctx.pollChild(alpha);
  const all = await ctx.awaitAll([alpha, beta]);
  const any = await ctx.awaitAny([beta]);
  return {
    polled: polled.status === "fulfilled" ? [polled.value, polled.valueText] : polled.status,
    all: all.map((o) => (o.status === "fulfilled" ? [o.value, o.valueText] : o.status)),
    any: [any.value, any.valueText],
  };
});

// setScope resolves with the previous scope's text: "" when none, then `vo:<type>:<key>:`.
// `a-b` is the row that round-trips a dash; a `:` in a name is refused by the host (cleat#5250, hostTextScopeRefused below).
export const hostTextScope = workflow(async (ctx) => {
  const first = await ctx.setScope("order", "o-1");
  const second = await ctx.setScope("order", "a-b");
  const third = await ctx.setScope("", "");
  return { first, second, third };
});

// cleat#5250: a name the host refuses rejects readably, and the scope held before it still holds. Each message is returned, with the
// scope read back at the end.
export const hostTextScopeRefused = workflow(async (ctx) => {
  await ctx.setScope("order", "o-1");
  const refused: string[] = [];
  for (const [type, key] of [
    ["order", "a:b"],
    ["a:b", "k"],
    ["order", "a:" + "b".repeat(1000)],
  ]) {
    try {
      await ctx.setScope(type, key);
      refused.push("accepted");
    } catch (e) {
      refused.push((e as Error).message);
    }
  }
  return { refused, scope: ctx.getScope() };
});
