import { workflow } from "@cleat/ts";

// cleat#4182: ONE native operation, then return. None of these is a loop. Each registers a defer, does its setup, reaches
// probe/loop, and runs a single operation sized to cost more than the fuel budget the test gives it, so the budget runs out
// INSIDE the operation. See typescript_defer_kill_single_op_test.go for what each row asserts and the measured cost.

export const oneRepeat = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  await ctx.call("probe", "loop", {});
  "x".repeat(8_000_000);
  return { ok: true };
});



export const oneSort = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const items = new Array(60_000).fill("b");
  await ctx.call("probe", "loop", {});
  items.sort();
  return { ok: true };
});

export const oneHoleyIndexOf = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const holey: any = { length: 40_000_000 };
  await ctx.call("probe", "loop", {});
  Array.prototype.indexOf.call(holey, 1);
  return { ok: true };
});
