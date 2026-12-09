# Contract: cleat-4843-retired-payload-keys: the worker loads an open-only list of retired payload keys

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleat-worker/config.go`, `cmd/cleat-worker/setup.go`, `cmd/cleat-worker/main.go` (call sites only), their tests, `docs/how-to/rotate-payload-encryption-key.md`, one `changelog.d/` fragment.
- **Not** `engine/keyring.go` (`NewKeyRing` already accepts N previous keys — READ it; if a change is genuinely needed, stop and say why), any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. No real key, credential or sealed value appears in a test, a log or the PR — generated 32-byte keys only.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout; it never sleeps to "let it settle".
- A mutant is applied to your working tree only, shown red, reverted before the commit; use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, the touched packages' tests, the tree-scanning guards. A guard you did not run is UNMEASURED.
- **This task needs no container. Start none**, and state in the PR that you created none.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4843` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: the flag surface and its rationale; the validation table (each refusal and its test); the SIGHUP behaviour and its test; the previous-key classification test; each mutant with its red run and correct attribution; every cited file:line re-derived at the PR's head; the per-claim status; Deviations (or "none"); Not done; containers (none).
- **Time:** 180-minute limit; over 150 minutes, stop at plan review and say what you would cut. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4843-retired-payload-keys`** and nothing else. **Merge is by the agent.**
