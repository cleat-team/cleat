cleat#4522: use-plugins.md: document plugin HTTP routes (root mount, per-plugin route tables, prerequisites, registered names)

Fix cleat#4522, as the issue below describes. It is copied here as it stood when this task was written. It is a documentation task.

## The issue: #4522, use-plugins.md: document plugin HTTP routes (root mount, per-plugin route tables, prerequisites, registered names)

**Problem.** `docs/how-to/use-plugins.md` explains configuration and `plugin_call`, but not a plugin's HTTP side. I found each of these by trial or by reading the source (`release/v0.6.0` `70e51029`):

1. **Where routes mount.** Plugin routes are registered on the worker's root mux, the same one as the core API (`cmd/cleat-worker/main.go`, the comment above the `RegisterRoutes` loop). So it's `POST /webhooks`, not `/api/plugins/notifications/webhooks` or `/plugins/notifications/…`. All plugins share one namespace. A wrong guess returns the web UI's HTML with `200` (#4517).
2. **Per-plugin routes.** `audit-log.md` documents its routes. `notifications` (`POST/GET /webhooks`, `GET/PUT/DELETE /webhooks/{id}`, `GET /webhooks/{id}/deliveries`, `POST …/redeliver`) and the others have no route reference.
3. **Prerequisites found only at the moment of use:**
   - `POST /webhooks` requires a `secret` ("secret is required").
   - Storing the secret requires `CLEAT_SECRET_MASTER_KEY` on the worker ("this worker has no secret master key configured…"), and restarting it.
   - Reaching a webhook receiver on a private address needs `--plugin-egress-allow-private <host>`.
4. **What a delivery looks like:** the `X-Webhook-Signature`, `X-Webhook-Event` and `X-Webhook-Delivery` headers, the body, and how to verify the signature.
5. **Registered names vs. package names:** `audit-log`, `webhook-ingest`, `email-notify` and others differ from their directory names. `--list-plugins` is the truth; say so where `plugin_call` is introduced.

**Proposal.** Add a "Plugin HTTP routes" section (mount point, shared namespace, auth), a route table per plugin, or generated from `RegisterRoutes`, and a prerequisites line per plugin.

Found while evaluating 0.6.0 on a realistic app (decision webhooks to provider offices).


## For this task

- **Add a "Plugin HTTP routes" section** to `docs/how-to/use-plugins.md`: where routes mount (the root mux, one shared namespace), how they are authenticated, and a route table for each built-in plugin that registers routes.
- **Build the route tables from the code**, each plugin's `RegisterRoutes`, not from the issue. Name each source file. If a plugin's routes already have a reference page (as `audit-log` does), link it instead of repeating it.
- **Prerequisites:** one line per plugin that has them (the webhook `secret`, `CLEAT_SECRET_MASTER_KEY`, `--plugin-egress-allow-private`), with the error text a reader sees without them, quoted from the code.
- **Delivery format and signature verification** for `notifications`, from the code.
- **Registered names vs directory names:** say that `--list-plugins` is the truth, where `plugin_call` is introduced.
- #4517 (a wrong path returns the web UI with 200) is a separate issue: mention it, don't fix it.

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
