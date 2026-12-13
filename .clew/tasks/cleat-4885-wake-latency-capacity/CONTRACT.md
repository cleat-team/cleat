# Contract: cleat#4885 remainder — wake latency and parked capacity

The base is current `develop`. The PR targets `develop`.

## Files

- `docs/benchmarks/wake-latency.md` (new), `testdata/` additions (a harness or extensions of the step-throughput one — new directory preferred), one report script, and the policy changelog line.
- **Not** engine, worker or SDK behaviour, `docs/benchmarks/throughput.md`'s numbers, `.github/workflows/`, `deploy/`, the pin, or `CHANGELOG.md`.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Databases run in this task's own containers only; never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.
- State the machine (model, cores, RAM) and the database configuration in the document's honesty block.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the honesty block, the trigger definitions and one number's derivation; labels anything unsettled UNMEASURED. A reviewer does not re-run the benchmark.

## Other

- **`Refs #4885`** (or `Closes` only if the task's coverage rule is met). READY, not a draft.
- The body carries: what was measured and where; the honesty block; the raw-rows location and the report command; Chromium-free reproducibility (which commands rerun it); Deviations (or "none"); Not done.
- **Time:** 180-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
