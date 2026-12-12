# Contract: cleat#4946 slice 2 — the validator and `cleat capability-check`

The base is current `develop`. The PR targets `develop`.

## Files

- A validator package (beside `contract/` or under it), the `cmd/cleat` command and its help, tests, the changelog fragment.
- **Not** `.github/workflows/`, `engine/` behaviour, the service/HTTP API beyond the existing served route, migrations, the pin, `deploy/`.

## Decisions already taken

- O1 all workflow-facing ids mandatory; O2 limits are notices; **O5 WASI imports are a notice, never a finding**; O4 the command name `cleat capability-check`.
- Component inputs exit 2 until slice 5; do not implement a component reader here.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create; check the DISK-LOW flag before heavy work.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Start only what a test needs; remove yours.
- Never read, print or copy a credential; the validator's credential path must never appear in a report.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff against §9 and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4946`** on a line of its own (a slice, not the design issue). READY, not a draft.
- The body carries: the §9.3 rules implemented; each finding and its combination rule; the exit-code table; the text/json examples; every red-before; Deviations (or "none"); Not done.
- **Time:** 240-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- The branch is fixed by clew-agent from the task path. **Merge is by the agent.**
