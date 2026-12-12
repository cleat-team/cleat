# Contract: cleat#4301 — hold an AwaitPromise wait

The base is current `develop`. The PR targets `develop`.

## Files

- `engine/durablecalls.go`, the residency admission and wait code it names, the store's non-consuming promise read, and tests; the changelog fragment if user-visible.
- **Not** the HTTP API, SDKs, `.github/workflows/`, migrations (unless a read-only helper needs none), the pin, or `deploy/`.

## Dialect evidence

- Run dialect-gated tests **per dialect with only that dialect's DSN** and read the skips; add the `scripts/skip-ledger.d/` fragment if any skip changes (a new dialect-gated test costs one skip per job that does not run it).
- If a SQL Server container cannot run locally, mark it UNMEASURED and say what would settle it; the other dialects still run.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create; check the DISK-LOW flag before heavy work.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Start only the scratch DBs the tests need; remove yours; kill only pids you started, never `pkill -f`.
- Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and the evidence and labels what it could not settle as UNMEASURED. A reviewer's claim about store behaviour is checked against the migrations, not only the Go path.

## Other

- **`Closes #4301`** on a line of its own. READY, not a draft.
- The body carries: the kind admitted and why it is separate; the non-consuming read and what it guarantees; the release comparison on each store; the suite of red-before/green per dialect; the bypass sweep; Deviations (or "none"); Not done; containers used.
- **Time:** 180-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- The branch is fixed by clew-agent from the task path. **Merge is by the agent.**
