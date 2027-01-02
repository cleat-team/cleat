# Where the TypeScript guest differs from Node

TypeScript is a **tier-1** guest language (`tiers.yaml`, cleat#4185; it was tier 2 from 2026-11-17 and in development, not supported, before that: cleat#3825). This is the list of
known places where code that runs under Node gives a different answer in the guest, which runs on QuickJS inside a WASM
module with no clock, no event loop and no randomness of its own. It records what was measured and what was not, and each row
names the test that holds it.

A divergence is **silent** when the guest returns a plausible wrong value with no error, and **loud** when it throws. Silent
ones are the dangerous kind and must be fixed or removed before any support claim; loud ones are documented with a workaround.

Only what was looked at is listed; there may be more. The differential sweep (cleat#4184) is the systematic version of the
first 27-case survey, and it now runs in CI: see **The differential sweep (cleat#4184)** below for the areas, the npm
packages (the same four, unmodified), what it does not cover, and how to re-derive it.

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
| 9 | These web built-ins are not defined in the guest, so using them throws `TypeError`: `atob` and `btoa`, `structuredClone`, `AbortController` and `Event`/`EventTarget`. Node answers each case (and where Node itself throws, it throws a `DOMException`, not a `TypeError`). Cases: `web/atob padding`, `web/atob invalid throws`, `web/atob bad char throws`, `web/btoa non-latin1 throws`, `web/btoa latin1`, `web/structuredClone Date/Map`, `web/structuredClone cycle`, `web/structuredClone function throws`, `web/structuredClone Error`, `web/AbortController abort reason`, `web/Event / EventTarget`. | loud (`TypeError`) | **not implemented**; found by the differential sweep (cleat#4184), not changed | the differential sweep pins each case's exact guest and Node outcome in `sweepAccepted` (`typescript_sweep_pins_native_test.go`, run untagged in the tier-2 jobs) |
| 10 | `Atomics` is not defined in the guest: `Atomics.add` throws `ReferenceError` where Node returns the previous value. Case: `binary/Atomics add`. | loud (`ReferenceError`) | **not implemented**; found by the differential sweep (cleat#4184), not changed | `sweepAccepted` in `typescript_sweep_pins_native_test.go` |
| 11 | `Intl` is not defined in the guest (`typeof Intl` is `"undefined"`, measured 2026-12-17), so `new Intl.NumberFormat(...)` throws `TypeError`, where Node formats the number. An Intl subset, or a real `Intl`, is the follow-up cleat#5131. Case: `intl/intl/Intl.NumberFormat use {icu}`. | loud (`TypeError`) | **not implemented**; the follow-up is cleat#5131 | `sweepAccepted` in `typescript_sweep_pins_native_test.go` |
| 12 | A `v`-flag regular expression whose class uses a property escape with set subtraction (`[\p{L}--[a-z]]`) throws `SyntaxError` at construction in the guest, where Node matches. This row covers only that case; the `v`-flag set operations (`[\w&&\d]` and the rest) are different cases, and they are **loud** now, covered by row 20. Case: `regex/v-flag class set {ucd}`. | loud (`SyntaxError`) | **not implemented**; found by the differential sweep (cleat#4184), not changed | `sweepAccepted` in `typescript_sweep_pins_native_test.go` |
| 13 | A regular expression with the same group name in two alternatives (`(?<a>x)\|(?<a>y)`) throws `SyntaxError` at construction in the guest, where Node accepts it. Case: `regex/duplicate named groups across alternatives`. | loud (`SyntaxError`) | **not implemented**; found by the differential sweep (cleat#4184), not changed | `sweepAccepted` in `typescript_sweep_pins_native_test.go` |
| 14 | `Number#toLocaleString` owner-decision throws — loud `RangeError` for a non-`'en-US'` string locale, a `null` in either position, and a locale array or options object; a number, boolean, symbol or bigint locale is not refused, because Node ignores those too and the default-shape fix answers them (by design, owner decision 2026-12-17). Cases: `intl/number/toLocaleString('de-DE') on 1234.5 {icu}`, `intl/number/toLocaleString('de-DE') on 5 {icu}`, `intl/number/toLocaleString('en') on 1234.5 {icu}`, `intl/number/toLocaleString('en-us') on 1234.5 {icu}`, `intl/number/toLocaleString('fr-FR') on 1234.5 {icu}`, `intl/number/toLocaleString('tr') on 1234.5 {icu}`, `intl/number/toLocaleString(['de-DE']) on 1234.5 {icu}`, `intl/number/toLocaleString(['en-US']) on 1234.5 {icu}`, `intl/number/toLocaleString(en-US,{getter minFD}) on 1 {icu}`, `intl/number/toLocaleString(en-US,{minFD:0}) on 0 {icu}`, `intl/number/toLocaleString(en-US,{minFD:0}) on 5 {icu}`, `intl/number/toLocaleString(en-US,{minFD:2}) on 1 {icu}`, `intl/number/toLocaleString(en-US,{minFD:2}) on NaN {icu}`, `intl/number/toLocaleString(en-US,{nonenumerable maxFD:5}) on 1.23456 {icu}`, `intl/number/toLocaleString(null as locale) on 5 {icu}`, `intl/number/toLocaleString(undefined, null) on 1234.5 {icu}`, `intl/number/toLocaleString(undefined, null) on 5 {icu}`, `intl/number/toLocaleString({} as locale) on 1234.5 {icu}`, `intl/number/toLocaleString({} as locale) on 5 {icu}` | **loud** (`RangeError`) | **by design** (owner decision 2026-12-17) | `sweepAccepted` in `typescript_sweep_fix_fix-number-locale_test.go` (plus `TestTypeScriptSweepBuiltinsAgreeWithNode`) |
| 15 | `Date#toLocaleString` owner-decision throws — a non-`'en-US'` string locale and a locale array or options object, plus a non-default time zone and a year of 0000 or below, which QuickJS prints as `0000`/`-0001` and Node folds by era. A `null` locale is left uncased here (Node throws `TypeError`, the guest ignores it), unlike row 14 (by design, owner decision 2026-12-17). Cases: `intl/date/toLocaleString('en-US',{timeZone:America/New_York}) at d1 {icu}`, `intl/date/toLocaleString('en-US',{timeZone:UTC}) at d1 {icu}`, `intl/date/toLocaleString() at year -0001 {icu}`, `intl/date/toLocaleString() at year -1200 {icu}`, `intl/date/toLocaleString() at year 0000 {icu}`, `intl/date/toLocaleString(empty locale array) at d1 {icu}`, `intl/date/toLocaleString(locale array ['en-US']) at d1 {icu}`, `intl/date/toLocaleString(non-default locale 'de-DE') at d1 {icu}`, `intl/date/toLocaleString(non-default locale 'de-DE') on Invalid Date {icu}`, `intl/date/toLocaleString(non-default locale 'en-GB') at d1 {icu}`, `intl/date/toLocaleString(non-default locale 'en-us') at d1 {icu}`, `intl/date/toLocaleString(non-default locale 'tr') at d1 {icu}`, `intl/date/toLocaleString(non-null object in locale position) at d1 {icu}`, `intl/date/toLocaleString(options object or locale array) at d1 {icu}`, `intl/date/toLocaleString(options object or locale array) on Invalid Date {icu}`, `intl/date/toLocaleString(options {hour12:false}) at d1 {icu}` | **loud** (`RangeError`) | **by design** (owner decision 2026-12-17) | `sweepAccepted` in `typescript_sweep_fix_fix-date-locale_test.go` |
| 16 | `Date#toLocaleDateString` owner-decision throws — the same shapes as row 15, including the year bound and the uncased `null` locale (by design, owner decision 2026-12-17). Cases: `intl/date/toLocaleDateString('de-DE') at d1 {icu}`, `intl/date/toLocaleDateString() at year -0001 {icu}`, `intl/date/toLocaleDateString() at year -1200 {icu}`, `intl/date/toLocaleDateString() at year 0000 {icu}`, `intl/date/toLocaleDateString(empty locale array) at d1 {icu}`, `intl/date/toLocaleDateString(locale array ['en-US']) at d1 {icu}`, `intl/date/toLocaleDateString(non-default locale 'de-DE') at d1 {icu}`, `intl/date/toLocaleDateString(non-default locale 'de-DE') on Invalid Date {icu}`, `intl/date/toLocaleDateString(non-default locale 'en-GB') at d1 {icu}`, `intl/date/toLocaleDateString(non-default locale 'en-us') at d1 {icu}`, `intl/date/toLocaleDateString(non-default locale 'tr') at d1 {icu}`, `intl/date/toLocaleDateString(non-null object in locale position) at d1 {icu}`, `intl/date/toLocaleDateString(options object or locale array) at d1 {icu}`, `intl/date/toLocaleDateString(options object or locale array) on Invalid Date {icu}`, `intl/date/toLocaleDateString(options {hour12:false}) at d1 {icu}`, `intl/date/toLocaleDateString(options {timeZone:'America/New_York'}) at d1 {icu}`, `intl/date/toLocaleDateString(options {timeZone:'UTC'}) at d1 {icu}` | **loud** (`RangeError`) | **by design** (owner decision 2026-12-17) | `sweepAccepted` in `typescript_sweep_fix_fix-date-locale_test.go` |
| 17 | `Date#toLocaleTimeString` owner-decision throws — the same shapes as row 15 except the year bound, which cannot fire because the output carries no year, and the uncased `null` locale carries over (by design, owner decision 2026-12-17). Cases: `intl/date/toLocaleTimeString(empty locale array) at d1 {icu}`, `intl/date/toLocaleTimeString(locale array ['en-US']) at d1 {icu}`, `intl/date/toLocaleTimeString(non-default locale 'de-DE') at d1 {icu}`, `intl/date/toLocaleTimeString(non-default locale 'de-DE') on Invalid Date {icu}`, `intl/date/toLocaleTimeString(non-default locale 'en-GB') at d1 {icu}`, `intl/date/toLocaleTimeString(non-default locale 'en-us') at d1 {icu}`, `intl/date/toLocaleTimeString(non-default locale 'tr') at d1 {icu}`, `intl/date/toLocaleTimeString(non-null object in locale position) at d1 {icu}`, `intl/date/toLocaleTimeString(options object or locale array) at d1 {icu}`, `intl/date/toLocaleTimeString(options object or locale array) on Invalid Date {icu}`, `intl/date/toLocaleTimeString(options {hour12:false}) at d1 {icu}`, `intl/date/toLocaleTimeString(options {timeZone:'America/New_York'}) at d1 {icu}`, `intl/date/toLocaleTimeString(options {timeZone:'UTC'}) at d1 {icu}` | **loud** (`RangeError`) | **by design** (owner decision 2026-12-17) | `sweepAccepted` in `typescript_sweep_fix_fix-date-locale_test.go` |
| 18 | `String#localeCompare` owner-decision throws — any locale but the primitive `'en-US'`, a locale array, an options object, and any non-ASCII operand in either position, because the shipped order model is an ASCII model (by design, owner decision 2026-12-17). Cases: `intl/compare/boolean locale true on ASCII {icu}`, `intl/compare/defined options 'x' on ASCII {icu}`, `intl/compare/e-acute vs e-circ {icu}`, `intl/compare/e-acute vs f {icu}`, `intl/compare/locale array ['en-US'] on ASCII {icu}`, `intl/compare/non-ASCII argument 'e-acute' on 'a' {icu}`, `intl/compare/non-default locale 'de-DE' on ASCII {icu}`, `intl/compare/non-default locale 'en-us' on ASCII {icu}`, `intl/compare/null locale on ASCII {icu}`, `intl/compare/number locale 5 on ASCII {icu}`, `intl/compare/options object {numeric:true} on ASCII {icu}`, `intl/compare/sharp-s vs ss {icu}` | **loud** (`RangeError`) | **by design** (owner decision 2026-12-17) | `sweepAccepted` in `typescript_sweep_fix_fix-compare_test.go` |
| 19 | `String#toLocaleUpperCase`/`String#toLocaleLowerCase` owner-decision throws — the same locale and options shapes (by design, owner decision 2026-12-17). Cases: `intl/string/toLocaleLowerCase('tr') on I {icu}`, `intl/string/toLocaleLowerCase(non-default locale 'de-DE') on I {icu}`, `intl/string/toLocaleUpperCase('tr') on i {icu}`, `intl/string/toLocaleUpperCase(locale array []) on i {icu}`, `intl/string/toLocaleUpperCase(non-default locale 'de-DE') on i {icu}`, `intl/string/toLocaleUpperCase(null locale) on i {icu}`, `intl/string/toLocaleUpperCase(number locale 5) on i {icu}`, `intl/string/toLocaleUpperCase(options object {}) on i {icu}` | **loud** (`RangeError`) | **by design** (owner decision 2026-12-17) | `sweepAccepted` in `typescript_sweep_fix_fix-compare_test.go` |
| 20 | `v`-flag set operations (`&&` intersection, `--` subtraction, nested classes) through the global `RegExp` binding — loud `RangeError`; the guest's parser has no set operations and would read the class as a union. Reached through `new RegExp`, the call form, and a `v` literal that `build.sh`'s `--target=es2020` lowers into the call form. Cases: `regex/v-flag intersection`, `regex/v-flag intersection of nested classes`, `regex/v-flag intersection of single characters`, `regex/v-flag intersection via the call form`, `regex/v-flag subtraction`, `regex/v-flag subtraction of a nested class` | **loud** (`RangeError`) | **by design** (owner decision 2026-12-17) | `sweepAccepted` in `typescript_sweep_fix_loud-regex_test.go` |
| 21 | L0 — the guest's locale is `en-US` and its time zone is `UTC`, and the oracle runs under the same pair; a workflow must not depend on the machine's zone anyway. | — | **by design** | the sweep runs both sides under `en-US`/`UTC` (row 6 is the UTC half) |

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

## The differential sweep (cleat#4184)

`tests/typescript/typescript_sweep_test.go` runs one case list in both places — the guest, built by
`packages/cleat-ts/build.sh`, and Node — and compares what each side prints, line by line. It runs untagged in the three
TypeScript jobs (the three Tier 1 Gate `--typescript` jobs and the three `TypeScript Tier 2` ones: PostgreSQL, MySQL and SQL Server) and their `full-matrix.yml` mirror, on Node 24. A difference is
disposed of in one of three ways and nothing else is accepted: a pin in `sweepAccepted` for a difference that is **loud** (a
row above, Kind loud, with the exact outcome on both sides); a `sweepFixes`/`sweepWrappers` entry for a difference a prelude
block fixes or makes throw; or a `sweepVendorReported` entry for a conversion the guest cannot intercept. A case that starts to
agree fails as a **stale pin**, and an area with an unpinned difference fails as **unlisted**. Re-derive the whole run with

    go test ./tests/typescript/ -run TestTypeScriptSweep -count=1 -v | grep ' cases, '

**No case or pin counts are quoted here on purpose:** they move with every case added, and this repository's rule is that a
number carries the command that re-derives it. The registration data lives in the per-block files
(`tests/typescript/typescript_sweep_fix_<block>_test.go`, `typescript_sweep_pins_native_test.go`).

### The areas and the corpus

One corpus file per area under `tests/typescript/testdata/conformance/sweep/`, all run through `sweep_builtins.ts`, plus
`lib.ts` (the case runner, the seeded families, and the `show` renderer) and `prelude.ts` (the per-block tamper controls):

| area | what it compares |
|---|---|
| `intl` | `Number#toLocaleString`, `Date#toLocale{,Date,Time}String`, `String#localeCompare` and the case methods, `Intl.NumberFormat`, and the seeded families |
| `number` | `Number` and `BigInt` conversions, the numeric specials, `toString`/`toFixed`/`toPrecision`/`toExponential` |
| `date` | `Date` construction, parsing, the getters and setters, `toString`/`toISOString`/`toJSON`, `Date + 1` and template interpolation |
| `regex` | the `RegExp` constructor, the `v`-flag set-operation shapes, `exec`/`test`, the `d`/`s`/`u` flags |
| `string` | `String` methods, normalisation, `at`/`codePointAt`, the locale case methods |
| `json` | `JSON.parse`/`stringify` and the reviver/replacer contexts |
| `binary` | `TypedArray`, `DataView`, `Atomics`, base64 and hex, `Float16Array` |
| `web` | the web built-ins a workflow might reach for: `atob`/`btoa`, `structuredClone`, `AbortController`/`Event`, `TextEncoder`/`TextDecoder` |
| `prelude` | one tamper control per prelude block (G9) |
| `errors` | the *shape* of every patched method: a Proxy that logs its traps, `[native code]`, and one extra stack frame |

The Stage 2 `more` arrays are empty in every area file: the expansion was cut, and the PR that recorded the dispositions
names it under Not done.

### The tests it sits beside

The sweep is one of several differential tests over the same guest; each compares against Node and each holds its own rows:

- `TestTypeScriptDateSettersAgreeWithNode` — row 1;
- `TestTypeScriptURLAgreesWithNode`, `TestTypeScriptURLSearchParamsAgreeWithNode`, `TestTypeScriptURLSettersAgreeWithNode`,
  `TestTypeScriptURLOpaquePathSpaceAgreesWithNode`, `TestTypeScriptURLContextualRules`,
  `TestTypeScriptURLJoinerContextSweep`, `TestTypeScriptURLRefusesWhatItCannotAnswer`,
  `TestTypeScriptURLFileURLsAgreeWithNode`, `TestTypeScriptURLFileSpecShortening`,
  `TestTypeScriptURLHostCodePointSweep`, `TestTypeScriptURLIDNAContextRules`,
  `TestTypeScriptURLIDNASpecRefusesMalformedLabels` — row 2 and the URL sections above;
- `TestTypeScriptTextCodecAgreesWithNode`, `TestTypeScriptTextCodecKeepsStreamsAbsentAndNamesItsRefusals` — rows 3, 7, 8.

### The npm packages

`tests/typescript/testdata/sweep_npm/` is a **test-only** dependency directory: `private`, exact versions in
`devDependencies`, one `<package>.ts` per package exporting `sweepNpm`, and a `package-lock.json` that `npm ci
--ignore-scripts` installs. The lockfile is **audited before every install** (`auditSweepLockfile`): every entry resolves
under `https://registry.npmjs.org/`, carries an `integrity`, and has no `hasInstallScript`; the root's `devDependencies`
equal the package list; every version is exact. A lockfile that fails the audit is a refusal, not an install.
`.github/dependabot.yml` does not cover this directory, by intent: changing a pinned version changes the oracle's subject and
is a deliberate re-measurement.

| package | version | why it is swept |
|---|---|---|
| `zod` | 4.6.7 | validates workflow input and output; row 2 was found through `z.url()` |
| `date-fns` | 4.4.0 | deadline arithmetic on top of row 1's setters |
| `lodash-es` | 4.18.1 | general glue (`cloneDeep`, `isEqual`, `sortBy`, `camelCase`) |
| `uuid` | 14.0.3 | idempotency keys (`v4`/`v7` with the SDK's replay-safe random) |

No core package is a load failure: `sweepNPMLoadFailures` is empty. A package the guest cannot load is pinned there with its
exact guest error and Node evidence, and gets a loud row; there is none today.

Not swept, with reasons: `nanoid` and `luxon` (named as out of scope by the plan), `dayjs` and `semver` (the first Stage 2
expansion, cut), and `decimal.js`, `yaml`, `ajv` (the stretch packages, cut). Each is a deliberate omission, not a claim that
it agrees.

### The prelude

`packages/cleat-ts/builtins.ts` is imported **first** into every guest build, before the SDK and any workflow code, and has no
imports and no exports. Five blocks, one per method family or binding; `CLEAT_TS_BUILTINS_OFF=<block>[,<block>]` (a
`build.sh` switch, empty in a shipped build) compiles a block out, which is the control build every red-before run uses.

| block | kind | what it does |
|---|---|---|
| `fix-date-suffix` | post | appends ` (Coordinated Universal Time)` to `Date#toString`/`toTimeString`, and so to `Date + 1`, template interpolation, `String(date)` and `Symbol.toPrimitive("default")`, which resolve through the patched property |
| `fix-number-locale` | post+throw | the en-US default shape for `Number#toLocaleString`, plus loud `RangeError`s for a non-`'en-US'` string locale, a `null` in either position, and a locale array or options object (a primitive locale Node ignores is not refused) |
| `fix-date-locale` | post+throw | the unpadded en-US default shape for `Date#toLocale{,Date,Time}String`, plus loud `RangeError`s for a non-`'en-US'` string locale and a locale array or options object, a non-default time zone, and a year of 0000 or below on the two methods that print a year (`toLocaleString`, `toLocaleDateString`); a `null` locale is not refused |
| `fix-compare` | post+throw | ASCII ICU-root ordering for `String#localeCompare`, plus loud `RangeError`s for every non-default locale/options shape on all three methods, and for any non-ASCII operand on `String#localeCompare` in either position (the case methods' non-ASCII operands are not guarded: their default shapes agree) |
| `loud-regex` | loud | refuses a `v`-flag pattern with an unescaped `&&`/`--` inside a character class through the global `RegExp` binding |

Each F-post block carries its predicate (P2), its equivalence argument (P3) and its seeded family (P4) as comments in
`builtins.ts`. A family is at least 2,000 generated inputs over the predicate's whole class and boundary, produced in both
engines from the same LCG and the same `DataView` bits, one line per member, and it must agree in full. The six families are
`date/suffix`, `intl/number/seeded`, `intl/date/locale`, `intl/date/locale-date`, `intl/date/locale-time` and
`intl/compare/ascii`. The controls (P5/G6) are agreeing inputs **inside** the method's broad class that the guard must not
match — every explicit-default spelling, the non-finite receivers, and the shapes the contract names — and they are listed in
each `sweepFixes`/`sweepWrappers` entry, where a missing or failing control is an error.

Every patched method is a `Proxy` of the original, not a wrapper function: `name`, `length`, the descriptive flags and
`[native code]` are what they were, and an error thrown through one carries one more stack frame (the `errors` area holds
that shape, which is why `TestTypeScriptBuiltinErrorStacksMatchTheUnpatchedQuickJS` compares against the **unpatched**
QuickJS). Nothing per-call reads an object argument (G4: `typeof`, `===`, `args.length`, and `args[i]` only below
`args.length`), and nothing is looked up after load (G8: the intrinsics a block calls are captured at load, and each block's
`tamper set:` comment lists them; the `prelude/tamper/<block>` case replaces every one of them and must still agree).
`loud-regex`'s guard is purely syntactic — a v-flag pattern with an unescaped `&&`/`--` at class depth 1 or more is refused,
whether or not a particular subject would have exposed the difference — and a call outside that guard runs the original
unchanged.

### Guest feature presence

`sweepGuestPresence` (`tests/typescript/typescript_sweep_test.go`) is keyed by **patched method**, never by block, and
`TestTypeScriptSweepGuestFeaturePresence` compares it with what `sweepPresence()` reports from the guest in both directions:
a key the guest does not report, a key it reports that has no pin, a `toString` without `[native code]`, and a changed trap
log are each a failure. A Proxy of the original keeps the target's own text, so presence proves the reported binding is a
`Proxy` of the original rather than a shadowing JavaScript wrapper — not that a block ran: with a block compiled out
(`CLEAT_TS_BUILTINS_OFF=<block>`) the untouched native methods report the same text and the same log, and this test stays
green. What proves installation is mutant M2, whose un-listed fixed/seeded rows appear when a block is compiled out. The
eleven keys:

| pinned key | `Native` (the patched binding's `toString`) | trap log |
|---|---|---|
| `Number.prototype.toLocaleString` | `function toLocaleString() { [native code] }` | none |
| `Date.prototype.toLocaleString` | `function toLocaleString() { [native code] }` | none |
| `Date.prototype.toLocaleDateString` | `function toLocaleDateString() { [native code] }` | none |
| `Date.prototype.toLocaleTimeString` | `function toLocaleTimeString() { [native code] }` | none |
| `String.prototype.localeCompare` | `function localeCompare() { [native code] }` | none |
| `String.prototype.toLocaleUpperCase` | `function toLocaleUpperCase() { [native code] }` | none |
| `String.prototype.toLocaleLowerCase` | `function toLocaleLowerCase() { [native code] }` | none |
| `Date.prototype.toString` | `function toString() { [native code] }` | none |
| `Date.prototype.toTimeString` | `function toTimeString() { [native code] }` | none |
| `Date.prototype[Symbol.toPrimitive]` | `function [Symbol.toPrimitive]() { [native code] }` | `get:toString` |
| `RegExp` | `function RegExp() { [native code] }` | `get:Symbol(Symbol.match)`, `get:Symbol(Symbol.toPrimitive)`, `get:toString`, `get:Symbol(Symbol.toStringTag)` |

The trap log is the **unpatched** method's log: it is produced with a logging Proxy in the position each reporter passes
it — the locale argument for `Number.prototype.toLocaleString`, the three `Date.prototype.toLocale*String` methods,
`String.prototype.toLocaleUpperCase`, `String.prototype.toLocaleLowerCase` and `String.prototype.localeCompare`; an argument
the method ignores for `Date.prototype.toString` and `Date.prototype.toTimeString`; the **receiver** for
`Date.prototype[Symbol.toPrimitive]`; and the pattern for `RegExp`.
It is what the same call logs with the block off — every block forwards a non-primitive it
does not own to the original untouched (G4). That is deliberate and measured: turning each of the five blocks off in turn
leaves this table unchanged, so presence catches a *rewritten* binding and the trap-log pin catches a block that starts
reading an argument it used to forward; a *removed* block is caught by M2, whose rows the sweep reports as unlisted.

### Node versions

Measured 2026-12-18 on **Node 26.4.0** and **Node 24.24.0** (`npx -y node@24`); the TypeScript jobs pin Node 24. The two agree
on every pin and every case, so there is no `NodeByMajor` entry and no version-split row. The `[needs ...]` cases are
compared locally on Node 26 and pinned guest-side in CI (`sweepNeedsGuestPins`), because Node 24 lacks some of the globals
they use.

### Reported (vendored QuickJS)

**None.** A V case is one whose difference is produced inside `crates/cleat-js-plugin/vendor/rquickjs-sys/quickjs/`, in an
operation the guest **cannot intercept from JavaScript**, with no compliant guard possible and no throw already. The `v`-flag
set operations look like the candidate, and the measurement rules it out: `build.sh` bundles every guest with
`--target=es2020`, and esbuild lowers a `v`-flag literal (`/[\w&&\d]/v`) to `new RegExp("[\\w&&\\d]", "v")`, so there is a
JavaScript-level call site — the global `RegExp` binding — and `loud-regex` already makes it loud. No case qualifies.

### What the sweep does not cover

- error messages and stack text (the `errors` area compares the *shape*, not the text);
- async ordering, generators, and Proxy/Reflect edge cases beyond the shapes listed;
- syntax that `--target=es2020` lowers, which runs as the lowered form;
- `[needs ...]` behaviour against Node in CI (the guest pins are compared; the Node side only locally);
- buffer state outside the projections a case prints;
- performance and recursion depth;
- Unicode beyond the listed inputs;
- **the side effects of option reads**: Node reads its options and calls getters and Proxy traps; the guest's locale methods
  read none. Only result values are compared;
- members of a patched method's class outside its seeded family's distribution;
- the packages not swept above, Node-only APIs, and modules not built by `build.sh`;
- the Stage 2 coverage that was cut.

The surface is **not** closed.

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

The prelude (cleat#4184), measured on macOS arm64 on 2026-12-18 with
`OUT_DIR=<dir> packages/cleat-ts/build.sh tests/typescript/testdata/workflows/hello.ts hello` and `ls -l`, once with an empty
`builtins.ts` and once with the shipped one: a deployed `hello.ts` module goes **2,071,836 to 2,103,137 bytes (+31,301, about
1.5%)** with all five blocks compiled in. The plugin is **unchanged** at 1,817,350 bytes, because the prelude is guest-side
code and not plugin code. `CLEAT_TS_BUILTINS_OFF` compiles a block out for a control build; it is not a size switch.

## How a row is held

A conformance test runs one source, plain JavaScript in a `.ts` file under `tests/typescript/testdata/conformance/`, in both
places and compares what each prints: the guest through the module `build.sh` builds, Node through the same source bundled by
esbuild. The oracle is Node itself, not a belief about Node. Every fix is also run **with its shim left out of the build**
(`CLEAT_SHIMS_OFF=<name> REBUILD_PLUGIN=1`), and the test must fail: row 1 does (235 of 631 cases differ without it), and row 2 does (re-measured 2026-12-09 with `CLEAT_SHIMS_OFF=url REBUILD_PLUGIN=1`: `TestTypeScriptURLAgreesWithNode`, `TestTypeScriptURLSettersAgreeWithNode`, `TestTypeScriptURLOpaquePathSpaceAgreesWithNode` and `TestTypeScriptURLContextualRules` all fail with `URL is not defined`).

The oracle is **Node 24 or newer** for the URL rows, and the tests fail, not skip, on an older one. Node 20 (which the TypeScript job used until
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

A control build used to leave the shim-less plugin in `packages/cleat-ts/.work/`, where the next ordinary build reused it (cleat#3897). It now compiles its own plugin into `.work/cleat-plugin.control-<k>.wasm` and never writes the shipped plugin (cleat-plugin.wasm in the same directory); a plugin file is rebuilt when the `.variant` file beside it does not name the variant asked for.

## Where the guest differs from the other cleat SDKs

The rows above are guest-versus-Node. These are guest-versus-Go-and-Rust, and they matter for a different reason: a cleat
workflow's behaviour should not depend on which language it was written in. A guest is allowed to differ where the
difference is **recorded here**; what it may not do is differ silently.

| # | Difference | What it means for you | Held by |
|---|---|---|---|
| D1 | **A killed workflow's defers run, except when ONE native operation is longer than the reserve by itself.** The host stops a runaway guest through two soft arms, both read from `cleat_interrupt_requested`: within a reserve of the remaining fuel (when `--wasm-instruction-limit` is set) or of the remaining instance timeout (always). The plugin polls that from a QuickJS interrupt handler, QuickJS raises an exception user code cannot catch, and the Rust frames return rather than being abandoned, so nothing is left borrowed and the drain runs. **Until cleat#4182 the poll came only once per ~10,000 bytecode operations**, so a guest whose work stayed inside native built-ins reached no poll at all (a loop of `"x".repeat(1_000_000)`: none in 400M fuel or 2s; the 26.2M fuel / 8.2ms figure the reserve was sized from was labelled `JSON.parse` of 200k elements but was measured from before the shape's setup, so it is a setup interval, not a parse gap) and ended on the hard trap with its defers lost. **Now QuickJS counts native work** (every C loop iteration, and one tick per 64 bytes moved by `memcpy`/`memcmp`/`memchr`/`memset`/`memmove`) and polls on that count at the next bytecode tick, and four long operations poll from inside (`JSON.parse`, `JSON.stringify`, `String.prototype.repeat`, the default `sort` comparison). Nothing JavaScript can see changes. The patch is `crates/cleat-js-plugin/vendor/rquickjs-sys/CLEAT-PATCH.md`. **The residue is one native operation, with no poll inside it, whose cost exceeds the reserve (32M fuel at most, 120ms at least).** Four instances, each with its scale: (1) `Array.prototype.indexOf` over a holey receiver of 40M elements (pinned by a row); a string search costs about 110 fuel per character, so the same limit is a single `indexOf`/`===` over roughly 300 KB of string (one `===` on two equal 1 MB strings cost about 189M fuel before the fix); (2) **releasing a large object graph**: freeing 200k live objects costs about 860 fuel per object, 172M (measured 2026-12-14 on plain QuickJS too: 162M), with no poll between the frees. **Since the review of cleat#4182 the plugin's QuickJS polls inside that release** (`free_zero_refcount`): once the host has asked the guest to stop, the rest of the release is left undone, because the instance is discarded after the drain, so a kill landing inside it, or inside the unwind of a half-parsed result, no longer spends the reserve on frees. The row `spin_json` (a loop that parses a 200k-object payload and drops it) now runs its defers on both arms; before the poll it lost them on the fuel arm (control build: no poll at all in 12G fuel; shipped build before the release poll: largest completed gap 195M, defers lost). A release that COMPLETES between two polls still costs its 172M, which is why that row is exempt from the half-reserve gap bound (`gapExempt`) while its defers are asserted; a loop of such releases is stopped at the next poll, not inside one release that began before the stop; (3) the preamble of `TypedArray.prototype.sort` with a comparator, an index array filled one element at a time (20 fuel per element, 60M at 3M elements, measured 2026-12-14), which the reserve covers up to about 1.6M elements; (4) QuickJS's cycle collector (`JS_RunGC`) walks every live object, which is the same kind of single pass and has no poll; no row kills a workflow inside one, so whether it loses defers is UNMEASURED. Instance (2)'s 860 fuel/object was measured for the release, not for the collector. | A workflow whose cleanup matters must not hand one giant input to one native call without ever yielding, and must not build and drop tens of thousands of objects in one statement on a metered budget. That is true on every SDK: a native call that never returns starves every cooperative stop, and no SDK can interrupt one. The limit is now a single operation, not a loop of operations. | `TestTypeScriptAKilledWorkflowRunsItsDefersInEveryEndlessShape` (every endless shape in `interruptShapes`, both arms, also asserting the largest fuel gap after the loop is reached is under half the reserve; `fuelResidue` is empty: no row is asserted to lose its defers), `TestTypeScriptASingleNativeOperationLongerThanTheReserve` (the positive rows and the pinned residue, which fails saying so if it moves), and `TestTypeScriptKilledWorkflowRunsItsDefers` / `TestTypeScriptSoftKillsWithASubSecondBudget` for the two arms. The reserve numbers and how to re-derive them are in `engine/wasmtime_options.go`. |
| D2 | **Narrowed (cleat#4183): in a host-run drain, a defer body whose suspension reaches the ordinary call path (`settle()`, which a sleep, a call or a promise wait takes) no longer stops the older bodies. A body that suspends through an update dispatch still stalls the drain; `continueAsNew` no longer suspends (cleat#5212), and a `continueAsNew` or a `defer` in a defer body is refused before any host call.** For the first kind, this guest now follows [ABI.md §2.10c](../../ABI.md#210c-a-defer-body-that-suspends) R2, as Rust's host export `__cleat_run_deferred` does. **Before the change** (MEASURED 2026-12-14 by `TestTypeScriptDeferSuspensionRule` arm H): ops `[newer_before]`, with no completed body count reported (`defers_run=0`), so the older bodies' calls never reached the host. A scratch probe (MEASURED 2026-12-14, uncommitted; its throw-mode control, where the older body is entered by construction, passed, and its invoke-error control was not run) showed the drain stalled at the suspending body and the older body was never entered; the probe's raw readings and encoding are in the PR evidence. The row's earlier wording, "the later bodies run but record nothing", was wrong for the shipped build: it described the non-shipped `SUSPEND_MODE=throw`. **Now:** each body of a host drain starts with the suspended flag cleared (`__cleat_defer_body_begin`, per body and never per call), and a suspending body ends with a `SuspendSignal` rejection that `drainDefers` isolates. | **R2 holds only for suspensions routed through `settle()`.** `groups/updates.ts`' dispatch still hands out its own never-settling promise, so a body suspending through it still stalls a host drain. (`groups/continuation.ts` did too, until cleat#5212: `continueAsNew` now resolves, and in a defer body it rejects before any host call, so it no longer stalls one.) **A `finally` or `catch` around a suspending `await` in a defer body now runs in a host drain, where before it never did.** For the rest of that body the suspension stays recorded (O2, not defined or changed here), and what a call does then depends on its kind (READ from the code): a direct call (`ctx.call`, `callRaw`, and the other calls that do not wait) is refused and rejects again; `log` and `setQueryState` do nothing; the read-only methods (`now`, `uuid`, `workflowId`, `runId`, `version`, the scope and JSON helpers) still answer; **a wait** (`sleep`, `waitForSignal`, a child's or a promise's await, `awaitAll`/`awaitAny`, `waitForEvent`, `dispatchUpdates`) first polls for updates, the poll is refused, and the SDK answers with a promise that never settles (`groups/updates.ts`), so the body parks, the host drain stalls, and the older bodies do not run. **Do not wait in a `finally` or `catch` of a defer body.** The suspending body's own work after its wait is not done (the R2 residue, in every SDK). The guest's own drain still stops at the suspending body and finishes on the wake (R1). | `TestTypeScriptDeferSuspensionRule` (arms H, G1, G2) and, for the throw-mode control, `TestTypeScriptThrowModeDeferBodySuspensionIsRefusedAfterIt`. Not held: O2 (a body that handles its own suspension), and the update-dispatch suspension. `continueAsNew` returns control and the refusal in a defer body: `TestTypeScriptADeferRunsWhenTheBodyReturnsAfterContinueAsNew`, `TestTypeScriptADeferBodyCannotContinueAsNewOrDeferAgain`. |
| D3 | **Signal and update payloads arrive parsed, and so do call, child, side-effect and promise results; the host's own text is beside the decoded value where Go and Python return it (cleat#5211).** `waitForSignal`, `pollSignal` and an update handler get `JSON.parse` of the delivered text, or the text when it does not parse (`index.ts` `parseJSON`; `groups/updates.ts` `runOne`). The Go and Rust SDKs get the text itself (`SignalResult.Payload`, `AwaitedSignal.payload`). **The text is kept as a named field on the members where Go and Python return it:** `waitForSignal` `payloadText`, `awaitPromise` `valueText`, `awaitAll`, `awaitAny` and `pollChild` `valueText`, `listCrons` `inputText`, and `setScope`'s `text` (the host's previous-scope string, `""` or `vo:<type>:<key>:`). Each is the host's bytes as they came; the decoded field beside it is unchanged. `pollSignal`, an update handler's payload, `call`, `child` and `sideEffect` still have no text field (cleat#4530). | The delivered text is already the store's form, not the sender's bytes, on every SDK ([what text a payload arrives as](../../docs/how-to/common-patterns.md#what-text-a-payload-arrives-as)). Here it is also parsed, so the text is lost and a JSON string whose content is JSON arrives as the parsed value (`"123"` becomes `123`). A timeout, a delivered `null` and a signal sent with no payload all give `payload: ""`; use `timedOut`. A raw-text field on the remaining members is a follow-up (cleat#4530). | `packages/cleat-ts/testing.test.ts` "a signal the test queues before the run is seen by waitForSignal" (harness, which skips the store's decode); `tests/typescript/typescript_worker_test.go` `TestTypeScriptRunsAllThreeSuspensionsOnARealWorker` (real worker: the JSON string `"hello"` arrives as `hello`); the text fields: `tests/typescript/typescript_host_text_test.go` and the hostcalls leg's `await-signals`, `await-promise`, `await-all-children`, `await-any-child`, `poll-child`, `list-crons` and `set-scope` cases. No test pins the JSON-string-of-JSON case. |
| D4 | **A payload argument is a VALUE and is JSON-encoded, where Go, Rust and Python take TEXT** (cleat#5241, cleat#5218). `send`, `scheduleInvoke`, `callRetry`, `callHeartbeat`, `signalWorkflow`, `startChildWithOptions`, `runDetached`, `startDetached`, `pluginCall`, `pluginCallStreaming`, `resolvePromise` and `scheduleCron`'s `options.input` run their argument through `JSON.stringify`, so the text `ok` crosses as `"ok"` (two bytes more), and a text of exactly the host's payload limit crosses as limit + 2 bytes and is refused. **`rawText(text)` is the way out**: given as the WHOLE argument of one of those twelve members it sends `text` byte for byte, so the host sees what Go and Python send, including text that is not valid JSON (`scheduleCron` is then refused with `input is not valid JSON`, the refusal a value can never reach). `callRaw` does the same for `call`, and `rejectPromise` takes text. A `rawText` anywhere else (`call`, `child`, `continueAsNew`, `sideEffect`, nested inside a value) throws a `TypeError` naming `rawText`, as `JSON.stringify` of one does in your own code. `rawText("")` given to `scheduleCron` means no input, as an omitted one does (the host maps empty text to `{}`). `callRetry`'s plugin binding re-serialises a VALUE's request (object keys come out sorted) and refuses text that is not JSON; it does neither to a `rawText`. | A plain string still crosses as a JSON string: `resolvePromise(id, "ok")` stores `"ok"` with its quotes, where Go and Python store `ok`. Use `rawText("ok")` for the text. A value is never silently treated as text, because a string that happens to be valid JSON (`"123"`) would otherwise change meaning with its content. | `TestTypeScript.*RawText` (`tests/typescript/typescript_raw_text_test.go`: the limit, the bytes recorded, the stored promise text, the empty cron input, the refusals), the `testing.test.ts` schedules test (malformed input is the host's refusal), and the 24 hostcalls tuples that were known failures for cleat#5241 and cleat#5218 (the leg's guest sends `rawText`). |

Defers otherwise behave as in the other SDKs: they run after the workflow returns **or throws**, in reverse registration
order, each body awaited, and one failing body does not stop the rest. They do **not** run when the workflow suspends — a
suspended run has not finished, and running cleanup at the first sleep would release work the resumed run still needs. The exception is a defer *segment* — the host replaying a workflow whose outcome is already decided purely to run its cleanup — where the host drains the table itself through `__cleat_run_deferred` (`TestTypeScriptDeferSegmentRunsOnlyTheDefers`).

In a host-run drain (a defer segment, or after a kill), a body whose suspension reaches `settle()` is abandoned at its wait, and the drain continues (R2; `TestTypeScriptDeferSuspensionRule`). A body suspending through an update dispatch still stalls it (D2); `continueAsNew` and `defer` in a defer body reject before any host call (cleat#5212). In the workflow's own drain, a suspending body suspends the segment, and the wake finishes it and then the rest (R1).

## The test harness (cleat#3828)

`packages/cleat-ts/testing.ts` runs the module that gets deployed, so the guest cannot drift from what a worker runs. What
CAN drift is the host around it: the runner supplies stubbed answers and in-memory stores, and a stub that stopped
matching the shipped store would turn the harness from a detector into a green light. So the stubs are stated here
rather than assumed.

| # | Difference | What it means for you | Held by |
|---|---|---|---|
| H1 | **The harness scripts durable CALLS, PROMISES and CHILDREN, and queues SIGNALS.** A test may pass `answers` (`{"<service>/<operation>": <JSON text>}`); a durable call the script does not name is **refused** with the missing key, not answered with `{}`. It may pass `promises` (`{"<name>": <value>}`), `promiseRejects` (`{"<name>": "<message>"}`), `signals` (`{"<name>": [<payload>, …]}`) and `children` (`{"<name>": {"result": …}}` or `{"<name>": {"error": "…"}}`). A name a script does not cover is **not** invented: an unscripted promise stays pending, an unqueued signal is not found and an unscripted child stays **running**, so a workflow waiting on any of them **SUSPENDS** rather than failing or being handed an empty answer. | A scripted answer exercises **the workflow's handling of the value**, nothing else. **A promise is settled ON CREATE and a child is reported as finished BEFORE the run began** — stand-ins for the other run and for the child's own execution — so the harness tests "the workflow creates, awaits and uses the value", not the park-then-resume path either really takes. A signal is already queued when the run starts, which is the "delivered before the first poll" case and not the "delivered while parked" one. The child store answers `GetChildCompletedAtMs` with a near-zero instant for the same reason: a real child's completion is compared against the parent's durable clock (#847), and this process has one segment and no clock to compare. | **`cmd/cleat-ts-run`'s `scriptedCaller`/`loadAnswers`, `memoryPromises`, `memorySignals` and `memoryChildren`**, unit-tested in `main_test.go` and `stores_test.go` (all of which run without a toolchain). The end-to-end half is `packages/cleat-ts/testing.test.ts`, which pairs every store test with its control — scripted completes, unscripted parks — and includes a child that FAILS, so the parent's error path is exercised too. It runs in the tier-2 CI job. |
| H2 | **Updates are scripted through the `updates` store** (cleat#3827 group A). A test passes `scripts: { updates: [{ name, payload? }, …] }`; each is pending from the start and delivered oldest first, and `extras.updates` reports `{ completed, pending, settled }`. | **Every update is pending BEFORE the run starts**: this tests "the handler answers an update", not "an update arrives while the workflow is parked". A workflow that polls for none gets none, and a name that is not registered fails the run rather than configuring nothing. | `cmd/cleat-ts-run`'s update store and `TestTypeScriptUpdatesAreAnsweredByTheGuestsHandlers`; the worker half is the per-dialect job's test. |
| H3 | **The replay recorder (`ReplayRecorder`, cleat#5322) records two seams, and Go's harness records twenty-one families.** `enableReplay()` → `run()` → `startReplay()` → `run()` → `assertReplayDivergence(n)` is Go's `EnableReplay` / `StartReplay` / `AssertReplayDivergence`. Recorded: every durable call under Go's key `DurableCall\|<service>\|<operation>\|<request>`, and the scripted fetch under `Fetch\|<method>\|<url>\|<headersJSON>\|<body>` (Go has no fetch family). The key is the RAW request text the guest serialised: insertion order, `1.0` written `1`, `undefined` dropped. Fields are joined with an unescaped `\|`, as in Go. **Not recorded:** sleep, now, random, version, uuid, defer, continue-as-new and side effects (the engine answers them itself); signals, children, promises and locks (engine store methods, not one call each); scripted plugin calls (out of scope). | A change in a call that is not recorded is NOT a divergence here, where Go counts it. `send` and `scheduleInvoke` reach the recorded seam from goroutines the engine does not join: a recording keeps one only if its goroutine got there before the run returned, and keeps it as `DurableCall\|…`, where Go has `DurableSend\|` and `ScheduleInvoke\|`, so a recorded send can answer a durable call with the same service, operation and request. The history crosses a process boundary as JSON, so a recorded ERROR replays as a plain error with the same text, not the same type. `assertReplayDivergence` refuses before `startReplay()` (Go's passes a 0 there); the count accumulates over the `run()`s since `startReplay()`. **A fetch needs a `scripts.fetch`:** without one the engine refuses `cleat_fetch` before any Fetcher, so nothing could be recorded or checked, and a run that fetched, in a recording or a replay, is `Unmeasured` rather than a false 0 (Python needs no stub for a hit). | **`cmd/cleat-ts-run/replay_test.go`** (the tape, the key, `loadReplay`, the freeze, both fetch refusals) and the `replay:` tests in `packages/cleat-ts/testing.test.ts`, which run the deployed module through the recorder and include the changed-argument case Go's harness pins. |
