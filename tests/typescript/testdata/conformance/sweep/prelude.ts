import type { Case } from "./lib";

// The prelude area of the differential sweep (cleat#4184): the controls of the blocks packages/cleat-ts/builtins.ts adds to every
// guest build. A block is an `if (on("fix-<name>"))` or `if (on("loud-<name>"))` section there; each block that lands adds ONE case,
// `tamper/<block>`, inside its own region below and no case outside it.
//
// WHAT A TAMPER CASE IS (plan rule G9). Workflow code runs after the prelude and can replace any global or prototype property, so a
// block must resolve nothing at call time. The case proves that:
//
//     { name: "tamper/<block>", run: () => {
//         const restore = tamperBegin();            // defines throwing getters on Array.prototype[0..3]; replaces nothing yet
//         try {
//           tamper("Reflect.apply");                 // one call per name, each replacing that binding with a function that throws
//           tamper("Function.prototype.call");
//           tamper("Function.prototype.apply");
//           tamper("<each name of the block's `// tamper set:` comment>");
//           return <ONE agreeing in-class call of the patched method>;   // for a block that throws: an input it does not throw on
//         } finally { restore(); }                   // restores every binding and removes the getters, before the case returns
//       } },
//
// Node is unaffected by any of it, so the case must AGREE with Node; a block that looked something up at call time throws
// "tampered" in the guest and the line differs. TablesAreConsistent reads this file and builtins.ts as text and requires, per block,
// the markers below, a case named tamper/<block> between them, a tamper("<name>") for Reflect.apply, Function.prototype.call,
// Function.prototype.apply and every name in the block's tamper-set comment (a line `// tamper set: a, b, c` directly above the
// `if` or inside it; each name is a global binding path such as `Object.is` or `String.prototype.indexOf`), and a `finally`.
//
// The order inside the case matters because it must not trip over its own tampering: tamperBegin first (the getters go on before any
// binding is replaced), the tamper calls last, the one in-class call between them and the restore, and nothing else.

declare const globalThis: any;

// Everything the helper itself calls is captured at load, so tampering with a binding cannot stop the helper restoring it.
const apply = Reflect.apply;
const defineProperty = Object.defineProperty;
const strIndexOf = String.prototype.indexOf;
const strSlice = String.prototype.slice;
const ErrorCtor = Error;

type Undo = { holder: any; key: string; orig: unknown; next: Undo | null };
// The undo list is a chain of objects, never an array: with Array.prototype[0..3] holding throwing accessors that have no setter, an
// array write at those indices fails, and the helper has to keep working inside that window.
let undo: Undo | null = null;

function throwing(): never { throw new ErrorCtor("tampered"); }

// tamperBegin defines throwing getters at Array.prototype[0..3] and returns the function that undoes it and every tamper() since.
export function tamperBegin(): () => void {
  for (let i = 0; i < 4; i++) defineProperty(Array.prototype, i, { get: throwing, configurable: true });
  return () => {
    while (undo !== null) {
      undo.holder[undo.key] = undo.orig; // plain assignment, never a lookup that could be tampered with
      undo = undo.next;
    }
    for (let i = 0; i < 4; i++) delete (Array.prototype as any)[i];
  };
}

// tamper("a.b.c") replaces globalThis.a.b.c with a function that throws.
export function tamper(path: string): void {
  let cur: any = globalThis;
  let rest = path;
  for (;;) {
    const dot = apply(strIndexOf, rest, ["."]) as number;
    if (dot < 0) break;
    cur = cur[apply(strSlice, rest, [0, dot]) as string];
    rest = apply(strSlice, rest, [dot + 1]) as string;
  }
  if (typeof cur[rest] !== "function") throw new ErrorCtor("tamper: " + path + " is not a function");
  undo = { holder: cur, key: rest, orig: cur[rest], next: undo };
  cur[rest] = throwing;
}

export const core: Case[] = [
  {
    name: "realm intact",
    // The names a block patches resolve to functions, and the intrinsics the tamper cases replace are native. Agreement with Node
    // is the point: it fails if a block's load left a global in a state Node does not have.
    run: () => {
      const paths: Array<[any, string]> = [
        [Number.prototype, "toLocaleString"], [Date.prototype, "toString"], [Date.prototype, "toTimeString"],
        [Date.prototype, "toLocaleString"], [Date.prototype, "toLocaleDateString"], [Date.prototype, "toLocaleTimeString"],
        [String.prototype, "localeCompare"], [String.prototype, "toLocaleUpperCase"], [String.prototype, "toLocaleLowerCase"],
        [Reflect, "apply"], [Function.prototype, "call"], [Function.prototype, "apply"], [Object, "is"],
      ];
      const out: string[] = [];
      for (let i = 0; i < paths.length; i++) {
        const f = paths[i][0][paths[i][1]];
        out[i] = typeof f + ":" + (apply(strIndexOf, Function.prototype.toString.call(f), ["[native code]"]) >= 0);
      }
      return [out, typeof Date.prototype[Symbol.toPrimitive], typeof RegExp];
    },
  },
  // <region fix-date-suffix>
  {
    name: "tamper/fix-date-suffix",
    run: () => {
      const d = new Date(Date.UTC(2024, 0, 2, 3, 4, 5));
      const restore = tamperBegin();
      try {
        tamper("Reflect.apply");
        tamper("Function.prototype.call");
        tamper("Function.prototype.apply");
        tamper("String.prototype.concat");
        tamper("String.prototype.slice");
        tamper("Object.is");
        return d.toString();
      } finally { restore(); }
    },
  },
  // </region fix-date-suffix>
  // <region fix-number-locale>
  {
    name: "tamper/fix-number-locale",
    run: () => {
      const restore = tamperBegin();
      try {
        tamper("Reflect.apply");
        tamper("Function.prototype.call");
        tamper("Function.prototype.apply");
        tamper("String.prototype.slice");
        tamper("String.prototype.indexOf");
        tamper("String.prototype.charCodeAt");
        tamper("String.prototype.concat");
        tamper("String.fromCharCode");
        tamper("RangeError");
        return (1234.5).toLocaleString();
      } finally { restore(); }
    },
  },
  // </region fix-number-locale>
  // <region fix-date-locale>
  {
    name: "tamper/fix-date-locale",
    run: () => {
      const d = new Date(Date.UTC(2024, 0, 2, 3, 4, 5));
      const restore = tamperBegin();
      try {
        tamper("Reflect.apply");
        tamper("Function.prototype.call");
        tamper("Function.prototype.apply");
        tamper("String.prototype.charCodeAt");
        tamper("String.prototype.slice");
        // One agreeing default call per patched method: the block captured every method it calls at load, so tampering with the
        // global bindings changes nothing and the three lines agree with Node.
        return d.toLocaleString() + "|" + d.toLocaleDateString() + "|" + d.toLocaleTimeString();
      } finally { restore(); }
    },
  },
  // </region fix-date-locale>
  // <region fix-compare>
  {
    name: "tamper/fix-compare",
    run: () => {
      const restore = tamperBegin();
      try {
        tamper("Reflect.apply");
        tamper("Function.prototype.call");
        tamper("Function.prototype.apply");
        tamper("String.prototype.charCodeAt");
        tamper("String.prototype.indexOf");
        tamper("String.fromCharCode");
        tamper("RangeError");
        // One agreeing default call per patched method: the block captured every binding it calls at load, so tampering with the
        // globals changes nothing and the three answers agree with Node.
        return "a".localeCompare("B") + "|" + "i".toLocaleUpperCase() + "|" + "I".toLocaleLowerCase();
      } finally { restore(); }
    },
  },
  // </region fix-compare>
  // <region loud-regex>
  {
    name: "tamper/loud-regex",
    run: () => {
      const restore = tamperBegin();
      try {
        tamper("Reflect.apply");
        tamper("Function.prototype.call");
        tamper("Function.prototype.apply");
        tamper("Reflect.construct");
        tamper("String.prototype.charCodeAt");
        tamper("String.prototype.indexOf");
        tamper("RangeError");
        // A v-flag pattern with no set operation: forwarded untouched through the same captured bindings.
        return new RegExp("[a-z]+", "v").exec("abc")![0];
      } finally { restore(); }
    },
  },
  // </region loud-regex>
];
