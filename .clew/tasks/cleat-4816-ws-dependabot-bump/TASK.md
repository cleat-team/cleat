cleat#4816 (deps): bump ws past 8.23.0 in the two DBOS example lockfiles, closing Dependabot #128 and #129

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `examples/integration-hub-dbos-port/package-lock.json` and `examples/order-lifecycle-dbos-port/package-lock.json` (and their `package.json` only if an override is needed), one `changelog.d/` fragment. It must not run beside another task or pull request that changes those two examples: if you find one open when you start, stop and say so.**

## Why this task exists

Dependabot #128 and #129 are open **high**: `ws` `>= 8.0.0, < 8.23.0`, GHSA-37g9-w4hg-h9qr (memory-exhaustion DoS via unbounded automatic pong responses), in the two example lockfiles (`ws` 8.22.0 today). The examples are demos, not the product, but they ship on the default branch and are part of the security posture.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4816` on a line of its own, whose body says "Closes nothing."** (The dependabot alerts are closed by the dependency graph after the merge, not by a closing keyword.)

1. **Bump `ws` to >= 8.23.0** in both lockfiles, using the examples' own package manager so the lockfile stays consistent (`npm install`/`npm update ws` inside each example, then verify `node_modules/ws` version in the lockfile). If `ws` is transitive only, an `overrides` entry in `package.json` is acceptable — say why in the PR.
2. **Show it did not break the examples**: whatever the examples' own check is (a build, a type check, a test) — run it in both and quote the summary. If an example has no check, say so and run `npm ci` in it.
3. **Say whether the dependency graph will clear the alerts** after the merge (the alerts re-evaluate on the next push), and whether any other lockfile in the repo carries the same `ws` range (search for it; report, do not fix unrelated ones).
4. **One `changelog.d/` fragment**: the examples' `ws` is past GHSA-37g9-w4hg-h9qr.

**Not for this task:** the CodeQL alert (#20 has its own diagnosis task), any other dependency, the product's own dependencies, or a `.github/` change.

## Acceptance

- The lockfile change is minimal and reproducible; the version in both lockfiles is >= 8.23.0.
- The examples' check result is quoted.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
