cleat#4520: Guide: model a long-lived entity with human actions (one run per business object, updates, query-state queues)

Fix cleat#4520, as the issue below describes. It is copied here as it stood when this task was written. It is a documentation task.

## The issue: #4520, Guide: model a long-lived entity with human actions (one run per business object, updates, query-state queues)

**Problem.** Cleat has the pieces for one of the most common durable-workflow designs, but no guide that assembles them. Without one, I concluded twice that a capability was missing when it wasn't. The design: one long-lived run per business object (an order, a claim, a prior-authorization request), with people acting on it over days.

What exists, scattered:
- **The human-in-the-loop tutorial** (`signals-and-human-loop.md`) uses signals only. It never mentions updates, which are what an action needing an answer ("approve" → "approved", or "you can't, it's claimed by X") should use.
- **Updates over HTTP** are three sentences in `sdk-api.md`.
- **Finding runs by their state** (`find-a-run.md`, cleat#3775) is excellent, but no SDK README links it from `set_query_state`. I first concluded the feature didn't exist.
- **Idempotent start, webhooks on completion, and `audit-log.record_event`** are each documented somewhere else.

**Proposal: a how-to, "Model a long-lived entity with human actions".** Built around one worked example, roughly:

1. One run per entity, started with an `Idempotency-Key` derived from the business id.
2. Each human action is an update handler. Raise to refuse, and the message reaches the caller verbatim. Updates aren't idempotent and can return `409 update_already_pending`.
3. State machine and finality: the run ends when the entity is final; later updates get `409 … cannot accept updates`.
4. Queues and dashboards come from `set_query_state` plus `?state.<k>=<v>` and `X-Total-Count`, with the GIN index and the encryption trade-off (#3776).
5. Notify on completion with `notifications.send_webhook`, and record the trail with `audit-log.record_event`.
6. **What stays in the app:**
   - reference data;
   - end-user authentication and per-user visibility (cleat authenticates API callers, not your end users);
   - how data reaches the run: pushed in, because a workflow can't fetch your private backend.
7. Known limits, linked: #4511 (until fixed: wait in slices) and the attribution gap (#4514).

A runnable example directory would make the guide testable in CI, as the quick starts are.

Found while evaluating 0.6.0 on a realistic app (prior-authorization requests). The spike workflow was about 130 lines of Python and could seed the example.


## For this task

- **Write the how-to** at `docs/how-to/model-a-long-lived-entity.md`, and link it from the docs index and from `docs/tutorials/signals-and-human-loop.md`.
- **Build on what's on `develop` and link it, rather than repeating it:**
  - `docs/how-to/call-an-update.md` (merged from #4521) for the caller's side of an update;
  - `docs/how-to/find-a-run.md` for state queries;
  - the idempotent-start, webhook and `audit-log` pages.
- **The worked example is a generic business object** (an order, or a request awaiting approval). Show its workflow in Python, as the other how-tos do, and check each API call against the SDK's code.
- **No runnable example directory in this task.** The issue suggests one, but it would add CI. Say in the PR that it's a follow-up.
- **Known limits:** link #4511 with its workaround (wait in slices) and #4514. Describe neither as fixed.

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
