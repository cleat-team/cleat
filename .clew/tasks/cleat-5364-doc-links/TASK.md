cleat#5364: fix the verified broken relative links and dead anchors in error-codes, troubleshooting, contributor guides, upgrading and CHANGELOG

Read cleat#5364 (the full verified list), then each file at the pushed head under `origin/develop`: `docs/reference/error-codes.md` (:31-52), `docs/troubleshooting.md` (:40, :60, :191, :319, :341, :623, :712, :844, :972, :990, :1003, :1006), `docs/contributor/plugins/plugin-migration-guide.md:61`, `docs/contributor/plugins/plugin-security.md` (:4, :1007), `docs/operations/deploying-to-production.md:432`, `docs/operations/upgrading.md:398`, `CHANGELOG.md:696`. One PR; docs only.

**1. Anchors.** Fix each to the real GitHub heading id at the head (verify by reading the heading text and slugging it; if a heading has an explicit `{#id}` use it):
- `docs/reference/error-codes.md` — all 20 rows of the "Error Code Overview" table link with 2 hyphens (`#e001--goroutines`); headings are `## E00N -- Title`, so ids have 4 hyphens (`#e001----goroutines`). Fix every row, and E016's wrong slug (`osenv` vs `osgetenv`).
- `docs/troubleshooting.md:40` → the heading says "and": `#5-worker-scaling-and-performance`.
- `docs/troubleshooting.md:60` → `#61-determinism-violation-codes-e001--e021`.
- `docs/contributor/plugins/plugin-security.md:1007` → `#9-monitoring`.
- `docs/operations/upgrading.md:398` → `#rolling-back-a-schema-migration--there-is-no-down-path`.
- `CHANGELOG.md:696` — the target id does not exist; the relevant heading is `### An update to a run that has finished` (`an-update-to-a-run-that-has-finished`). Change only the link; do not touch `[Unreleased]` (the release fold rewrites it).

**2. Relative paths.**
- `docs/contributor/plugins/plugin-migration-guide.md:61` → `../../../plugins/llm/plugin.json`.
- `docs/contributor/plugins/plugin-security.md:4` — the link target `../plans/plugin-security-model.md` never existed; remove the link (keep the words) or point at the real security doc (`docs/explanation/security-model.md` or `plugin-security.md` itself — read both and pick the right one, say which).
- `docs/operations/deploying-to-production.md:432` → `../reference/database-backends.md#82-index-strategy`.
- `docs/troubleshooting.md` at :191, :319, :341, :623, :712, :844, :972, :990, :1003 — source-file links (`engine/credentials.go`, `engine/mssql_store.go` ×2, `plugin/plugin.go` ×2, `plugin/recovery.go` ×2, `engine/version_gc.go`, `engine/errors.go`) need a `../` prefix.
- `docs/troubleshooting.md:1006` → `../reference/database-backends.md` (the file was renamed).

**3. Do not touch the verified-fine links** (the `#L<N>` GitHub permalinks in `docs/benchmarks/wake-latency.md`; the anchors into `ABI.md`/`ABI.md#249-plugin_call` cited from the plugin guides). If a listed anchor turns out already right at the head (a fix landed since the review), say so in the PR and leave it.

Verify: for each changed link, re-read the target file and heading at the pushed head (state it); `git diff --stat` shows only the listed files; the repo's tree-scanning guards on docs; no Go change, so no `go test`. Out of scope: building a link checker (filed separately), other link classes, prose rewrites.

PR: READY; `Closes #5364` on its own line; body Summary, Verification (each command with its result line), Deviations (or none), every file:line true at the pushed head; branch `feature/cleat-5364-doc-links`; merge by the agent; never merge on red. Docs-only: light merge gate (D58).
