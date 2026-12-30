import { workflow } from "@cleat/ts";

// cleat#5322: workflows for the replay recorder. Each makes calls whose arguments and order the test can change through the input,
// so one module serves the unchanged run, the changed-argument run, the swapped run and the extra-call run.

interface ReplayInput {
  /** The amount charged: a changed argument is a changed key. */
  amount?: number;
  /** Make the two calls in the other order. */
  swap?: boolean;
  /** Make a third call, one the recording did not make. */
  extra?: boolean;
}

export const replay = workflow<ReplayInput, Record<string, unknown>>(async (ctx, input) => {
  const amount = input.amount ?? 10;
  const out: Record<string, unknown> = {};
  if (input.swap) {
    out.audit = await ctx.call("audit", "record", { kind: "charge" });
    out.charge = await ctx.call("payments", "charge", { amount });
  } else {
    out.charge = await ctx.call("payments", "charge", { amount });
    out.audit = await ctx.call("audit", "record", { kind: "charge" });
  }
  if (input.extra) out.risk = await ctx.call("risk", "score", {});
  return out;
});

// A fetch whose URL the test changes. The result is what the response said, so a replayed answer is visible in it.
export const replayFetch = workflow<{ url: string }, { status: number; body: string }>(async (ctx, input) => {
  const r = ctx.fetch(input.url);
  return { status: r.status, body: r.body };
});

// No host call at all: the recording is `[]`, and it must round-trip.
export const replayEmpty = workflow(async () => ({ done: true }));
