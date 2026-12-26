import { workflow } from "@cleat/ts";

// cleat#4182: ORDINARY finite workloads, for measuring what the native-work counting costs a workflow that is never killed.
// Each returns; none is endless. TestMeasureNativePollOverhead (build tag measure) runs each on the shipped plugin and on the
// control build (CLEAT_SHIMS_OFF=nativepoll) and reports the fuel and wall time of each.

// small calls: many cheap bytecode operations and short native calls
export const ovhCalls = workflow(async (_ctx) => {
  let acc = 0; let s = "";
  for (let i = 0; i < 300_000; i++) {
    acc += Math.max(i, 3) % 7;
    if (i % 1000 === 0) s += String(acc);
  }
  return { acc, n: s.length };
});

// large inputs: JSON of 5k objects, parsed and written 20 times
export const ovhJson = workflow(async (_ctx) => {
  const text = JSON.stringify(Array.from({ length: 5_000 }, (_, i) => ({ i, name: "item" + i })));
  let n = 0;
  for (let k = 0; k < 20; k++) n += JSON.stringify(JSON.parse(text)).length;
  return { n };
});

// large inputs: sort, join, split over 20k strings
export const ovhSortJoin = workflow(async (_ctx) => {
  const items = Array.from({ length: 20_000 }, (_, i) => String((i * 7919) % 20_011));
  let n = 0;
  for (let k = 0; k < 5; k++) n += items.slice().sort().join(",").split(",").length;
  return { n };
});

// strings and regular expressions over 200 KB
export const ovhText = workflow(async (_ctx) => {
  const big = "lorem ipsum dolor sit amet ".repeat(8_000);
  let n = 0;
  for (let k = 0; k < 10; k++) n += big.replace(/o/g, "0").indexOf("zzz") + (/sit amet l/.test(big) ? 1 : 0) + big.toUpperCase().length;
  return { n };
});
