# Contract: cleat#4181 (coverage half) — the whole TS package on all three dialects

The base is current `develop`. The PR targets `develop`.

## Files

- `.github/workflows/typescript-tier2.yml` (the dialect jobs and their preconditions), the workflow guard script the coverage claim extends, and their self-tests.
- **Not**: branch protection, `tiers.yaml`, `tier1-gate.yml`, or any `runs-on` change.

## Proof

- Every TypeScript test package appears in the run list of each dialect job (name the list in the body, from the workflow, not from memory).
- A missing toolchain fails the job: show the guard, not a claim.
- The extended guard fails on a package a job omits: its red-before.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks the package list against `git ls-files` of the TS tree, and the guard against the case it claims to catch.

## Other

- **`Refs #4181`** on its own line. READY, not a draft.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
