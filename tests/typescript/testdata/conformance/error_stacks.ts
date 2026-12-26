// cleat#4182: the error name, message and stack of built-ins that fail, recorded so a change to QuickJS's native paths cannot
// alter what a guest sees. The golden file is generated from the control build (CLEAT_SHIMS_OFF=nativepoll), which is QuickJS
// with the native-work counting compiled out. Nothing here is compared with Node: the stack text is QuickJS's own.
declare function __cleat_result(json: string): void;

const show = (label: string, f: () => unknown): string => {
  try {
    f();
    return label + " -> no error";
  } catch (e) {
    const err = e as Error;
    return label + " -> " + err.name + " | " + err.message + " | " + JSON.stringify(err.stack);
  }
};

export function errorStacks(): void {
  const out: string[] = [];
  out.push(show("sort comparator throws", () => [3, 2, 1].sort(() => { throw new Error("cmp"); })));
  out.push(show("JSON.parse syntax error", () => JSON.parse('{"a": 1,, }')));
  out.push(show("replace callback throws", () => "abc".replace(/b/, () => { throw new TypeError("cb"); })));
  out.push(show("repeat(-1)", () => "x".repeat(-1)));
  out.push(show("new RegExp('(')", () => new RegExp("(")));
  out.push(show("toJSON throws", () => JSON.stringify({ toJSON() { throw new RangeError("tojson"); } })));
  const bad = new Proxy({ length: 3 }, { get(_t, p) { if (p === "length") return 3; throw new Error("proxy " + String(p)); }, has() { return true; } });
  out.push(show("indexOf on a throwing proxy", () => Array.prototype.indexOf.call(bad, 1)));
  __cleat_result(JSON.stringify(out));
}
