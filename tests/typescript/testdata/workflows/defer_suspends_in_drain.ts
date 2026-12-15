import { workflow } from "@cleat/ts";

// cleat#4183: the shared defer-suspension fixture (ABI.md section 2.10c), identical in every SDK. OLDER is registered
// first, NEWER second, so a LIFO drain runs NEWER first. NEWER suspends on a durable sleep between two calls. Nothing
// here catches anything: a suspension unwinds the body that saw it (O2 is not exercised).
export const deferSuspendsInDrain = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("cleanup", "older", {});
  });
  await ctx.defer(async () => {
    await ctx.call("cleanup", "newer_before", {});
    await ctx.sleep(60000);
    await ctx.call("cleanup", "newer_after", {});
  });
  await ctx.call("work", "body", {});
  return { result: "done" };
});
