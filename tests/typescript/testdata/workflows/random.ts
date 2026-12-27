import { workflow } from "@cleat/ts";

// cleat#5219. `ctx.random()` is a signed i64 as a `bigint`. `typeof` and the decimal text are returned, because a bigint cannot cross
// `JSON.stringify` and a `number` here would show the rounding the `bigint` exists to avoid.
export const randomBigint = workflow<Record<string, never>, { type: string; text: string }>(async (ctx) => {
  const r = ctx.random();
  return { type: typeof r, text: String(r) };
});
