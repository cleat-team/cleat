# Where the TypeScript guest differs from Node

TypeScript is a **tier-2** guest language: in development, **not supported** (cleat#3825, `tiers.yaml`). This is the list of
known places where code that runs under Node gives a different answer in the guest, which runs on QuickJS inside a WASM
module with no clock, no event loop and no randomness of its own. It records what was measured and what was not, and each row
names the test that holds it.

A divergence is **silent** when the guest returns a plausible wrong value with no error, and **loud** when it throws. Silent
ones are the dangerous kind and must be fixed or removed before any support claim; loud ones are documented with a workaround.

Only what was looked at is listed. The first survey ran 27 cases over four npm packages (zod 4.6.7, date-fns 4.4.0,
lodash-es 4.18.1, uuid 14.0.3) unmodified; there may be more.

| # | Divergence | Kind | Status | Held by |
|---|---|---|---|---|
| 1 | `Date` setters given a non-finite argument returned `NaN` but left the date unchanged (spec: an Invalid Date). `date-fns` `isValid(parseISO("nope"))` was `true`. | **silent** | **fixed** (the `datesetters` shim in `crates/cleat-js-plugin/src/shims.js`) | `TestTypeScriptDateSettersAgreeWithNode`: 631 cases against Node |
| 2 | No `URL` or `URLSearchParams`. zod's `z.url()` calls `new URL(...)` inside a `try`/`catch`, so the `ReferenceError` was swallowed and a valid URL reported invalid. | **silent** | **fixed** for what can be answered exactly (the `url` shim), setters included (cleat#4016); for the hosts it cannot answer it throws, which a catch-all such as zod's still reads as "invalid" (see below) | `TestTypeScriptURLAgreesWithNode` (the whole `urls.ts` corpus), `TestTypeScriptURLSearchParamsAgreeWithNode`, `TestTypeScriptURLSettersAgreeWithNode` (the eight setters, cleat#4016), `TestTypeScriptURLOpaquePathSpaceAgreesWithNode` (cleat#4021), `TestTypeScriptURLContextualRules` and `TestTypeScriptURLJoinerContextSweep` (CheckJoiners, cleat#4020), `TestTypeScriptURLRefusesWhatItCannotAnswer` (the hosts a setter or constructor refuses on purpose) |
| 3 | No `TextEncoder` / `TextDecoder`. | loud (`ReferenceError`) | **fixed** (the `textcodec` shim in `crates/cleat-js-plugin/src/shims.js`), for UTF-8 only — see rows 7 and 8 for what still differs | `TestTypeScriptTextCodecAgreesWithNode`: 91 cases against Node, including lone surrogates (U+FFFD), a BOM split across stream chunks, `fatal`, `stream`, and `encodeInto`'s read/written counts |
| 4 | No timers: `setTimeout`, `setInterval`, `setImmediate` are not defined, by design (a timer is not a durable operation). lodash-es `debounce` fails with `setTimeout is not defined`. The static check refuses a source that names one. | loud | by design | `TestTypeScriptStaticCheckRefusesATimerAndNamesTheLine` |
| 5 | No `crypto`. uuid `v4()`/`v7()` with no arguments fails with `crypto is not defined`. With the `random` option supplied they equal Node: pass the SDK's replay-safe random in. | loud | by design | none yet |
| 6 | Local time is UTC: the guest has no time zone. A workflow must not depend on the machine's zone anyway, since a replay may run elsewhere. | — | by design | the conformance tests run Node with `TZ=UTC` |
| 7 | `TextDecoder` implements UTF-8 and nothing else. A valid WHATWG label for another encoding (`utf-16le`, `windows-1252`, the ISO-8859 family, the CJK encodings) throws `RangeError` naming cleat#3829; a label WHATWG does not define throws `RangeError` worded like Node's. Nothing is ever decoded as if it were UTF-8. | loud | by design | `TestTypeScriptTextCodecKeepsStreamsAbsentAndNamesItsRefusals` |
| 8 | `TextDecoderStream` and `TextEncoderStream` are **undefined**, not throwing stubs: a library that feature-detects `typeof TextDecoderStream === "function"` must see the truth rather than discover it later. | loud (`ReferenceError` at the use) | by design | `TestTypeScriptTextCodecKeepsStreamsAbsentAndNamesItsRefusals` pins `typeof` as `"undefined"`, so defining them later fails the test and updates this row |
| 9 | These web built-ins are not defined in the guest, so using them throws `TypeError`: `atob` and `btoa`, `structuredClone`, `AbortController` and `Event`/`EventTarget`. Node answers each case (and where Node itself throws, it throws a `DOMException`, not a `TypeError`). Cases: `web/atob padding`, `web/atob invalid throws`, `web/atob bad char throws`, `web/btoa non-latin1 throws`, `web/btoa latin1`, `web/structuredClone Date/Map`, `web/structuredClone cycle`, `web/structuredClone function throws`, `web/structuredClone Error`, `web/AbortController abort reason`, `web/Event / EventTarget`. | loud (`TypeError`) | **not implemented**; found by the differential sweep (cleat#4184), not changed | the differential sweep pins each case's exact guest and Node outcome in `sweepAccepted` (`typescript_sweep_pins_native_test.go`, behind the `sweepwip` tag, so not yet run in CI) |
| 10 | `Atomics` is not defined in the guest: `Atomics.add` throws `ReferenceError` where Node returns the previous value. Case: `binary/Atomics add`. | loud (`ReferenceError`) | **not implemented**; found by the differential sweep (cleat#4184), not changed | `sweepAccepted` in `typescript_sweep_pins_native_test.go` (behind the `sweepwip` tag) |
| 11 | `Intl` is not defined in the guest (`typeof Intl` is `"undefined"`, measured 2026-12-17), so `new Intl.NumberFormat(...)` throws `TypeError`, where Node formats the number. An Intl subset, or a real `Intl`, is the follow-up cleat#5131. Case: `intl/intl/Intl.NumberFormat use {icu}`. | loud (`TypeError`) | **not implemented**; the follow-up is cleat#5131 | `sweepAccepted` in `typescript_sweep_pins_native_test.go` (behind the `sweepwip` tag) |
| 12 | A `v`-flag regular expression whose class uses a property escape with set subtraction (`[\p{L}--[a-z]]`) throws `SyntaxError` at construction in the guest, where Node matches. This row covers only that case; the `v`-flag intersection `[\w&&\d]` is a different case, and it is **silent**, not covered here. Case: `regex/v-flag class set {ucd}`. | loud (`SyntaxError`) | **not implemented**; found by the differential sweep (cleat#4184), not changed | `sweepAccepted` in `typescript_sweep_pins_native_test.go` (behind the `sweepwip` tag) |
| 13 | A regular expression with the same group name in two alternatives (`(?<a>x)\|(?<a>y)`) throws `SyntaxError` at construction in the guest, where Node accepts it. Case: `regex/duplicate named groups across alternatives`. | loud (`SyntaxError`) | **not implemented**; found by the differential sweep (cleat#4184), not changed | `sweepAccepted` in `typescript_sweep_pins_native_test.go` (behind the `sweepwip` tag) |

## What the URL shim does and does not do

It is the WHATWG URL algorithm for the part that can be done exactly: the special schemes (`http`, `https`, `ws`, `wss`, `ftp`,
`file`) and generic ones, relative resolution against a base, percent-encoding, IPv4 hosts (including the hex, octal and short
forms), IPv6 hosts in brackets (including the embedded-IPv4 form, written back as hex pairs as the specification does),
`file:` URLs (the empty host, `localhost` folded to it, and a Windows drive letter kept in the path), internationalised hosts,
`URLSearchParams` in full, `URL.canParse` and `URL.parse`, and all ten setters (cleat#4016): `search` and `hash`, which update
`searchParams`, and `href`, `protocol`, `username`, `password`, `host`, `hostname`, `port` and `pathname`, each the specification's
state override on the parsed record, so a value the specification refuses is **ignored**, as Node ignores it.

IDNA is NFKC folding (fullwidth and compatibility forms), the three non-ASCII dot characters becoming `.`, lowercasing,
percent-encoded UTF-8 decoded first (so `m%C3%BCnchen.de` is `münchen.de`), and RFC 3492 Punycode. Validity is **measured, not
tabulated by hand**: a table of the code points Node 26.4.0 accepts in a label, plus RFC 5893's bidi rule approximated with the
measured right-to-left class. A label already in `xn--` form is **checked, not trusted**: it must decode, its decoded form must
be what UTS46 would have emitted (NFKC, case-folded — with the two measured exceptions, SHARP S and Cherokee — and free of
default-ignorable code points), it must contain a non-ASCII code point and satisfy the same validity and bidi rules, and its
re-encoding must be the same payload.

**The exhaustive check, measured 2026-11-17:** every code point U+0000-U+10FFFF (1,112,064, surrogates excluded), in a raw
label and in an already-Punycode-encoded one, compared with Node 26.4.0. **Zero code points are silently accepted in either
form.** In the `xn--` form the guest refuses some code points Node accepts; that count is a property of the **Node version**,
not of the shim — **23** on 26.4.0 and **28,179** on 24.22.3, which accepts malformed `xn--` payloads that 26 refuses — and
all of them are **loud**: the shim throws where Node answers.

Because an accept/refuse comparison cannot see a host both sides accept and encode DIFFERENTLY, the resulting host VALUE is
compared too, over every seventh BMP code point and a stride of the supplementary planes, in the between-letters and
label-initial positions. That found three real encoding faults the accept/refuse sweep could not: default-ignorable code
points were kept instead of removed (`a­b` was `xn--ab-5da` where Node says `ab`), a label could start with a combining
mark, and UTS46 case folding is not `toLowerCase`. The first two are fixed; the third — Cherokee, Cyrillic Extended-C, Greek
Extended's ypogegrammeni forms, U+0345, U+03F2/U+03F9 and the Greek mathematical alphanumerics — is **refused** rather than
mis-encoded, because reproducing it needs the UTS46 table. cleat-review's exhaustive value probe on this shim reads
**0 silent accepts, 0 silent value differences, 1,409 loud**.

**Rules that need context are probed with pairs**, which a single-code-point sweep cannot replace (cleat-review's pairs
probe, 57,600 hosts: 0 silent accepts, 0 silent value differences, 11,538 loud; a second probe over 50,880 hosts: 0 silent).
Three were found this way and each is pinned in `urls_idna_context.ts`:
- **capital sigma**: UTS46 folds it to sigma ALWAYS, while JavaScript's `toLowerCase` applies Final_Sigma and turns a
  label-final capital sigma into final sigma, so `ΕΛΛΑΣ.gr` was `xn--mxahsa0b.gr` instead of `xn--mxahsa5b.gr`. The shim folds
  U+03A3 before lowercasing;
- **combining-mark order**: lowercasing can move a mark out of canonical order (U+0130 + a mark), so NFC runs again after it;
- **bidi class AN labels**: the shim refuses the whole class — U+0600-U+0605, U+0660-U+0669, U+066B-U+066C, U+06DD,
  U+0890-U+0891, U+08E2, U+10D30-U+10D39, U+10E60-U+10E7E — and the Extended Arabic-Indic digits U+06F0-U+06F9 (bidi class EN).
  **This bullet said the refusal was "loud against 26, exact against 24", and that was true of one input only.** Re-measured
  2026-12-09 on Node 24.21.0 and 26.4.0 (`new URL("http://<label>.example/")` for each): Node 24 refuses a **raw label made of
  nothing but AN digits** (`١٢٣`) and accepts a valid right-to-left label that contains one (`اب١` is `xn--mgbc5o`) and every
  `xn--` form (`xn--9hbcd`); Node 26 accepts all of them; both versions accept the Extended digits (`۱۲`, `اب۱`). So the refusal
  is **loud against 26 and loud against 24, except for a raw all-AN label, where it is exact**. It is never silent. Held by the
  probes `AN digits only`, `extended digits only`, `RTL arabic digit` and `RTL arabic extended digit` in `urls_context.ts`.
  **Narrowing the refusal is not done here** (loud is the safe direction, and it is a separate change).

`TestTypeScriptURLHostCodePointSweep` re-runs the code-point sweep (BMP in full plus a stride of the supplementary planes; the
whole range is longer than one guest execution is allowed), fails on any silently accepted code point or any host value that
differs where both sides accept, and reports the loud set against a sanity bound rather than a census.
`TestTypeScriptURLContextualRules` holds the joiner and bidi probes, `TestTypeScriptURLIDNAContextRules` the sigma, ordering
and digit rules, and `TestTypeScriptURLIDNASpecRefusesMalformedLabels` the malformed `xn--` labels.

**The contextual rules a single-code-point sweep cannot see** are covered by the probes in
`tests/typescript/testdata/conformance/urls_context.ts`, each in raw and `xn--` form, answered by both sides (the host VALUE is
compared, not only accept or refuse) and held by `TestTypeScriptURLContextualRules`: ZWNJ/ZWJ after a Devanagari, a Malayalam and
a Brahmi virama, ZWNJ between Arabic and Mongolian joining letters with and without transparent marks between, the same joiners
with no joining context, a joiner at the end of a label in a bidi domain, an all-RTL label, an RTL label ending in a European
digit, an Arabic digit and a combining mark, EN and AN in one RTL label, an RTL label starting with a digit, RTL beside a Latin
label, an RTL letter with a Latin one, and three Hebrew/Catalan context checks. `CONTEXTO` is not applied by Node either, which
the probe records: `l·x`, a middle dot with no Catalan context, is accepted by both.

**CheckJoiners (cleat#4020) is implemented**, from three tables **measured from Node, 2026-12-09** and generated by
`tests/typescript/testdata/conformance/gen_url_joiners.js` over **every** code point U+0000-U+10FFFF that the allow-tables admit,
on Node 24.21.0 and 26.4.0, which **agreed on all three**: `URL_VIRAMA` (61 code points, 27 above U+FFFF), `URL_JOIN_LEFT` (1,097,
124 above) and `URL_JOIN_RIGHT` (1,243, 141 above). Re-derive with `node gen_url_joiners.js` under each Node. **A ZWJ is valid only
directly after a virama; a ZWNJ after a virama, or between a left- and a right-joining letter.** The scan is not what RFC 5892 says:
**the scan to the left of a ZWNJ stops only at a code point in `URL_JOIN_LEFT`, and the scan to the right only at one in
`URL_JOIN_RIGHT`; every other code point is skipped**, whatever its joining type. So `ب ا ZWNJ ب` is accepted (ALEF is right-joining
only, so the left scan passes it and reaches ب). The generator checks that model against Node and prints the disagreements; measured
2026-12-09 it reads **0 of 167,214** (code point, partner) controls on each version (it excludes U+0040, which its shape check lets
through as userinfo). An earlier version of this shim stored a fourth table, `URL_JOINING` (1,253 entries), described as "the
complement of the transparent set" with the transparent set at 158,394 of 159,499; that arithmetic was wrong (159,499 − 158,394 is
1,105, and the table was those 1,105 **plus 148** right-only and left-only letters re-added by hand, because the transparent probes
passed for them), and it made the shim refuse `ب ا ZWNJ ب` and U+A872 where Node accepts them (and would have made a check on the mapped label refuse every presentation form that ends in an alef). Stating the
two scans directly needs neither the table nor the re-add, and those cases are now exact. The generator counts a probe only when
the URL kept its shape, because `URL_ALLOWED` was itself measured with a probe that a `#`, `/`, `?` or `\` truncates: without that
check a virama sweep returns 65, not 61.

**The check runs on the MAPPED label** (after NFKC, lowercase and NFC), as Node does. The first version checked the label as
written, on the evidence of U+FBEA, and that was wrong in the silent direction: for `क` U+0951 VIRAMA ZWJ, canonical reordering moves
U+0951 (ccc 230) after the virama (ccc 9), so Node's label is `क VIRAMA U+0951 ZWJ` and it **refuses** both that and the ZWNJ form
(MEASURED on Node 24.21.0 and 26.4.0), where a check on the written label saw the virama directly before the joiner and accepted.
U+FBEA is not evidence for the written label: mapped, it is `ئا`, and the right model (above) skips the alef. Held by the probes
`virama reordered by NFC ZWJ/ZWNJ (raw)`, `presentation form ZWNJ` and `arabic alef skipped left of ZWNJ` in `urls_context.ts`, each
shown red against the mutant that restores the old behaviour. Another joiner beside a ZWNJ is a deliberate loud refusal (`ب ZWNJ
ZWNJ ب`, which Node accepts).

Result, measured 2026-12-09 on the current probes (115): **0 silent on Node 26.4.0 (18 loud) and 0 silent on Node 24.21.0 (31 loud)**,
and the loud sets are **pinned by name** in `contextLoud` (`typescript_conformance_test.go`), so the set can change only on
purpose: a probe that starts to be refused fails as new, one that stops fails as stale. What the 18 on Node 26 are: the AN and
Extended-digit probes (above); `RTL starts digit`, which the shim refuses under RFC 5893 rule 1 and Node does not apply (**not
changed here**); `arabic Latin ZWNJ`, a Latin letter Node skips inside an Arabic label that the shim's bidi rule refuses;
`ZWNJ ZWNJ between arabic`, `virama ZWJ ZWNJ` and `virama ZWNJ ZWJ`, the second-joiner refusals. The 31
on Node 24 are those plus the `xn--` forms of every probe the shim refuses on joiners or bidi, because **Node 24 does not apply
CheckJoiners or CheckBidi to an `xn--` label** (it accepts `xn--ab-j1t`; Node 26 refuses it, and so does the shim, which checks the
decoded label, as it does for a malformed one). The earlier sentence here, "**0 silent, 12 loud** — the 12 are the six valid
joiner labels in their raw and `xn--` forms", **did not match a re-measurement**: the old shim on the old 48 probes read **14 loud
on Node 26.4.0 and 20 on Node 24.21.0** (on 26: the five valid joiner labels, 10 lines, plus the `RTL arabic digit` pair and the `RTL
starts digit` pair; on 24: the same 10 and the AN pair, plus 8 `xn--` lines 24 does not check, and no raw starts-digit line, which
24 refuses). The six was five. All the joiner labels now conform.

`TestTypeScriptURLJoinerContextSweep` holds the tables at code-point level: each sampled code point in each position a joiner cares
about (`urls_joiners.ts`), raw labels only. A guest refusal where Node accepts is a **joiner** refusal only if the same label
without the joiner is accepted, so a bidi refusal does not count; it fails unless the code point is in `joinerKnownLoud` (`0x200c`, a second joiner). **It compares the BMP in full and every 61st code point above it**, because the whole range does not fit
one guest execution (30s), while the tables were generated over the whole range. What the sample cannot see is held by named
probes: the Brahmi virama and Adlam probes in `urls_context.ts` are the supplementary guard (a `URL_VIRAMA` truncated to the BMP
is red on them). The sweep runs as ten guest entries (one per shape, the two skip shapes in two halves each); each logs how much of the 30s budget `Execute` alone used (the build is not counted), which was **3.7-6.5 s** on a development machine on Node 26.4.0, MEASURED 2026-12-09. Two virama shapes in one entry, 12.3 s here, exceeded the 30s budget on the CI runner (MEASURED, cleat#4016 CI run), so the runner is at least 2.4 times slower than that machine.

**What is now conformant, and what is not.** Row 2's cleat#4020 gap (valid ZWNJ/ZWJ hosts refused) is closed. The `RTL starts digit`
and AN refusals remain, loud, outside this change.

**The eight setters (cleat#4016) are implemented** and compared with Node on every getter (`urls_setters.ts`, held by
`TestTypeScriptURLSettersAgreeWithNode`: every value of every setter on 18 receivers, except the one host value the shim refuses on purpose (`é b` on a special scheme) and the empty host on `foo:/a`, so a valid international host (`münchen.de`, `é`, `xn--mnchen-3ya.de`) is compared like any other, special, non-special, `file:`, opaque,
with and without credentials and a port, plus the accessor shapes and `searchParams` following `href`). They threw before; Node
accepts a valid value and silently ignores an invalid one, so the throw was loud and the real answer was a value the caller goes on
to use. Three of Node's behaviours are the kind a guess would get wrong and the corpus pins: `host` is **not atomic** (`z:99999`
sets the host and ignores the port); `username` and `password` do **not** strip tab and newline, they encode them (`a%09b`),
where `host`, `port` and `pathname` strip them; and `port = ""` clears the port but `port = "\t"`, which strips to nothing,
leaves it. Measured 2026-12-09 on Node 24.21.0 and 26.4.0: **0 differences over 3,655 corpus lines on each**, and, on the head before the joiner check moved to the mapped label (not re-run since: UNMEASURED on this one, and the setters did not change), a differential fuzz
(200,000 random short values over the setters and receivers, an alphabet of `a 1 . : [ ] / \ ? # @ % é` and whitespace) with **0
silent differences** on each, every guest throw being one of the two shapes below.

**The line that was drawn, and why it is still safe.** `parseHost` returns null both for "Node refuses this too" and for "the
shim cannot answer this" (the `foldRefused` classes, a malformed `xn--` label, a joiner), and Node 24 and 26 disagree about some of
them in **both** directions (`hostname = "xn--a.com"` is ignored on 26 and set on 24; `hostname = "١٢٣.com"` is set on 26 and
ignored on 24). In the constructor that is harmless: a TypeError either way. In a setter, ignoring it would turn "Node sets the
host" into a silent no-op. So a `host`/`hostname` setter **ignores a host only when the refusal is certain on every Node version**
— the value is pure ASCII after percent-decoding with no `xn--` label, or percent-decoding gave invalid UTF-8 (`%FF.com`,
`a%C3`), or the scheme is not special (an opaque host has no IDNA) — and **throws** `cleat: URL: setting URL.host to a host the
guest cannot answer is not supported in the guest` for any other. Held by `TestTypeScriptURLRefusesWhatItCannotAnswer`, with the
other half (a certain refusal is ignored, not thrown) held by the compared corpus. A second throw: `host = ""` (or `"/x"`) on a
non-special URL that has no host (`foo:/a`) is `foo:/a` on Node 26 and `foo:///a` on Node 24. **That departs from this file's
rule** below (follow the specification and name the version): the specification gives Node 24's answer, but this is a mutation of an
existing URL, not an input-parsing rule, and following either version would silently differ from the other in a value the caller
goes on to use, where a throw is loud against both. If the owner prefers the specification's answer, it is one line.

**That is loud to code that lets the error out, and not to code that catches everything.** zod's `z.url()` wraps `new URL` in a
`try`/`catch`: for a host the shim cannot answer in the constructor it still reports "invalid" where Node says valid. Row 2 is fixed
for every input and setter value the shim answers and **remains silent through a catch-all for a host it refuses**. It is
unchanged for constructor inputs; zod does not call a setter, so a setter's `unsupported` does not reach `z.url()`.

**A space before `?` or `#` in an opaque path (cleat#4021)** is percent-encoded (`foo:a #x` is `foo:a%20#x`, `foo:a  #x` is
`foo:a %20#x`), **at parse time**: clearing the hash afterwards leaves `foo:a%20`, where the shim kept the raw space and dropped it
(`foo:a`). Node 24.21.0 and 26.4.0 agree; held by `TestTypeScriptURLOpaquePathSpaceAgreesWithNode` (122 lines, 71 of which differed
before the fix; the planning pass also prototyped the change over 898,776 short inputs with 0 differences on either version, which was
not re-run here). The old `stripOpaque` helper, which removed a
trailing space once the query and fragment were gone, was deleted: an opaque path can no longer end in a raw space while one
exists, so it could not fire, and the corpus is green without it.

**Where Node itself departs from the specification** (measured on Node 26.4.0, not in the guest): a relative input that carries a
fragment is accepted against a base with an opaque path (`new URL("x#y", "foo:bar")` is `foo:bar/x#y`, while `new URL("x",
"foo:bar")` throws). The specification makes every one of them a failure unless the input starts with `#`, and the guest follows
the specification. Those pairs are excluded from the comparison in `urls.ts`.

## What fixing one costs

Row 1 is a patch over the setters in the plugin's initialisation script. Measured on macOS arm64, `hello.ts`: the plugin
grows by 377 bytes (1,082,221 to 1,082,598) and a deployed module by 4,340 bytes (1,125,603 to 1,129,943, about 0.4%), because
the initialised heap carries the patched functions.

Row 2, measured 2026-11-14 on the same machine with the same toolchain: the plugin grows by 1,405 bytes (1,274,892 to
1,276,297) and a deployed `hello.ts` module by **74,202 bytes (1,330,301 to 1,404,503, about 5.6%)**, for the compiled classes
that the initialised heap carries. That is the price of removing a silent wrong answer from every module, used or not.

Re-measured 2026-12-09 after the setters, the joiner tables and the opaque-path change, on macOS arm64 with
`OUT_DIR=<dir> REBUILD_PLUGIN=1 packages/cleat-ts/build.sh tests/typescript/testdata/workflows/hello.ts hello` and `ls -l`, once
with `origin/develop`'s `shims.js` and once with this change's: the plugin goes **1,712,650 to 1,790,699 bytes (+78,049)** and a
deployed `hello.ts` module **1,946,600 to 2,045,873 bytes (+99,273, about 5.1%)**. (The first figures here, +82,374 and +104,194, were taken
before the `URL_JOINING` table was removed; the base figures are unchanged.) The base figures are higher than the 2026-11-14
ones above because the plugin and the shim grew in between; only the delta is this change's.

## How a row is held

A conformance test runs one source, plain JavaScript in a `.ts` file under `tests/typescript/testdata/conformance/`, in both
places and compares what each prints: the guest through the module `build.sh` builds, Node through the same source bundled by
esbuild. The oracle is Node itself, not a belief about Node. Every fix is also run **with its shim left out of the build**
(`CLEAT_SHIMS_OFF=<name> REBUILD_PLUGIN=1`), and the test must fail: row 1 does (235 of 631 cases differ without it), and row 2 does (re-measured 2026-12-09 with `CLEAT_SHIMS_OFF=url REBUILD_PLUGIN=1`: `TestTypeScriptURLAgreesWithNode`, `TestTypeScriptURLSettersAgreeWithNode`, `TestTypeScriptURLOpaquePathSpaceAgreesWithNode` and `TestTypeScriptURLContextualRules` all fail with `URL is not defined`).

The oracle is **Node 24 or newer** for the URL rows, and the tests fail, not skip, on an older one. Node 20 (which the tier-2 job used until
this row) leaves `^` unencoded in a path and drops the root slash of a non-special URL whose path `..` climbs above the root (`foo:`
where the current specification gives `foo:/`): against it the corpus reports 9 differences that are the oracle's age and not the
shim's. Measured 2026-11-14 on Node 20.20.2, 24.21.0 and 26.4.0; the last two agree with the shim on every case except the one
documented in the next paragraph. Two answers that vary by Node version, `new URLSearchParams(null)` and the key order of an
iterator's result object, are left out of the corpus.

**Where Node's own versions disagree, the shim follows the specification and names the version it is tested against.** One
place is known: shortening a `file:` path whose only segment starts with a drive letter but is longer than two code points.
The specification pops `C:x` (`file:///C:x/..` is `file:///`), Node 24 does the same, and Node 26 keeps it. The URL corpus is
compared against the Node CI pins (24), so that shape is excluded from the comparison and pinned guest-side by
`TestTypeScriptURLFileSpecShortening` -- neither version can quietly change the answer.

A second place, in the same family: **a malformed `xn--` label**. Node 26 refuses an empty payload (`http://a.xn--/`), one
that decodes to a control character (`xn--a`, `xn--1ug`, `xn--kba`), one that is not NFC or not lowercase (`xn--a-xbb`,
`xn--kkg`), and the Cherokee small letters; Node 24 accepts them. The shim takes the stricter answer and refuses, which is
exact against Node 26 and **loud** against Node 24 -- the direction the flip's condition allows. Those inputs are excluded
from the comparison (they would test whichever Node the runner has) and pinned guest-side by
`TestTypeScriptURLIDNASpecRefusesMalformedLabels`, together with five valid labels that must still be accepted.

**Joiners in an `xn--` label** are a third place: Node 24 does not apply CheckJoiners or CheckBidi to one (it accepts
`xn--11b2e898f`, a Devanagari ZWNJ with no virama), Node 26 does, and so do the specification and the shim. Exact against 26,
loud against 24, and the `xn--` forms are therefore left out of `JoinerContextSweep` (raw labels only).

**Setters** add two: `foo:/a` with `host = ""` (above), and the two IDN `hostname` values above. None else was found: the corpus
was run under both versions and each run read 0 differences over 3,655 lines, on 2026-12-09.

A control build leaves the shim-less plugin in `packages/cleat-ts/.work/`, and the next ordinary build reuses it (cleat#3897): run the next build with `REBUILD_PLUGIN=1` to put the shipped plugin back.

## Where the guest differs from the other cleat SDKs

The rows above are guest-versus-Node. These are guest-versus-Go-and-Rust, and they matter for a different reason: a cleat
workflow's behaviour should not depend on which language it was written in. A tier-2 guest is allowed to differ where the
difference is **recorded here**; what it may not do is differ silently.

| # | Difference | What it means for you | Held by |
|---|---|---|---|
| D1 | **A killed workflow's defers run, except when ONE native operation is longer than the reserve by itself.** The host stops a runaway guest through two soft arms, both read from `cleat_interrupt_requested`: within a reserve of the remaining fuel (when `--wasm-instruction-limit` is set) or of the remaining instance timeout (always). The plugin polls that from a QuickJS interrupt handler, QuickJS raises an exception user code cannot catch, and the Rust frames return rather than being abandoned, so nothing is left borrowed and the drain runs. **Until cleat#4182 the poll came only once per ~10,000 bytecode operations**, so a guest whose work stayed inside native built-ins reached no poll at all (a loop of `"x".repeat(1_000_000)`: none in 400M fuel or 2s; the 26.2M fuel / 8.2ms figure the reserve was sized from was labelled `JSON.parse` of 200k elements but was measured from before the shape's setup, so it is a setup interval, not a parse gap) and ended on the hard trap with its defers lost. **Now QuickJS counts native work** (every C loop iteration, and one tick per 64 bytes moved by `memcpy`/`memcmp`/`memchr`/`memset`/`memmove`) and polls on that count at the next bytecode tick, and four long operations poll from inside (`JSON.parse`, `JSON.stringify`, `String.prototype.repeat`, the default `sort` comparison). Nothing JavaScript can see changes. The patch is `crates/cleat-js-plugin/vendor/rquickjs-sys/CLEAT-PATCH.md`. **The residue is one native operation, with no poll inside it, whose cost exceeds the reserve (32M fuel at most, 120ms at least).** Four instances, each with its scale: (1) `Array.prototype.indexOf` over a holey receiver of 40M elements (pinned by a row); a string search costs about 110 fuel per character, so the same limit is a single `indexOf`/`===` over roughly 300 KB of string (one `===` on two equal 1 MB strings cost about 189M fuel before the fix); (2) **releasing a large object graph**: freeing 200k live objects costs about 860 fuel per object, 172M (measured 2026-12-14 on plain QuickJS too: 162M), with no poll between the frees. **Since the review of cleat#4182 the plugin's QuickJS polls inside that release** (`free_zero_refcount`): once the host has asked the guest to stop, the rest of the release is left undone, because the instance is discarded after the drain, so a kill landing inside it, or inside the unwind of a half-parsed result, no longer spends the reserve on frees. The row `spin_json` (a loop that parses a 200k-object payload and drops it) now runs its defers on both arms; before the poll it lost them on the fuel arm (control build: no poll at all in 12G fuel; shipped build before the release poll: largest completed gap 195M, defers lost). A release that COMPLETES between two polls still costs its 172M, which is why that row is exempt from the half-reserve gap bound (`gapExempt`) while its defers are asserted; a loop of such releases is stopped at the next poll, not inside one release that began before the stop; (3) the preamble of `TypedArray.prototype.sort` with a comparator, an index array filled one element at a time (20 fuel per element, 60M at 3M elements, measured 2026-12-14), which the reserve covers up to about 1.6M elements; (4) QuickJS's cycle collector (`JS_RunGC`) walks every live object, which is the same kind of single pass and has no poll; no row kills a workflow inside one, so whether it loses defers is UNMEASURED. Instance (2)'s 860 fuel/object was measured for the release, not for the collector. | A workflow whose cleanup matters must not hand one giant input to one native call without ever yielding, and must not build and drop tens of thousands of objects in one statement on a metered budget. That is true on every SDK: a native call that never returns starves every cooperative stop, and no SDK can interrupt one. The limit is now a single operation, not a loop of operations. | `TestTypeScriptAKilledWorkflowRunsItsDefersInEveryEndlessShape` (every endless shape in `interruptShapes`, both arms, also asserting the largest fuel gap after the loop is reached is under half the reserve; `fuelResidue` is empty: no row is asserted to lose its defers), `TestTypeScriptASingleNativeOperationLongerThanTheReserve` (the positive rows and the pinned residue, which fails saying so if it moves), and `TestTypeScriptKilledWorkflowRunsItsDefers` / `TestTypeScriptSoftKillsWithASubSecondBudget` for the two arms. The reserve numbers and how to re-derive them are in `engine/wasmtime_options.go`. |
| D2 | **Narrowed (cleat#4183): in a host-run drain, a defer body whose suspension reaches the ordinary call path (`settle()`, which a sleep, a call or a promise wait takes) no longer stops the older bodies. A body that suspends through an update dispatch or `continueAsNew` still stalls the drain.** For the first kind, this guest now follows [ABI.md §2.10c](../../ABI.md#210c-a-defer-body-that-suspends) R2, as Rust's host export `__cleat_run_deferred` does. **Before the change** (MEASURED 2026-12-14 by `TestTypeScriptDeferSuspensionRule` arm H): ops `[newer_before]`, with no completed body count reported (`defers_run=0`), so the older bodies' calls never reached the host. A scratch probe (MEASURED 2026-12-14, uncommitted; its throw-mode control, where the older body is entered by construction, passed, and its invoke-error control was not run) showed the drain stalled at the suspending body and the older body was never entered; the probe's raw readings and encoding are in the PR evidence. The row's earlier wording, "the later bodies run but record nothing", was wrong for the shipped build: it described the non-shipped `SUSPEND_MODE=throw`. **Now:** each body of a host drain starts with the suspended flag cleared (`__cleat_defer_body_begin`, per body and never per call), and a suspending body ends with a `SuspendSignal` rejection that `drainDefers` isolates. | **R2 holds only for suspensions routed through `settle()`.** `groups/updates.ts`' dispatch and `groups/continuation.ts` still hand out their own never-settling promises, so a body suspending through them still stalls a host drain. **A `finally` or `catch` around a suspending `await` in a defer body now runs in a host drain, where before it never did.** For the rest of that body the suspension stays recorded (O2, not defined or changed here), and what a call does then depends on its kind (READ from the code): a direct call (`ctx.call`, `callRaw`, and the other calls that do not wait) is refused and rejects again; `log` and `setQueryState` do nothing; the read-only methods (`now`, `uuid`, `workflowId`, `runId`, `version`, the scope and JSON helpers) still answer; **a wait** (`sleep`, `waitForSignal`, a child's or a promise's await, `awaitAll`/`awaitAny`, `waitForEvent`, `dispatchUpdates`) first polls for updates, the poll is refused, and the SDK answers with a promise that never settles (`groups/updates.ts`), so the body parks, the host drain stalls, and the older bodies do not run. **Do not wait in a `finally` or `catch` of a defer body.** The suspending body's own work after its wait is not done (the R2 residue, in every SDK). The guest's own drain still stops at the suspending body and finishes on the wake (R1). | `TestTypeScriptDeferSuspensionRule` (arms H, G1, G2) and, for the throw-mode control, `TestTypeScriptThrowModeDeferBodySuspensionIsRefusedAfterIt`. Not held: O2 (a body that handles its own suspension), and the update-dispatch and `continueAsNew` suspensions. |
| D3 | **Signal and update payloads arrive parsed.** `waitForSignal`, `pollSignal` and an update handler get `JSON.parse` of the delivered text, or the text when it does not parse (`index.ts` `parseJSON`; `groups/updates.ts` `runOne`). The Go and Rust SDKs get the text itself (`SignalResult.Payload`, `AwaitedSignal.payload`). Call, child, side-effect and promise results are parsed here too. | The delivered text is already the store's form, not the sender's bytes, on every SDK ([what text a payload arrives as](../../docs/how-to/common-patterns.md#what-text-a-payload-arrives-as)). Here it is also parsed, so the text is lost and a JSON string whose content is JSON arrives as the parsed value (`"123"` becomes `123`). A timeout, a delivered `null` and a signal sent with no payload all give `payload: ""`; use `timedOut`. A raw-text field is a follow-up (cleat#4530). | `packages/cleat-ts/testing.test.ts` "a signal the test queues before the run is seen by waitForSignal" (harness, which skips the store's decode); `tests/typescript/typescript_worker_test.go` `TestTypeScriptRunsAllThreeSuspensionsOnARealWorker` (real worker: the JSON string `"hello"` arrives as `hello`). No test pins the JSON-string-of-JSON case. |

Defers otherwise behave as in the other SDKs: they run after the workflow returns **or throws**, in reverse registration
order, each body awaited, and one failing body does not stop the rest. They do **not** run when the workflow suspends — a
suspended run has not finished, and running cleanup at the first sleep would release work the resumed run still needs. The exception is a defer *segment* — the host replaying a workflow whose outcome is already decided purely to run its cleanup — where the host drains the table itself through `__cleat_run_deferred` (`TestTypeScriptDeferSegmentRunsOnlyTheDefers`).

In a host-run drain (a defer segment, or after a kill), a body whose suspension reaches `settle()` is abandoned at its wait, and the drain continues (R2; `TestTypeScriptDeferSuspensionRule`). A body suspending through an update dispatch or `continueAsNew` still stalls it (D2). In the workflow's own drain, a suspending body suspends the segment, and the wake finishes it and then the rest (R1).

## The test harness (cleat#3828)

`packages/cleat-ts/testing.ts` runs the module that gets deployed, so the guest cannot drift from what a worker runs. What
CAN drift is the host around it: the runner supplies stubbed answers and in-memory stores, and a stub that stopped
matching the shipped store would turn the harness from a detector into a green light. So the stubs are stated here
rather than assumed.

| # | Difference | What it means for you | Held by |
|---|---|---|---|
| H1 | **The harness scripts durable CALLS, PROMISES and CHILDREN, and queues SIGNALS.** A test may pass `answers` (`{"<service>/<operation>": <JSON text>}`); a durable call the script does not name is **refused** with the missing key, not answered with `{}`. It may pass `promises` (`{"<name>": <value>}`), `promiseRejects` (`{"<name>": "<message>"}`), `signals` (`{"<name>": [<payload>, …]}`) and `children` (`{"<name>": {"result": …}}` or `{"<name>": {"error": "…"}}`). A name a script does not cover is **not** invented: an unscripted promise stays pending, an unqueued signal is not found and an unscripted child stays **running**, so a workflow waiting on any of them **SUSPENDS** rather than failing or being handed an empty answer. | A scripted answer exercises **the workflow's handling of the value**, nothing else. **A promise is settled ON CREATE and a child is reported as finished BEFORE the run began** — stand-ins for the other run and for the child's own execution — so the harness tests "the workflow creates, awaits and uses the value", not the park-then-resume path either really takes. A signal is already queued when the run starts, which is the "delivered before the first poll" case and not the "delivered while parked" one. The child store answers `GetChildCompletedAtMs` with a near-zero instant for the same reason: a real child's completion is compared against the parent's durable clock (#847), and this process has one segment and no clock to compare. | **`cmd/cleat-ts-run`'s `scriptedCaller`/`loadAnswers`, `memoryPromises`, `memorySignals` and `memoryChildren`**, unit-tested in `main_test.go` and `stores_test.go` (all of which run without a toolchain). The end-to-end half is `packages/cleat-ts/testing.test.ts`, which pairs every store test with its control — scripted completes, unscripted parks — and includes a child that FAILS, so the parent's error path is exercised too. It runs in the tier-2 CI job. |
| H2 | **Updates are scripted through the `updates` store** (cleat#3827 group A). A test passes `scripts: { updates: [{ name, payload? }, …] }`; each is pending from the start and delivered oldest first, and `extras.updates` reports `{ completed, pending, settled }`. | **Every update is pending BEFORE the run starts**: this tests "the handler answers an update", not "an update arrives while the workflow is parked". A workflow that polls for none gets none, and a name that is not registered fails the run rather than configuring nothing. | `cmd/cleat-ts-run`'s update store and `TestTypeScriptUpdatesAreAnsweredByTheGuestsHandlers`; the worker half is the per-dialect job's test. |
