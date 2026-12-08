cleat#4850: the rest-bucket pins apply at any bucket count — or a guard refuses a bucket-count change — the 4-way split silently voided them

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `scripts/tier-gate.sh` (`rest_shard_names`, the pin table and its recipe comment) and its self-test, one `changelog.d/` fragment if the change ships. It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4850 (filed from the 4-way fan-out, #4833): `rest_shard_names` applies the 334 heavy-test pins **only when the rest bucket count is 2** (`if n == 2 and name in pins`). With four rest buckets the pool silently falls back to `sha1 % 4` — uniform **by name, not by time** — which is why rest shard 7/8 ran **35 min against 24–28 for its siblings** (run 48082087269) and is now the whole critical path of the gate. The pins are the one mechanism that would have balanced it.

**Read at your head, and quote what you find:** `scripts/tier-gate.sh`'s `rest_shard_names` and the pin table with the **recipe comment already there** for re-deriving it; the self-test; run 48082087269's per-shard durations and the log the recipe consumes.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4850` on a line of its own, whose body says "Closes nothing."**

1. **Re-derive the pins for four buckets by the recipe in the comment** (or delete the pin table honestly and say so) — and make the pins apply **at any bucket count** they were derived for, refusing to fall back silently when the count changes.
2. **A guard** so a bucket-count change cannot silently void the pins again: the self-test fails when the pins exist and the count does not match what they were derived for, with the message saying what to re-derive.
3. **Show the effect:** the new per-shard split (from the recipe's data) and, if a run allows, the measured shard durations; at minimum the counts per bucket before/after.
4. **One `changelog.d/` fragment** if the change ships.

**Not for this task:** the bucket counts themselves, any test's content, any workflow file, any migration.

## Acceptance

- The pins apply or the check refuses; the guard turns red on a count change; the before/after split is in the PR.
- `bash -n`, shellcheck, `tier-gate.sh --self-test` and `--verify-shard-coverage 8 --engine-buckets 4` pass.

CONTRACT.md is binding where this file and it disagree.
