cleat#4453: transient sum.golang.org and registry failures inside test and guest builds are retried from a warm cache, not paid for with a re-run

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits the module-download path inside tests and guest builds (a shared helper or `scripts/`), its callers, tests, and the CI steps only if a script-side fix cannot reach them (then stop and name it). It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4453: three CI failures on 2026-11-23 were transient `sum.golang.org` stream errors — inside `cleat build`, inside a guest build in `TestPluginCalls_MultiDB` (required `Layer 3 — Multi-DB`), and inside `Chaos sample` — each fixed by re-running a job, each costing a reviewer and blocking a required context. Registry quota pulling `mysql:8.4` did the same in two other legs.

**Read at your head:** how `cleat build` and the guest builds fetch modules (the steps whose logs show `verifying module: … sum.golang.org/tile/...`), what the jobs already warm (`GOMODCACHE`, any pre-download step), `GOFLAGS`, and the issue's directions.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4453` on a line of its own, whose body says "Closes nothing."**

1. **Make the module downloads a retried, warm-cache operation:** a small shared helper (a shell function or a Go helper used by both `cleat build` and the guest build path) that runs `go mod download` with a bounded retry on a transient stream/network error (say the bound and the classified errors), using the job's warmed `GOMODCACHE` where one exists.
2. **Prove it:** a test that makes the download fail transiently then succeed (a fake proxy or a stubbed transport) shows one retry and success; the helper's retry does **not** swallow a real verification failure (checksum mismatch fails at once).
3. **Say what is not covered:** the registry-quota pulls (image, not Go modules) — name the cause and whether a retry there is in scope (it is not, unless a script this task owns already wraps them).
4. **One `changelog.d/` fragment** if behaviour ships.

**Not for this task:** the module graph, any test that measures CI duration, any workflow file without naming it, any migration.

## Acceptance

- The transient failure is retried with a stated bound; a checksum mismatch fails immediately; the fake-transport test shows both.
- The helper is used by both the `cleat build` path and the guest build path (or the one that exists is named).
- `gofmt`/`go vet`/the touched tests, shellcheck where shell, the guards.
