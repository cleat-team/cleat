ci: pin one wasm-tools version across every workflow and the python-toolchain Dockerfile (1.255.0 and 1.263.0 today)

Read cleat#3923. At `develop` `96e96e04` the pin sites are (re-derive with `git grep -n 'WASM_TOOLS_VERSION\|WASM_TOOLS_SHA256' origin/develop`):

- `.github/workflows/tier1-gate.yml` — `WASM_TOOLS_VERSION: "1.255.0"`, `WASM_TOOLS_SHA256: a62237f4…3072`, fetched by `scripts/fetch-wasm-tools.sh`
- `.github/workflows/chaos.yml`, `.github/workflows/engine-stack-move.yml`, `.github/workflows/hostcalls.yml` — the same 1.255.0 + digest (copies of tier1-gate's pin)
- `.github/workflows/e2e-cross-language.yml` — `WASM_TOOLS_VERSION: "1.263.0"`, `WASM_TOOLS_SHA256: 21c036c1…5431`; its comment says unifying the sites is a separate change
- `scripts/docker/python-toolchain.Dockerfile` — `ARG WASM_TOOLS_VERSION=1.255.0`, downloaded from the release with no digest check

The issue says three sites; there are six now. Choose ONE version and use it everywhere.

**For this task.** ONE PR to `develop`, READY, `Closes #3923`, branch `feature/cleat-3923-wasm-tools-single-version`.

1. **Choose by measurement, not by preference.** Both pins are already in the tree. Before choosing, check what each version offers for the subcommands the tree uses: `wasm-tools --version`, `wasm-tools component --help` (is `component decompose` present?), `wasm-tools component wit`, `wasm-tools validate` on a fixture. Prefer `1.255.0` (five of the six sites, the dev container, the tier1-gate pin) unless a measurement shows `e2e-cross-language.yml` or the Dockerfile needs something only `1.263.0` has — then state the measurement and move all sites to 1.263.0.
2. **Unify.** Change every site to the chosen version with its matching offline SHA256 (re-derive the digest: `sha256sum` of the release tarball for that version, and say whether you re-verified its SLSA attestation with `gh attestation verify`). e2e-cross-language.yml moves to the chosen version + digest and its "unifying is a separate change" comment is rewritten. Update every comment that states why its version is what it is.
3. **Dockerfile digest.** Add a sha256 check to the Dockerfile's wasm-tools download for the chosen version (it currently has none), or state in the PR body why it cannot (say which proof is UNMEASURED).
4. **Verify** (each command with its result line): `bash scripts/fetch-wasm-tools.sh --self-test`; `bash scripts/lint.sh` (the workflow guard); `python3 scripts/check-workflow-guards.py` if that is how the repo runs it (find it in the workflows); a grep proof that no other version string remains; `docker build` of the Dockerfile only if a local engine is available — otherwise UNMEASURED, and say so. A workflow YAML change is not run here: the remote runs are UNMEASURED until CI.
5. **Changelog:** CI-only change — no fragment needed; say so on its own line in the PR body, or add the `Changelog: none - CI toolchain pin` line if a guard demands one (`changelog.d/README.md`).
6. **Not in scope:** changing how the engine or SDK uses wasm-tools, `scripts/fetch-wasm-tools.sh`'s retry policy, caching, or any other tool pin (Go, Node, Python).

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #3923` on its own line; body: the chosen version and the measurement behind it, every site changed with the digest, each command with its result line, Deviations (or none), Not done; every claim carries READ, MEASURED or UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
