# What a bundle scan of a TypeScript workflow would refuse, measured (cleat#5323)

Refs #5323. Measured 2026-12-27 on `develop` at `e942d4883`, darwin/arm64. **No refusal changed.** `cmd/cleat-ts-check`
and `packages/cleat-ts/build.sh` are untouched, and this document does not propose scanning bundles. It measures what
such a scan would have done, so that a decision can be taken on numbers.

Labels: **READ** is from the source at the head above; **MEASURED** was run, with the instrument in the appendix;
**DERIVED** is computed from MEASURED cells; **UNMEASURED** was not run, with what would measure it (section 7).

## 1. Question and short answer

`cleat-ts-check` scans the workflow's own `.ts` before esbuild runs (READ, `packages/cleat-ts/build.sh:44-45`), and
its header says a dependency's bundled code "is not seen" (READ, `cmd/cleat-ts-check/main.go:10`). If it scanned
esbuild's **output** instead, how many occurrences of the 17 refused names (`cmd/cleat-ts-check/scan.go:26`) would sit
outside the workflow's own source, and would a correct workflow be refused?

- **Yes, a bundle scan with today's rules would refuse correct workflows, three ways (MEASURED).**
  1. **It cannot finish on 3 of the 4 real dependencies.** The tokenizer exits 2 (UNMEASURED, which stops the build,
     READ `packages/cleat-ts/build.sh:45`) on the bundles of sweep `zod`, `lodash_es` and `date_fns`, each at a regex literal that holds a
     quote (the limit `cmd/cleat-ts-check/scan.go:57` documents). An independent parse of the same bundles finds **0** refused-name
     references in all three.
  2. **A dependency method named like a refused name is flagged.** With the regex literals blanked so the tokenizer can
     finish (section 3.5), `zod` draws one TS005 `process`: the method definition `process(schema, ...)` at
     `zod/v4/core/json-schema-generator.js:73`, which is not a reference to the global.
  3. **`uuid` draws 3 TS003 `crypto` findings** in `dist/rng.js:3` and `dist/v4.js:4,5`, and the 3 are the same for a
     workflow that imports `v4` and passes `{ random }`, the documented way to use it
     (READ, `packages/cleat-ts/DIVERGENCES.md:21`). A `v5`-only workflow has 0.
- **The allow marker does not carry into a bundle the way it does into a file (MEASURED, section 4).** esbuild dropped
  a plain `// cleat-ts: allow ...` comment, so a workflow that documents its one `typeof setTimeout` is clean on its
  source and draws a TS001 in its bundle. A `//! cleat-ts: allow ...` comment survived, moved to the last line, and then
  suppressed that code for the whole file, bundled dependency included.
- **Only 4 of the 17 names had a reference outside the workflow's own source in any real cell:** `setTimeout` and
  `clearTimeout` (lodash-es `debounce`, true positives, READ `packages/cleat-ts/DIVERGENCES.md:20`), `crypto` (uuid, false positive) and
  `Intl` (date-fns's `intlFormat`, only through a barrel import). The other 13 had **0** references in the 59
  non-control bundles (the four controls of section 2.4 plant references on purpose); one of them, `process`, still drew
  the `zod` finding above because arm A reads a method definition as a reference.
- **The esbuild preamble and the SDK held no refused reference at all in a real bundle.** 0 of 374 hits (controls
  included) were in the preamble. The SDK region held one object key, `fetch` at `packages/cleat-ts/groups/utilities.ts:69`,
  which no rule counts; the only SDK reference is the `clearInterval(0)` planted in the `kp` control's scratch copy.
- **No narrower rule fixes everything.** A "direct call sites only" rule removes the `uuid` findings, and it removes the
  `zod` method only if something decides what is a call beyond the text `name(`: a parser, or a rule on the token after
  the closing `)` (`{` means a definition; DERIVED, UNMEASURED), where a text rule on `name(` keeps it (section 5.3). It does so by no longer seeing `performance.now()`, `crypto.randomUUID()`, `Atomics.load()` or `Intl.X()`: it
  kept 4 of 10 planted known positives (section 5.3). "Outside the preamble" and "outside the SDK" change no number.

## 2. Method

### 2.1 What was built

- **Toolchain.** node v26.4.0; esbuild **0.28.2** (`packages/cleat-ts/package.json:7`, installed by `npm ci
  --ignore-scripts` from `packages/cleat-ts/package-lock.json`); `go1.27.4` for the scanner; analysis packages acorn
  8.19.2, acorn-walk 8.3.5, eslint-scope 9.1.3, `@jridgewell/trace-mapping` 0.3.31 (`npm install --no-save`).
  Dependencies of the sweep workflows from `tests/typescript/testdata/sweep_npm/package-lock.json` by `npm ci
  --ignore-scripts`: zod 4.6.7, lodash-es 4.18.1, date-fns 4.4.0, uuid 14.0.3 (pinned in `package.json` there).
- **Where.** A scratch copy of `packages/cleat-ts`, `tests/typescript/testdata`, `examples/ts-workflow` and
  `cmd/cleat-ts-check`, taken with `git archive HEAD`. Nothing in the repository was written but this file.
- **Bundles.** `build.sh`'s own esbuild step, reproduced without javy, link or pin, which do not change the JS
  (READ, `packages/cleat-ts/build.sh:158-` onward): the entry file from the heredoc at `packages/cleat-ts/build.sh:80-90`, then
  `esbuild <entry> --bundle --format=esm --target=es2020 --sourcemap=external --sources-content=false
  --alias:@cleat/ts=<index.ts> --outfile=<out>.js` (`packages/cleat-ts/build.sh:94-97`), no `--define`, no minification. Each bundle was
  kept in two **forms**: **(i)** esbuild's bare output with its external `.map`; **(ii)** the file after the relabel
  heredoc at `packages/cleat-ts/build.sh:112-155`, which rewrites each `// <path>` header, then **appends `globalThis.__cleat_sm = "..."`**
  (`packages/cleat-ts/build.sh:150-152`). Both heredocs were extracted from `build.sh` by `awk` and run verbatim (appendix B). `SRC_ROOT`
  was the workflow's directory, except for the sweep workflows, where it was `tests/typescript/testdata` so that `lib.ts`
  keeps the label `conformance/sweep/lib.ts`.
- **63 bundles, each in both forms.** (60 distinct workflow sources: `hello`, `journey` and `plugins` are built once in
  the core set and again among O1's 45.) The four workflows with no third-party import (`examples/ts-workflow/workflow.ts`,
  `hello`, `journey`, `plugins` under `tests/typescript/testdata/workflows/`); the four sweep workflows
  (`tests/typescript/testdata/sweep_npm/{zod,lodash_es,date_fns,uuid}.ts`, each `sweepNpm`, entry `m.sweepNpm()`);
  three constructed workflows: `deb` (lodash-es `debounce` and `throttle`, both called), `uuid_v5` (`v5` only),
  `uuid_v4r` (`v4({ random })` only); four controls (section 2.4); O1, every `tests/typescript/testdata/workflows/*.ts`
  (45); O2, three barrel imports (`import * as _ from "lodash-es"`, and the same for `date-fns` and `zod`).
- **Cost.** Rebuilding all 63 bundles and running both arms on both forms took 52 s in one MEASURED run on a machine
  shared with other work.

### 2.2 Two arms, neither of them ground truth

- **Arm A, strict.** The repository's `checkFile` (`cmd/cleat-ts-check/scan.go:60`), `scan.go` copied unmodified
  (`cmp` against the tree: identical) into a scratch module with a 65-line driver (appendix A) that prints exit status,
  findings with line and column, the `ALLOWED` list, and **suppressed sites**: a second run on a copy in which every
  `cleat-ts:` is overwritten by a string of the same length, minus the first run's findings.
- **Arm B, parsed.** acorn parses the bundle, eslint-scope resolves every reference, and a refused name is a **global**
  only if it is unresolved (it is in `globalScope.through`). It is classified as `call` (callee of a call or `new`),
  `typeof`, `globalThis.x` (qualified by `globalThis`, `self`, `window` or `global`, the same list as
  `cmd/cleat-ts-check/scan.go:47`) or `ref`. A reference that resolves to a binding is `shadowed-local`. Object keys and non-computed
  member properties are collected by a second pass, because acorn-walk never visits them as identifiers. Computed
  accesses such as `o["setTimeout"]` are in neither arm.
- **Arm A can finish only where it does not meet a regex literal that holds a quote.** Where it exits 2 the table says
  so and gives no arm A number. Section 3.5 reads the same bundles with the regex literals blanked.

### 2.3 Regions: one rule, derived twice

Every hit is given a region by the **`// <path>` header** nearest above it (found by matching a line against the
set of sources the map lists), and, independently, by **tracing its line and column through the source map**.
Both go through one rule, applied to paths normalised with `build.sh`'s own `label()` (READ, `packages/cleat-ts/build.sh:120-131`), so a
form (i) path and a form (ii) path give the same region:

| region | the source is |
|---|---|
| `preamble` | bundle text before the first header (esbuild's own helpers) |
| `sdk` | `*.entry.ts`, `builtins.ts`, `index.ts`, `waits.ts`, `groups/*` |
| `sweep-lib` | `conformance/sweep/lib.ts` |
| `dep:<pkg>` | a path with a `node_modules/` segment |
| `workflow-own` | everything else |

**The deliverable number is everything outside `workflow-own`**, preamble included. `unmapped` is a region only a trace
can return, and it pairs with `preamble` by construction. MEASURED: of **374 hits** (both arms, both forms, all 63
bundles), **0 disagreed** between the header region and the traced region. "Hit" is any arm A finding or suppressed site and any arm B global, shadowed-local, key, member-property or binding.
Region counts of those 374: `dep` 246, `sdk`
106, `workflow-own` 22, `preamble` 0, `sweep-lib` 0, `unmapped` 0. One bundle (sweep `zod`) has 99 headers for 98 sources,
because esbuild wrote the header of `zod/v4/classic/schemas.js` twice; both are the same region.

### 2.4 Controls, pre-registered

A count of a planted construct is worthless if esbuild dropped it, so each planted construct sits in a function the
entry reaches and feeds its value onward. Arm B had to find each before any arm A count of the control was read, and no
row below counts unless `kp` and `neg` matched in the same run.

| control | construction (sources in appendix C) | pre-registered |
|---|---|---|
| `kp` | dep `kp`: `setTimeout(...)`, `typeof process` and `process.env`, `globalThis.performance`, `typeof WeakRef` and `new WeakRef`, a called `function f(crypto){return crypto.x}`, `{fetch:1,crypto:2}`, `o.setInterval=`; dep `kp2`: `setImmediate(...)`, `Atomics.load(...)`; one `Intl.NumberFormat` in the workflow; one `clearInterval(0)` in a scratch copy of `index.ts` | arm A: `workflow-own` 1, `dep:kp` 8, `dep:kp2` 2, `sdk` 1. Arm B globals 1 / 6 / 2 / 1, `shadowed-local` `crypto` 1, keys 2 in `dep:kp` and 1 in `sdk`, member-property 1 |
| `neg` | a dep that uses all 17 names only as comments, strings, object keys and member properties, plus a called `function g(process){return process}` | arm A 2 (the parameter and its use); arm B globals 0, `shadowed-local` 1, keys 17 and member-properties 17 in the dep, keys 1 in `sdk` |
| `mk` | `examples/ts-workflow/workflow.ts` with `cmd/cleat-ts-check/testdata/allowed_with_reason.ts:1-2` prepended (a `//` marker and `typeof setTimeout`), entries `greet,f` | precondition: arm B `typeof setTimeout` 1 in `workflow-own`; then record survival of the marker |
| `mk!` | the same with `//!`, and `f` also calling `kp`'s `run()` | precondition as `mk` plus arm B `setTimeout` 1 in `dep:kp`; then survival, placement, and which suppressed sites are in `dep:kp` |

**One repair, recorded.** `neg` was first pre-registered with `sdk` keys 1 and measured 0: its workflow did not import
`@cleat/ts`, so `index.ts` was not in the bundle and the `fetch` key was not there to find. That is a fault in the
construction, and it was fixed there (`neg.ts` now imports and uses `workflow`), never in the expected count. Every bundle
was then rebuilt and re-analysed. No other control needed a repair.

## 3. Results (MEASURED)

### 3.1 Per bundle

"Region disagreements" counts both forms. An arm A cell for a bundle that exited 2 is not a zero; it is not a number.

| Bundle | Bytes (i / ii) | Arm A exit | Arm A findings outside `workflow-own` | Arm B globals outside `workflow-own` (call / ref / typeof / `globalThis.x`) | `shadowed-local` | Region disagreements |
|---|---|---|---|---|---|---|
| `ts-workflow` | 41,695 / 71,300 | 0 | 0 | 0 (0 / 0 / 0 / 0) | 0 | 0 |
| `hello` | 17,429 / 29,825 | 0 | 0 | 0 (0 / 0 / 0 / 0) | 0 | 0 |
| `journey` | 41,842 / 71,552 | 0 | 0 | 0 (0 / 0 / 0 / 0) | 0 | 0 |
| `plugins` | 43,451 / 74,319 | 0 | 0 | 0 (0 / 0 / 0 / 0) | 0 | 0 |
| sweep `zod` | 784,175 / 1,242,099 | 2 (`unterminated string at 2575:36`) | n/a (UNMEASURED) | 0 (0 / 0 / 0 / 0) | 0 | 0 |
| sweep `lodash_es` | 138,832 / 224,195 | 2 (`unterminated string at 1335:39`) | n/a (UNMEASURED) | 0 (0 / 0 / 0 / 0) | 0 | 0 |
| sweep `date_fns` | 137,481 / 229,272 | 2 (`unterminated string at 2179:77`) | n/a (UNMEASURED) | 0 (0 / 0 / 0 / 0) | 0 | 0 |
| sweep `uuid` | 38,435 / 69,985 | 1 | 3 | 3 (0 / 3 / 0 / 0) | 0 | 0 |
| `deb` (constructed) | 25,997 / 43,148 | 1 | 6 | 6 (6 / 0 / 0 / 0) | 0 | 0 |
| `uuid_v5` (constructed) | 22,999 / 40,378 | 0 | 0 | 0 (0 / 0 / 0 / 0) | 0 | 0 |
| `uuid_v4r` (constructed) | 19,262 / 33,226 | 1 | 3 | 3 (0 / 3 / 0 / 0) | 0 | 0 |
| `kp` (control) | 38,855 / 66,278 | 1 | 11 | 9 (4 / 2 / 2 / 1) | 1 | 0 |
| `neg` (control) | 42,548 / 72,808 | 1 | 2 | 0 (0 / 0 / 0 / 0) | 1 | 0 |
| `mk` (control) | 41,758 / 71,449 | 1 | 0 | 0 (0 / 0 / 0 / 0) | 0 | 0 |
| `mk!` (control) | 42,328 / 72,501 | 1 | 7 | 6 (2 / 1 / 2 / 1) | 1 | 0 |

Reading it: form (ii) gave the same findings, hits and exits as form (i) for **all 63 bundles**, so the appended
`__cleat_sm` string changed nothing (it is a string literal to both arms). The workflow's own source: for
**every** bundle, arm A's findings plus suppressed sites in `workflow-own` equal `checkFile` run directly on the
workflow's `.ts`. Every real workflow reads 0 = 0, which `packages/cleat-ts/build.sh:45` guarantees (it refuses otherwise), so the check
has content only on `kp` (1 = 1), `mk` and `mk!` (1 = 1 each, the one site being a finding in the bundle and an allowed
site in the file for `mk`, section 4).

### 3.2 Per name, outside `workflow-own`

Counts are **bundle-sites over the nine core non-control bundles of 3.1**: the four with no third-party import
(`ts-workflow`, `hello`, `journey`, `plugins`), the four sweep bundles and `deb`. A site that lands in three bundles counts three
times. **Not in this table**: `uuid_v5` (0), `uuid_v4r` (the same 3 `crypto` sites as sweep `uuid`, so `crypto` is 3 bundle-sites
here and 6 across 3.1), O1 (44 `fetch` keys in `sdk`, section 3.3) and the three O2 barrels, which add `setTimeout` +1
(`lodash-es/_baseDelay.js:18`) and `Intl` 2 (`date-fns`); the `Where` column says where. `key` is `{ name: v }` or a class or object key; `member-property` is `x.name`. Neither is a reference, and
neither arm of today's rule counts them.

| Name | Rule | call | ref | typeof | `globalThis.x` | `shadowed-local` | key | member-property | Where (region) |
|---|---|---|---|---|---|---|---|---|---|
| `setTimeout` | TS001 | 4 | 0 | 0 | 0 | 0 | 0 | 0 | dep:lodash-es 4 (O2 barrel: +1) |
| `setInterval` | TS001 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | - |
| `setImmediate` | TS001 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | - |
| `clearTimeout` | TS001 | 2 | 0 | 0 | 0 | 0 | 0 | 0 | dep:lodash-es 2 |
| `clearInterval` | TS001 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | - |
| `WeakRef` | TS002 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | - |
| `FinalizationRegistry` | TS002 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | - |
| `performance` | TS003 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | - |
| `crypto` | TS003 | 0 | 3 | 0 | 0 | 0 | 0 | 0 | dep:uuid 3 (`uuid_v4r`: the same 3) |
| `SharedArrayBuffer` | TS004 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | - |
| `Atomics` | TS004 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | - |
| `fetch` | TS005 | 0 | 0 | 0 | 0 | 0 | 3 | 0 | sdk (key) 3 |
| `XMLHttpRequest` | TS005 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | - |
| `WebSocket` | TS005 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | - |
| `process` | TS005 | 0 | 0 | 0 | 0 | 0 | 2 | 1 | dep:zod (key) 2; dep:lodash-es (member) 1 |
| `require` | TS005 | 0 | 0 | 0 | 0 | 0 | 0 | 2 | dep:lodash-es (member) 2 |
| `Intl` | TS006 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | - here; 2 refs in the O2 date-fns barrel (3.3) |

The three `fetch` keys are one source site, `packages/cleat-ts/groups/utilities.ts:69` (`fetch: (url, opts) => {`),
traced through the map in `ts-workflow`, `journey` and `plugins`. The `process` key at `zod/v4/core/index.js:1` is an
export alias (`process: () => processSchema`); the other, `json-schema-generator.js:73`, is a class method. The lodash-es
`process` and `require` member properties are `freeGlobal.process` and `freeModule.require("util")` in `_nodeUtil.js:13,19`.

**Sites of every reference outside `workflow-own`** (arm B, traced to the dependency's own source file and line). A path
such as `uuid/dist/rng.js:3` is relative to `node_modules/` and exists only after `npm ci --ignore-scripts` in
`tests/typescript/testdata/sweep_npm`, at the versions in 2.1; it is not a path in the repository:

| name | class | site |
|---|---|---|
| `crypto` | ref (`crypto.getRandomValues`) | `uuid/dist/rng.js:3` |
| `crypto` | ref (`crypto.randomUUID` as an `if` test) | `uuid/dist/v4.js:4` |
| `crypto` | ref (`crypto.randomUUID()`) | `uuid/dist/v4.js:5` |
| `setTimeout` | call | `lodash-es/debounce.js:103, 135, 177, 182` |
| `clearTimeout` | call | `lodash-es/debounce.js:152, 176` |
| `setTimeout` | call (barrel only, 3.3) | `lodash-es/_baseDelay.js:18` |
| `Intl` | ref (`new Intl.DateTimeFormat`, barrel only) | `date-fns/intlFormat.js:111` |
| `Intl` | ref (`new Intl.RelativeTimeFormat`, barrel only) | `date-fns/intlFormatDistance.js:198` |

None of these 12 sits behind a `typeof` test. The `v4.js:4` test reads `crypto.randomUUID`, so it throws a
`ReferenceError` where `crypto` is undefined rather than guarding it.

### 3.3 The optional cells

| Cell | Bundles | Arm A exit | Arm A findings outside `workflow-own` | Arm B globals outside `workflow-own` | Keys / member-properties outside `workflow-own` |
|---|---|---|---|---|---|
| O1: every `tests/typescript/testdata/workflows/*.ts` | 45 | 45×0 | 0 | 0 | 44 keys (`fetch`, region `sdk`), 0 member-properties |
| O2: date_fns barrel (`import * as`) | 1 | 2 (`unterminated string starting at 3025:77`) | n/a (UNMEASURED) | 2: dep:date-fns `Intl` ref 2 | 0 keys, 0 member-properties |
| O2: lodash barrel (`import * as`) | 1 | 2 (`unterminated string starting at 2163:39`) | n/a (UNMEASURED) | 7: dep:lodash-es `setTimeout` call 5; dep:lodash-es `clearTimeout` call 2 | 0 keys, 3 member-properties |
| O2: zod barrel (`import * as`) | 1 | 2 (`unterminated string starting at 2672:36`) | n/a (UNMEASURED) | 0: 0 | 2 keys, 0 member-properties |

O1 (every workflow in `tests/typescript/testdata/workflows/`): **0 refused references outside the workflow's
own source in 45 of 45**, arm A exit 0 on all, and the one `fetch` key in 44 of them (the 45th, `hello`, does not import the SDK).
O2 added what the pinned named imports did not reach: **`setTimeout` in `lodash-es/_baseDelay.js:18`** (`delay` and
`defer`) and **two `Intl` references in `date-fns/intlFormat.js:111` and `intlFormatDistance.js:198`**. The date-fns
sweep workflow imports `format`, not `intlFormat`, so tree-shaking left them out of the four pinned bundles.
(Two further constructed cells, `uuid_v5` and `uuid_v4r`, are in 3.1: 0 and 3.)

### 3.4 Why each exit 2 happens (step 6)

The first position arm A reports is the opening quote of a string that is really inside a regex literal. Traced through
the map: sweep `zod` at `zod/v4/core/regexes.js:36` (the `html5Email` pattern, which holds `'`), `lodash_es` at
`lodash-es/_isKey.js:5` (`reIsDeepProp`, `(["'])`), `date_fns` at `date-fns/format.js:29` (`formattingTokensRegExp`,
`''|'(''...`). Each is a regex literal containing a quote, which `cmd/cleat-ts-check/scan.go:57` documents the tokenizer does not recognise.
Form (i) and (ii) fail at the same position.

### 3.5 Arm A with the regex literals blanked

The three exit-2 bundles carry no number from arm A, which is exactly where one is wanted. To get one without changing
the check, each bundle was copied with every regex literal that acorn found replaced by `0` and spaces of the same length
(appendix A, `neutralize.mjs`), so no position moved and the same source map applies. This is a probe of the **bundle**,
not a proposed fix. It was checked against the known positives: the lodash and date-fns barrels still show every finding
arm B finds (7 of 7 and 2 of 2), so blanking did not hide a real hit. 20 hits across the six copies, 0 region disagreements.

| Bundle | Regex literals blanked | Arm A exit (blanked copy) | Arm A findings | Arm B globals | Arm A finding is |
|---|---|---|---|---|---|
| zod | 120 | 1 | 1 (dep:zod `process` 1) | 0 | a method definition, not a reference (arm B: 0 globals) |
| lodash-es | 19 | 0 | 0 (-) | 0 | - |
| date-fns | 114 | 0 | 0 (-) | 0 | - |
| barrel zod | 119 | 1 | 1 (dep:zod `process` 1) | 0 | a method definition, not a reference (arm B: 0 globals) |
| barrel lodash | 43 | 1 | 7 (dep:lodash-es `setTimeout` 5; dep:lodash-es `clearTimeout` 2) | 7 | a global reference (arm B agrees) |
| barrel date-fns | 120 | 1 | 2 (dep:date-fns `Intl` 2) | 2 | a global reference (arm B agrees) |

The zod finding is `process(schema, _params = ...) {` in `class JSONSchemaGenerator`
(`zod/v4/core/json-schema-generator.js:73`). It is a **method definition**: today's tokenizer skips a key only when a `:`
follows (`cmd/cleat-ts-check/scan.go:196-204`, READ), and a shorthand method is followed by `(`. A direct probe confirmed it on two three-line
files (MEASURED): `{ process(schema, params) { ... } }` exits 1 with TS005, `{ process: () => 1 }` exits 0, and
`class A { process(s) {...} static fetch(u) {...} }` exits 1 with TS005 for both `process` and `fetch`. Scanning zod's
**source files** one by one (not the bundle) found two `process` findings, and the second,
`to-json-schema.js:131`, is `export { processSchema as process }`, an alias esbuild resolves away; so the bundle has one
where the sources have two.

## 4. The controls (MEASURED, same run as every row above)

| control | pre-registered | measured | match |
|---|---|---|---|
| `kp` arm A | `workflow-own` 1, `dep:kp` 8, `dep:kp2` 2, `sdk` 1 | 1, 8, 2, 1 (both forms) | yes |
| `kp` arm B | globals 1 / 6 / 2 / 1; `shadowed-local` 1 (`dep:kp`, `crypto`); keys 2 `dep:kp` and 1 `sdk`; member-property 1 | the same | yes |
| `neg` arm A | 2 | 2 (`process`, parameter and use) | yes |
| `neg` arm B | globals 0, `shadowed-local` 1, keys 17 `dep:neg` and 1 `sdk`, member-properties 17 | the same | yes, after the repair in 2.4 |
| header region vs traced region | no disagreement | 0 of 374 | yes |
| `mk` precondition | arm B `typeof setTimeout` 1 in `workflow-own` | 1 | held |
| `mk` direct `checkFile` on the workflow's `.ts` | exit 0, TS001 allowed | exit 0, `ALLOWED TS001`, 1 suppressed site | as expected |
| `mk!` precondition | arm B `typeof setTimeout` 1 in `workflow-own`, `setTimeout` call 1 in `dep:kp` | 1 and 1 | held |

What `mk` and `mk!` measured:

- **`mk`: the plain `//` marker was dropped.** `grep cleat-ts` on the bundle finds nothing. Arm A on the bundle: exit 1, one
  TS001 `setTimeout` in `workflow-own`, no `ALLOWED`. Direct `checkFile` on the same source: exit 0. The step 5(b)
  comparison for `mk` is **findings plus suppressed sites**: direct 0 + 1, bundle 1 + 0, equal. The gap in findings
  alone is the measurement, not an attribution fault.
- **`mk!`: the `//!` marker survived, as the last line of the bundle** (after `export { ... }`, so in no module's
  region), and it is read like any `//` comment (READ, `cmd/cleat-ts-check/scan.go:114-121`). Arm A on the bundle: `ALLOWED TS001`, and the
  suppressed sites are **two**: the workflow's own `typeof setTimeout` and **`dep:kp`'s `setTimeout(...)`**. A marker
  is file-wide (READ, `cmd/cleat-ts-check/scan.go:119-121` and `cmd/cleat-ts-check/scan.go:237-247`), a bundle is one file, so the marker silenced a dependency's
  TS001 it was never written for. The other 7 `dep:kp` findings stayed (exit 1).

## 5. Verdict

### 5.1 Would a bundle scan refuse a correct workflow today?

Yes. Three sweep workflows that the repository's sweep compares against Node (READ, `sweepCoreNPM` below, not rerun here) would stop the build: `zod`, `lodash_es` and `date_fns`
as UNMEASURED (exit 2), and `zod` as TS005 once the tokenizer finishes. `uuid` would be refused with 3 TS003 even when it
is used the way `packages/cleat-ts/DIVERGENCES.md:21` says to. (That the `v4({ random })` case runs in the guest is READ, not rerun here:
the sweep compares it with Node, `tests/typescript/testdata/sweep_npm/uuid.ts:9`, and `uuid` is in
`sweepCoreNPM`, `tests/typescript/typescript_sweep_test.go:595`. **UNMEASURED in this session.**) A workflow with a plain
`//` allow marker would be refused for a finding it had already declared. Today's build does none of this, because it
scans the source (`packages/cleat-ts/build.sh:44-45`).

### 5.2 Which globals

| name(s) | outside `workflow-own` | verdict |
|---|---|---|
| `crypto` | 3 per bundle, all in `uuid` (sweep `uuid` and `uuid_v4r`) | **false positive** for a workflow that passes `random`; absent from a `v5`-only bundle |
| `process` (zod) | 0 references, 1 method definition | **false positive** in arm A only, once it can finish; 0 in arm B |
| `setTimeout`, `clearTimeout` | 4 and 2 in lodash-es `debounce`; 1 more in `_baseDelay.js`, which `delay` and `defer` use | **true positives**: the function fails at run time if called (READ, `packages/cleat-ts/DIVERGENCES.md:20`). Importing `debounce` and never calling it is refused all the same |
| `Intl` | 2, date-fns `intlFormat*`, only through `import *` | not reached by any pinned workflow; whether it would fail in the guest is UNMEASURED |
| the other 12 (`setInterval`, `setImmediate`, `clearInterval`, `WeakRef`, `FinalizationRegistry`, `performance`, `SharedArrayBuffer`, `Atomics`, `fetch`, `XMLHttpRequest`, `WebSocket`, `require`) | 0 | `fetch` appears once as an SDK object key and `require` twice as a lodash-es member property, neither flagged |

### 5.3 Would a narrower rule avoid them? (DERIVED from the classes in 3.1 to 3.5)

"Planted known positives" is the 10 global references in `kp` (1 in `workflow-own`, 6 in `dep:kp`, 2 in `dep:kp2`, 1 in
`sdk`), the only cells where the right answer is known to be "flag".

| rule | `uuid` (3) | lodash timers (6) | `zod` `process` | date-fns barrel `Intl` (2) | planted kept | what it costs |
|---|---|---|---|---|---|---|
| today's rules on the bundle | 3 | 6 | 1 (if it finished) | 2 | 10 of 10 | exit 2 on 3 of 4 deps |
| **direct call sites, as text** (a token `name` followed by `(`) | **0** | 6 | **1** | **0** | **4 of 10** | a tokenizer can do it, but the `zod` method definition `process(schema, ...) {` is textually `name(` and stays; misses `process.env`, `performance.now()`, `Atomics.load()`, `Intl.X()`, `typeof x`, `globalThis.x` |
| **direct call sites, as callee** (callee of a call or `new`, so a method definition is not one) | **0** | 6 | **0** | **0** | **4 of 10** | telling a definition from a call needs a parser, or a rule on the token after the matching `)`: `{` there means a definition, since esbuild ends a call statement with `;` (the previous token cannot decide it: a method `process(s) {` and a call `process(s);` both follow `{` or `}`). The `)` rule is DERIVED, **UNMEASURED**: it was not run on the `zod` bundle (the section 3.5 probe, with the match extended to the closing `)`, would settle it), and a tokenizer narrowed this way still exits 2 on 3 of the 4 dependencies; the same misses |
| exempt `typeof x` operands | 3 | 6 | 1 | 2 | 8 of 10 | removes nothing real: 0 of the real sites is a `typeof` operand |
| exempt references inside a `typeof` guard (`typeof x === ... ? x...`) | 3 | 6 | 1 | 2 | 6 of 10 | also drops `process.env` and `new WeakRef` in `kp`'s `run()` (appendix C); removes nothing real: 0 of the real sites is guarded |
| scope-resolved globals only (arm B) | 3 | 6 | **0** | 2 | 10 of 10 | needs a parser, not a tokenizer; `shadowed-local` hits in real bundles: 0 |
| outside the esbuild preamble | 3 | 6 | 1 | 2 | 10 of 10 | no-op: 0 of 374 hits are in the preamble |
| outside the SDK region | 3 | 6 | 1 | 2 | 9 of 10 | no-op on real bundles: 0 refused references in `sdk` |
| `workflow-own` only (today's build) | 0 | 0 | 0 | 0 | 1 of 10 | no dependency coverage; it is the status quo |

The two call-site rows differ in one cell, `zod`, and only because of what decides a callee: both are DERIVED (the arm A
`zod` finding is the text `process(schema,`, section 3.5; arm B's classes give the callee reading).

So: **a call-site rule is the only listed one that clears `uuid`, and it clears it by blinding the scan to the
namespace-style use (`crypto.getRandomValues`, `performance.now`, `Atomics.*`, `Intl.*`) that most of TS003, TS004 and TS006 is about.**
Nothing narrower clears the exit-2 problem, which needs a regex-aware tokenizer or a parser. The two arm A false
positives with a real cause (`uuid`'s `crypto`, `zod`'s `process` method) need different fixes, and the `uuid` one is not
a scan defect at all: the bundle holds the `crypto` code of a function whether or not the workflow's arguments reach it,
and a scan cannot tell a `v4({ random })` workflow from a `v4()` one. Only a per-dependency allowance would (DERIVED). The existing
marker cannot be one (it is file-wide, section 4) and a comment inside `node_modules` is not the workflow author's to
edit.

### 5.4 The allow marker

Section 4 is the answer: with the plain form, a bundle scan refuses what the file scan allowed; with `//!`, it allows
more than the author wrote. Neither is what the marker's reason string (`cmd/cleat-ts-check/scan.go:49`) claims, which is why a bundle scan
that kept the marker would need to read it from the source, not the bundle.

## 6. Sample-size caveat

Four npm packages, the only third-party imports in any `.ts` file under `tests/typescript/testdata`, `examples/ts-workflow`
and `packages/cleat-ts` (READ, a `grep` of their `from "..."` lines; pinned by
`tests/typescript/testdata/sweep_npm/package-lock.json`), 63 bundles, and the esbuild flags above. The
`uuid` and `lodash-es` findings are two packages out of four. **These numbers do not extrapolate to arbitrary npm
packages**: how many bundle a `process.env.NODE_ENV` read, a `globalThis.crypto` feature test or a `setTimeout`-based
debounce is a property of the ecosystem, not of this sample. The `process`/`NODE_ENV` pattern in particular did not
appear (0 references to `process` in any of the 4 packages).

## 7. UNMEASURED, and what would measure it

| not measured | to measure |
|---|---|
| arm A on `zod`, `lodash_es`, `date_fns` and their barrels, as `checkFile` would run on the bundle | `checkFile` with regex-literal recognition; this document's number for it is the blanked-copy probe in 3.5 |
| whether a `uuid` `v4({ random })` workflow runs in the guest | `go test ./tests/typescript -run TestTypeScriptSweepNPMPackagesAgreeWithNode` (the test is at `tests/typescript/typescript_sweep_test.go:692`; it needs the javy toolchain), not run here |
| whether `Intl.DateTimeFormat` fails in the guest | run a `date-fns` `intlFormat` workflow through `build.sh` |
| minified bundles (`esbuild --minify`), where names change and a one-line bundle changes every line number | rebuild with `--minify` and rerun appendix A |
| the QuickJS shims, `crates/cleat-js-plugin/src/shims.js`: compiled into the plugin wasm, not into the esbuild bundle (READ, `packages/cleat-ts/build.sh:166`), so a bundle scan never sees them. They name the refused globals as strings at `crates/cleat-js-plugin/src/shims.js:1150-1151` | `checkFile` on that file exits 0 with 0 findings (MEASURED once, 2026-12-27); it is plugin source, outside any bundle |
| linux | esbuild's output is platform-independent (READ); not rerun |

## Appendix A. The instrument (scratch scripts, reproduced because the numbers depend on them)

These were not committed; they are reproduced so each number above can be re-derived. Arm A is `scan.go` plus this driver
(module `scana`, `go 1.22`, built with `go build -o tool/scanA-bin .`; the scratch root `$S` holds `tool/`, `repo/` and `out/<bundle>/{i.js,i.js.map,ii.js,meta.json}`):

```go
package main

// Scratch driver (NOT committed): runs the repo's checkFile (scan.go, copied unmodified) on one file and prints JSON.
// Suppressed sites = findings of a run on a copy where every "cleat-ts:" is overwritten by a same-length string (so no
// marker is read and no position moves), minus the findings of the run on the file itself.
import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
)

type F struct {
	Line, Col int
	Code, Name string
}
type Out struct {
	Exit       int
	Unmeasured string
	Tokens     int
	Findings   []F
	Allowed    []string
	Suppressed []F
}

func conv(fs []finding) []F {
	var o []F
	for _, f := range fs {
		o = append(o, F{f.line, f.col, f.code, f.name})
	}
	sort.Slice(o, func(i, j int) bool { return o[i].Line < o[j].Line || (o[i].Line == o[j].Line && o[i].Col < o[j].Col) })
	return o
}

func main() {
	path := os.Args[1]
	r := checkFile(path)
	out := Out{Tokens: r.tokens, Unmeasured: r.unmeasured, Allowed: r.allowed, Findings: conv(r.findings)}
	switch {
	case r.unmeasured != "":
		out.Exit = 2
	case len(r.findings) > 0:
		out.Exit = 1
	}
	if r.unmeasured == "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			panic(err) // a failed read would otherwise report 0 suppressed sites
		}
		neu := strings.ReplaceAll(string(raw), "cleat-ts:", "xxxxxxxxx")
		tmp := os.TempDir() + fmt.Sprintf("/scana-%d.ts", os.Getpid())
		if err := os.WriteFile(tmp, []byte(neu), 0o600); err != nil {
			panic(err)
		}
		r2 := checkFile(tmp)
		os.Remove(tmp)
		have := map[string]bool{}
		for _, f := range out.Findings {
			have[fmt.Sprintf("%d:%d:%s", f.Line, f.Col, f.Name)] = true
		}
		for _, f := range conv(r2.findings) {
			if !have[fmt.Sprintf("%d:%d:%s", f.Line, f.Col, f.Name)] {
				out.Suppressed = append(out.Suppressed, f)
			}
		}
	}
	b, _ := json.Marshal(out)
	fmt.Println(string(b))
}
```

The run behind this document used a version of this driver that ignored the `os.ReadFile` and `os.WriteFile` errors;
the checks above were added afterwards and change no measured number. Had the write failed, the run would have reported
0 suppressed sites; the controls `mk`, `mk!` and `kp` report non-zero ones, so it did not.

Both arms, both region derivations, and the controls' counts come from this one script
(`node analyze.mjs <bundle dir> <i|ii|n>`; `n` is the blanked copy). It reads `meta.json` (`cwd`, `srcroot`, `wf`, `mapdir`)
and writes `<form>.json`:

```js
// Scratch analyzer (NOT committed). usage: node analyze.mjs <bundle dir> <form i|ii>
// Arm A: the repo's checkFile (scanA-bin). Arm B: acorn + eslint-scope. Regions: header (nearest preceding "// <path>") and source map.
import fs from "fs"; import path from "path"; import { execFileSync } from "child_process";
import * as acorn from "acorn"; import * as walk from "acorn-walk"; import * as escope from "eslint-scope";
import { TraceMap, originalPositionFor } from "@jridgewell/trace-mapping";
const S = path.resolve(path.dirname(new URL(import.meta.url).pathname), "..");
const [dir, form] = [process.argv[2], process.argv[3]];
const meta = JSON.parse(fs.readFileSync(path.join(dir, "meta.json"), "utf8"));
const file = path.join(dir, form + ".js");
const src = fs.readFileSync(file, "utf8"); const lines = src.split("\n");
const NAMES = "setTimeout setInterval setImmediate clearTimeout clearInterval WeakRef FinalizationRegistry performance crypto SharedArrayBuffer Atomics fetch XMLHttpRequest WebSocket process require Intl".split(" ");
const Q = new Set(["globalThis", "self", "window", "global"]);
const HERE = meta.cwd, ROOT = meta.srcroot;
// label(): build.sh's own rule (the relabel heredoc), in JS, for form (i) paths, which esbuild writes cwd-relative as written.
const under = (a, d) => { const r = path.relative(d, a); return (r === ".." || r.startsWith(".." + path.sep)) ? null : r; };
function label(a) { a = fs.realpathSync(a); let r = under(a, ROOT); if (r !== null) return r; r = under(a, HERE); if (r !== null) return r;
  const parts = a.split(path.sep); const i = parts.indexOf("node_modules"); if (i >= 0) return parts.slice(i).join("/"); return "external/" + path.basename(a); }
// source map + set of valid header labels
let sources, mappings;
if (form === "i" || form === "n") { const m = JSON.parse(fs.readFileSync(path.join(dir, "i.js.map"), "utf8")); sources = m.sources.map(s => label(path.resolve(meta.mapdir, s))); mappings = m.mappings; }
else { const mm = /^globalThis\.__cleat_sm = (".*");$/m.exec(src); const o = JSON.parse(JSON.parse(mm[1])); sources = o.s; mappings = o.m; }
const tm = new TraceMap({ version: 3, sources, names: [], mappings });
const labelSet = new Set(sources);
const hdrLabel = p => { if (form === "i" || form === "n") { const f = path.join(HERE, p); return fs.existsSync(f) && fs.statSync(f).isFile() ? label(f) : null; } return labelSet.has(p) ? p : null; };
const seg = []; let cur = "(preamble)"; let hdrs = 0;
for (const l of lines) { const m = /^\/\/ (\S.*)$/.exec(l); if (m) { const lb = hdrLabel(m[1]); if (lb !== null) { cur = lb; hdrs++; } } seg.push(cur); }
function region(lb) {
  if (lb === "(preamble)") return "preamble"; if (lb === "(unmapped)") return "unmapped";
  const i = lb.lastIndexOf("node_modules/"); if (i >= 0) { const rest = lb.slice(i + 13).split("/"); return "dep:" + (rest[0].startsWith("@") ? rest[0] + "/" + rest[1] : rest[0]); }
  if (lb.includes("conformance/sweep/") || lb === "external/lib.ts") return "sweep-lib";
  if (lb.endsWith(".entry.ts") || ["builtins.ts", "index.ts", "waits.ts"].includes(lb) || lb.startsWith("groups/")) return "sdk";
  return "workflow-own";
}
const hdrRegion = line => region(seg[line - 1]);
const smRegion = (line, col0) => { const p = originalPositionFor(tm, { line, column: col0 }); return p.source == null ? "unmapped" : region(p.source); };
// ---- arm A
const A = JSON.parse(execFileSync(path.join(S, "tool/scanA-bin"), [file], { encoding: "utf8", maxBuffer: 1 << 28 }));
const u16col = (line, byteCol1) => { const b = Buffer.from(lines[line - 1], "utf8"); return b.subarray(0, byteCol1 - 1).toString("utf8").length; };
const tagA = f => { const c0 = u16col(f.Line, f.Col); return { ...f, line: f.Line, name: f.Name, code: f.Code, col0: c0, hdr: hdrRegion(f.Line), sm: smRegion(f.Line, c0), text: lines[f.Line - 1].slice(Math.max(0, c0 - 30), c0 + 50) }; };
const armA = { exit: A.Exit, unmeasured: A.Unmeasured, tokens: A.Tokens, allowed: A.Allowed, findings: (A.Findings || []).map(tagA), suppressed: (A.Suppressed || []).map(tagA) };
if (A.Unmeasured) { const m = /(\d+):(\d+)/.exec(A.Unmeasured); if (m) { const l = +m[1]; const c0 = u16col(l, +m[2]); armA.unmeasuredAt = { line: l, col0: c0, hdr: hdrRegion(l), text: lines[l - 1].slice(Math.max(0, c0 - 40), c0 + 60) }; } }
// ---- arm B
const armB = { hits: [], keys: [], memberProps: [], bindings: [], error: null };
try {
  const ast = acorn.parse(src, { ecmaVersion: "latest", sourceType: "module", locations: true, ranges: true });
  const parent = new Map(); walk.fullAncestor(ast, (node, st, anc) => { if (node.type === "Identifier") parent.set(node, anc[anc.length - 2]); });
  const sm = escope.analyze(ast, { ecmaVersion: 2022, sourceType: "module" });
  const gs = sm.globalScope; const through = new Set(gs.through.map(r => r.identifier));
  const add = (arr, o) => arr.push({ ...o, hdr: hdrRegion(o.line), sm: smRegion(o.line, o.col0), text: lines[o.line - 1].slice(Math.max(0, o.col0 - 30), o.col0 + 50) });
  let nUnresolved = 0, nParentMissing = 0;
  for (const sc of sm.scopes) for (const r of sc.references) {
    const id = r.identifier; if (!NAMES.includes(id.name)) continue;
    const loc = { name: id.name, line: id.loc.start.line, col0: id.loc.start.column };
    if (!r.resolved) { nUnresolved++; if (!through.has(id)) throw new Error("unresolved reference not in globalScope.through at " + loc.line); }
    else { add(armB.hits, { ...loc, cls: "shadowed-local" }); continue; }
    const p = parent.get(id); if (!p) nParentMissing++;
    let cls = "ref", memberBase = false;
    if (p && p.type === "UnaryExpression" && p.operator === "typeof") cls = "typeof";
    else if (p && (p.type === "CallExpression" || p.type === "NewExpression") && p.callee === id) cls = "call";
    else if (p && p.type === "MemberExpression" && p.object === id) memberBase = true;
    add(armB.hits, { ...loc, cls, memberBase });
  }
  if (nUnresolved !== through.size && [...through].filter(i => NAMES.includes(i.name)).length !== nUnresolved) throw new Error("through mismatch");
  armB.nParentMissing = nParentMissing;
  // bindings (declaring sites) of refused names: arm A flags these but they are not references
  for (const v of sm.scopes.flatMap(s => s.variables)) if (NAMES.includes(v.name)) for (const id of v.identifiers) add(armB.bindings, { name: id.name, line: id.loc.start.line, col0: id.loc.start.column });
  // globalThis.x : Q.name where the property is a refused name (the Identifier visitor never reaches a non-computed property)
  walk.full(ast, n => {
    if (n.type === "MemberExpression" && !n.computed && n.property.type === "Identifier" && NAMES.includes(n.property.name)) {
      const o = { name: n.property.name, line: n.property.loc.start.line, col0: n.property.loc.start.column };
      if (n.object.type === "Identifier" && Q.has(n.object.name)) add(armB.hits, { ...o, cls: "globalThis.x", qual: n.object.name });
      else add(armB.memberProps, o);
    }
    if ((n.type === "Property" || n.type === "PropertyDefinition" || n.type === "MethodDefinition") && !n.computed && n.key.type === "Identifier" && NAMES.includes(n.key.name) && !(n.type === "Property" && n.shorthand))
      add(armB.keys, { name: n.key.name, line: n.key.loc.start.line, col0: n.key.loc.start.column });
  });
} catch (e) { armB.error = String(e && e.message || e); armB.hits = []; }
const res = { name: meta.name, form, bytes: Buffer.byteLength(src), lines: lines.length, headers: hdrs, labels: sources.length, armA, armB };
fs.writeFileSync(path.join(dir, form + ".json"), JSON.stringify(res));
const cnt = (arr, k) => arr.reduce((m, h) => (m[h[k]] = (m[h[k]] || 0) + 1, m), {});
console.log(meta.name, form, "A exit", armA.exit, "findings", armA.findings.length, "B hits", armB.hits.length, armB.error ? "B ERROR " + armB.error : "", "hdrs", hdrs, "labels", sources.length);
```

The blanked copy of 3.5 is made by:

```js
// Scratch (NOT committed): write <dir>/n.js = <dir>/i.js with every regex literal replaced by "0" + spaces of the same length,
// so no position moves and checkFile (which does not recognise regex literals) can finish. Prints how many literals were blanked.
import fs from "fs"; import * as acorn from "acorn"; import * as walk from "acorn-walk";
const dir = process.argv[2]; const src = fs.readFileSync(`${dir}/i.js`, "utf8");
const ast = acorn.parse(src, { ecmaVersion: "latest", sourceType: "module", ranges: true });
const spans = []; walk.full(ast, n => { if (n.type === "Literal" && n.regex) spans.push([n.start, n.end]); });
spans.sort((a, b) => b[0] - a[0]); let out = src;
for (const [s, e] of spans) { if (src.slice(s, e).includes("\n")) throw new Error("regex literal with newline"); out = out.slice(0, s) + "0" + " ".repeat(e - s - 1) + out.slice(e); }
if (out.length !== src.length) throw new Error("length changed");
fs.writeFileSync(`${dir}/n.js`, out); console.log(dir.split("/").pop(), "regex literals blanked:", spans.length);
```

## Appendix B. Producing the bundles

`entrygen.py` and `relabel.py` are the two heredocs of `build.sh`, extracted, not retyped:

    awk '/^python3 - "\$entries"/{f=1;next} f&&/^PY$/{exit} f' packages/cleat-ts/build.sh > entrygen.py   # build.sh:81-89
    awk '/^SOURCEMAP=\$\{SOURCEMAP:-1\} python3/{f=1;next} f&&/^PY$/{exit} f' packages/cleat-ts/build.sh > relabel.py   # build.sh:113-154

`build1.sh <tree> <name> <workflow> <camelCaseEntries> <SRC_ROOT>` (run from the scratch copy, `$S` its root):

```bash
#!/usr/bin/env bash
# usage: build1.sh <tree> <name> <workflow rel to tree> <camel,exports> <srcroot rel to tree>
# Reproduces build.sh's entry generation, esbuild step and relabel step; skips javy/link/pin (they do not change the JS).
set -euo pipefail
S=$(cd "$(dirname "$0")/.." && pwd)
tree=$S/$1; name=$2; wf=$(cd "$tree/$(dirname "$3")" && pwd)/$(basename "$3"); camels=$4; srcroot=$(cd "$tree/$5" && pwd)
HERE=$tree/packages/cleat-ts; cd "$HERE"; W=.work; mkdir -p $W
snake=$(python3 - "$camels" <<'PY'
import re,sys
cam=lambda e:(lambda p:p[0]+"".join(x.title() for x in p[1:]))(e.split("_"))
out=[]
for c in sys.argv[1].split(","):
    s=re.sub(r"([A-Z])",lambda m:"_"+m.group(1).lower(),c)
    assert cam(s)==c,(c,s)
    out.append(s)
print(",".join(out))
PY
)
entry=$W/$name.entry.ts
python3 "$S/tool/entrygen.py" "$snake" "$entry" "${wf%.ts}.ts" "$HERE/builtins.ts"
./node_modules/.bin/esbuild "$entry" --bundle --format=esm --target=es2020 --sourcemap=external --sources-content=false \
  --alias:@cleat/ts="$HERE/index.ts" --outfile="$W/$name.js" --log-level=warning
d=$S/out/$name; mkdir -p "$d"
cp "$W/$name.js" "$d/i.js"; cp "$W/$name.js.map" "$d/i.js.map"
SRC_ROOT=$srcroot SOURCEMAP=1 python3 "$S/tool/relabel.py" "$W/$name.js" "$W/$name.js.map" > "$d/relabel.log"
cp "$W/$name.js" "$d/ii.js"
printf '{"name":"%s","cwd":"%s","srcroot":"%s","wf":"%s","mapdir":"%s"}\n' "$name" "$(python3 -c "import os;print(os.path.realpath('.'))")" "$(python3 -c "import os,sys;print(os.path.realpath(sys.argv[1]))" "$srcroot")" "$(python3 -c "import os,sys;print(os.path.realpath(sys.argv[1]))" "$wf")" "$(python3 -c "import os;print(os.path.realpath('$W'))")" > "$d/meta.json"
echo "built $name: i $(wc -c < $d/i.js) ii $(wc -c < $d/ii.js) bytes; $(cat $d/relabel.log)"
```

The pinned installs: `npm ci --ignore-scripts` in `packages/cleat-ts` and in `tests/typescript/testdata/sweep_npm`.
`deb`, `uuid_v5`, `uuid_v4r`, the barrels and the controls are scratch sources next to the sweep workflows (or in a `ctl/`
directory beside a second copy of the tree, where `index.ts` carries one extra line,
`export function plantedSdk() { return clearInterval(0); }`).

## Appendix C. The control sources

`ctl/node_modules/kp/index.js` (`kp2` is `setImmediate(function () {})` and `Atomics.load(new Int32Array(1), 0)` returned
in an array from `run2()`; each dependency has a one-line `package.json` with `"main": "index.js"`):

```js
export function run() {
  const out = [];
  out.push(setTimeout(function () {}, 1));
  out.push(typeof process === "undefined" ? 0 : process.env);
  out.push(globalThis.performance);
  out.push(typeof WeakRef === "function" ? new WeakRef({}) : 0);
  function f(crypto) { return crypto.x; }
  out.push(f({ x: 1 }));
  const o = {};
  o.setInterval = 1;
  out.push(o);
  out.push({ fetch: 1, crypto: 2 });
  return out;
}
```

`ctl/kp.ts`: `import { run } from "kp"; import { run2 } from "kp2"; import { plantedSdk } from "@cleat/ts";` and
`export function kp() { return [Intl.NumberFormat, run(), run2(), plantedSdk()]; }`. `ctl/neg.ts`:
`import { workflow } from "@cleat/ts"; import { neg as n } from "neg"; export const neg = workflow(async () => n());`, where
`neg` exports a function whose body holds a comment naming all 17 names, an array of the 17 as strings, an object with
the 17 as keys, 17 assignments `o.<name> = <i>;`, and `function g(process) { return process; }` called as `g(1)`.
`ctl/mk.ts` is `cmd/cleat-ts-check/testdata/allowed_with_reason.ts` followed by `examples/ts-workflow/workflow.ts`;
`ctl/mkbang.ts` has `import { run } from "kp";` on line 1, the same two lines with `//!` and
`return [typeof setTimeout, run()];`, then the workflow. Entries `greet,f` for both.
