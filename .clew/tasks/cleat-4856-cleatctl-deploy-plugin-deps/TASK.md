cleat#4856: `cleatctl deploy` records the binary's own plugin_deps on the new row, not the previous version's, so the row and the binary cannot disagree

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/cleatctl/deploy.go` (the `pluginDeps` carry-forward and the `EnforcePluginDeps` call) and its tests, one `changelog.d/` fragment if the behaviour change ships. It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4856 (found while building cleat#4526): `cleatctl deploy` carries the **previous** version's plugin list forward — `pluginDeps = latest.PluginDeps` at `cmd/cleatctl/deploy.go:294`, with `{}` on a first deploy — while the wasm binary it stores keeps the names its own build stamped. Where the two differ the row and the binary disagree; `cleat deploy` (the other deploy path) records the binary's names from its metadata (`cmd/cleat/main.go:604` writes `derivePluginDeps(usage)` into the binary; its row comes from `meta.PluginDeps` at ~1218). On replay the worker compares a version's row with the binary serving that version (`engine/version_compat.go`, called from `cmd/cleat-worker/setup.go`), so a mismatch makes `Execute` return `version validation failed`. cleat#4526 makes every build carry names, so the disagreement becomes reachable in ordinary use.

**Read at your head, and quote what you find:** `cmd/cleatctl/deploy.go` around the carry-forward (~294) and the `EnforcePluginDeps(ctx, pluginSrc, engine.BinaryPluginDeps(wasmBytes), pluginDeps, …)` call (~335); `cmd/cleat/main.go`'s `PluginDeps`/`derivePluginDeps` and `meta.PluginDeps` uses; `engine.BinaryPluginDeps` (`engine/plugin_deps_check.go:88` — reads the metadata, returns nil when there is none); the version-compat check in `engine/version_compat.go` and where the worker calls it; `cmd/cleatctl/deploy_plugin_roundtrip_test.go`, `deploy_unchanged_test.go`, `a_cli_deploy_naming_an_unregistered_plugin_is_refused_test.go`, `deploy_runs_on_every_dialect_test.go`.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4856` on a line of its own, whose body says "Closes nothing."**

1. **Record the binary's own names on the row.** Replace the `latest.PluginDeps` carry-forward with the deps the wasm binary itself carries — `engine.BinaryPluginDeps(wasmBytes)`, `{}` when it returns nil — so the new row and the binary it stores agree by construction, the same source `cleat deploy` records. Keep every other field's semantics as they are (ABI, `MinVersion` = previous version, the dedup path, `EntryPointSchemas`, `Exposure`, `InputValidationDisabled`): deploy semantics belong to cleat#3600, and this task changes the plugin_deps source only.
2. **Say what changed for callers:** a first deploy now records the binary's names rather than `{}`; a redeploy of a binary whose names changed records the new names rather than inheriting the old. One `changelog.d/` fragment (`changed:`/`fixed:` — say which, and why).
3. **Tests, each falsified by a named mutant (red test names in the PR body):**
   - **The disagreement case:** v1 deployed naming a plugin, then a v2 binary naming a different set deployed through `cleatctl` → the new row's `plugin_deps` equals the v2 binary's names. **Mutant: restore the carry-forward → red.**
   - **The replay consequence:** the version-compat check run against the new row and the new binary accepts (no `version validation failed`). **Mutant: as above → red.**
   - **First deploy:** records the binary's names, not `{}`. **Mutant: `{}` on first deploy as before → red.**
   - **The refusal is unchanged:** a binary naming a plugin the store cannot serve is still refused by `EnforcePluginDeps` (the existing test must stay green; say it did).
4. **Per-dialect runs** for any test over `registeredBackends`: run with only that DSN set, read the skip names, and put the 4-line `scripts/skip-ledger.d/` fragment in the same commit. Run `scripts/check-skips.sh` and the migration guards (no migration here, but the guards run over the tree) before the first push.

**Not for this task:** what `cleat deploy build` writes into metadata (`derivePluginDeps`); the enforcement policy, `ErrUnmetPluginDeps` or the override (`engine/plugin_deps_check.go`); `engine/version_compat.go`'s rules; any other field of the definition row; any migration.

## Acceptance

- The row's `plugin_deps` is the binary's own list on first deploy and on redeploy; the replay comparison passes; the unregistered-plugin refusal still fires; the four mutants are red and named.
- `gofmt`, `go vet`, the touched packages' tests, the guards; the PR body states the commands and their result lines.
- What the task asks for is built, or the PR says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
