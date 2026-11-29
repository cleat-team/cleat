cleat#4531: Go SDK: the @cleatEntry comment in the quick start and scaffolds is never read; building against a checkout needs undocumented replace directives; SDK module pulls in the engine

Fix cleat#4531, as the issue below describes. It is copied here as it stood when this task was written. It is a documentation task.

## The issue: #4531, Go SDK: the @cleatEntry comment in the quick start and scaffolds is never read; building against a checkout needs undocumented replace directives; SDK module pulls in the engine

Found while porting one realistic workflow to Go on `release/v0.6.0` `70e51029`. The port passes the same 18 HTTP checks as Python. Three problems a Go reader hits.

## 1. The `@cleatEntry` comment in the quick start and every scaffold is never read (docs, misleading)

- The CLI's own error text says so (`cmd/cleat/main.go:2003`): *"a `// @cleatEntry(name=...)` comment is not read, so changing its name= does not rename anything."* The entry-point name is the exported function name in snake_case (`PriorAuth` → `prior_auth`).
- Yet `docs/tutorials/quick-start.md` step 4, `cmd/cleat/init.go`, every template under `cmd/cleat/templates/`, and `examples/agent/agent.go` all emit `// @cleatEntry(name="…")`, which suggests it's what names the entry point.
- A second inert marker, `//cleat:entry`, runs through `testdata/` (e.g. `testdata/updatedispatch/main.go:25`). Meanwhile `cmd/cleat/examples_build_test.go:46` says "There is no `//cleat:entry` marker to look for."

**Fix:** remove the comment from the scaffolds and the quick start, and say in one sentence how Go names entry points. Or, if the comment stays, have `cleat build` warn when `name=` differs from the derived name, as the `cleat.yaml` `entry_points:` check (`main.go:1996`) already does.

## 2. Building against a checkout ahead of the release needs undocumented `replace` directives (friction)

The proxy's latest `github.com/cleat-team/cleat/cleat` is v0.5.0, so `cleat init` (which "builds against the latest *released* SDK") resolves to it, not to the tree under test. What works:

```
replace github.com/cleat-team/cleat/cleat => /path/to/cleat/cleat
require github.com/cleat-team/cleat/cleat v0.0.0
replace github.com/cleat-team/cleat => /path/to/cleat
require github.com/cleat-team/cleat v0.0.0
```

With that in place, `cleat build` works from outside the checkout. **Fix:** add a short "build against a checkout or a release branch" note to the quick start or CONTRIBUTING. It's what anyone trying a release candidate does.

## 3. The workflow SDK module pulls in the whole engine (packaging)

`cleat/go.mod` requires `github.com/cleat-team/cleat` (the engine) unconditionally. The engine brings wasmtime-go, three SQL drivers (`go-mssqldb`, `go-sql-driver/mysql`, `lib/pq`), OpenTelemetry and gRPC, all for a WASM leaf package that calls `SetQueryState`, `PluginCall` and `AwaitSignals`. A two-workflow project's `go.sum` was 74 lines, mostly these. **Fix:** move what the SDK needs from the engine module into the SDK module, or a small shared one. At minimum, document the cost.

Related, filed separately: the E009 restriction on function values (#4525) and deploy-time plugin dependencies (#4526).


## For this task

- Part 1's documentation: `docs/tutorials/quick-start.md` stops showing `// @cleatEntry(name=...)` as what names the entry point, and says in one sentence how Go names it (from `cmd/cleat/main.go`).
- Part 2: document the `replace` directives for building against a checkout, where the Go SDK's build is documented.
- Follow-ups, not this task: the scaffolds and templates under `cmd/cleat/` (they're the CLI's output), a `cleat build` warning, and part 3's packaging.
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
