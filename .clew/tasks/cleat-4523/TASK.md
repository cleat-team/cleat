cleat#4523: Docs: audit-log attribution section, plus small Python, signal, query-state and install fixes

Fix cleat#4523, as the issue below describes. It is copied here as it stood when this task was written. It is a documentation task.

## The issue: #4523, Docs: audit-log attribution section, plus small Python, signal, query-state and install fixes

Two groups of documentation fixes from one evaluation of 0.6.0 on a realistic app.

## 1. `docs/reference/audit-log.md`: say what attribution the log provides

The page is accurate about each column. `user_id` holds the OAuth subject or key for a request, and the workflow id for `record_event`. What it doesn't spell out is the consequence when an *app* calls cleat for its users:

- every request row names the app's API key (`key:<id>`), the same for every end user;
- `signal_received` / `update_received` history events carry no caller;
- an end user's identity appears only if the app puts it in `record_event`'s `details`, and then it's asserted by the app, not verified by cleat.

**Proposal.** Add an "Attribution" section next to "what this does not establish":
- what's verified (the key, or the OAuth subject);
- what's asserted (`details`);
- the recommended pattern today: the app authenticates the user and passes a stable user id in the update payload and in `details`; the workflow records it.

Link the feature request for on-behalf-of identity (#4514).

## 2. Small fixes

- **Python quick start:** the start input is keyed by the entry function's *parameter name*, including for dataclass parameters. `def prior_auth(h, req: PriorAuthInput)` takes `{"input": {"req": {...}}}`. The quick start shows only the `name: str` case, and `*.wasm.schema.json` is the place to check.
- **Signals over HTTP:** `payload` must be a JSON **string**; an object is a `400` ("cannot unmarshal object … of type string"). The payload is stored as JSON and comes back re-serialized (keys reordered, spacing compacted), so a caller that signs or hashes it should compare semantically. `database-backends.md §7.4` says this, but the signal docs don't link it.
- **`set_query_state` (all SDK READMEs):** link `docs/how-to/find-a-run.md`, and note that under `--encrypt-sensitive-payloads` the state filter becomes a window over recent runs (#3776).
- **README "Installation":** show the image tag form, `ghcr.io/cleat-team/cleat-worker:v0.6.0` (also `0.6`). I guessed `:0.5.0`, didn't find it, and wrongly concluded there were no versioned images.
- **`signals-and-human-loop.md`:** add a short "signal or update?" box. A signal is fire-and-forget; an update gets an answer, or a refusal with a reason. Link the updates how-to (#4521).


## For this task

- **Part 1, the "Attribution" section** in `docs/reference/audit-log.md`, as the issue proposes, from the code: what `user_id` holds per row kind, and what the history events carry. Link #4514, and don't describe it as built.
- **Part 2, each small fix is checked against the code first:**
  - the Python quick start's input key (the parameter name; check how the schema is generated);
  - a signal's `payload` as a JSON string, and its re-serialization;
  - `set_query_state`'s link to `find-a-run.md` in every SDK README, with the `--encrypt-sensitive-payloads` window note (#3776);
  - the image-tag form in the README's Installation section (`ghcr.io/cleat-team/cleat-worker:v0.6.0` and `0.6`);
  - the "signal or update?" box in `docs/tutorials/signals-and-human-loop.md`, linking `docs/how-to/call-an-update.md` (merged from #4521).
- **One PR for both parts**, as the issue groups them. If a fix turns out wrong against the code, leave it out and say why.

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
