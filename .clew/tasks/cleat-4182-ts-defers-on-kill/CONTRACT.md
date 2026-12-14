# Contract: cleat#4182 — TS defers survive a kill

The base is current `develop`. The PR targets `develop`.

## Files

- `crates/cleat-js-plugin/` (the interrupt/poll path and the native built-ins it can bound), its tests, the D1 probes, and `packages/cleat-ts/DIVERGENCES.md` / contract docs for any stated limit.
- **Not**: other SDKs' defer paths (#4183 decides those), the suite's CI wiring (#4181), `tiers.yaml`.

## The guarantee

- A killed TypeScript workflow runs its defer bodies exactly as before the kill, in every endless shape the probes cover.
- The poll gap after the fix is measured and reported (fuel and wall time), not asserted.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.
- A Rust build is required; do not leave target/ growth unbounded beyond what the build needs.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks the measured gap against the probe it came from, and that no endless shape was removed from the probe set to make the test pass.

## Other

- **`Refs #4182`** on its own line. READY, not a draft.
- **Time:** 180-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
