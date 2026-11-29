cleat#4519: Python SDK README: the 'No direct database access' alternatives don't exist or are refused by the egress floor

Fix cleat#4519, as the issue below describes. It is copied here as it stood when this task was written. It is a documentation task.

## The issue: #4519, Python SDK README: the 'No direct database access' alternatives don't exist or are refused by the egress floor

**Problem.** The "No direct database access from WASM" section of `python-sdk/README.md` gives three alternatives, and all three fail in practice:

1. **`h.plugin_call("postgres", "query", {"sql": ...})`:** there's no `postgres` plugin (`cleat-worker --list-plugins` lists 22, none of them it).
2. **`h.cleat_call("db-service", "query", ...)`:** "Call a registered backend service". There's no service registry. A named service other than `http.fetch` needs a Go plugin compiled into the worker (`docs/reference/error-codes.md`).
3. **`h.cleat_fetch("https://api.example.com/orders", ...)` to "an external API that wraps database access":** `cleat_fetch` is off unless `--enable-workflow-fetch` is set. More importantly, the egress floor always refuses loopback and RFC1918 addresses, and an API that wraps your database is almost always on one. The section doesn't link `docs/operations/egress-policy.md`.

A reader following this section designs around something that doesn't exist (1, 2) or is refused in their deployment (3). That's what happened to me.

**Proposal: rewrite the section around what works today:**
- **The app passes data in:** the start input, signals, and update payloads. Updates are the request/reply path.
- **The workflow publishes data out:** `set_query_state`, found with `GET /api/workflows?state.<key>=<value>` (`docs/how-to/find-a-run.md`), and its result.
- **Plugins that provide data** (`pgvector`, `blobstore`, `llm`), via the typed `Plugins` wrapper.
- **`http.fetch` / `cleat_fetch` for public endpoints only,** with a link to `egress-policy.md` and one sentence: "your own backend on a private address is refused, by design".

If operator-declared services (#4515) land, add them here as the way to call your own backend.

Found while evaluating 0.6.0 on a realistic app.


## For this task

- **Rewrite the section in `python-sdk/README.md`** around what works today, as the issue proposes. Check each alternative against the code before you write it: the plugin list (`cleat-worker --list-plugins`, or the registry in the code), `cleat_call`'s services, `cleat_fetch`'s flag and the egress floor (`docs/operations/egress-policy.md`).
- If the other SDK READMEs (TypeScript, Java, Rust, C#) carry the same three alternatives, fix them the same way in this PR, and list each file.
- Don't document #4515 (operator-declared services) as available: it isn't built.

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
