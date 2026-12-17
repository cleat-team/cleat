cleat#4712 (measure, loaded) round 14: close the round-3 findings and run one real cell from the shipped runner

## Why this task exists

Owner has lifted the person-review hold on PR #5070 (2026-12-15 21:46Z). The prior task branch `feature/cleat-4712-burst-under-load-13` (PR #5070, head `d020a5b2`) carries the harness and note; its round-3 review, the person review, and contract round 10 name the remaining items. This rework adopts that branch, closes them, and opens a **fresh** PR (the old PR is closed so its files are not serial-held). Do not redo the measurement design or the 13 rounds of contract revisions.

## For this task

- **Base and branch:** current `develop` plus PR #5070's tree. Fetch `origin/feature/cleat-4712-burst-under-load-13` and start your task branch from `FETCH_HEAD` (head `d020a5b2`) before editing, so the diff is only your fixes on top of that tree.
- **Marker check (round-3 SHOULD_FIX, BLOCKER in person review):** `docs/design/idle-pass-burst-under-load.md:111` runs `test ! -e "$ULOAD_DISK_MARKER" && make wasmtime-archive`, which passes vacuously when the variable is unset (`test ! -e ""`). Use the script's resolved default (`MARKER=${ULOAD_DISK_MARKER:-/Users/Shared/localssd/rcownie/DISK-LOW}`, `.sh:54`) or `${ULOAD_DISK_MARKER:?...}` and align the `.sh:5` header comment; show with the variable unset and with a marker file present that the check refuses.
- **One real cell from the shipped runner (contract round 10, person-review item 1):** run `docs/design/idle-pass-burst-under-load.sh pg <outdir> ULOAD_N=1000 ULOAD_ROUNDS=6` on a quiet host (its host-load gate must pass; if the host is too busy, wait/retry or record the readiness stop — never publish a non-qualifying cell). Append its provenance and rows beside the existing rows. State clearly in the note and PR body that the earlier rows came from runner `4dbebd7a` (script blob `3acc274c`) and what changed in the runner afterwards (`run_bounded` status race, removal/cleanup fixes, generated-content hash, `CLEAT_TEST_DB`), or replace them with the new cell if it qualifies.
- **Round-3 SHOULD_FIXes:**
  1. Process lifetime: the watchdog signals the leader PID alone and a further signal can interrupt the watchdog wait; descendants can survive the leader. Make termination cover the group within the shared budget and add the two deterministic fixtures the review named as UNMEASURED (fork-before-registration interruption; a TERM-resistant descendant), verifying child, descendant and watchdog death.
  2. `docs/design/idle-pass-burst-under-load.md:32-42` misstates the `possible_harm` rule and the PostgreSQL N=10,000 verdicts against the busy control (B/S gap +300,581 µs against a 34,845 µs spread; B/S and M/S are `possible_harm`). Describe the alternative triggers in `cmd/cleat-worker/tenant_scale_burst_under_load_stats_test.go:158-165` and qualify the host attribution.
  3. Mutation record (CLAUDE.md rule 6): run mutants (a) restoring the `[ -n "$CID" ] && rm_one "$CID"` fallback against the no-fallback/`psfail` cases and (c) the `psfail` case against the old `run_bounded` loop; state (b) fingerprint back to metadata hash and (d) `CLEAT_TEST_DB` left set as unguarded if they stay so; update the PR body's PASS count and correct/remove the stale M16 row; add each mutant's command to the transcript; re-wrap `md:68-71` if still long.
- **Not:** changing the verdict ("harm not shown") unless the new cell changes it (say so if it does); implementing a bound or changing a default (owner decides); touching other files.

## Acceptance

- `Refs #4712`; `no-changelog: measurement`; READY PR; body with rows, statistics and control spread; harness and exact rerun command; the verdict; Deviations updated (runner revision and changes); Not done; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
