cleat#4528: C# SDK: README says signals, updates and plugin calls aren't wrapped (they are); builds only inside a git checkout; fixtures fail on arm64

Fix cleat#4528, as the issue below describes. It is copied here as it stood when this task was written. It is a documentation task.

## The issue: #4528, C# SDK: README says signals, updates and plugin calls aren't wrapped (they are); builds only inside a git checkout; fixtures fail on arm64

Found while porting one realistic workflow (update handlers, query state, plugin calls, signals) to the C# SDK on `release/v0.6.0` `70e51029`, arm64 macOS, built through `cleat build --target csharp` (native linux/arm64 container). The port passes the same 18 HTTP checks as Python, and the SDK itself worked well. These are docs and packaging problems.

## 1. The README says the SDK can't do what it does (high)

`packages/cleat-csharp/README.md:163-169`, "What is not here yet", says that apart from `Call`, `Sleep`, `Now`, `Random`, `Log`, the ids, `Version`, `Defer` and `PollCancellation`:

> every other function … (retries and heartbeats, signals, children, promises, handlers, messaging, plugin calls, locks, scopes, fetch, cron, continue-as-new) is not wrapped yet … The packed NuGet package, the `cleat build` target and the tier-2 gate are also later items.

All of those are implemented in `src/Bindings/`, and the port used four of them:

| The README says "not wrapped" | It's in |
|---|---|
| handlers | `HostCalls.Updates.cs` (`RegisterUpdateHandler`, `DispatchUpdates`, …) |
| signals | `HostCalls.Signals.cs` |
| plugin calls | `HostCalls.H.cs` (`PluginCall`, typed `PluginCall<TReq,TResp>`) |
| children / promises | `HostCalls.Children.cs` / `HostCalls.Promises.cs` |
| locks, scopes | `HostCalls.D.cs` |
| retries, heartbeats, continue-as-new | `HostCalls.A.cs` |
| messaging, cron | `HostCalls.F.cs` |
| fetch | `HostCalls.G.cs` |

`cleat build --target csharp` and the tier-2 gate exist as well. `tiers.yaml` is right: everything is bound except `durable-register-query-handler`. Someone deciding from the README whether C# supports updates or signals is told no. **Fix:** rewrite the section to match `tiers.yaml`.

## 2. It builds only from inside a cleat git checkout, which is stricter than documented (high)

- **Outside a checkout:** `UNMEASURED: cannot find packages/cleat-csharp/build.sh … (set CLEAT_CSHARP_DIR to it)`.
- **With `CLEAT_CSHARP_DIR` set**, it still fails. `csharpMountRoot` (`cmd/cleat/build_csharp.go`) mounts "the nearest ancestor of the project that is a git checkout". Outside one, the project's import of `…/packages/cleat-csharp/build/Cleat.Sdk.props` isn't mounted, and the build fails with `error MSB4019: The imported project "/packages/cleat-csharp/build/Cleat.Sdk.props" was not found.` (repro: a working project copied verbatim outside the checkout).
- `tiers.yaml` says only "a SOURCE package a project imports by path from a cleat checkout". The real requirement is to sit **inside a git checkout that contains `packages/cleat-csharp/`**.
- `CLEAT_CSHARP_DIR` is documented only in Go code and tests (`cmd/cleat/build_csharp.go:77-103`).

**Fix:** state the real constraint in the README and quick start, document `CLEAT_CSHARP_DIR` (and that it doesn't lift the requirement), or mount the SDK directory separately from the project.

## 3. The SDK's fixture projects don't build on arm64 (medium)

`packages/cleat-csharp/fixture/Cleat.Fixture.csproj` and `fixture-typed/Cleat.FixtureTyped.csproj` hardcode `runtime.linux-x64.microsoft.dotnet.ilcompiler.llvm`. Copied onto an arm64 host, which the README invites ("the toolchain's pinned shape, measured working"), they fail with `error : Add a PackageReference for 'runtime.linux-arm64.Microsoft.DotNet.ILCompiler.LLVM' …`.

`examples/csharp-workflow/Cleat.Example.csproj` and `tests/csharp/testdata/hello/Hello.csproj` already use the portable `runtime.$(NETCoreSdkPortableRuntimeIdentifier).microsoft.dotnet.ilcompiler.llvm`, and `build.sh`'s own error text recommends it. The `csharp-tier2-arm64` leg builds `hello`, not the fixtures, so CI doesn't see this. **Fix:** use the portable reference in both fixtures.

## 4. A porting trap worth a line in the README (medium)

The natural way to "record a plugin failure, don't fail the run", `try { h.PluginCall(…) } catch (Exception e) { … }`, swallows `CleatSuspendException`. The vet catches it (**CV101**: "this catch can swallow CleatSuspendException…"), but as a warning, and `cleat build` doesn't refuse on warnings. The fix the vet suggests, `catch (Exception e) when (e is not CleatSuspendException)`, works. **Suggest:** show that filter in the README's error-handling example. Consider making CV101 an error when the `try` body contains a host call.

## 5. Small gap

Update-handler payloads have no typed (`JsonSerializerContext`) convenience; only the entry point does, so handlers parse `JsonNode` by hand.

## What worked well
- Returning a `JsonNode` gives a single-encoded result.
- Handler exceptions reach `error_msg` verbatim.
- Builds take 9.4 s / 7.5 s (warm caches); modules are about 1.5–1.6 MB.


## For this task

- Parts 1, 4 and 5, and part 2's documentation: rewrite `packages/cleat-csharp/README.md`'s "What is not here yet" to match `tiers.yaml` and `src/Bindings/`, add the porting note, and state the real build requirement as it is today. Check each against the code.
- Follow-ups, not this task: making the build work outside a git checkout (part 2's fix), and the arm64 fixtures (part 3).
- **This task does the documentation parts only:** READMEs, `docs/`, and shipped examples. Each part that needs a change to SDK library code, the CLI, templates, tests or packaging goes in the PR under "Follow-ups", one line each, with the file it would change. The maintainers file them.
- **Closing:** if the PR does every part of the issue, `Closes #N`. Otherwise `Refs #N`, plus the sentence `Does not close it.` (CLAUDE.md rule 3), and check `closingIssuesReferences` is empty after opening.

## Acceptance

- What the issue asks for is written, or the PR says which part isn't, and why.
- Every link resolves (relative links to files that exist on `develop`), and every command or request shown matches the code you cite.
- `scripts/` and CI's docs checks pass. Run any docs or link check the repository has locally, and say which you ran in the PR, each with its summary line.
- The PR body lists each behaviour you documented with where you confirmed it (file and function, or a command you ran), labelled measured, derived or read from the code.

CONTRACT.md is binding and wins where this file and it disagree.

## Every task in this repository

- **Read `CLAUDE.md` first, and its section "Rules every PR follows (including clew tasks)" in full.** It is binding. In short:
  - a docs-only PR needs no `changelog.d` fragment and no `no-changelog:` line;
  - the PR body has `Closes #N` with a plain hash, on a line of its own;
  - the repository is public: no internal paths, no commercial or strategy words, no exploitation detail;
  - every claim is labelled measured, derived or read from the code.
- **Docs describe the code on `develop`, not the issue.** Each behaviour the issue reports was observed on 0.6.0. Check every one against the code before writing it down, and cite the file and function. Where the code and the issue disagree, follow the code and say so in the PR.
- **Never change product code** (`engine/`, `cmd/`, `plugin/`, `plugins/`, `auth/`, `cleat/`, the SDKs' library code). If the docs can't be right without a code change, write the docs for today's behaviour, and say in the PR what should change, as a follow-up.
- **This machine is shared.**
  - Never run `go clean -cache`, `-modcache` or any prune.
  - Never stop or remove containers you didn't create, and never use a `ws-cleat-*` container: those belong to other work.
  - If you run anything against a database, start your own container on an ephemeral port (`-p 127.0.0.1::5432`, then read the port back), use a fresh database, and remove the container when you finish.
- No `.github/workflows/` edit: the token can't push one.
