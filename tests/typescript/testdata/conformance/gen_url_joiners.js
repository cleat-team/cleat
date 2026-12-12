// Re-derives the three UTS46 CheckJoiners tables in crates/cleat-js-plugin/src/shims.js (URL_VIRAMA, URL_JOIN_LEFT,
// URL_JOIN_RIGHT) from Node, and CHECKS the scan model the shim builds on them (cleat#4020):
//
//     node tests/typescript/testdata/conformance/gen_url_joiners.js [path/to/shims.js]
//
// Run it under Node 24 AND Node 26 and commit the INTERSECTION of each table: where the two disagree the shim refuses, which is
// loud and never silent. It prints each table as a range string and its size and its count above U+FFFF, then the model check.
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
//
// The scan model (MEASURED, and not what RFC 5892 says): the scan to the left of a ZWNJ stops only at a code point in JOIN_LEFT, and
// the scan to the right only at one in JOIN_RIGHT; every other code point is skipped, whatever its joining type. `ب ا ZWNJ ب` is
// accepted (ALEF is right-joining only, so the left scan skips it and reaches ب). The model predicts, for every code point X whose
// control `P X P` is accepted:
//
//     accept(P X ZWNJ P)  <=>  (X in JOIN_LEFT or P in JOIN_LEFT) and P in JOIN_RIGHT
//     accept(P ZWNJ X P)  <=>  P in JOIN_LEFT and (X in JOIN_RIGHT or P in JOIN_RIGHT)
//
// and the last two lines of output count the code points where Node disagrees. Both must be 0. (This replaces a "transparent"
// table of 158,394 code points and its 1,253-entry complement, which described the same skipping from the other side and
// needed 148 members re-added by hand: those 148 were exactly the right-joining-only and left-joining-only letters the model
// above skips on one side.)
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

const fmt = (set) => {
  const a = [...set].sort((x, y) => x - y), out = [];
  for (let i = 0; i < a.length;) {
    let j = i; while (j + 1 < a.length && a[j + 1] === a[j] + 1) j++;
    out.push(i === j ? a[i].toString(16) : a[i].toString(16) + "-" + a[j].toString(16));
    i = j + 1;
  }
  return out.join(",");
};
console.log("node " + process.versions.node + ", candidates " + cand.length);
for (const [name, set] of [["URL_VIRAMA", virama], ["URL_JOIN_LEFT", left], ["URL_JOIN_RIGHT", right]]) {
  console.log(name + " size=" + set.size + " above_FFFF=" + [...set].filter((c) => c > 0xffff).length);
  console.log(name + " = " + fmt(set));
}

// The scan model, checked over every candidate whose control (`P X P`, the same label without the joiner) is accepted. A host
// terminator that survives the shape check as userinfo (`@`) is the one known false alarm of the probe, and is excluded by name.
const probeArtifact = new Set([0x40]);
const mismatch = { left: [], right: [] };
let checked = 0;
for (const c of cand) {
  if (c === 0x200c || c === 0x200d || probeArtifact.has(c)) continue;
  const x = String.fromCodePoint(c);
  for (const p of P) {
    if (!accept(p + x + p)) continue;
    checked++;
    const pc = p.codePointAt(0);
    if (accept(p + x + ZWNJ + p) !== ((left.has(c) || left.has(pc)) && right.has(pc))) mismatch.left.push(c.toString(16));
    if (accept(p + ZWNJ + x + p) !== (left.has(pc) && (right.has(c) || right.has(pc)))) mismatch.right.push(c.toString(16));
  }
}
console.log("model checked on " + checked + " (code point, partner) controls");
console.log("model mismatches, X left of the ZWNJ: " + mismatch.left.length + " " + mismatch.left.slice(0, 20).join(" "));
console.log("model mismatches, X right of the ZWNJ: " + mismatch.right.length + " " + mismatch.right.slice(0, 20).join(" "));
if (mismatch.left.length || mismatch.right.length) process.exitCode = 1;
