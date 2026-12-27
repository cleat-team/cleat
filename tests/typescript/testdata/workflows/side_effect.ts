import { workflow } from "@cleat/ts";

// cleat#4113. One frozen value, and a count of how often its function ran in THIS execution. Every execution is a fresh instance, so the
// module-level counter starts at zero: a first run reports ran=1, and a replay that returns the recorded value WITHOUT calling the
// function reports ran=0.
let ran = 0;

export const sideEffectOnce = workflow<Record<string, never>, { value: string; ran: number }>(async (ctx) => {
  const value = await ctx.sideEffect(() => {
    ran += 1;
    return `computed-in-run-${ran}`;
  });
  return { value, ran };
});

// cleat#5243. `sideEffectWrite` dispatches the write alone: no lookup first, so on a replay the text it resolves with is the RECORDED one.
export const sideEffectWriteDirect = workflow<{ v: string }, { value: string }>(async (ctx, input) => {
  return { value: await ctx.sideEffectWrite(input.v) };
});
