# What a build records about plugin operations, and the smallest check for a misspelt one (measured)

Refs #5321. Measured 2026-12-27 at `develop` `bad042988`, except the Markdown table in section 3, which was measured at this branch's head (it counts this file among the 316 `.md` files; the base has 315). **No behaviour change**: this file is the whole change.

Every row ends in one of three labels. **READ**: taken from the code at that `file:line`; it says what the code does, not
what a run did. **MEASURED**: a command was run at the base above; the command is given (Appendices A and B hold the
scripts). **UNMEASURED**: not run, with what would run it. A *plugin operation* here is the second argument of a plugin
call (`PluginCall(plugin, function, input)`), the name a plugin registers with `FuncOptions{Name: ...}`.

## Summary

1. **No SDK records an operation.** `cleat.metadata` carries `plugin_deps` (plugin name to `"*"`) and
   `plugin_deps_unknown` (call sites whose plugin name was unreadable), and nothing else about a call
   (`wasm/metadata.go:25`, `:32`). All six builds read the plugin argument only (argument 0; for Go, the index
   `PluginParamIndex` returns, which is 1 for `cleat.PluginCallTyped`) (READ, table 1).
2. **Nothing catches a misspelt operation before run time.** The issue's correction comment says it "is still caught
   only by `cmd/cleat-plugin-verify`". That tool checks plugin **names** only: it extracts one string per call and
   reports one code, `P001 Unknown plugin` (`cmd/cleat-plugin-verify/main.go:534`, `:517`). A misspelt operation on a
   real plugin fails in the worker, when the call runs (`engine/plugins.go:712`, streams `:937`) (READ).
3. **The operation is a literal at almost every site the counter found.** 48 of 63 plugin call sites in `examples/` and
   `tests/` (76%) pass both the plugin and the operation as string literals, and **no site in those two roots passes a literal plugin
   with a non-literal operation** (MEASURED, section 3). 49 of the 63 have a literal operation (the 48 plus one
   site with a run-time plugin and a literal operation). The sample is test-heavy; the rate for real user code is
   UNMEASURED.
4. **The documentation holds real misspelt operations.** Of 25 two-literal plugin calls in tracked `.md` files, 5
   name a built-in plugin with an operation it does not register (`llm` with `complete`, `complete_stream`,
   `Generate`), and 3 name a plugin that is not a built-in (MEASURED, section 3). A user who copies one has the defect.
5. **13 of the 14 plugins that register operations have no machine-readable operation list.** The operations live in Go
   code that runs when a worker starts. One built-in plugin, `llm`, has a `plugin.json`; the registry table holds
   plugin names only (section 4).
6. **Smallest candidate (A): a build-time, warn-only check against a checked-in catalog of the built-in plugins'
   operations**, pinned to the registration code by a drift test. It covers literal sites in all six SDKs, does not
   depend on Go source at user build time, and has real costs the table in section 6 names: the Python build
   cannot import a Go catalog, and a catalog is a second copy that can be older than the worker (UNMEASURED cost,
   no line count claimed).

## 1. What `cleat.metadata` records, per SDK

The fields are `PluginDeps` and `PluginDepsUnknown` (`wasm/metadata.go:25`, `:32`). A non-empty `plugin_deps_unknown`
is read by nothing that refuses a deploy (`docs/how-to/deploy-workflows.md:296`). MEASURED, tree-wide:
`git grep -n PluginDepsUnknown -- '*.go' ':!*_test.go'` has no hit in `engine/` or `cmd/cleat-worker/`; outside the
three assignment sites (`cmd/cleat/build_metadata.go:54`, `cmd/cleat/main.go:679`, `cmd/cleat-ts-meta/main.go:47`)
the readers are `cmd/cleat/deploy_target.go:539` and `cmd/cleat/deploy_target_direct.go:432`, which print a `Warning:` line and
continue, and `cmd/cleat/main.go:2115`, which renders the list in `deploy` output (READ).

| SDK | recorded | from which code | call shapes covered | operation read? | where the operation sits (signature) |
|---|---|---|---|---|---|
| Go | names + unknown | type checker: `PluginCallSite` (`internal/analyzer/plugin_target.go:85`), collected at `wasm/usage.go:631-676`, stamped by `derivePluginDeps` (`cmd/cleat/main.go:2063`, called `:671`, stored `:678-679`) | any method of `cleat.HostCalls` with a parameter named `plugin` or `pluginName` (`internal/analyzer/plugin_target.go:44`, so there is no method list to fall behind), a `PluginCaller` method read through `PluginTarget` (`internal/analyzer/plugin_target.go:221`), and `cleat.PluginCallTyped`; `NewPluginFunc` itself is excluded (`internal/analyzer/plugin_target.go:114`) | **No**: `argSite` (`internal/analyzer/plugin_target.go:128`) reads only the index `PluginParamIndex` (`internal/analyzer/plugin_target.go:47`) returns | `PluginCall(pluginName, functionName, inputJSON)` interface `cleat/runtime.go:93`, implementation `:1375`; `PluginCallTyped(h, plugin, function, request)` `cleat/plugin.go:48` |
| Python | names + unknown | `ast`: `visit_Call` (`python-sdk/scripts/stamp_metadata.py:291`); `PLUGIN_METHODS` (`python-sdk/scripts/stamp_metadata.py:212`, five methods); run by `build_wasm.py` (`stamp_script`, `python-sdk/scripts/build_wasm.py:72`, `:79`) | `x.plugin_call`, `plugin_call_streaming`, `plugin_call_typed`, `wait_for_event`, `wait_for_event_ms`; any other mention is unknown (`second_reading`) | **No**: `node.args[0]`, else keyword `plugin_name` or `plugin` (`python-sdk/scripts/stamp_metadata.py:296-300`) | `plugin_call(plugin_name, function_name, input)` `python-sdk/cleat_sdk/host_calls.py:3703`; `wait_for_event(plugin, function, ...)` `:2800`, `wait_for_event_ms` `:2860` |
| TypeScript | names + unknown | `scanTS` (`cmd/cleat-ts-meta/plugin_deps.go:26`, called `cmd/cleat-ts-meta/main.go:41-48`) into `plugindeps.ScanCode`; the binary runs as `go run ./cmd/cleat-ts-meta` (`packages/cleat-ts/build.sh:187`) | `pluginCall`, `pluginCallStreaming`, `waitForEvent` (`internal/plugindeps/plugindeps.go:93`) | **No**: `ScanCode` cuts the first argument at the first top-level `,` (`firstArgEnd`, `:214`) | `pluginCall(plugin, func, input)` `packages/cleat-ts/groups/plugins.ts:63`; `waitForEvent(plugin, func, signalNames, opts)` `:123` |
| Rust | names + unknown | `scanRustPluginDeps` (`cmd/cleat/plugin_deps_scan.go:58`), wired `cmd/cleat/build_rust.go:135` | seven of the eleven names (`internal/plugindeps/plugindeps.go:93`) are `.method(` calls and are read; the other four, the free `coded_*` functions (`coded_plugin_call`, `coded_plugin_call_streaming`, `coded_wait_for_event`, `coded_wait_for_event_resumable`), have no `.` receiver, so `callRE` (`:124`) does not read them and the loose reading reports them as unknown, not as names; the `Plugins` wrapper is reported unknown (`wrapperRE`, `:116`) | **No** (same `ScanCode`) | `plugin_call(plugin_name, function_name, input_json)` `crates/cleat-sdk/src/host_calls.rs:1860`; free `coded_plugin_call` `:847` |
| Java | names + unknown | `scanJavaPluginDeps` (`cmd/cleat/plugin_deps_scan.go:71`), wired `cmd/cleat/build_java.go:235` | six methods; `new Plugins(` is unknown | **No** | `pluginCall(String pluginName, String functionName, String inputJson)` `crates/cleat-java/src/main/java/cleat/HostCalls.java:2027` |
| C# | names + unknown | `scanCSharpPluginDeps` (`cmd/cleat/plugin_deps_scan.go:87`), wired `cmd/cleat/build_csharp.go:234` | four methods; a named argument is read only as `pluginName:` (`namedArg`, `internal/plugindeps/plugindeps.go:133`) | **No** | `PluginCall(string pluginName, string functionName, string inputJson)` `packages/cleat-csharp/src/Bindings/HostCalls.H.cs:33`; `WaitForEvent` `packages/cleat-csharp/src/Bindings/HostCalls.Wait.cs:34` |

All rows READ. Two claims behind them were also checked as a set:

- **The operation is argument 1 in every listed method.** MEASURED, `2026-12-27`: a regex over the declarations printed the first two parameters of every method
  in the Rust (11), Java (6) and Python (5) lists, and each reads `plugin, function` in that order (a throwaway regex, not saved; re-derive by reading the signatures at the
  cited lines); C# was read from the four signatures (`packages/cleat-csharp/src/Bindings/HostCalls.H.cs:33`, `:99`; `packages/cleat-csharp/src/Bindings/HostCalls.Wait.cs:34`, `:64`), and
  TypeScript from `packages/cleat-ts/groups/plugins.ts:63`, `:74`, `:123`.
- **A shape the strict reading misses is reported, not dropped.** `callRE` needs a `.` before the method name
  (`internal/plugindeps/plugindeps.go:124`), so a free call such as Rust `coded_plugin_call(...)` is not read as a call; the loose reading
  (`looseRE`, `:125`, used in `ScanCode` `:168`) lists it as "referenced but not read as a call", an unknown. That
  function is `#[doc(hidden)]` (`crates/cleat-sdk/src/host_calls.rs:846`). The method lists are pinned to the SDK
  source by `TestPluginMethodTablesMatchTheSDK` (`cmd/cleat/plugin_deps_scan_test.go:227`) and, for Python,
  `test_plugin_methods_match_host_calls` (`python-sdk/tests/test_plugin_deps_scan.py:237`). I did not run either
  (UNMEASURED: `go test ./cmd/cleat -run TestPluginMethodTablesMatchTheSDK -count=1 -v | grep -c '^=== RUN'`, and read the
  count first).

### Typed wrappers

A wrapper names the plugin and the operation inside the SDK, so user code cannot misspell the operation. The SDK's own
definitions can, and they are literals.

| SDK | wrapper (READ) | what the build does with a use of it |
|---|---|---|
| Go | `cleat/pluginclients/{auditlog,email,notifications,webhookingest}`; each `var X = cleat.NewPluginFunc[...]("plugin", "op")`, e.g. `cleat/pluginclients/auditlog/client.go:20`; `NewPluginFunc` is `cleat/plugin_caller.go:41` | the plugin name is resolved by `PluginTarget` (`internal/analyzer/plugin_target.go:239`); the operation string is not read |
| Python | `Plugins` `python-sdk/cleat_sdk/plugins.py:423` | reported unknown (`python-sdk/scripts/stamp_metadata.py:365-372`) |
| Rust | `Plugins` `crates/cleat-sdk/src/plugins.rs:167` | reported unknown (`wrapperRE`) |
| Java | `Plugins` `crates/cleat-java/src/main/java/cleat/Plugins.java:54` | reported unknown (`wrapperRE`) |
| TypeScript, C# | none found: `git grep -n 'class Plugins' packages/cleat-ts packages/cleat-csharp python-sdk` has one hit, the Python class above (MEASURED) | not applicable |

**MEASURED**, the wrappers' own literals against the registered set (section 4, Appendix B, whole tree): of the pairs the
counter finds in `crates/cleat-sdk/src/plugins.rs` (19) and `crates/cleat-java/src/main/java/cleat/Plugins.java` (19),
none is a built-in plugin with an unregistered operation. Python's wrapper reaches its calls through a helper the counter
does not read, so it was measured separately: all 20 uses of `self._call(` in `python-sdk/cleat_sdk/plugins.py` have the
form `self._call(self._h, "<plugin>", "<operation>", ...)` (regex `self\._call\(\s*self\._h,\s*"([^"]+)",\s*"([^"]+)"` finds
20 of 20), and none names an unregistered operation of a built-in plugin. Go's four `pluginclients` packages hold 6
`NewPluginFunc` literals (per-file counts 1, 3, 1, 1 from `git grep -c 'cleat.NewPluginFunc\[' -- cleat/pluginclients ':!*_test.go'`), each of whose
operation is in the section 4 table (READ: auditlog `record_event`, email `check_status`/`send`/`send_template`,
notifications `send_webhook`, webhookingest `await_webhook`).

## 2. What deploy and worker check today (READ)

Two gates, neither sees an operation:

| gate | where | compares |
|---|---|---|
| plugin dependencies | `engine.EnforcePluginDeps` (`engine/plugin_deps_check.go:179`), `CheckPluginDeps` (`engine/plugin_deps_check.go:100`; semantics `engine/plugin_deps_check.go:1-11`). Four call sites (MEASURED: `git grep -n 'EnforcePluginDeps(' -- '*.go' ':!*_test.go'`): the worker's `cmd/cleat-worker/plugin_deps_gate.go:46`, reached from the definition POST by `refusePluginDeps` (`cmd/cleat-worker/server.go:3874`); `cmd/cleat/deploy_target.go:739` (`cleat deploy`, direct path); `cmd/cleatctl/deploy.go:381`; `cmd/deploy-workflow/main.go:249` | plugin **names** (binary and row) against `admin.registered_plugins` |
| capability admission | `engine/capability_admission.go:1-14` | a module's required `call.*` ids against the pool's capability record; it cites the gate above as its precedent |

The claiming worker checks its own loaded plugins and their versions again at claim time (`pluginDepProblems`,
`cmd/cleat-worker/setup.go:10747`): names and versions, not operations. `cleat deploy` prints the recorded names
(`cmd/cleat/main.go:1279`) and has `--allow-missing-plugins` (`:1214`).

**`cmd/cleat-plugin-verify` (READ):** it parses Go source (`go/parser`; `scanWorkflowFile`, `cmd/cleat-plugin-verify/main.go:449`). Plugin names come from
each plugin directory's Go (`scanPlugins` `cmd/cleat-plugin-verify/main.go:201`, `extractPluginName` `cmd/cleat-plugin-verify/main.go:229`). For each call it takes one string,
`extractStringArg(ce, 0)` or an offset by method table (`cmd/cleat-plugin-verify/main.go:534`), and reports `P001 Unknown plugin %q` with a nearest-name
suggestion (`bestMatch` `cmd/cleat-plugin-verify/main.go:555`). The word "operation" or a function name is not read anywhere in it
(MEASURED: `grep -n -i 'operation\|functionName\|function name' cmd/cleat-plugin-verify/main.go` prints nothing). It is run by no workflow
and by neither `cleat build` nor `cleat deploy`: `git grep -n plugin-verify .github` has no hit (MEASURED), and outside
prose the only references are `Makefile:201`, `Makefile:235`, `Makefile:244`.

**At run time (READ):** `engine/plugins.go:712` fails the call with "plugin function X/Y not registered. Check that the
plugin is deployed and its version satisfies the workflow's plugin_deps."; a stream does the same at `:937`. A test
pins the text: `engine/a_plugin_call_behaves_as_recorded_before_the_dispatcher_test.go:319` (`p/nope`). It is a failed
call inside a run, not a refused deploy. The end-to-end run against a real worker is UNMEASURED (needs a worker and a
database).

## 3. Is the operation a literal? Call-site counts (MEASURED)

Command (Appendix A, at the repo root, tracked files only):
`python3 -I count.py examples` and `python3 -I count.py tests`. It matches the SDK's plugin-call method names (section 1's
lists, plus Go `NewPluginFunc`), splits the arguments with a balanced-bracket scan, and classifies argument 0 and 1.
Rows it prints are excluded by name below, not dropped silently.

| SDK | root | both literal | plugin literal, operation not | plugin not literal | excluded (false positive) |
|---|---|---:|---:|---:|---|
| Go | `examples/` | 2 | 0 | 0 | 3 comments: `examples/ai-agent-platform/agent.go:55`, `examples/ai-agent-platform/backend/main.go:92`, `examples/order-lifecycle/order.go:447` |
| Go | `tests/` | 21 | 0 | 3 | 2 format strings: `tests/plugin-harness/cleattest_plugin_test.go:156`, `:184` |
| Python | `examples/` | 0 | 0 | 0 | |
| Python | `tests/` | 1 | 0 | 3 | |
| TypeScript | `examples/` | 0 | 0 | 0 | |
| TypeScript | `tests/` | 13 | 0 | 2 | |
| Rust | `examples/` | 2 | 0 | 1 | |
| Rust | `tests/` | 4 | 0 | 3 | |
| Java | `examples/` | 1 | 0 | 0 | |
| Java | `tests/` | 4 | 0 | 3 | |
| C# | both | 0 | 0 | 0 | |
| **all** | | **48** | **0** | **15** | 5 |

Total 63 real sites (48 + 15); the counter printed 68 rows (63 + 5 excluded). An earlier hand count in the task notes said
"67 / 50"; it counted two comment rows as literal Go sites and two format-string rows as non-literal, and is superseded by this table.

- **The 15 non-literal sites** are all harness code that takes the plugin from input on purpose: the five script guests in
  `tests/hostcalls/testdata/guests/{go,java,python,rust,typescript}` (10 sites), the four plugin-harness workflows
  (`tests/plugin-harness/cleattest_plugin_test.go:154`, `tests/plugin-harness/testdata/javaworkflow/src/main/java/com/cleat/example/PluginHarnessWorkflow.java:140`,
  `tests/plugin-harness/testdata/pythonworkflow/plugin_harness_workflow.py:20`, `tests/plugin-harness/testdata/rustworkflow/src/lib.rs:13`), and one example reading the
  plugin from workflow input (`examples/rust-workflow/src/lib.rs:478`, `&input.plugin`) (READ, from the printed rows).
- **C#**: 5 tracked `.cs` files under the two roots and 0 call sites (MEASURED:
  `git ls-files examples tests | grep -c '\.cs$'` prints 5). The one C# site with two literals in the whole tree is
  `packages/cleat-csharp/conformance/GroupDispatch.cs:31` (MEASURED:
  `git grep -nE '\.(PluginCall|PluginCallStreaming|WaitForEvent|WaitForEventMs)\("' -- '*.cs'` has one hit).
- **Typed-wrapper uses leave no string site** in `examples/order-lifecycle` and `examples/b2b-saas-control-plane` (Go
  `pluginclients`, e.g. `examples/b2b-saas-control-plane/provision.go:204`, `auditlog.RecordEvent.Call`, and `:218`, `email.Send.Call`); the counter cannot see them (READ of the counter's method list). They are the reason 63 is a count of
  string sites, not of plugin calls.
- **Real user code is UNMEASURED.** 57 of the 63 sites are under `tests/`, mostly harness fixtures. The documentation is
  the nearest stand-in for user code and is measured next.

**Documentation snippets (MEASURED).** An earlier draft of this section said `python3 -I count.py docs` prints no row, so no
documentation snippet adds to the sample. That was wrong, and the check could not have said otherwise: `count.py` reads
only code files (`.go .py .ts .js .rs .java .cs`), and `docs/` holds Markdown only. The measurement that answers the question
is the same counter pointed at Markdown: `countmd.py` is `count.py` with its `for lang, (ms, exts) in M.items():` line replaced
by `for lang, (ms, exts) in [('md', (sorted({m for v in M.values() for m in v[0]}), {'.md'}))]:` (every SDK's method names,
`.md` files only), **and with its `COMMENT` rule turned off**: the line `cls = 'COMMENT' if text.startswith(('//', '#', '*', '/*')) else k`
becomes `cls = k`. That rule is for code, where those prefixes start a comment; in Markdown `*` starts emphasis or a bullet and `#` a heading,
so the rule dropped a real call (`docs/design/wait-for-event-update-delivery-spike.md:22`, a line beginning `**Shape.**`) from the counts an earlier
draft published (24 and 2, where this table says 25 and 3). It is run as
`python3 -I countmd.py . | grep -v '^docs/design/plugin-operation-names-measured.md:' > rows-md.txt`, then joined with `python3 -I ops.py rows-md.txt`.
It reads fenced code and prose alike, and it reads this file too, which quotes call syntax, so its row count moves with every edit of it; the `grep -v` is the
exclusion, and without it the join counts this file's both-literal quotations as extra non-built-in plugins (the unfiltered output at this commit was
27 both-literal rows and 5 non-built-ins, against 25 and 3).

| tracked `.md` files | both-literal rows (this file excluded) | built-in plugin, operation registered | plugin is not a built-in | built-in plugin, operation **not** registered |
|---|---:|---:|---:|---:|
| 316 (`git ls-files '*.md' \| grep -c .`, at this branch's head); 0 `.mdx`, `.rst`, `.adoc` | 25 | 17 | 3 | **5** |

The 5 wrong pairs are real known-positives for any future check, each a built-in plugin with an operation its
registration does not contain (section 4; `llm` registers `chat`, `chat_stream`, `embed`, `list_models`):

| `file:line` | pair |
|---|---|
| `docs/explanation/plugin-system.md:216` | `llm`, `complete` |
| `docs/explanation/plugin-system.md:368` | `llm`, `complete` |
| `docs/explanation/plugin-system.md:371` | `llm`, `complete_stream` (streaming call) |
| `docs/explanation/plugin-system.md:374` | `llm`, `complete` |
| `docs/reference/sdk-api.md:218` | `llm`, `Generate` |

The 3 whose plugin is not a built-in are `packages/cleat-csharp/README.md:89` (`notify`, `send`),
`python-sdk/README.md:171` (`logger`, `send`) and `docs/design/wait-for-event-update-delivery-spike.md:22` (`claimplug`, `claim`, the fixture plugin that document names). They may be placeholders for a third-party plugin; whether each is meant as one is
a judgment this file does not make, and the registry cannot say (no `plugins/` directory registers any of the three names). The
other 19 rows (this file excluded; the unfiltered output at this commit has 30, 11 of them this file's) are not both-literal calls: parameter lists with placeholder
names (`plugin`, `function`, `pluginName`, `String pluginName`), two Go host-function signatures
(`docs/explanation/wasm-compilation.md:295`, `:298`), and one prose mention with unquoted names
(`docs/design/wait-for-event-update-delivery-spike.md:50`). Read from the printed rows, `awk -F'\t' '$6=="plugin-nonliteral"'`. Negative control:
the 17 correct pairs (`audit-log`/`record_event`, `kvstore`/`put`, `webhook-ingest`/`await_webhook` and others) are not reported.
A narrower grep, `git grep -nE '\.(PluginCall|pluginCall|plugin_call|WaitForEvent|waitForEvent|wait_for_event)\("[^"]+", *"[^"]+"' -- '*.md'`,
finds 20 (it needs a `.` before the name, omits the streaming method, and reads one line, so a call whose arguments sit on the next line is
missed); the counter's 25 are those 20 plus `docs/explanation/plugin-system.md:371` and `:374`, `docs/how-to/wait-for-a-webhook.md:111` (split
over two lines), `python-sdk/README.md:171` and `docs/design/wait-for-event-update-delivery-spike.md:22` (no `.` before the name)
(MEASURED, `comm` over the two `file:line` lists).

**What that changes.** The earlier reading, that no misspelt operation exists to test against, is true of code and false of
documents. A document is also a place a misspelling comes from: a user who copies one of the five lines into a workflow
has the defect this issue is about. Candidate A would flag it at that user's build, and would not flag the document, which is not
built. A check on the documents themselves (the same catalog run over Markdown in CI) is a separate possibility and UNMEASURED
here. Fixing the five lines is out of scope of this change (it adds one file).

**The join, and the claim "no misspelt operation exists today" (MEASURED).** Appendix B joins each both-literal row to
the registered operations of section 4: `python3 -I ops.py rows-examples.txt rows-tests.txt`.

| set | built-in plugin, operation registered | plugin is not a built-in | built-in plugin, operation **not** registered |
|---|---:|---:|---:|
| `examples/` + `tests/` (48 rows) | 32 | 16 | **0** |
| whole tree, `python3 -I count.py .` (226 rows) | 115 | 99 | **12** |

The 16 are fixture names, not built-ins: `demo`, `claimplug` and the placeholders `p`/`f`
(`examples/rust-all-host-calls/src/lib.rs:124-125`; `tests/typescript/testdata/workflows/plugins.ts`, `update_wait_for_event.ts`;
`examples/saga-java-port/src/main/java/com/cleat/saga/MoneyTransfer.java:456`). **So there is no misspelt operation in
`examples/` or `tests/` by this pattern**, and the premise for the check's test is that it must be given one: plant
`kvstore` / `putt`. Known-positive run: a row `"kvstore" "putt"` fed to Appendix B is reported `NOT REGISTERED`; the
real rows alone report none.

The twelve whole-tree rows are not misspellings; each is a test or fixture that uses a built-in plugin's name with an
arbitrary operation on purpose: `cleat/cleattest/cleattest_primitives_test.go:805`, `:813`, `:833` (`event-triggers`, `poll`, a
mock), `cleat/cleattest/cleattest_test.go:262` (`other_function`, an expected failure),
`cmd/cleat-ts-meta/testdata/fileset/src/helper.ts:1`, `cmd/cleat/plugin_deps_scan_test.go:66-67`, and
`python-sdk/tests/test_plugin_deps_scan.py:48`, `:71`, `:96`, `:178`, `:204` (scanner fixtures). That is **12 of 127**
built-in-named whole-tree pairs: it sizes the false-positive class "a test double or fixture reusing a built-in
plugin's name" (section 6). Whether `cleat build` reads such files: READ for Java (`src/main` only, "src/test is not packaged",
`cmd/cleat/plugin_deps_scan.go:69-77`) and Rust (`src` minus `src/bin`, and `#[cfg(test)]` items removed, `:56-66`), so a fixture
under a Java test tree or a Rust test module is not scanned; UNMEASURED for Go (whether the analyzer loads `_test.go`), C# and TypeScript
(`walkFiles` and their file sets, `cmd/cleat/plugin_deps_scan.go:35`).

## 4. Where each plugin's operations are declared (MEASURED)

One mechanism for every plugin: `RegisterHostFunctions(scope plugin.FuncRegistry)` (`plugin/plugin.go:819`) calling
`scope.Register`, `plugin.RegisterTyped` or `RegisterStream` with `plugin.FuncOptions{Name: "<op>"}`
(`plugin/plugin.go:835`). It is Go code that runs when a worker starts; there is no data file behind it.
The plugin's name (not its directory name) is the `Name:` of `plugin.Register(plugin.PluginInfo{...})`.

**Two derivations, which can disagree** (Appendix B): (a) a multi-line regex for `FuncOptions{` ... `Name: "<op>"` over
tracked non-test `plugins/**/*.go`; (b) per directory, a count of `scope.Register(`, `RegisterTyped(scope`, `RegisterStream(`
sites in the same files. Result at `bad042988`: **24 plugin directories, 14 register operations, 27 operations in all,
and (a) and (b) agree on every directory.** The full listing `git grep -n 'FuncOptions{' -- 'plugins/*.go' ':!*_test.go'`
has 27 lines, equal to the total, and every `Name:` is a string literal (no `NON-LITERAL` row). Outside `plugins/` the
listing `git grep -n 'FuncOptions{' -- '*.go' ':!plugins' ':!*_test.go'` (MEASURED; without the `'*.go'` and `':!*_test.go'` it also returns test and
documentation hits) finds only the generators and their fixtures: `cmd/cleat-gen/pluginclient.go:20`, `:306`, `:312`, the three `cmd/cleat-gen/testdata/pluginclient/` fixtures, and `internal/plugingen/go.go:272`, `:274`.

| plugin (registered name) | directory under `plugins/` | operations, each at `file:line` |
|---|---|---|
| `audit-log` | `auditlog` | `record_event` `plugins/auditlog/host_functions.go:77` |
| `blobstore` | `blobstore` | `put` `plugins/blobstore/host_functions.go:43`; `get` `plugins/blobstore/host_functions.go:49` |
| `email-notify` | `email` | `send` `plugins/email/host_functions.go:25`; `send_template` `plugins/email/host_functions.go:28`; `check_status` `plugins/email/host_functions.go:31` |
| `eventstore` | `eventstore` | `read` `plugins/eventstore/host_functions.go:72`; `append` `plugins/eventstore/host_functions.go:77` |
| `event-triggers` | `eventtriggers` | `await_event` `plugins/eventtriggers/host_functions.go:19` |
| `feature-flags` | `featureflags` | `evaluate_flag` `plugins/featureflags/host_functions.go:21` |
| `kafka-connect` | `kafkaconnect` | `produce` `plugins/kafkaconnect/host_functions.go:22` |
| `kvstore` | `kvstore` | `get` `plugins/kvstore/host_functions.go:71`; `list` `plugins/kvstore/host_functions.go:76`; `put` `plugins/kvstore/host_functions.go:81`; `delete` `plugins/kvstore/host_functions.go:86` |
| `llm` | `llm` | `chat` `plugins/llm/host_functions.go:20`; `chat_stream` `plugins/llm/host_functions.go:32`; `embed` `plugins/llm/host_functions.go:39`; `list_models` `plugins/llm/host_functions.go:56` |
| `notifications` | `notifications` | `send_webhook` `plugins/notifications/host_functions.go:26` |
| `pagerduty-alert` | `pagerdutyalert` | `trigger_incident` `plugins/pagerdutyalert/host_functions.go:22`; `resolve_incident` `plugins/pagerdutyalert/host_functions.go:25` |
| `pgvector` | `pgvector` | `search` `plugins/pgvector/host_functions.go:23`; `upsert` `plugins/pgvector/host_functions.go:33`; `delete` `plugins/pgvector/host_functions.go:47` |
| `slack-notify` | `slacknotify` | `send_message` `plugins/slacknotify/host_functions.go:23` |
| `webhook-ingest` | `webhookingest` | `await_webhook` `plugins/webhookingest/host_functions.go:23` |

**Registering no operation:** `dag`, `datadogexport`, `jobqueue`, `oauthprovider`, `plugintest`, `ratelimiter`,
`scheduledbackup`, `scheduler`, `tenantlifecycle`, `tenantquota` (10 directories). MEASURED: nine of them have no
`RegisterHostFunctions` in non-test code (`git grep -n RegisterHostFunctions -- 'plugins/<dir>/*.go' ':!*_test.go'`);
`scheduler` defines one that registers nothing (`plugins/scheduler/host_functions.go:12`, documented as a no-op).
Whether a call to one of these should be flagged is a policy
choice for the catalog, not something the registration code answers.

(The task notes said "14 plugins register 29 operations" and listed 9 operation-less directories in one place and 10 in
another. The 14 rows sum to 27 and there are 10; those figures are corrected here.)

**Machine-readable lists that exist, and their reach (READ unless stated):**

- `plugins/llm/plugin.json`: `host_functions` = `chat`, `chat_stream`, `embed`, `list_models` (MEASURED: read with `json`,
  equal to the `llm` row above). It is kept equal to the registration by `TestManifestTypesMatchGoStructs`
  (`plugins/llm/manifest_type_parity_test.go:77`), which runs the real `RegisterHostFunctions`. **It is the only built-in
  plugin manifest**; the only other `plugin.json` in the tree is `examples/third-party-plugin/plugin.json` (`greet`, `reverse`)
  (MEASURED: `git ls-files '*plugin.json'`).
- The schema is `plugin/manifest.go:24` (`HostFunctions`); `plugin.LoadManifest` is used by `cmd/cleat-gen-plugin/main.go:28`
  and `cmd/cleat/plugin_cmd.go:75`.
- `plugins/index.yaml`: names, versions, descriptions; no operations (MEASURED: `grep -c 'functions\|operations' plugins/index.yaml` prints 0).
- **The repo disagrees with itself about the manifest.** `cmd/cleat-gen/pluginclient.go:9` says the source of truth is the
  compiler-checked registration, "never a hand-maintained plugin.json" (cleat#2656 records a drift);
  `docs/contributor/plugins/plugin-migration-guide.md:43` says "The manifest is the source of truth for all SDKs".
- **Stored registry:** `admin.registered_plugins` has `plugin_name`, `first_seen_at`, `last_seen_at` only
  (`migrations/postgres/008_registered_plugins.sql:25`; the same file name exists under `migrations/mysql` and
  `migrations/mssql`). `plugin.PluginInfo` (`plugin/plugin.go:123`) has no operation field, and `/api/plugins`
  returns that descriptor plus health (`PluginStatusWire`, `cmd/cleat-worker/wire_core.go:188`). **A deploy has nothing
  to read an operation from in the database today.**

**So: 13 of the 14 operation-registering plugins have no machine-readable operation list** (every plugin except `llm`).

## 5. What an operation check needs, per SDK (READ)

The place that finds the call and splits its arguments already exists in each SDK; what is missing is reading the next
argument and somewhere to put it.

| SDK | change | notes |
|---|---|---|
| Go | a `FunctionParamIndex` beside `PluginParamIndex` (`internal/analyzer/plugin_target.go:47`) matching `functionName` or `function`; `argSite` (`internal/analyzer/plugin_target.go:128`) reads it; `PluginSite` gains an operation | `NewPluginFunc("p","f")`: the second string, read where `PluginTarget` resolves `NewPluginFunc` (`internal/analyzer/plugin_target.go:239`) |
| Python | `node.args[1]`, else keyword `function_name` (`plugin_call*`, `python-sdk/cleat_sdk/host_calls.py:3703`) or `function` (`wait_for_event*`, `python-sdk/cleat_sdk/host_calls.py:2803`, `:2863`) | mirrors `_PLUGIN_NAME_KEYWORDS` (`python-sdk/scripts/stamp_metadata.py:220`) |
| Rust, Java, C#, TypeScript | in `ScanCode` (`internal/plugindeps/plugindeps.go:168`): a second `firstArgEnd` from the end of argument 0, `literalName` on it, and a place on `Result` (`internal/plugindeps/plugindeps.go:22`, today `Names` and `Unknown` only) for the pair | C# named argument `functionName:` beside `namedArg` (`:133`); a non-literal operation stays unknown |

**Process boundary.** A Go catalog package reaches `cmd/cleat` (Go, Rust, Java, C#) and `cmd/cleat-ts-meta` (the same
module, run with `go run` from the same tree). It does **not** reach Python: `stamp_metadata.py` is stdlib-only by design
(`python-sdk/scripts/stamp_metadata.py:205-207`), and its failure is non-fatal, so a Python check can be silently absent. The script is not the CLI's: it is
found by `locatePythonBuildScript` (`wasm/build.go:755`) in a checkout's `python-sdk/` or in the **installed `cleat-sdk`
package**, so a CLI and a script from different releases are an ordinary case, not a corner (READ). TypeScript has a milder form of the same
skew: `cleat build` runs `packages/cleat-ts/build.sh` from a toolchain directory it finds (`cmd/cleat/build_ts.go:164`), and that
script runs `go run ./cmd/cleat-ts-meta` from the checkout holding it (`packages/cleat-ts/build.sh:187`, `ROOT` at `:29`), so a catalog compiled
into `cleat-ts-meta` comes from that checkout's release, which can differ from the CLI's (READ; whether it does in practice is UNMEASURED). With a JSON copy of the catalog
read by the script, the Python check needs no new metadata field (the script prints its own warning); with the pairs carried
back to `cmd/cleat`, the stamp or a side file gains them.

A deploy-time check needs the pairs recorded in the artifact: a new `cleat.metadata` field in every SDK, a wire change
(READ: `wasm/metadata.go:25-32` has no place for it).

## 6. Candidates

| | A: build-time, warn-only, built-in catalog | B: deploy-time, against the live registry | C: did-you-mean with no catalog |
|---|---|---|---|
| when it runs | `cleat build` (all six) | beside `EnforcePluginDeps`, so at all four of its call sites (section 2), or the paths it skips admit a misspelt operation | n/a |
| depends on Go source at user build time | no (reads a checked-in catalog) | no | n/a |
| needs | one catalog; one drift test running each plugin's `RegisterHostFunctions` against a recording registry (the shape `registeredNames` already has, `plugins/llm/manifest_type_parity_test.go:54-75`; or the existing extractor `extractFuncOptionsName`, `cmd/cleat-gen/pluginclient.go:309`, which reads a literal `FuncOptions{Name: ...}` from compiler-checked source, but is called only for `RegisterTyped` calls (`:245`), so `scope.Register` and `RegisterStream` sites would need it extended); the argument-1 reads of section 5; for Python a second copy of the catalog (JSON) and a parity test, or the pairs carried back to `cmd/cleat` | workers report `(plugin, operation)` at registration; a metadata field in every SDK; a check at the four call sites. **Storage may need no new table**: `admin.registered_capabilities` exists on three dialects (`migrations/postgres/028_the_pool_records_which_capabilities_a_worker_serves.sql:35`, `migrations/mysql/026_the_pool_records_which_capabilities_a_worker_serves.sql`, `migrations/mssql/043_the_pool_records_which_capabilities_a_worker_serves.sql`), keys on free text `capability_id` (1 to 128 bytes, `validCapabilityRow`, `engine/capability_record.go:106`), and is written at worker registration (`engine/worker_registry.go:161`), so an id such as `plugin.<name>.<op>` fits the column and the writer. **It cannot be reused as it stands, for three reasons (READ):** (1) `RequiredCallIDs` (`engine/capability_required.go:22`) derives ids from the module's import section, and an operation is a string argument, not an import, so the derivation is still a new metadata field in every SDK; (2) every id there is a `call.*` id (`engine/capability_record.go:3`), and the admission check is built around it (`engine/capability_admission.go:1-14`), so a second id family means changing what "met" means; (3) nothing deletes from the table and a served row is never downgraded (`engine/capability_record.go:11`, `:37`), so an operation removed from a plugin stays recorded, a false negative a live registry would not have. The cost is therefore the metadata field and the check, not a migration | a list to compare against: none exists for a third-party plugin, and none is machine-readable for 13 built-ins, so it reduces to A |
| covers | literal sites in six SDKs; typed-wrapper use needs no check | literal sites, **third-party plugins included**, no version skew | |
| cost | UNMEASURED (no line count claimed); no schema or ABI change | UNMEASURED; wire change in every SDK (schema change only if the capability table is not reused) | |
| false positives | see below | a worker that has not yet started with the new operation | |
| false negatives | non-literal sites; plugins outside the catalog (every third-party plugin; the 10 operation-less directories, by policy) | non-literal sites | |

**Recommendation: A**, as a later, separate task. It is the only one that is build-time, needs no schema change, and
needs no Go source at the user's build. **It must warn, not refuse**, for these reasons (each READ or MEASURED above):

1. **CLI and worker version skew.** An operation added to a plugin after the CLI was built reads as misspelt; the other direction reads as fine. (READ; a catalog is a copy.)
2. **A third-party plugin that reuses a built-in's name** with different operations. In one worker this cannot happen: `plugin.Register` panics `plugin %q registered twice` (`plugin/registry.go:24-32`) (READ). It remains possible in a custom worker that does not link the built-in (the worker links them by blank import, `cmd/cleat-worker/main.go:84-108`, with `pgvector` deliberately not linked at the time of that measurement; cleat#3890 linked it), and for a workflow built against the catalog and deployed to such a worker (READ).
3. **Test doubles and fixtures that reuse a built-in name with arbitrary operations**: 12 of 127 built-in-named pairs in the whole tree (section 3).
4. **Python:** the catalog must be a second artefact, and the script that reads it can be from a different release than the CLI (section 5).

The "did you mean" part would be new text, not an existing feature: `cleat-plugin-verify`'s nearest-name search
(`bestMatch`) works on plugin names and is not shared code.

## 7. Not measured

- Real user workflows (section 3). A sample of real user repositories would size the literal rate; the Markdown snippets are the only stand-in measured.
- Documentation fixes and a docs check: the 5 wrong pairs and 2 non-built-in plugin names are listed in section 3, not fixed here.
  Whether code comments and the docs of non-Markdown formats hold more is UNMEASURED.
- Whether `cleat build` scans test files, for Go, C# and TypeScript (section 3).
- The run-time failure end to end, and the cost of B or A in lines: needs a worker and a database, or an implementation.
- Rust's and Java's `Plugins` wrappers beyond the 19 pairs each that the counter reads. (The figure is the counter's; a looser regex
  finds 20 in the Rust wrapper because `("then", "too_large")` at `crates/cleat-sdk/src/plugins.rs:879` is a pair of strings inside a JSON literal, not a plugin call.)
- Dynamic `Name:` in a plugin: none is in the tree today (section 4). A future one would print as a `NON-LITERAL` row in
  Appendix B's derivation (a), and (b) would count it, which is why the full `FuncOptions{` listing is read as well.

## Appendix A. Call-site counter (`count.py`)

Run at the repository root: `python3 -I count.py examples > rows-examples.txt`, `python3 -I count.py tests > rows-tests.txt`,
`python3 -I count.py . > rows-all.txt` (about 2 s). Each row is `file:line TAB lang TAB method TAB arg0 TAB arg1 TAB class`; a
row whose line starts with `//`, `#`, `*` or `/*` is class `COMMENT`. **Limits:** regex-based, so it counts source inside
raw strings and format strings (the two `tests/plugin-harness/cleattest_plugin_test.go:156`, `:184` rows above, and one in `cmd/cleat/tutorial_content_guard_test.go:312`);
it misses wrapper uses; it takes argument 0 and 1 as plugin and operation for every method, so the Go package function
`cleat.PluginCallTyped(h, plugin, function, req)` (`cleat/plugin.go:48`) would read as "plugin not literal" (latent: no
site in `examples` or `tests`, MEASURED `git grep -nE 'cleat\.PluginCallTyped\(' -- examples tests` prints nothing).
Known-positive for a run: `examples/saga-java-port/src/main/java/com/cleat/saga/MoneyTransfer.java:456` (Java, both
literal) and `examples/rust-workflow/src/lib.rs:478` (Rust, plugin not literal) must appear in `rows-examples.txt`.

```python
"""Plugin call-site counter for cleat#5321. Usage: python3 -I count.py [-v] ROOT... (run at the repo root)."""
import re, subprocess, sys, collections

M = {
 'go':  (['PluginCall','PluginCallStreaming','PluginCallTyped','WaitForEvent','NewPluginFunc'], {'.go'}),
 'py':  (['plugin_call','plugin_call_streaming','plugin_call_typed','wait_for_event','wait_for_event_ms'], {'.py'}),
 'ts':  (['pluginCall','pluginCallStreaming','waitForEvent'], {'.ts','.js'}),
 'rs':  (['plugin_call','plugin_call_streaming','plugin_call_typed','plugin_call_streaming_typed','coded_plugin_call',
          'coded_plugin_call_streaming','wait_for_event','wait_for_event_ms','wait_for_event_resumable_ms',
          'coded_wait_for_event','coded_wait_for_event_resumable'], {'.rs'}),
 'java':(['pluginCall','pluginCallStreaming','pluginCallTyped','pluginCallOutcome','waitForEvent','waitForEventMs'], {'.java'}),
 'cs':  (['PluginCall','PluginCallStreaming','WaitForEvent','WaitForEventMs'], {'.cs'}),
}

def split_args(s, i):
    out, d, cur, q = [], 0, '', None
    while i < len(s):
        c = s[i]
        if q:
            cur += c
            if c == '\\': cur += s[i+1]; i += 1
            elif c == q: q = None
        elif c in '"\'`': q = c; cur += c
        elif c in '([{': d += 1; cur += c
        elif c in ')]}':
            if d == 0: out.append(cur.strip()); return out
            d -= 1; cur += c
        elif c == ',' and d == 0: out.append(cur.strip()); cur = ''
        else: cur += c
        i += 1
    return out

LIT = re.compile(r'^(?:\w+\s*:\s*)?(?:"[^"\\]*"|\'[^\'\\]*\'|`[^`$\\]*`)$')
roots = [a for a in sys.argv[1:] if not a.startswith('-')]
files = subprocess.check_output(['git', 'ls-files'] + roots, text=True).split('\n')
tot = collections.defaultdict(collections.Counter)
for f in files:
    if not f: continue
    ext = '.' + f.rsplit('.', 1)[-1] if '.' in f else ''
    for lang, (ms, exts) in M.items():
        if ext not in exts: continue
        try: s = open(f).read()
        except OSError: continue
        for m in re.finditer(r'(?:\.|\b)(' + '|'.join(ms) + r')\s*(?:::<[^()]*>|<[^()]*>|\[[^\]()]*\])?\s*\(', s):
            a = split_args(s, m.end())
            if len(a) < 2: continue
            if re.search(r'(fn|func|def|public|static|void|string|String|Task)\s+$', s[max(0, m.start()-12):m.start()]): continue
            p, o = bool(LIT.match(a[0])), bool(LIT.match(a[1]))
            k = 'both-literal' if p and o else 'plugin-literal,op-nonliteral' if p else 'plugin-nonliteral'
            ln = s[:m.start()].count('\n') + 1
            text = s.split('\n')[ln-1].lstrip()
            cls = 'COMMENT' if text.startswith(('//', '#', '*', '/*')) else k
            tot[(lang, cls)][f] += 1
            print('%s:%d\t%s\t%s\t%s\t%s\t%s' % (f, ln, lang, m.group(1), a[0][:30], a[1][:30], cls))
print('--- totals (lang, class): count')
for (lang, cls), c in sorted(tot.items()): print(lang, cls, sum(c.values()))
```

## Appendix B. Registered operations, and the join (`ops.py`)

`python3 -I ops.py` prints, per plugin directory, the plugin name, derivation (a) `a=`, derivation (b) `b=`, and each
operation with its `file:line`. With row files as arguments it joins their `both-literal` rows to that table.

```python
"""Registered plugin operations, two derivations, and a join against count.py rows.
Usage at the repo root:  python3 -I ops.py              print the operation table
                         python3 -I ops.py ROWS...      join the both-literal rows of count.py outputs against it"""
import re, subprocess, collections, os, sys

files = [f for f in subprocess.check_output(['git', 'ls-files', 'plugins/*.go'], text=True).split('\n')
         if f and not f.endswith('_test.go')]
A = collections.defaultdict(list)   # derivation (a): dir -> [(file, line, op)] from FuncOptions{ ... Name: "op"
B = collections.Counter()           # derivation (b): dir -> registration call sites
names = {}                          # dir -> the plugin's registered name
for f in files:
    d = f.split('/')[1]
    s = open(f).read()
    for m in re.finditer(r'FuncOptions\{', s):
        window = re.sub(r'//[^\n]*', '', s[m.end():m.end() + 1500])
        n = re.search(r'\bName:\s*("([^"]*)"|[^,}\s]+)', window)
        ln = s[:m.start()].count('\n') + 1
        A[d].append((f, ln, n.group(2) if n and n.group(2) is not None else 'NON-LITERAL:' + (n.group(1) if n else 'none')))
    B[d] += len(re.findall(r'\bscope\.Register\(|\bRegisterTyped\(scope|\bRegisterStream\(', s))
    for m in re.finditer(r'plugin\.Register\(\s*plugin\.PluginInfo\{', s):
        nn = re.search(r'\bName:\s*"([^"]+)"', s[m.end():m.end() + 300])
        if nn: names[d] = nn.group(1)
dirs = sorted({f.split('/')[1] for f in files})
reg = {names[d]: {o for _, _, o in A[d]} for d in dirs if A.get(d) and d in names}

if len(sys.argv) == 1:
    for d in dirs:
        ops = A.get(d, [])
        print('%-16s %-16s a=%d b=%d %s' % (d, names.get(d, '-'), len(ops), B[d],
              ' '.join('%s@%s:%d' % (o, f.split('/', 1)[1], l) for f, l, o in ops)))
    print('dirs=%d with-ops=%d total-ops=%d' % (len(dirs), sum(1 for d in dirs if A.get(d)), sum(len(A[d]) for d in dirs)))
    print('derivations disagree on:', [d for d in dirs if len(A.get(d, [])) != B[d]])
else:
    c = collections.Counter()
    for fn in sys.argv[1:]:
        for line in open(fn):
            p = line.rstrip('\n').split('\t')          # file:line, lang, method, arg0, arg1, class
            if len(p) == 6 and p[5] == 'both-literal':
                pl, op = p[3].strip('"\'`'), p[4].strip('"\'`')
                if pl not in reg: c['plugin is not a built-in'] += 1
                elif op in reg[pl]: c['built-in, operation registered'] += 1
                else: c['BUILT-IN, OPERATION NOT REGISTERED'] += 1; print('NOT REGISTERED', p[0], pl, op)
    print(dict(c))
```
