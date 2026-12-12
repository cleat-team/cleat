# Contract: cleat#4958 + #4959 — the carried design-doc findings

The base is current `develop`. The PR targets `develop`.

## Files

- `docs/design/implementation-boundary.md` and `docs/design/tier-capabilities.md`, and nothing else.
- **Not** code, `engine/`, `cmd/`, `.github/workflows/`, migrations, the pin, or `deploy/`.

## Content rules

- READ each cited line at your head; the line numbers are from the merged commit and may move. Fix the sentence's meaning, in the style the surrounding rows use.
- Do not re-open the design decisions themselves: the `unavailable`/`claims` vocabulary, the R4 scope and the 1a.3 rule are being made consistent, not redesigned. If a fix would change a decision rather than its wording, STOP and say so in the PR.

## Safety

- Docs only; nothing is run, promoted or deployed. Never read, print or copy a credential.
- Never touch the dogfood box or any container. This machine is shared: no caches or prunes.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff against the issues and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4958` and `Refs #4959`**, or `Closes` both only when all five fixes are in and the body says so per item. READY, not a draft.
- The body carries: each fix with the before/after sentence; Deviations (or "none"); Not done; `no-changelog: docs only`.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- The branch is fixed by clew-agent from the task path; no branch name is an instruction. **Merge is by the agent.**
