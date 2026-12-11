# Contract: cleat#4946 — the tier capability set and validation contract (design only)

The base is current `develop`. The PR targets `develop`.

## Files

- A new `docs/design/tier-capabilities.md`; a one-line link from the design-doc index or README if one exists.
- **Not** code, `engine/`, `cmd/`, `clew-service`/`cleat-service`, `.github/workflows/`, migrations, the pin, `tiers.yaml`, or `deploy/`.

## Content rules

- The three asks from #4946, answered: the machine-readable capability set, the validation contract (inputs, outputs, exit codes, the two distinct findings), the subset rule and its check.
- "Tier" is a deployment tier (database-only vs a Temporal-like implementation), never the tier 1/2/3 of `tiers.yaml`.
- The decomposition goes in the PR body in issue-body form (the agent token cannot create issues).
- Do not implement; do not edit the inventory's classifications in #4943's document.

## Safety

- Docs only; nothing is run, promoted or deployed. Never read, print or copy a credential.
- Never touch the dogfood box or any container. This machine is shared: do not run caches or prunes of any kind.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff against #4946, #4930 and the inventory doc, and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4946` and `Refs #4930`** on lines of their own (design only; do not close #4946). READY, not a draft.
- The body carries: the design's decisions with the evidence for each, the decomposition, Deviations (or "none"), Not done, `no-changelog: design doc only`.
- **Time:** 180-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- The branch is fixed by clew-agent from the task path; no branch name here is an instruction. **Merge is by the agent.**
