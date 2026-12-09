// Re-derives the four UTS46 CheckJoiners tables in crates/cleat-js-plugin/src/shims.js (URL_VIRAMA, URL_JOIN_LEFT,
// URL_JOIN_RIGHT, URL_JOINING) from Node (cleat#4020):
//
//     node tests/typescript/testdata/conformance/gen_url_joiners.js [path/to/shims.js]
//
// Run it under Node 24 AND Node 26 and commit the INTERSECTION of each table (for URL_JOINING, the UNION: it is the set the shim
// treats as not transparent, so the safe direction is the larger one): where the two disagree the shim refuses, which is loud and
// never silent. It prints each table as a range string and its size and its count above U+FFFF.
//
// The candidates are EVERY code point from U+0000 to U+10FFFF (surrogates excluded) that the shim's own URL_ALLOWED or URL_RTL
// admits, with no stride: the generator runs on Node and has no execution limit. A probe is accepted only when the URL it builds
// has the intended SHAPE -- two labels, an empty path, query, fragment, userinfo and port -- because URL_ALLOWED was itself measured
// with a probe that a host-terminating code point (`#`, `/`, `?`, `\`) truncates: `क#<ZWNJ>` reads as the host `क` and would be
// "accepted". Checking the shape, rather than listing the four, is what makes the filter not depend on a hand list.
//
//   VIRAMA     = ⋃ accept(क X J)          J in {ZWNJ, ZWJ}            (Devanagari KA, X, joiner: X is a virama)
//   JOIN_LEFT  = ⋃ accept(X ZWNJ P)       P in {ب, ᠠ}                 (X may stand left of a ZWNJ)
//   JOIN_RIGHT = ⋃ accept(P ZWNJ X)       P in {ب, ᠠ}                 (X may stand right of a ZWNJ)
//   TRANSPARENT = (⋃ accept(P X ZWNJ P)) ∩ (⋃ accept(P ZWNJ X P)) \ (JOIN_LEFT ∩ JOIN_RIGHT)
//   JOINING    = candidates \ TRANSPARENT       (the table the shim stores)
//
// Measured, and not what RFC 5892 says: Node treats a code point that has no joining type as TRANSPARENT, and skips it when it
// looks for the letter on either side of a ZWNJ. `ب a ZWNJ ب` is accepted (`a` is skipped, `ب` is dual-joining), where the RFC's
// transparent class is only the combining marks. TRANSPARENT is therefore nearly every candidate (158,394 of 159,499 on both
// versions), and the table that fits in the shim is its complement, the 1,105 code points that have a joining type.
//
// Two partners, so a bidi refusal does not pass for a joining refusal. Raw labels only: Node 24 does not apply CheckJoiners to an
// xn-- label (DIVERGENCES.md).
"use strict";
const fs = require("fs");
const path = require("path");

const shimsPath = process.argv[2] || path.join(__dirname, "../../../../crates/cleat-js-plugin/src/shims.js");
const src = fs.readFileSync(shimsPath, "utf8");
const literal = (name) => {
  const m = new RegExp("const " + name + " = \\(([\\s\\S]*?)\\n    \\);").exec(src);
  if (!m) throw new Error("cannot find " + name + " in " + shimsPath);
  return [...m[1].matchAll(/"([^"]*)"/g)].map((x) => x[1]).join("");
};
const ranges = (str) => str.split(",").map((r) => { const [a, b] = r.split("-"); return [parseInt(a, 16), parseInt(b || a, 16)]; });
const candidates = [];
for (const name of ["URL_ALLOWED", "URL_RTL"]) {
  for (const [a, b] of ranges(literal(name))) for (let c = a; c <= b; c++) if (c < 0xd800 || c > 0xdfff) candidates.push(c);
}
const cand = [...new Set(candidates)].sort((a, b) => a - b);

const ZWNJ = "\u200c", ZWJ = "\u200d";
const accept = (label) => {
  try {
    const u = new URL("http://" + label + ".example/");
    if (u.hostname.split(".").length !== 2 || !u.hostname.endsWith(".example")) return false;
    if (u.pathname !== "/" || u.search !== "" || u.hash !== "" || u.username !== "" || u.password !== "" || u.port !== "") return false;
    return true;
  } catch (_) { return false; }
};
const sweep = (fn) => { const s = new Set(); for (const c of cand) if (fn(String.fromCodePoint(c))) s.add(c); return s; };
const P = ["ب", "ᠠ"];

const virama = sweep((x) => accept("क" + x + ZWNJ) || accept("क" + x + ZWJ));
const left = sweep((x) => P.some((p) => accept(x + ZWNJ + p)));
const right = sweep((x) => P.some((p) => accept(p + ZWNJ + x)));
const t1 = sweep((x) => P.some((p) => accept(p + x + ZWNJ + p)));
const t2 = sweep((x) => P.some((p) => accept(p + ZWNJ + x + p)));
const both = new Set([...left].filter((c) => right.has(c)));
const transparent = new Set([...t1].filter((c) => t2.has(c) && !both.has(c)));
// A code point that can stand beside a ZWNJ has a joining type, so it is never transparent here even if a probe says it is: U+A872
// (Phags-pa superfixed letter KA) is in JOIN_LEFT and ALSO passes both transparent probes, a Node quirk. The shim then treats it as
// a letter, which is loud on the one shape Node accepts (`P ZWNJ U+A872 P`) and never silent. The overlap is printed below.
const overlap = [...transparent].filter((c) => left.has(c) || right.has(c));
const joining = new Set(cand.filter((c) => !transparent.has(c) || left.has(c) || right.has(c)));

const fmt = (set) => {
  const a = [...set].sort((x, y) => x - y), out = [];
  for (let i = 0; i < a.length;) {
    let j = i; while (j + 1 < a.length && a[j + 1] === a[j] + 1) j++;
    out.push(i === j ? a[i].toString(16) : a[i].toString(16) + "-" + a[j].toString(16));
    i = j + 1;
  }
  return out.join(",");
};
console.log("node " + process.versions.node + ", candidates " + cand.length + ", transparent " + transparent.size + ", transparent AND in LEFT/RIGHT: " + overlap.map((c) => c.toString(16)).join(" "));
for (const [name, set] of [["URL_VIRAMA", virama], ["URL_JOIN_LEFT", left], ["URL_JOIN_RIGHT", right], ["URL_JOINING", joining]]) {
  console.log(name + " size=" + set.size + " above_FFFF=" + [...set].filter((c) => c > 0xffff).length);
  console.log(name + " = " + fmt(set));
}
