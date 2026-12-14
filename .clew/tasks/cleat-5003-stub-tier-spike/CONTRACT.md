# Contract: cleat#5003 — the stub-tier spike

The base is current `develop`. The PR targets `develop`. The #4883 suite package is on develop.

## Files

- `spike/stub-tier/` (new tree; a go.work entry if the repo's module layout needs one), one runner script, `docs/design/stub-tier-findings.md`.
- **Not**: `engine/`, `plugins/`, `cmd/cleat-worker/`'s production paths, `tiers.yaml`, or any migration. The stub may reuse `cleat/wasmtestsdk`-style guest fixtures and the SDK types, but not `engine`'s store.
- If the suite needs a small hook to run against a non-engine worker (a base URL), that hook is part of this task and must not change what the suite asserts.

## The five scenarios

start-and-read-result; a signal that wakes a suspended run; a durable timer firing; tenant isolation across two tenants; an idempotent re-start. Everything else in the suite: unmeasured/unsupported, with the reason, in the suite's own mechanism.

## The findings document

Three lists, each entry naming the scenario that exposed it. "No findings" is not an acceptable outcome without the verbatim run output showing the five passing and the rest unmeasured-with-reason.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.
- The spike binds to an ephemeral port; it must not bind a fixed port a CI job also uses.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks the findings against the run output, and that no unmeasured scenario is described as passing.

## Other

- **`Refs #4883`**, **`Refs #5003`** on their own lines. READY, not a draft.
- The body carries: the store choice; the run output verbatim; the three lists; the spike's fate (deleted or archived, and where); Deviations (or "none"); Not done.
- **Time:** 240-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
