# Contract: cleat#4930 — the contract statement (docs only)

The base is current `develop`. The PR targets `develop`.

## Files

- `docs/design/implementation-boundary.md` (a new section, or a linked new `docs/design/contract.md`); a one-line link from the design-doc index or README if one exists.
- **Not** code, `engine/`, `cmd/`, `.github/workflows/`, migrations, the pin, or `deploy/`.

## Content rules

- Developer contract (tier-invisible) vs operator contract (tier-aware), and the rule that a tier dependency in the developer surface is a defect.
- The black-box HTTP suite (#4883) is the executable contract.
- Leaks are named by existing issue number only (#4935–#4941, #4877–#4883); do not re-decide them, and do not promise a stability guarantee that #4882 has not decided.

## Safety

- Docs only; nothing is run, promoted or deployed. Never read, print or copy a credential.
- Never touch the dogfood box or any container. This machine is shared: do not run caches or prunes of any kind.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff against the inventory doc and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4930` and `Refs #4943`** on lines of their own (this is one piece of the theme; it does not close the spine issue). READY, not a draft.
- The body carries: the statement's location, the inventory entries it rests on (quoted), Deviations (or "none"), Not done, `no-changelog: docs only`.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- The branch is fixed by clew-agent from the task path; no branch name here is an instruction. **Merge is by the agent.**
