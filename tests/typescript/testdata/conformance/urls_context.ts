// The contextual rules a single-code-point sweep cannot see (cleat#3898): joiners and bidi. Each host is one a sweep of
// single code points cannot construct -- ZWNJ after a virama, ZWNJ between Arabic dual-joining letters, an RTL label ending
// in a digit or a combining mark, EN and AN in one RTL label, an RTL label starting with a digit, RTL and Latin labels in one
// host. Both sides answer the same question per host, so the comparison is about the RULE and not about one character.
//
// CONTEXTO is not modelled, and Node does not model it either: `l·x` (a middle dot with no Catalan context) is accepted
// by Node, which the list records. The measured result is in DIVERGENCES.md row 2.
declare function __cleat_result(json: string): void;

const CASES: [string, string][] = [
  ["http://\u0915\u094d\u200c\u0937.example/", "devanagari virama ZWNJ (raw)"],
  ["http://xn--11b2ezcs70k.example/", "devanagari virama ZWNJ (xn--)"],
  ["http://\u0915\u094d\u200d\u0937.example/", "devanagari virama ZWJ (raw)"],
  ["http://xn--11b2ezcw70k.example/", "devanagari virama ZWJ (xn--)"],
  ["http://\u0915\u200c\u0937.example/", "devanagari no virama ZWNJ (raw)"],
  ["http://xn--11b2e898f.example/", "devanagari no virama ZWNJ (xn--)"],
  ["http://\u0915\u200d\u0937.example/", "devanagari no virama ZWJ (raw)"],
  ["http://xn--11b2er09f.example/", "devanagari no virama ZWJ (xn--)"],
  ["http://\u0d15\u0d4d\u200c\u0d37.example/", "malayalam virama ZWNJ (raw)"],
  ["http://xn--bwc2ezc097h.example/", "malayalam virama ZWNJ (xn--)"],
  ["http://\u0d15\u0d4d\u200d\u0d37.example/", "malayalam virama ZWJ (raw)"],
  ["http://xn--bwc2ezc497h.example/", "malayalam virama ZWJ (xn--)"],
  ["http://\u0628\u200c\u0628.example/", "arabic dual ZWNJ (raw)"],
  ["http://xn--ngba799q.example/", "arabic dual ZWNJ (xn--)"],
  ["http://\u0628\u200d\u0628.example/", "arabic dual ZWJ (raw)"],
  ["http://xn--ngba000r.example/", "arabic dual ZWJ (xn--)"],
  ["http://\u0627\u200c\u0627.example/", "arabic nonjoin ZWNJ (raw)"],
  ["http://xn--mgba000r.example/", "arabic nonjoin ZWNJ (xn--)"],
  ["http://a\u200cb.example/", "latin ZWNJ (raw)"],
  ["http://xn--ab-j1t.example/", "latin ZWNJ (xn--)"],
  ["http://\u05d0\u05d1\u05d2.example/", "all RTL (raw)"],
  ["http://xn--4dbcd.example/", "all RTL (xn--)"],
  ["http://\u05d0\u05d11.example/", "RTL european digit (raw)"],
  ["http://xn--1-zhcd.example/", "RTL european digit (xn--)"],
  ["http://\u0627\u0628\u0661.example/", "RTL arabic digit (raw)"],
  ["http://xn--mgbc5o.example/", "RTL arabic digit (xn--)"],
  ["http://\u05d0\u05d1\u05b0.example/", "RTL combining (raw)"],
  ["http://xn--7cb7dd.example/", "RTL combining (xn--)"],
  ["http://\u05d01\u0661.example/", "RTL EN and AN (raw)"],
  ["http://xn--1-zhc05b.example/", "RTL EN and AN (xn--)"],
  ["http://a.\u05d0\u05d1.example/", "LTR beside RTL (raw)"],
  ["http://a.xn--4dbc.example/", "LTR beside RTL (xn--)"],
  ["http://1\u05d0\u05d1.example/", "RTL starts digit (raw)"],
  ["http://xn--1-0hcd.example/", "RTL starts digit (xn--)"],
  ["http://\u05d0a.example/", "RTL with Latin (raw)"],
  ["http://xn--a-zhc.example/", "RTL with Latin (xn--)"],
  ["http://\u05d0\u05d1-\u05d2.example/", "RTL hyphen (raw)"],
  ["http://xn----zhcdf.example/", "RTL hyphen (xn--)"],
  ["http://\u0627\u0628\u05d0.example/", "RTL Arabic mixed (raw)"],
  ["http://xn--4db7od.example/", "RTL Arabic mixed (xn--)"],
  ["http://l\u00b7l.example/", "catalan middle dot (raw)"],
  ["http://xn--ll-0ea.example/", "catalan middle dot (xn--)"],
  ["http://l\u00b7x.example/", "catalan invalid context (raw)"],
  ["http://xn--lx-0ea.example/", "catalan invalid context (xn--)"],
  ["http://\u05e6\u05f3.example/", "hebrew geresh (raw)"],
  ["http://xn--reb0a.example/", "hebrew geresh (xn--)"],
  ["http://\u05d0\u05f3\u05d1.example/", "hebrew geresh context (raw)"],
  ["http://xn--4dbc5h.example/", "hebrew geresh context (xn--)"],
  // CheckJoiners (cleat#4020). The raw hosts were measured on Node 24.21.0 and 26.4.0 on 2026-12-09 and agree, except that the
  // all-AN-digits label is refused by 24 and accepted by 26. The xn-- form of a raw host Node accepts is Node's own output; for
  // one it refuses it is the Punycode of the raw label, which Node 24 accepts (it does not check an xn-- label) and Node 26 refuses.
  ["http://\u0628\u064e\u200c\u0628.example/", "arabic mark ZWNJ (raw)"],
  ["http://xn--ngba7iz95i.example/", "arabic mark ZWNJ (xn--)"],
  ["http://\u0628\u200c\u064e\u0628.example/", "arabic ZWNJ mark (raw)"],
  ["http://xn--ngba7iy95i.example/", "arabic ZWNJ mark (xn--)"],
  ["http://\u0628\u064e\u200c\u064e\u0628.example/", "arabic mark ZWNJ mark (raw)"],
  ["http://xn--ngba7ia3604a.example/", "arabic mark ZWNJ mark (xn--)"],
  ["http://\u0628\u200c\u0627.example/", "arabic ZWNJ alef (raw)"],
  ["http://xn--mgbb899q.example/", "arabic ZWNJ alef (xn--)"],
  ["http://\u0627\u200c\u0628.example/", "arabic alef ZWNJ (raw)"],
  ["http://xn--mgbc799q.example/", "arabic alef ZWNJ (xn--)"],
  ["http://\u0710\u200c\u0710.example/", "syriac ZWNJ (raw)"],
  ["http://xn--9mba103q.example/", "syriac ZWNJ (xn--)"],
  ["http://\u0628\u200d\u0628.example/", "arabic ZWJ after letter (raw)"],
  ["http://xn--ngba000r.example/", "arabic ZWJ after letter (xn--)"],
  ["http://\u1820\u200c\u1820.example/", "mongolian ZWNJ (raw)"],
  ["http://xn--26ea791d.example/", "mongolian ZWNJ (xn--)"],
  ["http://\u1820a\u200c\u1820.example/", "mongolian Latin ZWNJ (raw)"],
  ["http://xn--a-v4jb522f.example/", "mongolian Latin ZWNJ (xn--)"],
  ["http://\u0628a\u200c\u0628.example/", "arabic Latin ZWNJ (raw)"],
  ["http://xn--a-0mcb526x.example/", "arabic Latin ZWNJ (xn--)"],
  ["http://\u0915\u094d\u200c.example/", "virama ZWNJ at end (raw)"],
  ["http://xn--11b6iv14e.example/", "virama ZWNJ at end (xn--)"],
  ["http://\u0915\u094d\u200d.example/", "virama ZWJ at end (raw)"],
  ["http://xn--11b6iy14e.example/", "virama ZWJ at end (xn--)"],
  ["http://\u200c\u0915.example/", "leading ZWNJ (raw)"],
  ["http://xn--11b178i.example/", "leading ZWNJ (xn--)"],
  ["http://\u200d\u0915.example/", "leading ZWJ (raw)"],
  ["http://xn--11b378i.example/", "leading ZWJ (xn--)"],
  ["http://\u200c.example/", "lone ZWNJ (raw)"],
  ["http://xn--0ug.example/", "lone ZWNJ (xn--)"],
  ["http://\u0628\u200c\u200c\u0628.example/", "ZWNJ ZWNJ between arabic (raw)"],
  ["http://xn--ngba799qa.example/", "ZWNJ ZWNJ between arabic (xn--)"],
  ["http://\u0915\u094d\u200d\u200c\u0937.example/", "virama ZWJ ZWNJ (raw)"],
  ["http://xn--11b2ezcs70kea.example/", "virama ZWJ ZWNJ (xn--)"],
  ["http://\u0915\u094d\u200c\u200d\u0937.example/", "virama ZWNJ ZWJ (raw)"],
  ["http://xn--11b2ezcs70kfa.example/", "virama ZWNJ ZWJ (xn--)"],
  ["http://\u0915\u094d\u200c.\u05d0\u05d1.example/", "virama ZWNJ in a bidi domain (raw)"],
  ["http://xn--11b6iv14e.xn--4dbc.example/", "virama ZWNJ in a bidi domain (xn--)"],
  ["http://\u0915\u094d\u200d.\u05d0\u05d1.example/", "virama ZWJ in a bidi domain (raw)"],
  ["http://xn--11b6iy14e.xn--4dbc.example/", "virama ZWJ in a bidi domain (xn--)"],
  ["http://\u0915\u094d\u200c\u0937.\u05d0\u05d1.example/", "virama ZWNJ letter in a bidi domain (raw)"],
  ["http://xn--11b2ezcs70k.xn--4dbc.example/", "virama ZWNJ letter in a bidi domain (xn--)"],
  ["http://\u{11013}\u{11046}\u200c\u{11013}.example/", "brahmi virama ZWNJ (raw)"],
  ["http://xn--0ug4565gba6r.example/", "brahmi virama ZWNJ (xn--)"],
  ["http://\u{11013}\u{11046}\u200d\u{11013}.example/", "brahmi virama ZWJ (raw)"],
  ["http://xn--1ug2565gba6r.example/", "brahmi virama ZWJ (xn--)"],
  ["http://\u{11013}\u200c\u{11013}.example/", "brahmi no virama ZWNJ (raw)"],
  ["http://xn--0ug4565gba.example/", "brahmi no virama ZWNJ (xn--)"],
  ["http://\u{1e922}\u200c\u{1e922}.example/", "adlam ZWNJ (raw)"],
  ["http://xn--0ug1411pba.example/", "adlam ZWNJ (xn--)"],
  ["http://\u0661\u0662\u0663.example/", "AN digits only (raw)"],
  ["http://xn--9hbcd.example/", "AN digits only (xn--)"],
  ["http://\u06f1\u06f2.example/", "extended digits only (raw)"],
  ["http://xn--embc.example/", "extended digits only (xn--)"],
  ["http://\u0627\u0628\u06f1.example/", "RTL arabic extended digit (raw)"],
  ["http://xn--mgbc71d.example/", "RTL arabic extended digit (xn--)"],
  ["http://\u1820\ua872\u200c\u1820.example/", "phags-pa ZWNJ left (raw)"],
  ["http://xn--26ea791dvv1m.example/", "phags-pa ZWNJ left (xn--)"],
  ["http://\u1820\u200c\ua872\u1820.example/", "phags-pa ZWNJ right (raw)"],
  ["http://xn--26ea791dwv1m.example/", "phags-pa ZWNJ right (xn--)"],
  // CheckJoiners runs on the MAPPED label (cleat#4020); an earlier version checked the label as written. U+FBEA is a presentation form
  // that NFKC maps to U+0626 U+0627, so the label that is checked has an ALEF directly left of the ZWNJ. ALEF joins only to its
  // right, so Node's left scan skips it and reaches U+0626: both versions accept. A check that stopped the left scan at ALEF would
  // refuse it (loud), and `arabic alef skipped left of ZWNJ` is the same shape written out.
  ["http://\ufbea\u200c\u0628.example/", "presentation form ZWNJ (raw)"],
  ["http://xn--lgbcd526x.example/", "presentation form ZWNJ (xn--)"],
  ["http://\u0628\u0627\u200c\u0628.example/", "arabic alef skipped left of ZWNJ (raw)"],
  ["http://xn--mgbbb526x.example/", "arabic alef skipped left of ZWNJ (xn--)"],
  // Canonical reordering moves the stress sign (ccc 230) after the virama (ccc 9), so the label that is checked is KA VIRAMA SIGN
  // ZWJ, where the ZWJ no longer follows the virama. Node refuses it on both versions; a check on the written label sees the
  // virama directly before the joiner and accepts, which is SILENT. The third host is already in canonical order.
  ["http://\u0915\u0951\u094d\u200d.example/", "virama reordered by NFC ZWJ (raw)"],
  ["http://\u0915\u0951\u094d\u200c.example/", "virama reordered by NFC ZWNJ (raw)"],
  ["http://\u0915\u094d\u0951\u200d.example/", "virama then sign ZWJ (raw)"],
];

export function urlsContext(): void {
  const out: string[] = [];
  for (const [host, name] of CASES) {
    let verdict: string;
    // The VALUE is part of the verdict: a host both sides accept must be the same host, not only an accepted one.
    try { verdict = "accept " + new URL(host).hostname; } catch { verdict = "refuse"; }
    out.push(name + " -> " + verdict);
  }
  __cleat_result(JSON.stringify(out));
}
