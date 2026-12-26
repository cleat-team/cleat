import type { Case } from "./lib";
const R = (src: string, flags: string) => new RegExp(src, flags);
export const core: Case[] = [
  { name: "named groups", run: () => "2024-01-02".match(R("(?<y>\\d+)-(?<m>\\d+)", ""))!.groups },
  { name: "duplicate named groups across alternatives", run: () => R("(?<a>x)|(?<a>y)", "").exec("y")!.groups },
  { name: "variable-length lookbehind", run: () => R("(?<=a+)b", "").exec("aaab")!.index },
  { name: "negative lookbehind", run: () => R("(?<!a)b", "").exec("abcb")!.index },
  { name: "\\p{L}", run: () => R("\\p{L}+", "u").exec("héllo wörld")![0], dep: "ucd" },
  { name: "\\p{Script=Greek}", run: () => R("\\p{Script=Greek}+", "u").exec("abc αβγ def")![0], dep: "ucd" },
  { name: "\\p{Emoji}", run: () => R("\\p{Emoji_Presentation}", "u").test("😀"), dep: "ucd" },
  { name: "v-flag class set", run: () => R("[\\p{L}--[a-z]]", "v").exec("abcDef")![0], dep: "ucd" },
  { name: "v-flag intersection", run: () => R("[\\w&&\\d]+", "v").exec("ab12")![0] },
  { name: "d indices", run: () => R("(?<x>b)", "d").exec("abc")!.indices!.groups!.x },
  { name: "/ſ/iu matches s", run: () => R("ſ", "iu").test("s"), dep: "ucd" },
  { name: "/ſ/i matches s", run: () => R("ſ", "i").test("s"), dep: "ucd" },
  { name: "/K/iu matches Kelvin", run: () => R("K", "iu").test("K"), dep: "ucd" },
  { name: "/\\u212a/i matches k", run: () => R("\\u212a", "i").test("k"), dep: "ucd" },
  { name: "y with lastIndex", run: () => { const r = R("a", "y"); r.lastIndex = 1; return [r.test("ba"), r.lastIndex]; } },
  { name: "y with lastIndex miss", run: () => { const r = R("a", "y"); r.lastIndex = 0; return [r.test("ba"), r.lastIndex]; } },
  { name: "matchAll without g throws", run: () => [..."abc".matchAll(R("b", ""))] },
  { name: "matchAll with g", run: () => [..."a1b2".matchAll(R("\\d", "g"))].map(m => m.index) },
  { name: "replaceAll with fn and named", run: () => "a1b2".replace(R("(?<d>\\d)", "g"), (...a: any[]) => "<" + a[a.length - 1].d + ">") },
  { name: "backreference \\k", run: () => R("(?<q>['\"]).*?\\k<q>", "").exec("say 'hi' now")![0] },
  { name: "lazy and greedy", run: () => [R("a.*?b", "").exec("aXbXb")![0], R("a.*b", "").exec("aXbXb")![0]] },
  { name: "unicode sticky surrogate", run: () => R(".", "u").exec("😀")![0].length },
  { name: "non-unicode surrogate", run: () => R(".", "").exec("😀")![0].length },
  { name: "lastIndex after global exec", run: () => { const r = R("a", "g"); r.exec("aa"); return r.lastIndex; } },
  { name: "split with captures", run: () => "a1b2c".split(R("(\\d)", "")) },
  { name: "split with limit", run: () => "a,b,c".split(",", 2) },
  { name: "empty-match advance replace", run: () => "abc".replace(R("", "g"), "-") },
  { name: "empty-match advance replace unicode", run: () => "😀".replace(R("", "gu"), "-") },
  { name: "case-insensitive unicode", run: () => R("é", "i").test("É"), dep: "ucd" },
  { name: "\\b with unicode", run: () => R("\\bé", "").test("é") },
  { name: "\\s set", run: () => { let s = ""; for (const c of [9, 10, 11, 12, 13, 32, 160, 0x1680, 0x2000, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff, 0x180e]) s += R("\\s", "").test(String.fromCharCode(c)) ? "1" : "0"; return s; }, dep: "ucd" },
  { name: "\\w with i and u", run: () => R("\\w", "iu").test("ſ"), dep: "ucd" },
  { name: "dotAll", run: () => [R("a.b", "").test("a\nb"), R("a.b", "s").test("a\nb")] },
  { name: "multiline anchors", run: () => "a\nb".match(R("^b$", "m"))!.index },
  { name: "invalid regex throws", run: () => R("(", "") },
  { name: "invalid flag throws", run: () => R("a", "gg") },
  { name: "source escaping of /", run: () => R("/", "").source },
  { name: "source of empty", run: () => R("", "").source },
  { name: "toString of regex", run: () => String(R("a/b", "gi")) },
  { name: "flags order", run: () => R("a", "ysmigud").flags },
  { name: "nested quantifier", run: () => R("(?:a+b)+$", "").test("aabaabaabaabaabaab") },
  // ---- loud-regex (the loud- block of packages/cleat-ts/builtins.ts, cleat#4184) --------------------------------------------
  //
  // The block refuses a v-flag pattern with an unescaped && or -- inside a character class, because the guest's parser has no set
  // operations (it reads the class as a union). The CONTROLS are the near misses its G2 scan must not match — a v flag without an
  // operator, an operator outside a class (depth 0) with and without the v flag, an operator in a class WITHOUT the v flag, an
  // escaped \& on both paths (the scan's `\`-skip), and the two shapes BOTH engines reject (a u-flag -- class, an empty class
  // operand), where callOrig's native SyntaxError propagates before the scan and the two sides agree. The DIVERGENT rows are the
  // set-operation shapes the wrapper makes throw; each is pinned in sweepAccepted with the guest's RangeError and Node's outcome.
  { name: "v-flag without a set operation", run: () => R("[a-z]+", "v").exec("abc")![0] },
  { name: "&& outside a class under v", run: () => R("a&&b", "v").exec("a&&b")![0] },
  { name: "&& outside a class without v", run: () => R("a&&b", "").exec("a&&b")![0] },
  { name: "-- outside a class under v", run: () => R("a--b", "v").exec("a--b")![0] },
  { name: "&& in a class without v", run: () => R("[\\w&&\\d]+", "").exec("ab12")![0] },
  { name: "-- in a class without v", run: () => R("[\\w--\\d]", "").exec("ab12")![0] },
  { name: "-- in a u-flag class throws", run: () => R("[\\w--\\d]", "u").exec("ab12") },
  { name: "empty class operand throws", run: () => R("[&&]", "v") },
  { name: "escaped ampersand in a class without a flag", run: () => R("[\\&&]", "").exec("&")![0] },
  { name: "v-flag escaped ampersand", run: () => R("[\\&&]", "v").exec("&")![0] },
  { name: "v-flag subtraction", run: () => R("[\\w--\\d]+", "v").exec("ab12")![0] },
  { name: "v-flag subtraction of a nested class", run: () => R("[a-z--[aeiou]]+", "v").exec("abcde")![0] },
  { name: "v-flag intersection of nested classes", run: () => R("[[a-z]&&[aeiou]]+", "v").exec("abc")![0] },
  { name: "v-flag intersection of single characters", run: () => R("[a&&b]", "v").exec("&") },
  { name: "v-flag intersection via the call form", run: () => (RegExp as any)("[\\w&&\\d]+", "v").exec("ab12")[0] },
];
export const more: Case[] = [];
