# Contract: cleat#4879 S2 — the plugin-database flags

The base is current `develop`. The PR targets `develop`.

## Files

- `cmd/cleat-worker/config.go`, `cmd/cleat-worker/main.go`, `cmd/cleat-worker/setup.go` (startup selection), their tests, the two docs pages that document worker flags, one changelog fragment.
- **Not** `engine/` beyond reading, `migrations/`, `plugin/`, `deploy/`, `.github/workflows/`, the pin, or `CHANGELOG.md`.

## Serial hold — binding

- **This task owns `cmd/cleat-worker`'s config/startup while it runs.** No other task may edit those files beside it; if the coordinator sees one, it waits.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Tests use their own PostgreSQL containers only; never touch the dogfood box or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential; no DSN may appear in output.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the validation against design §3's table and the identity check's failure messages, and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4879`, `Refs #4930`** on their own lines. READY, not a draft.
- The body carries: the flag table; each refusal with its message; the identity-check design and where it probes; the changed call sites; each test's red-before; the changelog fragment; Deviations (or "none"); Not done.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
