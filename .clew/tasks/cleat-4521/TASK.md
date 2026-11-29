cleat#4521: How-to: call an update from your app (HTTP request, getting the answer, errors, refusals, latency)

Fix cleat#4521, as the issue below describes. It is copied here as it stood when this task was written. It is a documentation task.

## The issue: #4521, How-to: call an update from your app (HTTP request, getting the answer, errors, refusals, latency)

**Problem.** No tutorial or how-to shows the caller's side of an update. The whole contract is a few sentences in `docs/reference/sdk-api.md` (`RegisterUpdateHandler`), and the Python example `python-sdk/examples/update_handler_workflow.py` returns right after registering its handler, so it can never receive an update. Everything below I had to find out by experiment or by reading `server.go`.

**Proposal: a how-to, "Call an update from your app".** Cover:

- **The request.** `POST /api/workflows/:id/update/:name` takes the raw JSON payload as the body, with no envelope, and answers `202 {"promise_id": …}`.
- **Getting the answer.** Poll `GET /api/workflows/:id/promises`, find your `promise_id`, and read `status` (`resolved` / `rejected`), `result` or `error_msg`, and `resolved_at`. This needs an example, because the list holds every promise of the run.
- **Errors.** In Python, a handler that raises settles the promise as `rejected`, and the exception text becomes `error_msg`. That's the natural way to return "what to fix", and nothing currently says so. The validator returns only a `bool`, so it can't carry a reason; say when to use which.
- **Refusals:**
  - `409 update_already_pending` (one in-flight request per name);
  - `409 workflow is done and cannot accept updates`;
  - updates aren't idempotent: carry your own key for at-most-once.
- **Latency.** An update is handled at the run's next dispatch point.
- **Known issue cleat#4511:** a run suspended in one long wait doesn't handle a later update. Until it's fixed, wait in short slices, at the cost noted there.
- **Fix the Python example** so its workflow stays alive and handles updates.

If the long-poll proposal (#4513) lands, show the blocking form first and polling second.

Found while evaluating 0.6.0 on a realistic app.


## For this task

- **Write the how-to** at `docs/how-to/call-an-update.md`, and link it from `docs/reference/sdk-api.md`'s update section and from the docs index the other how-tos are listed in.
- **Each point the issue lists is confirmed against the code** (the update route, the promise list, the 409 refusals and their exact bodies, when an update is handled). Cite each.
- **Fix `python-sdk/examples/update_handler_workflow.py`** so its workflow stays alive and handles an update, as the issue asks. It's an example, not library code: this is in scope. Keep it as small as the other examples, and check it with whatever builds or tests the examples (say what you ran).
- Describe cleat#4511 as a known issue with its workaround, linked. Don't describe #4513 (long-poll) as available.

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
