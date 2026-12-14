import { workflow } from "@cleat/ts";

// cleat#4182: every endless shape the interrupt probes cover, each with a defer registered, so that the kill's
// outcome is whether the defer ran. interrupt_workloads.ts holds the same shapes WITHOUT a defer, for the poll-gap
// measurement; the first six bodies here are the ones measured there (cleat#3922) at the sizes measured there, with a defer added.
//
// Each shape reaches `probe/loop` once its setup is done, so a test can tell "the loop was reached" from "setup used the
// whole budget". None of these is a workflow anybody would write; each is one way a guest can hold the runtime without
// returning to its own bytecode loop. An exponential-backtracking regex stays out for the reason recorded in
// interrupt_workloads.ts; spin_regex_backtrack is polynomial, on constant input, and exercises the same libregexp
// backtrack poll.

// bytecode only (the original D1 probe)
export const spinLoop = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  await ctx.call("probe", "loop", {});
  for (let i = 0; ; i++) {
    if (i < 0) break;
  }
  return { ok: true };
});

// one JSON.parse of 200k objects: the shape behind the 26.2M-fuel gap measured in cleat#3922, with the defer added. Its
// setup (building the payload) is large, so the test gives this row its own budget (interrupt_shapes_test.go). On the FUEL arm
// this row loses its defers, and the reason is not the parse: see fuelResidue in interrupt_shapes_test.go.
export const spinJson = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const payload = JSON.stringify(Array.from({ length: 200000 }, (_, i) => ({ i, name: "x".repeat(20) })));
  await ctx.call("probe", "loop", {});
  for (;;) {
    JSON.parse(payload);
  }
  return { ok: true };
});

// one JSON.parse of 5k objects: the same shape as spinJson at a size where dropping the result fits the reserve, so it is
// positive on both arms.
export const spinJsonSmall = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const payload = JSON.stringify(Array.from({ length: 5_000 }, (_, i) => ({ i, name: "x".repeat(20) })));
  await ctx.call("probe", "loop", {});
  for (;;) {
    JSON.parse(payload);
  }
  return { ok: true };
});

// 10 KB repeat plus slice
export const spinString = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  await ctx.call("probe", "loop", {});
  for (;;) {
    const s = "x".repeat(10_000); s.slice(0, 1000);
  }
  return { ok: true };
});

// a native call per bytecode (Math.max)
export const spinNative = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  await ctx.call("probe", "loop", {});
  for (;;) {
    Math.max(1, 2);
  }
  return { ok: true };
});

// 10 KB repeat plus slice, after a probe/start call
export const spinStringProbe = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  await ctx.call("probe", "start", {});
  await ctx.call("probe", "loop", {});
  for (;;) {
    const s = "x".repeat(10_000); s.slice(0, 1000);
  }
  return { ok: true };
});

// 1 MB repeat plus slice: the shape that never polled before cleat#4182
export const spinStringBig = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  await ctx.call("probe", "loop", {});
  for (;;) {
    const s = "x".repeat(1_000_000); s.slice(0, 1000);
  }
  return { ok: true };
});

// an operator: a rope flattened by charCodeAt
export const spinConcat = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const big = "x".repeat(200_000);
  let i = 0;
  await ctx.call("probe", "loop", {});
  for (;;) {
    const s = big + String(i++); s.charCodeAt(s.length >> 1);
  }
  return { ok: true };
});

// an operator: === on two equal 16 KB strings that are distinct objects (one === on two 1 MB strings was measured at 189M fuel: a single operation longer than the reserve, the documented residue)
export const spinCompare = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const a = "x".repeat(16_000); const b = ("x".repeat(8_000) + "x".repeat(8_000));
  let k = 0;
  await ctx.call("probe", "loop", {});
  for (;;) {
    if (a === b) { k++; }
  }
  return { ok: true };
});

// an operator: multiply two 8k-bit BigInts
export const spinBigint = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const x = (1n << 8000n) - 1n; const y = (1n << 7999n) + 12345n;
  await ctx.call("probe", "loop", {});
  for (;;) {
    x * y;
  }
  return { ok: true };
});

// spread over an 8k array
export const spinSpread = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const arr = Array.from({ length: 8_000 }, (_, i) => i);
  await ctx.call("probe", "loop", {});
  for (;;) {
    [...arr];
  }
  return { ok: true };
});

// a generic receiver: indexOf.call on an object with 10k indexed properties
export const spinGenericReceiver = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const obj: any = { length: 10_000 }; for (let i = 0; i < 10_000; i++) obj[i] = i;
  await ctx.call("probe", "loop", {});
  for (;;) {
    Array.prototype.indexOf.call(obj, -1);
  }
  return { ok: true };
});

// an exceptional exit: JSON.parse of a long invalid text, caught
export const spinJsonParseError = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const bad = JSON.stringify(Array.from({ length: 8_000 }, (_, i) => ({ i }))) + "}";
  await ctx.call("probe", "loop", {});
  for (;;) {
    try { JSON.parse(bad); } catch (_e) { /* expected */ }
  }
  return { ok: true };
});

// a regex scan of a 1 MB subject with no match
export const spinRegexScan = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const big = "a".repeat(1_000_000);
  await ctx.call("probe", "loop", {});
  for (;;) {
    /zz/.test(big);
  }
  return { ok: true };
});

// a polynomial backtracking regex on constant input
export const spinRegexBacktrack = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const subject = "a".repeat(3000) + "c";
  await ctx.call("probe", "loop", {});
  for (;;) {
    /a*a*a*b/.test(subject);
  }
  return { ok: true };
});

// Array#shift then push over 50k elements
export const spinShift = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const q = Array.from({ length: 50_000 }, () => 0);
  await ctx.call("probe", "loop", {});
  for (;;) {
    q.shift(); q.push(0);
  }
  return { ok: true };
});

// Array#join over 4k elements
export const spinJoin = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const arr = Array.from({ length: 4_000 }, (_, i) => i);
  await ctx.call("probe", "loop", {});
  for (;;) {
    arr.join(",");
  }
  return { ok: true };
});

// String#split over a 12 KB string
export const spinSplit = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const text = "ab,".repeat(4_000);
  await ctx.call("probe", "loop", {});
  for (;;) {
    text.split(",");
  }
  return { ok: true };
});

// Array#sort with the default comparator over 2k strings
export const spinSort = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const items = Array.from({ length: 2_000 }, (_, i) => String((i * 7919) % 2_011));
  await ctx.call("probe", "loop", {});
  for (;;) {
    items.slice().sort();
  }
  return { ok: true };
});

// JSON.stringify of 8k objects
export const spinStringify = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const data = Array.from({ length: 8_000 }, (_, i) => ({ i, name: "x".repeat(10) }));
  await ctx.call("probe", "loop", {});
  for (;;) {
    JSON.stringify(data);
  }
  return { ok: true };
});

// Object.keys over a 4k-property object
export const spinKeys = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const o: Record<string, number> = {}; for (let i = 0; i < 4_000; i++) o["k" + i] = i;
  await ctx.call("probe", "loop", {});
  for (;;) {
    Object.keys(o);
  }
  return { ok: true };
});

// String#indexOf miss in a 64 KB string
export const spinIndexof = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const big = "x".repeat(64_000);
  await ctx.call("probe", "loop", {});
  for (;;) {
    big.indexOf("y");
  }
  return { ok: true };
});

// ArrayBuffer#slice of 1 MB (memcpy dominated)
export const spinTypedSlice = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const ab = new ArrayBuffer(1024 * 1024);
  await ctx.call("probe", "loop", {});
  for (;;) {
    ab.slice(0);
  }
  return { ok: true };
});

// TypedArray#sort with a comparator over 500k elements: the comparator is bytecode, so the poll is reached inside each
// comparison. The sort's own preamble (an index array filled one element at a time, 20 fuel per element, no poll) is 60M at 3M
// elements, which is why this is not larger. cleat_rqsort stops the rest of the sort once a comparison has raised; NO row
// shows that failing without it, because the scan left after a stop (about 40 fuel per element) and that preamble (20 per
// element) grow together, and no size has the scan over the reserve and the preamble under half of it (see CLEAT-PATCH.md).
export const spinTypedSortCmp = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  // period-100 sawtooth built with native calls only (a bytecode loop over 500k elements would use the setup budget)
  const ta = new Int32Array(500_000); ta.set(Array.from({ length: 100 }, (_, i) => (i * 37) % 100));
  for (let k = 100; k < ta.length; k *= 2) ta.copyWithin(k, 0, Math.min(k, ta.length - k));
  await ctx.call("probe", "loop", {});
  for (;;) {
    ta.slice().sort((a, b) => a - b);
  }
  return { ok: true };
});

// JSON.parse of a flat array of 200k integers: one parse plus the release of its result is over the half-reserve bound, and
// releasing the result alone (about 46 fuel per element) is under it, so what brings the gap under the bound is the poll
// inside the parser's token loop. This is the row that makes that poll load-bearing. Own budget (interrupt_shapes_test.go).
export const spinJsonFlat = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const payload = "[" + new Array(200_000).fill("1").join(",") + "]";
  await ctx.call("probe", "loop", {});
  for (;;) {
    JSON.parse(payload);
  }
  return { ok: true };
});

// JSON.stringify of a flat array of 500k integers: the same, on the writing side; the poll inside the value walk is what keeps
// the gap under the bound. Own budget.
export const spinStringifyFlat = workflow(async (ctx) => {
  await ctx.defer(async () => {
    await ctx.call("inventory", "cleanup", {});
  });
  const data = new Array(500_000).fill(1);
  await ctx.call("probe", "loop", {});
  for (;;) {
    JSON.stringify(data);
  }
  return { ok: true };
});
