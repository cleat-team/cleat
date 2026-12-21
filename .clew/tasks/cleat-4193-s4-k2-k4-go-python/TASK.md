cleat#4193 S4: classes K2 and K4 for Go and Python; wake mode, g1/g2/h templates, resumable wait

## Why this task exists

Slice S4 of the cross-SDK conformance suite (cleat#4193, `docs/design/cross-sdk-conformance.md` §8 S4
row): classes **K2 and K4** for Go and Python — the `wake` replay mode; the `g1`, `g2` and `h` templates
with every wait as X and the Go sleep cross-check against `TestGoDeferSuspensionRule`; `U.wait` and
`U.busy` for `set-scope`; `S.not-acquired` (contended lock, recorded, not a suspension) and
`N.no-store` for `acquire-lock`; timeouts `L.timeout.neg`, `.zero`, `.max`, `.wrap`; the resumable
wait's `I.*` and its in-step pattern (re-entry tokens earn `I.*`, the final token every other credit);
host seeds for every handle-taking K2 X with `wake` blocks settling by name, and `$from` produce-then-use
cases in `fresh` and `replay`; `D0.registration` for components; K2/K4 call-table rows → `required`;
K2/K4 identities → `covered` for Go and Python.

## For this task

Read cleat#4193, `docs/design/cross-sdk-conformance.md` in full (§3.2–3.6, §4, §5.2–5.4, §6.1–6.6,
§7.4–7.5, §8 S4 row), the merged `tests/hostcalls/` tree and guests, ABI.md §2.10c, `:811`, `:1317`,
`:714`, and issues #4144, #4189, #4153, #4537 before planning.

- The `wake` replay mode and host seeds (a `running` child, a `pending` promise) with `wake` blocks
  that settle them by name; the `g1`, `g2`, `h` templates (§3.6); the resumable wait's declared op
  pattern and Go's `composite-only: WaitForEventResumable`, `method: WaitForEvent` (§6.6); the
  `d_slot` of every `neverRefuse` K2/K4 step re-derived as `D3.answers` with `by: spec-refuse`.
- The 18 case files (8 K2, 10 K4), roughly 35 cases; dispatch arms only as needed in the Go and Python
  guests; K2/K4 rows of `calls.json` → `required` with their files.
- The §6.2 fixtures marked S4: the early stop in `g1`, and the `d0reg`, `g1`, `g2`, `h` template pins.
- `tests/hostcalls/inventory.json`: K2/K4 identities → `covered` for Go and Python, with **two stated
  exceptions only**: (1) an identity §3.4 declares unsupported for that SDK stays `listed pending` with
  its issue and earns no credit; (2) for Python, `wit:durable-await-child` is `listed pending: …
  #4537`, and its `g1`/`g2`/`h` tuples are in `known-failures.json` with `abi_cite: "ABI.md:714"` and
  the exact `departures` of their first run. Any other tier-1 departure is a stop-and-file, not an
  entry.
- Standing L rows expected: #4144/#4189 (`6c8678a5`, timeout <= 0 does not wait); zero timeouts record
  one event and replay from it (ABI.md:811, :1317, cleat#4153). The Go sleep cross-check uses the
  measured defer-suspension results in ABI.md §2.10c.
- **Not:** S5/S6 other SDKs, CI workflow changes, engine changes beyond what a tier-1 stop-and-file
  requires (none expected in this PR), the design document, #4184.

## Acceptance

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification (the
  aggregate output showing every K2/K4 identity covered or the two stated exceptions; any defect found,
  filed, with its issue number; the guard and tree-scanning guards; red-before/mutation evidence),
  Deviations (or none), Not done, changelog per repo policy; trailers contiguous and last; merge is by
  the agent.
- CONTRACT.md is binding.
