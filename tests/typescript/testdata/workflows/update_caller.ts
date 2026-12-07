import { workflow } from "@cleat/ts";

// cleat#4514. `ctx.updateCaller()` read before a dispatch, inside a validator and a handler, and after the dispatch. Nothing
// suspends, so everything observable is in the returned value.
export const updateCaller = workflow<Record<string, never>, { seen: unknown[]; outsideBefore: unknown; outsideAfter: unknown }>(async (ctx) => {
  const seen: unknown[] = [];
  const outsideBefore = ctx.updateCaller();
  await ctx.registerUpdateHandler(
    "who",
    () => {
      seen.push(ctx.updateCaller());
      return "ok";
    },
    () => {
      seen.push(ctx.updateCaller());
    },
  );
  await ctx.dispatchUpdates();
  const outsideAfter = ctx.updateCaller();
  return { seen, outsideBefore, outsideAfter };
});
