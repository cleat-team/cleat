cleat#4674: `wasmtime-archive.sh prepare` keeps the other platform's library it finds in the destination, or says aloud that it removed it

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `scripts/wasmtime-archive.sh` (`prepare`'s staging, its message, and its self-test) and one `changelog.d/` fragment if the script's behaviour is user-visible (say which). It must not run beside another task or pull request changing that script: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4674, and **we hit it ourselves**: `prepare` (`scripts/wasmtime-archive.sh:293`) stages the module tree with `find . -type f ! -name '*.a' …` (:340), writes **only the requested platforms'** `libwasmtime.a` (:345-360, default `host_platform` at :304), records only those in the manifest (:363), then `rm -rf "$dest"` and moves the stage over it (:367-372). So a prepare **for one platform silently deletes the other platform's libraries**. Measured reproduction (the issue's, and ours): prepare on this machine (macOS/arm64) → `build/macos-aarch64/libwasmtime.a` and `go vet ./engine/` pass; bind-mount the checkout into the `cleat-py-toolchain` container and run `prepare --platforms linux-aarch64` → exit 0, but back on the host `build/macos-aarch64` holds only `empty.go` and `go test ./engine/` fails with `ld: library 'wasmtime' not found`; preparing on the host again restores macOS and drops Linux. Only `--platforms macos-aarch64,linux-aarch64` keeps both. A "prepare succeeded" that broke the tree is the failure shape a worktree hits when it is prepared once for one consumer and then used by another.

**Read at your head, and quote what you find:** `prepare`'s staging copy, the platform loop, the manifest, the `rm -rf`/`mv`; the script's message functions (`unmeasured`, the "not installed" line) and its `self_test` (:455); the CI invocations (which platforms each job asks for).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4674` on a line of its own, whose body says "Closes nothing."**

1. **Keep what is already there:** when the destination holds other platforms' `libwasmtime.a` (and their manifest entries), the stage preserves them — copy them into the stage before the move — so a prepare for one platform never removes another. If a preserved library is stale against the archive the run just unpacked, say how you decide (same archive version; otherwise state the rule).
2. **Or say it aloud — but choose one and be explicit:** if preserving is not the right call for some platform pair, the script must **name every library it removes** on stderr and in the manifest, and the PR says why that is the decision. A silent removal is the bug; both fixes end it.
3. **The test that would have caught it:** a `prepare` for platform A over a directory already prepared for platform B leaves B's library in place and usable; run the self-test both ways (A then B, B then A) with a stub archive if a real download is too heavy. **Mutant: restore the wipe → red**, named.
4. **Our own reproduction as the known positive:** show the before state (prepare for the other platform deletes this one's library) and the after state (it survives), with the commands and their results.
5. **Changelog:** `fixed:` if the script's behaviour is user-visible; `none` otherwise — say which.

**Not for this task:** which platforms CI asks for; the archive's contents; the tool checks; any workflow change; any migration.

## Acceptance

- A prepare for one platform leaves another's library present and usable (or names every removal and the PR justifies it); the both-ways self-test exists; the mutant is red and named; the reproduction is shown.
- `bash -n`, the script's `self_test`, and any other guards the repo runs over `scripts/`.
- What the task asks for is built, or the PR says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding where this file and it disagree.
