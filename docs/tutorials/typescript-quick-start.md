# TypeScript quick start

> **Status: tier 1.** (`tiers.yaml`, `tier1.languages`; it was tier 2 until 2026-12-23, cleat#4185.) This page describes what exists and was measured. The known differences from Node are
> listed in `packages/cleat-ts/DIVERGENCES.md`, and the limits below are not a complete list.

Cleat runs a TypeScript workflow as a WASM module: your code runs on QuickJS (through Javy, in static mode) inside the
same engine that runs Go, Rust, Python and Java workflows. The module is about 2.0 MB, almost all of it
the JavaScript engine and its shims. The example below built to 1,976,305 bytes on 2026-11-29 (macOS arm64), and the Javy plugin it
embeds (`packages/cleat-ts/.work/cleat-plugin.wasm`) is 1,699,806 of that. Re-derive it with
`cleat build --target ts -o <dir> examples/ts-workflow/workflow.ts:greet` and `wc -c` on the output. The figure grows as the shims
do: it was 1,446,426 on 2026-11-17.

## What has and has not been run

| | Measured | Where |
|---|---|---|
| Build chain, harness, worker tests | Linux and macOS arm64 | `.github/workflows/typescript-tier2.yml`, and the Tier 1 Gate's three `--typescript` jobs (`.github/workflows/tier1-gate.yml`) |
| **PostgreSQL** | yes | the `TypeScript Tier 2 (Linux x86_64)` job and `Tier 1 Gate -- TypeScript (PostgreSQL)` |
| **MySQL** | yes, the whole package and the harness tests | the `TypeScript Tier 2 (Linux x86_64, MySQL)` job; the package alone in `Tier 1 Gate -- TypeScript (MySQL)` |
| **SQL Server** | yes, the whole package and the harness tests | the `TypeScript Tier 2 (Linux x86_64, SQL Server)` job; the package alone in `Tier 1 Gate -- TypeScript (SQL Server)` |

Until cleat#4181 the MySQL and SQL Server jobs ran only the tests that start a worker against a database. They now run every
test in `tests/typescript` and the node harness tests, with a missing toolchain or database a failure and not a skip.
`TestTypeScriptEveryJobRunsTheWholeSuiteOnItsDialect` fails if a job filters the package, omits a test file, carries a
condition the path classifier's gate does not permit, or does not declare what it needs.

The three `TypeScript Tier 2` display names above are **required status checks** (`tiers.yaml`'s `required_contexts`, which
classifies them `covers: tier1`, and `.github/required-checks.txt`), live in branch protection since 2026-12-19; the name keeps
"Tier 2" because renaming a live context is a branch-protection change. Tier 1 Gate also runs the package once per dialect, with
a missing toolchain a failure. Because a required context has to report on every pull request, the workflow has no `paths:`
filter: it runs on every change, and a `Path classifier` step (`scripts/ci-path-groups.py`, group `typescript`) decides
which changes need the suite. A docs-only diff skips the suite's steps and the job still reports success; every code change
runs all of it. The language is **tier 1** (cleat#4185): the Tier 1 Gate's `--typescript` jobs run the package on every dialect with no skip allowed.

Cleat treats multi-database support as a portability discipline. What is measured here is what the package's tests do on each database; nothing else about the guest was run on MySQL or SQL Server.

## 1. Prerequisites

Go, Node, and a Rust toolchain with the `wasm32-wasip1` target. Then, from a checkout, install the pinned Javy, esbuild and TypeScript:

```
packages/cleat-ts/bootstrap.sh
```

It verifies each download against `packages/cleat-ts/toolchain.lock` before running it, and exits 2 (`UNMEASURED`) on a
platform it has no pin for. The pins cover macOS arm64, Linux arm64 and Linux x86_64 only.

## 2. Write a workflow

`examples/ts-workflow/workflow.ts`:

```ts
import { workflow } from "@cleat/ts";

export const greet = workflow(async (ctx, input: { name: string }) => {
  const composed = await ctx.call<{ text: string }>("greeter", "compose", { name: input.name });
  const audited = await ctx.call<{ id: string }>("audit", "record", { text: composed.text });
  return { greeting: composed.text, auditId: audited.id };
});
```

Everything durable goes through `ctx`: `ctx.call`, `ctx.sleep`, `ctx.waitForSignal`, `ctx.child`, `ctx.now()`, `ctx.random()`.
The engine records each one, so a replay returns the recorded answer instead of repeating the effect.

**The input type is checked when a run starts.** `cleat build --target ts` also writes `out/<name>.wasm.schema.json` beside the
module, a JSON Schema for each entry point's `input` read from its TypeScript type (`packages/cleat-ts/schema-emitter.mjs`, which
uses the `typescript` compiler's type checker). The deploy stores it, and the worker answers a start whose input has the wrong
JSON type, or lacks a required property, with a 400 naming the field and rule, before any run is created. In `greet` above,
`{"input":{}}` is refused for the missing `name`. Note that an omitted input reaches the workflow as `{}`, so an input type with
required properties refuses it too, except when the parameter is optional (`input?: T`): that entry point is left untyped.

It reads strings, numbers, booleans, string- and number-literal unions, `T | null`, optional properties, arrays, `Record<string, T>`
and nested objects (an `interface`, a `type` or a class's public fields, declared in the file or imported from a local file). The
worker's validator enforces the `type` and `required` of every level, and the elements of an array. It does not yet check that a
string or number is one of a literal union's members, or that a `Record`'s values have their type: the schema states both, and
a start that breaks them is accepted today. A type it cannot read exactly (a `Date`, a tuple, an intersection, a `bigint`, an enum,
a recursive type, a class with `private` or `protected` members, an unresolved import, `any` or `unknown`) leaves that
entry point untyped, as if there were no schema, and the build says which entry and why on stderr (`schema: <entry>: <reason>`).
To switch the check off for one deployed version, deploy it with `cleatctl deploy workflow --no-validate-input`.

**Signal and update payloads arrive parsed.** `ctx.waitForSignal` gives `payload` as `JSON.parse` of the delivered text, or the text
itself when it does not parse, and `payloadText`, the delivered text itself; `ctx.pollSignal` returns that value directly, and `undefined` when nothing is queued. An update
handler's payload is parsed the same way, before `validate` runs (`packages/cleat-ts/index.ts` `waitForSignal` and `parseJSON`;
`packages/cleat-ts/groups/updates.ts` `runOne`). A timeout, a delivered JSON `null` and a `signalWorkflow` with no payload all give
`payload: ""`, so check `timedOut` to tell a timeout apart. The results of `ctx.call` and `ctx.child` are parsed too. `ctx.awaitPromise`, `ctx.awaitAll`, `ctx.awaitAny`, `ctx.pollChild` and
`ctx.listCrons` give the host's text beside the parsed value (`valueText`, `inputText`), and `ctx.setScope` resolves with the
previous scope's text in `text`. Two consequences:

1. `typeof payload` does not tell you what the sender meant. A JSON string whose content is JSON arrives as the parsed value: an HTTP
   signal whose `payload` field is `"123"` arrives as the number `123`, and `signalWorkflow(id, name, '{"b":1}')` from TypeScript
   arrives as an object.
2. A workflow that stores, forwards, signs or hashes a payload cannot recover the text that was sent from the parsed value.
   `JSON.stringify` of it can differ in key order, whitespace, escaping and number form. Read `payloadText` or `valueText` for the text.

The delivered text is not the sender's bytes in any SDK: the engine's store unwraps and compacts JSON first, as
[What text a payload arrives as](../how-to/common-patterns.md#what-text-a-payload-arrives-as) describes. The Go and Rust SDKs hand the
guest that text; TypeScript parses it, and the members named above also give the text. `ctx.pollSignal` and an update handler's
payload have no text field yet: that is a follow-up on
[cleat#4530](https://github.com/cleat-team/cleat/issues/4530). The difference is recorded in
[`DIVERGENCES.md`](../../packages/cleat-ts/DIVERGENCES.md#where-the-guest-differs-from-the-other-cleat-sdks) (D3).

**Return the value, not `JSON.stringify(value)`.** The result is JSON-encoded for you (`index.ts` `resultText`), so a string you
encoded yourself arrives as a JSON string literal.

The build refuses what would make a replay take a different path. A `setTimeout` is a build error naming the file, line and
global, and nothing is written (`TestTypeScriptCleatBuildTargetTSProducesTheModuleTheScriptDoes`). Use the `ctx` calls instead.

## 3. Build it

```
cleat build --target ts -o /tmp/out examples/ts-workflow/workflow.ts:greet
```

The argument is `file.ts:entry`; the entry is the exported name. The command prints no support notice, as the Go and Python builds do not. `cleat build` finds the toolchain by walking up from the working directory, or from the `cleat` executable, to
`packages/cleat-ts/build.sh`. To build from elsewhere, set `CLEAT_TS_DIR` to the `packages/cleat-ts` directory **of a full checkout**,
because `build.sh` builds Rust crates and a Go check from the checkout around it (`cmd/cleat/build_ts.go` `findTSToolchain`).

**What `cleat build` controls.** `cleat build` sets the output directory from `-o` and the source root itself, and names the module
after the source file. It **removes these ten variables from the environment before it runs `build.sh`, and prints nothing**:
`OUT_NAME`, `JAVY_DETERMINISTIC`, `SOURCEMAP`, `NAN_POLICY`, `SUSPEND_MODE`, `RESULT_CANONICAL`, `PLUGIN`, `CLEAT_SHIMS_OFF`,
`CLEAT_FAULT` and `CLEAT_TS_BUILTINS_OFF` (`tsScrubbedEnv` in `cmd/cleat/build_ts.go`; they are removed so that a variable left in your shell cannot change the
module with nothing on the command line to show it). So `SOURCEMAP=0 cleat build --target ts ...` still embeds the source map, and
`OUT_NAME` does not rename the output. `REBUILD_PLUGIN=1` is not on the list and reaches `build.sh`.

- `OUT_NAME` and `SOURCEMAP=0` are `build.sh`'s development settings.
- `JAVY_DETERMINISTIC` controls Javy's deterministic mode, which is **on** when it is unset.
- `SUSPEND_MODE`, `RESULT_CANONICAL`, `NAN_POLICY`, `CLEAT_SHIMS_OFF` and `CLEAT_FAULT` are determinism-test red controls, empty in a
  shipped build (the `build.sh` header). `CLEAT_SHIMS_OFF` and `CLEAT_FAULT` are compiled into the plugin, so a `build.sh` run with them
  compiles its own plugin into `.work/cleat-plugin.control-<k>.wasm` and leaves the shipped plugin (cleat-plugin.wasm in the same directory) alone (cleat#3897;
  `DIVERGENCES.md`).
- `PLUGIN` replaces the embedded plugin. It is used as is, so `PLUGIN` together with `CLEAT_SHIMS_OFF` or `CLEAT_FAULT` is refused (exit 2).

A non-default `--version` prints "`--version` is not stamped by the TypeScript target", and a `--channel` other than `latest` or
`stable` prints "`--channel` has no meaning for the TypeScript target"; neither changes the build. A warning for a stripped variable
that was set is a follow-up on cleat#4530.

The toolchain's caches, `.tools/`, `node_modules/` and `.work/`, live inside that `packages/cleat-ts`, so every build from one
checkout shares them.

## 4. Test it

`packages/cleat-ts/testing.ts` runs the **compiled module** (not your source) and returns what happened:

```ts
const run = runWorkflow(module, "greet", { name: "Ada" }, {
  answers: { "greeter/compose": JSON.stringify({ text: "Hello, Ada" }), "audit/record": JSON.stringify({ id: "a-1" }) },
});
```

You script the answers to your durable calls. **A call your script does not name is refused**, with an error that quotes the
missing key, rather than answered with `{}`; a workflow that passes on an empty object it never chose is the failure this
exists to prevent. `examples/ts-workflow/workflow.test.ts` runs both directions, and runs them against the module that the
build command above produced.

**What the harness scripts.** Durable calls (`answers`), promises (`promises`, `promiseRejects`), signals (`signals`) and
child workflows (`children`). A name your script does not cover is not invented: an unscripted promise stays pending, an
unqueued signal is not found, and an unscripted child stays running, so a workflow waiting on any of them **suspends** instead of
failing or quietly getting `{}`. Signals are delivered **before** the run starts; there is no mid-run delivery (`DIVERGENCES.md` H1). A signal queued this way reaches the workflow as written: it does not go through the store's unwrapping, so a queued string whose content is JSON stays a string in a test, while a delivered one is parsed (see the first paragraph of section 2).

**Updates, locks, fetch.** Updates are scripted with `scripts: { updates: [{ name, payload? }] }` and are all pending before the run starts, so a test covers a handler's answer, not an update arriving while the workflow is parked. A lock call without a `locks` script answers `false` (there is no store at all), and a `fetch` without a `fetch` script is **refused**, which is also a worker's default: configure the script you mean to test. A plugin call is answered from a scripted registry (`scripts: { plugins: { "plugin/function": { result | error | chunks } } }`), and `extras.pluginCalls` says what reached it. See the table in `packages/cleat-ts/testing.ts` for each store's fixture and what it reports.

**Replay.** `new ReplayRecorder()` (from `packages/cleat-ts/testing.ts`) is the TypeScript form of Go's `EnableReplay` / `StartReplay` / `AssertReplayDivergence`: `enableReplay()`, `run(module, entry, input, options)` the workflow, `startReplay()`, `run(...)` it again, then `assertReplayDivergence(0)`. It records the durable calls and the scripted fetch of the first run, and counts, in the second, the calls with no recorded counterpart. A changed argument or an added call is a divergence; a changed call order is not; a recorded answer wins over a new one. The assert throws until `startReplay()` has been called, and a fetch needs a `scripts.fetch` (otherwise the run is `Unmeasured`). What it does not record, and the other differences from Go, are `DIVERGENCES.md` H3.

## 5. Known limits

Each is recorded, with the test that holds it, in [`packages/cleat-ts/DIVERGENCES.md`](../../packages/cleat-ts/DIVERGENCES.md).

- **Every host call is bound or deliberately unbound; none is pending; the last, `cleat_wait_for_event_resumable`, was bound by the TypeScript half of cleat#4539** (cleat#3827; checked 2026-12-03). Three are deliberately unbound (four until cleat#4108 removed `cleat_register_query_handler`), each with a `permanent:` reason in `packages/cleat-ts/host-calls.json`: `cleat_poll_work` and `cleat_complete` (the worker's own handshake) and `cleat_interrupt_requested` (polled by the plugin itself, never by a workflow). `TestEveryHostCallIsBoundOrListed` reads that file and `host-calls.d/*.json` and fails when a call is in neither list, so a host call added later without a binding turns it red. Re-derive it, reading both files: `python3 -c "import json,glob;u={n:str(r) for f in ['packages/cleat-ts/host-calls.json']+glob.glob('packages/cleat-ts/host-calls.d/*.json') for n,r in json.load(open(f)).get('unbound',{}).items()};print(len(u),'unbound; pending:',[n for n,r in u.items() if r.startswith('pending:')])"` should print `3 unbound; pending: []`.
- **`continueAsNew` with `options.version` starts the next run on that version, or fails the run** if it is not deployed (cleat#4041). It never continues on the current version instead. `ctx.continueAsNew` resolves once the host accepts it, as Go's and Python's calls return (cleat#5212): the run is over from then on, so what follows runs only until the next call the host refuses, and the workflow's defers run when the body returns. Treat the call like a `return`.
- **A synchronous `ctx.fetch` throws a plain `Error`, not a `CleatError`**, which differs from the other bindings (a synchronous call cannot get the class).
- **A killed workflow's `ctx.defer` cleanup runs, except when ONE native operation is longer than the kill reserve by itself** (D1, cleat#3922, cleat#4053, cleat#4182). The host asks the guest to stop through an interrupt poll before its hard limit, so the drain runs, including for a loop of long native operations such as `"x".repeat(1_000_000)` or `JSON.parse` of a large payload (including dropping the result). A single native call that costs more than the reserve (32M fuel at most, 120 ms at least) and has no poll inside it can still reach the hard trap, and its defers are lost. Do not hand one giant input to one native call.
- **A cancelled one runs its cleanup too, on a different path.** Cancelling a *suspended* workflow that registered a defer makes the worker run the cleanup, asserted
  through the worker's own outbound calls (`TestTypeScriptDeferSegmentRunsOnARealWorker`). The two paths differ, and which one
  your workflow takes depends on how it stops.
- **A defer body that suspends (a sleep, say) ends the workflow's own drain for that segment, and the wake finishes it and then the older bodies.** In a host-run drain, the older bodies run at once, but the suspending body's work after its wait does not, and a `finally` around that wait now runs, with its service calls refused (ABI.md §2.10c; D2). Do not wait (sleep, await a signal, a child or a promise) in such a `finally` or `catch`: that wait never completes, and it stalls a host-run drain. This holds for the ordinary call path only: a body suspending through an update dispatch still stalls a host drain. A `continueAsNew` or a `defer` inside a defer body is refused before any host call (cleat#5212).
- **No timers, no `crypto`** (rows 4-5): `ReferenceError`, loud. **`TextEncoder`/`TextDecoder` are UTF-8 only** (rows 3, 7, 8): a `TextDecoder` for another encoding throws `RangeError`, and `TextDecoderStream`/`TextEncoderStream` are undefined.
- **Local time is UTC** (row 6).
- **Silent divergences from Node are the dangerous kind, and the list is not closed.** Row 1 (`Date` setters given a non-finite
  argument) is fixed and held by a 631-case comparison against Node. Row 2 (`URL`) is fixed **only for what the shim can answer
  exactly**: an IPv6 host, an internationalised host or a `file:` URL makes it throw, and a catch-all that swallows the throw, as
  zod's `z.url()` does, still reads a valid URL as invalid (cleat#3898). The list covers what was looked at: four npm packages,
  27 cases. There may be more.

## 6. Deploy it and run it for real

A worker runs the built `.wasm` like any other workflow module. Put the module where the worker will find it:

```bash
cleatctl -driver mysql -db "$CLEAT_DATABASE_URL" deploy workflow <name> <module.wasm>   # or postgres, or mssql
```

That works on PostgreSQL, MySQL and SQL Server. `-driver` and `-db` are global flags and go before the subcommand; `-driver` is
inferred from the shape of the database URL when you leave it out, and passing it is clearer. `deploy-workflow --driver
postgres|mysql|mssql --db <dsn> <name> <module.wasm>` is the standalone equivalent. `cleatctl deploy plugin` works on all three too
(cleat#4005; it was PostgreSQL-only before). The full how-to, including the version and plugin checks, is
[deploy-workflows](../how-to/deploy-workflows.md).

`TestTypeScriptRunsAllThreeSuspensionsOnARealWorker`, `TestTypeScriptRunSurvivesAKillInTheMiddleOfExecution` and
`TestTypeScriptDeferSegmentRunsOnARealWorker` in `tests/typescript/` do this on a real worker, and the TypeScript CI jobs run them
against PostgreSQL, MySQL and SQL Server. On MySQL and SQL Server they deploy through `deploy-workflow`, so that command is exercised by CI
on those databases. `cleatctl deploy workflow` on them was measured by cleat#4004's own tests, not by these jobs. `CLEAT_TS_DIALECT` (cleat#3992) selects the database when you run them yourself.
