cleat#4529: Java SDK README: nonexistent getQueryState(), no update-handler docs, POJO claim, Gradle 7.6.4 pin, double-encoding example

Fix cleat#4529, as the issue below describes. It is copied here as it stood when this task was written. It is a documentation task.

## The issue: #4529, Java SDK README: nonexistent getQueryState(), no update-handler docs, POJO claim, Gradle 7.6.4 pin, double-encoding example

Found while porting one realistic workflow (claim/reassign/decide update handlers, query state, plugin calls, signals) to Java on `release/v0.6.0` `70e51029`. The functional bug is #4524. These are the docs and build problems around it, all in `crates/cleat-java/README.md` unless noted.

## 1. A documented method doesn't exist

`README.md:397-399` ("`getQueryState()` is a host-side read") describes `getQueryState()`, with semantics and a sequence diagram. `HostCalls` has no such method (`grep -n getQueryState crates/cleat-java/src/main/java/cleat/HostCalls.java` finds nothing). The limitations table (`README.md:429-436`) still lists it as though it exists. **Fix:** remove it, and say that query state is read only externally (`GET /api/workflows/:id/query?key=`).

## 2. The HostCalls overview leaves out updates entirely

The "HostCalls overview" (lines 95–150) lists every category except updates: `registerUpdateHandler`, `dispatchUpdates`, `pollUpdate` and `completeUpdate` aren't mentioned, though they're implemented. Updates are how any workflow with human actions works; I found the API through `UpdateDispatchTest.java`. **Fix:** add an Updates section with an example, ideally one that becomes the live regression test #4524 asks for.

## 3. The limitations table overstates POJO support

Its first row says `JsonHelper.parse()` handles "… Map, List, Object, and POJOs". `parse` throws `UnsupportedOperationException` for any custom type, as `tiers.yaml` and `examples/saga-java-port/ISSUES.md` #8 say. The same table contradicts itself two rows later. **Fix:** remove "POJOs".

## 4. `@CleatEntry` binding isn't stated

A `@CleatEntry` method gets the whole payload in exactly one parameter, limited to `String`, `Object`, boxed primitives, `Map` and `List` (`CleatEntryProcessor.java:191-200`; `EntryParameterTypesMatchTheDecoderTest.java`). So an entry point takes `Map<String,Object>` and casts fields by hand. That's fine, but it should be in the Quick start. Today it's discoverable only from an internal test.

## 5. Build setup omits the Gradle constraint

- The TeaVM plugin works with the pinned **Gradle 7.6.4** wrapper, applied through `buildscript { classpath … }`; the `plugins { id … }` DSL fails (`examples/saga-java-port/ISSUES.md` #1/#2).
- A host with only Homebrew's Gradle 9.6.0 doesn't build out of the box. Every working Java fixture ships its own `gradlew`.

**Fix:** state the version pin and the `buildscript` form in "Build setup". Also mention that a composite build can point `projectDir` at an absolute path into a checkout; that worked from outside the checkout.

## 6. A shipped example teaches the double-encoding pattern

`examples/java-workflow/src/main/java/com/cleat/example/PlaceOrder.java` returns `"{\"status\":\"shipped\"}"`, a `String`. The generated wrapper `JsonHelper.stringify`s it, so the run result is double-encoded: the defect `tiers.yaml`'s `sdk-java` records as resolved on 2026-08-09 for `saga-java-port`. **Fix:** return a `Map` in `PlaceOrder`, and add one sentence to the README: return a `Map`, not a JSON `String`.

## 7. Noise

Every build prints three "File for type 'cleat.generated.…' created in the last round will not be subject to annotation processing" warnings. They're harmless, but they hide real warnings.


## For this task

- Parts 1 to 5 and 7, in `crates/cleat-java/README.md`: remove `getQueryState()`, add an Updates section (with an example checked against `UpdateDispatchTest.java`), fix the POJO claim, state `@CleatEntry` binding, and state the Gradle constraint the build actually has.
- Part 6: fix the shipped example's double encoding, if it's an example and not a test fixture. Check it still builds the way the other Java examples are built, and say what you ran.
- #4524 is the functional bug and is separate: link it, don't fix it.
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
