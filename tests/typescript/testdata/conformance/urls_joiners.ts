// CheckJoiners at code-point level, compared with Node (cleat#4020). The contextual probes (urls_context.ts) are whole hosts, so
// they hold the RULE; this holds the TABLES: every sampled code point X is put into each position a joiner cares about, and both
// sides say whether the host is accepted. Raw labels only: Node 24 does not check an xn-- label for joiners, so an xn-- sweep would
// measure the Node version and not the shim.
//
//   viramaZWNJ, viramaZWJ   `क X ZWNJ`, `क X ZWJ`    X may be a virama
//   leftB, leftM            `X ZWNJ ب`, `X ZWNJ ᠠ`    X may stand left of a ZWNJ        (ب Arabic, ᠠ Mongolian: two partners, so a
//   rightB, rightM          `ب ZWNJ X`, `ᠠ ZWNJ X`    X may stand right of a ZWNJ        bidi refusal does not pass for a joining one)
//   skipLeft, skipRight     `ᠠ X ZWNJ ᠠ`, `ᠠ ZWNJ X ᠠ`  X is skipped between a letter and the ZWNJ (the Arabic partner, where the left scan
//                                                    skips a right-joining letter, is held by the whole-host probes in urls_context.ts)
//
// Each shape has a CONTROL, the same label without the joiner. A guest refusal where Node accepts is loud, and is a joiner
// refusal only if the control is accepted: if the control is refused too, the cause is not CheckJoiners (a bidi rule, or a code
// point the shim refuses on its own account). The sweep compares the BMP in full and a strided sample above it, as urls_sweep.ts
// does, because the whole range does not fit one guest execution; the tables were generated over the full range
// (gen_url_joiners.js), and the off-stride supplementary cases are held by named probes in urls_context.ts.
declare function __cleat_result(json: string): void;

const ZWNJ = "‌", ZWJ = "‍", B = "ب", M = "ᠠ", KA = "क";
const SHAPES: [string, (x: string) => string, (x: string) => string][] = [
  ["viramaZWNJ", (x) => KA + x + ZWNJ, (x) => KA + x],
  ["viramaZWJ", (x) => KA + x + ZWJ, (x) => KA + x],
  ["leftB", (x) => x + ZWNJ + B, (x) => x + B],
  ["leftM", (x) => x + ZWNJ + M, (x) => x + M],
  ["rightB", (x) => B + ZWNJ + x, (x) => B + x],
  ["rightM", (x) => M + ZWNJ + x, (x) => M + x],
  ["skipLeft", (x) => M + x + ZWNJ + M, (x) => M + x + M],
  ["skipRight", (x) => M + ZWNJ + x + M, (x) => M + x + M],
];
const acc = (label: string): string => { try { return new URL("http://" + label + ".example/").hostname; } catch { return ""; } };
const ranges = (accepted: boolean[], samples: number[]): string => {
  const out: string[] = [];
  let i = 0;
  while (i < samples.length) {
    if (!accepted[i]) { i++; continue; }
    let j = i;
    while (j + 1 < samples.length && accepted[j + 1] && samples[j + 1] === samples[j] + 1) j++;
    out.push(samples[i].toString(16) + "-" + samples[j].toString(16));
    i = j + 1;
  }
  return out.join(",");
};

// Ten entries. One shape per entry, because several shapes over the sample do not fit one guest execution: 16 parses per sample
// took over the 30s wall-clock budget, and so did the two virama shapes together on the CI runner (cleat#4016, measured
// 2026-12-09: 6.2s a shape on a development machine, over 30s for two on the runner, so at least 2.4x). The two skip shapes cost
// the most, because nearly every code point is transparent and so nearly every parse succeeds (8.9s a shape here, so about 22s
// on the runner or more), and each is therefore two entries, a first and a second half of the sample list. The halves are
// contiguous, so the Go test compares each with the same slice of its own list. The Go test logs how much of the 30s each entry
// used, so a creeping sweep is seen before it times out.
export function urlsJoinersA(): void { sweep(0, 1, 0, 1); }
export function urlsJoinersB(): void { sweep(1, 2, 0, 1); }
export function urlsJoinersC(): void { sweep(2, 3, 0, 1); }
export function urlsJoinersD(): void { sweep(3, 4, 0, 1); }
export function urlsJoinersE(): void { sweep(4, 5, 0, 1); }
export function urlsJoinersF(): void { sweep(5, 6, 0, 1); }
export function urlsJoinersG(): void { sweep(6, 7, 0, 2); }
export function urlsJoinersH(): void { sweep(6, 7, 1, 2); }
export function urlsJoinersI(): void { sweep(7, 8, 0, 2); }
export function urlsJoinersJ(): void { sweep(7, 8, 1, 2); }

function sweep(from: number, to: number, part: number, parts: number): void {
  const shapes = SHAPES.slice(from, to);
  let samples: number[] = [];
  for (let cp = 0; cp <= 0xffff; cp++) samples.push(cp);
  for (let cp = 0x10000; cp < 0x110000; cp += 61) samples.push(cp);
  samples = samples.slice(Math.floor(part * samples.length / parts), Math.floor((part + 1) * samples.length / parts));
  const joined: boolean[][] = shapes.map(() => []), control: boolean[][] = shapes.map(() => []);
  const values: string[] = [];
  for (const cp of samples) {
    const surrogate = cp >= 0xd800 && cp <= 0xdfff;
    const x = surrogate ? "" : String.fromCodePoint(cp);
    shapes.forEach(([, f, k], i) => {
      if (surrogate) { joined[i].push(false); control[i].push(false); return; }
      const h = acc(f(x));
      joined[i].push(h !== "");
      control[i].push(acc(k(x)) !== "");
      // An accept/refuse sweep cannot see a host both sides accept and encode differently, so every 7th sample compares the VALUE.
      if (h !== "" && cp % 7 === 0) values.push(i + ":" + cp.toString(16) + ":" + h);
    });
  }
  const out: string[] = [samples.length.toString(), JSON.stringify(values)];
  shapes.forEach(([name], i) => { out.push(name, ranges(joined[i], samples), ranges(control[i], samples)); });
  __cleat_result(JSON.stringify(out));
}
