cleat#4530: TypeScript SDK: payloads arrive pre-parsed (raw text lost), quick-start size 37% stale, build env switches silently ignored

Fix cleat#4530, as the issue below describes. It is copied here as it stood when this task was written. It is a documentation task.

## The issue: #4530, TypeScript SDK: payloads arrive pre-parsed (raw text lost), quick-start size 37% stale, build env switches silently ignored

Found while porting one realistic workflow (update handlers, query state, plugin calls, signals) to TypeScript on `release/v0.6.0` `70e51029`, arm64 macOS. The port passes the same 18 HTTP checks as Python. Bootstrap (javy 9.1.0, esbuild 0.28.2) was clean, and cold start was 0.38 s. Three things to fix:

## 1. Signal and update payloads arrive pre-parsed, and the wire text is lost (gap)

`packages/cleat-ts/index.ts:213-218`: `waitForSignal` returns `payload: parseJSON(s.payload)`. `groups/updates.ts`'s `Delivery.payload` has the same shape. A workflow that needs the exact text a caller sent (to store, forward, sign or hash it) has to `JSON.stringify` the parsed value back. That isn't the same bytes: key order and escaping can differ. The other SDKs hand the guest the string. Nothing documents the difference.

**Fix:** document it, and expose the raw string next to the parsed value (e.g. `payloadText`).

## 2. The quick start's module size is 37% stale (docs)

`docs/tutorials/typescript-quick-start.md:7-8` gives 1,446,426 bytes for `examples/ts-workflow/workflow.ts:greet` (measured 2026-11-17). Today the same command on the same file gives **1,976,016 bytes**. Likely growth since then: TextEncoder/TextDecoder, URL/IDNA, `continueAsNew`, side-effect host-first. `crates/cleat-js-plugin/src/shims.js` alone is 70,812 bytes. **Fix:** re-measure, or have CI write the number, as other measured doc values are.

## 3. Build-time switches are silently ignored (friction)

`cmd/cleat/build_ts.go:121-123,166` strips `SOURCEMAP`, `NAN_POLICY`, `SUSPEND_MODE` and others from the environment before running `build.sh`. That's deliberate, but undocumented and silent: `SOURCEMAP=0 cleat build --target ts …` still embeds a 14,692-byte source map, with no message. **Fix:** print a warning naming any stripped variable that was set, and document which knobs `cleat build` owns.

## Minor
- **Caches live in the checkout.** `bootstrap.sh` installs into `packages/cleat-ts/.tools` and `node_modules`, and `build.sh` caches in `packages/cleat-ts/.work/`. Only the source location can be redirected (`CLEAT_TS_DIR`). That's fine for one user, but awkward for parallel or CI builds from a shared checkout.
- **Returning a JSON string double-encodes.** `return JSON.stringify({...})` (the Python idiom) double-encodes the result; return the object. Worth a line in the quick start (see the cross-SDK issue on result encoding).


## For this task

- Part 2: re-measure the quick start's module size with the command the page shows, and record the date and command beside the number (CLAUDE.md rule 5). If the TypeScript toolchain can't run here, say so and leave the number with a note instead of guessing.
- Part 1's and part 3's documentation: say that signal and update payloads arrive parsed (with the exact files), and which build-time switches `cleat build --target ts` ignores (`cmd/cleat/build_ts.go`).
- Follow-ups, not this task: a raw `payloadText`, and a warning for ignored switches.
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
